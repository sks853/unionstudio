// Package auth 实现平台「固化清单」：把选定的插件/服务钉死，
// 第三方无法停用、移除或覆盖它们；平台方通过签发新清单来更新。
//
// 清单里每条 Pin 都用 ed25519 私钥签名，运行期用当前生效公钥验签。
// 验签失败、字段非法的条目不会中断整份清单加载（否则一条坏条目会把平台拖垮），
// 而是进入 Rejected 并附上中文原因。
//
// 本包是叶子包：只依赖 Go 标准库，不引用工程内其它业务包。
package auth

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
)

// Pin 是一条固化条目：kind/id/name/sha256/note 全部参与签名，
// sig 为 ed25519 签名的 base64 标准编码。
type Pin struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"` // "plugin" 或 "service"，其它值在加载时判为无效
	Name   string `json:"name,omitempty"`
	Note   string `json:"note,omitempty"`   // 展示给运维的一句话，如"平台核心能力，不可移除"
	SHA256 string `json:"sha256,omitempty"` // 该插件/服务包的指纹；给定时，替换包必须与之一致
	Sig    string `json:"sig"`              // ed25519，base64
}

// Reject 记录一条未能通过校验的条目及其中文原因，便于运维定位。
type Reject struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

// manifest 是 protect.json 的外层结构，pins 之外的字段一律忽略。
type manifest struct {
	Pins []Pin `json:"pins"`
}

// Set 是一份固化清单的内存形态。宿主启动时加载、运行期可热加载，
// 因此内部用读写锁保护，允许并发读取与重新加载。
type Set struct {
	mu       sync.RWMutex
	pins     map[string]Pin      // key: kind + 分隔符 + id，仅存放验签通过的条目
	compiled map[string]struct{} // 编译进二进制的受保护 id，不区分 kind，无需签名
	rejected []Reject
}

// 清单条目内部 key 的分隔符，id 规则里不允许出现该字符，避免 key 撞车。
const keySep = "\x00"

// defaultReason 是条目没有填写 Note 时给出的默认中文说明。
const defaultReason = "平台固化条目，不可停用、移除或覆盖"

// utf8BOM 是 Windows 记事本另存 JSON 时常带的字节序标记。
var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

// Empty 返回一份空清单。nil 安全：后续查询不会 panic。
func Empty() *Set {
	return &Set{
		pins:     make(map[string]Pin),
		compiled: make(map[string]struct{}),
	}
}

// Load 从文件路径加载固化清单。文件不存在时返回空集合且 err==nil；
// 文件读取失败或清单 JSON 非法时返回错误。单条条目校验失败不会中断加载。
func Load(path string) (*Set, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return Empty(), nil
		}
		return nil, fmt.Errorf("读取固化清单失败: %w", err)
	}
	return Parse(raw)
}

// Parse 从内存字节解析固化清单，用于编译期注入的清单或测试。
// 整体 JSON 非法返回错误；条目级问题进入 Rejected，不抛错。
func Parse(raw []byte) (*Set, error) {
	raw = bytes.TrimPrefix(raw, utf8BOM)

	var m manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("固化清单不是合法 JSON: %w", err)
	}

	s := Empty()
	for _, p := range m.Pins {
		s.add(p)
	}
	return s, nil
}

// Compiled 把「产品编译进二进制的受保护 id」构造成受保护集合。
// 这类 id 就在二进制里，本身不可被第三方替换，因此不需要签名。
// id 非法的条目直接忽略：编译清单由代码给出，不属于运行期可注入内容。
func Compiled(ids []string) *Set {
	s := Empty()
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if !validID(id) {
			continue
		}
		s.compiled[id] = struct{}{}
	}
	return s
}

// Merge 把另一份清单并入当前清单（文件清单与内置/编译清单取并集）。
// 同一 kind+id 以已存在者为准，不覆盖；两个入参为 nil 都安全。
func (s *Set) Merge(other *Set) {
	if s == nil || other == nil {
		return
	}

	other.mu.RLock()
	defer other.mu.RUnlock()

	s.mu.Lock()
	defer s.mu.Unlock()

	for key, p := range other.pins {
		if _, exists := s.pins[key]; !exists {
			s.pins[key] = p
		}
	}
	for id := range other.compiled {
		if _, exists := s.compiled[id]; !exists {
			s.compiled[id] = struct{}{}
		}
	}
	s.rejected = append(s.rejected, other.rejected...)
}

// Protected 判断给定 kind/id 是否在固化清单内。nil *Set 返回 false。
func (s *Set) Protected(kind, id string) bool {
	if s == nil {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	if _, ok := s.pins[pinKey(kind, id)]; ok {
		return true
	}
	// 编译清单不区分 kind：任意 kind 下命中同一 id 都视为受保护。
	_, ok := s.compiled[id]
	return ok
}

// Reason 返回可读的保护原因：受保护时优先用 Note，没有 Note 给默认中文句；
// 未保护返回空串。nil *Set 返回空串。
func (s *Set) Reason(kind, id string) string {
	if s == nil {
		return ""
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	if p, ok := s.pins[pinKey(kind, id)]; ok {
		if note := strings.TrimSpace(p.Note); note != "" {
			return note
		}
		return defaultReason
	}
	if _, ok := s.compiled[id]; ok {
		return defaultReason
	}
	return ""
}

// Pins 返回已验证通过的条目，按 kind+id 排序；nil *Set 返回空切片。
func (s *Set) Pins() []Pin {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	out := make([]Pin, 0, len(s.pins))
	for _, p := range s.pins {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// Rejected 返回验签失败或字段非法的条目及原因；nil *Set 返回空切片。
func (s *Set) Rejected() []Reject {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	out := make([]Reject, len(s.rejected))
	copy(out, s.rejected)
	return out
}

// Len 返回受保护条目总数：签名清单条目数加编译清单 id 数。
// nil *Set 返回 0。
func (s *Set) Len() int {
	if s == nil {
		return 0
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.pins) + len(s.compiled)
}

// add 校验并登记单条 Pin：通过则进 pins，不通过则进 rejected。
// 调用方已持有写锁（Parse/Merge 路径除外）。
func (s *Set) add(p Pin) {
	p.ID = strings.TrimSpace(p.ID)
	p.Kind = strings.TrimSpace(p.Kind)

	if reason := validatePin(p); reason != "" {
		s.rejected = append(s.rejected, Reject{ID: p.ID, Reason: reason})
		return
	}
	if err := Verify(p); err != nil {
		s.rejected = append(s.rejected, Reject{ID: p.ID, Reason: err.Error()})
		return
	}
	s.pins[pinKey(p.Kind, p.ID)] = p
}

// validatePin 在验签之前检查结构性字段；返回空串表示通过。
func validatePin(p Pin) string {
	if p.Kind != "plugin" && p.Kind != "service" {
		return "kind 非法：仅支持 plugin 或 service"
	}
	if !validID(p.ID) {
		return "id 只能由字母、数字、_ 或 - 组成，长度 1..64"
	}
	if strings.TrimSpace(p.Sig) == "" {
		return "签名缺失"
	}
	return ""
}

// pinKey 生成签名清单内部 key，kind 在前便于按 kind 分组排查。
func pinKey(kind, id string) string {
	return kind + keySep + id
}

// validID 校验 id：仅字母、数字、_、-，1..64 字符，与插件 id 规则一致。
func validID(s string) bool {
	if len(s) == 0 || len(s) > 64 {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
		default:
			return false
		}
	}
	return true
}
