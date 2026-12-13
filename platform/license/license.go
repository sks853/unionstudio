// Package license 管理插件许可证：哪些插件免费、哪些需要授权码、授权是否有效。
//
// 存放位置是实例目录下的 licenses.json，格式刻意做成可手改的：
//
//	{"plugins":{"http-dl":{"kind":"free"},
//	            "pro-tools":{"kind":"paid","key":"US-AB12-CD34-EF56-7G8H","expires":"2027-06-30"}}}
//
// 平台只做「格式 + 校验位 + 有效期」三件事，不联网、不查服务器：
// 部署在内网、断网的机器同样要能判断授权状态。授权码的自校验位由本包
// MakeKey 生成，分发渠道在平台方手里，运行期不持有任何秘密。
//
// 本包是叶子包：只依赖标准库。
package license

import (
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// 许可证类型。
const (
	KindFree  = "free"  // 免费插件，视为始终授权
	KindPaid  = "paid"  // 付费插件，需要有效授权码
	KindTrial = "trial" // 试用，需要授权码且带到期日
)

// Item 是落盘的一条许可证。
type Item struct {
	Kind     string   `json:"kind"`
	Key      string   `json:"key,omitempty"`
	Expires  string   `json:"expires,omitempty"` // YYYY-MM-DD；空表示不过期
	Features []string `json:"features,omitempty"`
	Holder   string   `json:"holder,omitempty"` // 授权给谁，仅作展示
	Note     string   `json:"note,omitempty"`
}

// Requirement 是插件清单里申报的授权要求。
type Requirement struct {
	Required bool
	Features []string
}

// Status 是给界面看的一条状态。
type Status struct {
	ID         string   `json:"id"`
	Kind       string   `json:"kind"`
	Required   bool     `json:"required"`
	Authorized bool     `json:"authorized"`
	Reason     string   `json:"reason,omitempty"`
	Expires    string   `json:"expires,omitempty"`
	Holder     string   `json:"holder,omitempty"`
	Features   []string `json:"features,omitempty"`
	Missing    []string `json:"missing,omitempty"` // 清单要求但许可证没给的能力
}

// File 是 licenses.json 的外层结构。
type File struct {
	Plugins map[string]Item `json:"plugins"`
}

// Store 是内存中的许可证表，读写都要落盘，所以带锁。
type Store struct {
	mu    sync.RWMutex
	path  string
	items map[string]Item
	now   func() time.Time
}

// Open 读取许可证文件。文件不存在视为「全部免费」，不报错。
func Open(path string) (*Store, error) {
	s := &Store{path: path, items: map[string]Item{}, now: time.Now}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return s, nil
		}
		return nil, fmt.Errorf("读取许可证文件失败: %w", err)
	}
	var f File
	if err := json.Unmarshal(trimBOM(raw), &f); err != nil {
		return nil, fmt.Errorf("许可证文件不是合法 JSON: %w", err)
	}
	for id, it := range f.Plugins {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		it.Kind = normalizeKind(it.Kind)
		it.Key = NormalizeKey(it.Key)
		s.items[id] = it
	}
	return s, nil
}

// Path 返回许可证文件位置。
func (s *Store) Path() string { return s.path }

// Status 计算单个插件的授权状态。
func (s *Store) Status(id string, req Requirement) Status {
	id = strings.TrimSpace(id)
	st := Status{ID: id, Kind: KindFree, Required: req.Required, Authorized: true, Features: req.Features}

	s.mu.RLock()
	it, has := s.items[id]
	now := s.now()
	s.mu.RUnlock()

	if has {
		st.Kind = normalizeKind(it.Kind)
		st.Expires = it.Expires
		st.Holder = it.Holder
	} else if req.Required {
		// 清单要求授权但本地没登记：按付费处理，界面提示去填授权码。
		st.Kind = KindPaid
	} else {
		return st
	}

	if st.Kind == KindFree {
		st.Authorized = true
		return st
	}

	if !has || strings.TrimSpace(it.Key) == "" {
		st.Authorized = false
		st.Reason = "未填写授权码"
		return st
	}
	if err := ValidateKey(it.Key); err != nil {
		st.Authorized = false
		st.Reason = err.Error()
		return st
	}
	if exp := strings.TrimSpace(it.Expires); exp != "" {
		day, err := time.Parse("2006-01-02", exp)
		if err != nil {
			st.Authorized = false
			st.Reason = "到期日格式应为 YYYY-MM-DD"
			return st
		}
		// 到期当天仍然可用，从次日零点起失效。
		if now.After(day.Add(24 * time.Hour)) {
			st.Authorized = false
			st.Reason = "授权已于 " + exp + " 到期"
			return st
		}
	}
	if st.Kind == KindTrial && strings.TrimSpace(it.Expires) == "" {
		st.Authorized = false
		st.Reason = "试用授权必须带到期日"
		return st
	}

	granted := map[string]bool{}
	for _, f := range it.Features {
		granted[strings.ToLower(strings.TrimSpace(f))] = true
	}
	for _, want := range req.Features {
		if !granted[strings.ToLower(strings.TrimSpace(want))] {
			st.Missing = append(st.Missing, want)
		}
	}
	if len(st.Missing) > 0 {
		st.Authorized = false
		st.Reason = "授权不含能力: " + strings.Join(st.Missing, ", ")
		return st
	}
	st.Authorized = true
	st.Features = it.Features
	return st
}

// All 返回已登记的许可证，按 id 排序。
func (s *Store) All() map[string]Item {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string]Item, len(s.items))
	for k, v := range s.items {
		out[k] = v
	}
	return out
}

// Set 写入一条许可证并落盘。
func (s *Store) Set(id string, it Item) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("插件 id 不能为空")
	}
	it.Kind = normalizeKind(it.Kind)
	it.Key = NormalizeKey(it.Key)
	if it.Kind == KindPaid || it.Kind == KindTrial {
		if err := ValidateKey(it.Key); err != nil {
			return err
		}
	}
	if exp := strings.TrimSpace(it.Expires); exp != "" {
		if _, err := time.Parse("2006-01-02", exp); err != nil {
			return errors.New("到期日格式应为 YYYY-MM-DD")
		}
	}

	s.mu.Lock()
	s.items[id] = it
	s.mu.Unlock()
	return s.save()
}

// Clear 删除该插件的登记，回到「未登记」状态。
func (s *Store) Clear(id string) error {
	s.mu.Lock()
	delete(s.items, strings.TrimSpace(id))
	s.mu.Unlock()
	return s.save()
}

// save 原子落盘：先写临时文件再改名，避免掉电留下半个 JSON。
func (s *Store) save() error {
	s.mu.RLock()
	f := File{Plugins: make(map[string]Item, len(s.items))}
	for k, v := range s.items {
		f.Plugins[k] = v
	}
	s.mu.RUnlock()

	raw, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "licenses-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(append(raw, '\n')); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	_ = os.Chmod(name, 0o600)
	return os.Rename(name, s.path)
}

// ---------- 授权码 ----------

// 授权码是一串自校验的字符：US-XXXX-XXXX-XXXX-CCCC。
// 最后一组是前三组的 CRC32（十六进制后 4 位），
// 平台无需保存密钥也能挡住手抄错一位的情况。
const keyPrefix = "US"

const keyAlphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ"

// NormalizeKey 去掉空白与多余分隔，统一成大写。
func NormalizeKey(raw string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(strings.TrimSpace(raw)) {
		if strings.ContainsRune(keyAlphabet, r) {
			b.WriteRune(r)
		}
	}
	s := b.String()
	s = strings.TrimPrefix(s, keyPrefix)
	if len(s) != 16 {
		// 长度不对就原样返回，交给 ValidateKey 报错；
		// 不做"尽力修复"，避免把错码修成另一个合法码。
		return strings.ToUpper(strings.TrimSpace(raw))
	}
	return keyPrefix + "-" + s[0:4] + "-" + s[4:8] + "-" + s[8:12] + "-" + s[12:16]
}

// ValidateKey 校验授权码格式与校验位。
func ValidateKey(key string) error {
	k := NormalizeKey(key)
	parts := strings.Split(k, "-")
	if len(parts) != 5 || parts[0] != keyPrefix {
		return errors.New("授权码格式应为 US-XXXX-XXXX-XXXX-XXXX")
	}
	body := parts[1] + parts[2] + parts[3]
	want := parts[4]
	for _, r := range body + want {
		if !strings.ContainsRune(keyAlphabet, r) {
			return errors.New("授权码只能包含数字与大写字母")
		}
	}
	if checksum(body) != want {
		return errors.New("授权码校验位不匹配")
	}
	return nil
}

// MakeKey 按校验位算法拼出一个授权码。仅用于签发与测试：
// 它不包含持有者信息，防伪靠平台方的分发渠道。
func MakeKey(seed string) string {
	body := normalizeBody(seed)
	return keyPrefix + "-" + body[0:4] + "-" + body[4:8] + "-" + body[8:12] + "-" + checksum(body)
}

// checksum 取 CRC32 的后 4 位大写十六进制。
func checksum(body string) string {
	sum := fmt.Sprintf("%08X", crc32.ChecksumIEEE([]byte(body)))
	return sum[len(sum)-4:]
}

// normalizeBody 把任意输入压成 12 位大写字母数字，够长截断、不够补 0。
func normalizeBody(seed string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(seed) {
		if strings.ContainsRune(keyAlphabet, r) {
			b.WriteRune(r)
		}
		if b.Len() == 12 {
			break
		}
	}
	for b.Len() < 12 {
		b.WriteByte('0')
	}
	return b.String()
}

func normalizeKind(k string) string {
	switch strings.ToLower(strings.TrimSpace(k)) {
	case KindPaid:
		return KindPaid
	case KindTrial:
		return KindTrial
	default:
		return KindFree
	}
}

func trimBOM(b []byte) []byte {
	if len(b) >= 3 && b[0] == 0xEF && b[1] == 0xBB && b[2] == 0xBF {
		return b[3:]
	}
	return b
}