// 设置页归内核所有：内核注册自己的区块，产品与插件只追加区块。
//
// 页面 HTML、渲染、保存端点与「改动即保存」的交互都在这一份实现里；
// 谁拥有哪个区块，谁就提供该区块的保存函数。不存在「整页交给产品声明」这条路。
package web

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

// Kind 是字段的控件类型。取值与模板、app.js 里的 data-kind 一一对应。
type Kind string

const (
	KindText     Kind = "text"
	KindNumber   Kind = "number"
	KindSwitch   Kind = "switch"
	KindSelect   Kind = "select"
	KindPassword Kind = "password"
	KindPath     Kind = "path"
	KindAction   Kind = "action"
)

// Option 是下拉项，LabelKey 走 i18n 字典。
type Option struct {
	Value    string
	LabelKey string
}

// Field 是一个可保存字段，或一个动作按钮（Kind == KindAction）。
type Field struct {
	Key      string // 保存时的字段名，产品在 Save 里按它取值
	LabelKey string // i18n 键；产品可用中文原文当键（USN 的字典就是这么建的）
	Kind     Kind

	Value   string // 文本/数字/下拉/路径的当前值
	Checked bool   // switch
	Options []Option

	Min  int
	Max  int
	Step int

	// HasValue 是密码字段专用：已有已存凭据。界面据此提示「留空表示不修改」，
	// 并且允许在密码框为空时直接开启登录。
	HasValue bool
	// HintKey 是附加提示：密码框的 placeholder、数字框的「0 = 不截断」之类。
	HintKey string
	// DependsOn 指向同一页里的开关字段 Key：那个开关关掉时，本字段在界面上
	// 置灰不可编辑。开关关着还能改参数，改完也不生效，只会让人以为改了。
	DependsOn string

	// 动作字段
	URL        string // 目标接口或页面地址
	Method     string // 默认 POST
	ConfirmKey string // 非空时先弹确认，值是 i18n 键
	Style      string // primary / ghost / godanger / mini ghost
	Import     bool   // 选一个文件，把正文 POST 到 URL
	Navigate   bool   // 直接跳转，不发请求
}

// Section 是设置页的一个区块；Column 决定它落在左栏还是右栏。
type Section struct {
	ID       string
	TitleKey string
	Column   int
	Fields   []Field
	Actions  []Field
	// Note 是显示在标题右侧的只读文字，用来说明「现在是什么」——
	// 例如控制台此刻的监听地址。它是回显，不是输入框。
	Note string
	// NoteDialog 非空时标题右侧多一个修改入口，点开对应弹层再改。
	// 地址这类一改就换监听的值走这里，不占一个可以随手敲的输入框。
	NoteDialog string
}

// fieldView 把所属区块名带到字段模板里：字段自己不知道属于哪个 section，
// 而保存请求必须带上 section，否则产品无法定位写入目标。
type fieldView struct {
	Section string
	Field
}

// Views 给模板用：每个字段带上 section 名。
func (s Section) Views() []fieldView {
	out := make([]fieldView, 0, len(s.Fields))
	for _, f := range s.Fields {
		out = append(out, fieldView{Section: s.ID, Field: f})
	}
	return out
}

// SettingsPage 是一份可直接渲染的设置页视图：区块的当前值已组装好。
type SettingsPage struct {
	Sections []Section
	// SaveURL 是保存端点，默认 /api/settings；只有确实需要别名时才改。
	SaveURL string
	// Deprecated: 整页只有一个保存回调的旧形状，仅为尚未迁移的产品保留。
	// 新代码用 Settings 注册区块，一个区块一个保存函数。
	Save func(section string, changes map[string]any) error
}

// URL 返回保存端点。
func (p *SettingsPage) URL() string {
	if p == nil || strings.TrimSpace(p.SaveURL) == "" {
		return "/api/settings"
	}
	return p.SaveURL
}

// Left / Right 按栏拆分区块，模板只负责摆位置。
func (p *SettingsPage) Left() []Section  { return p.column(0) }
func (p *SettingsPage) Right() []Section { return p.column(1) }

func (p *SettingsPage) column(n int) []Section {
	if p == nil {
		return nil
	}
	out := make([]Section, 0, len(p.Sections))
	for _, s := range p.Sections {
		if s.Column == n {
			out = append(out, s)
		}
	}
	return out
}

// Settings 是设置页的唯一所有者：区块按注册顺序排列，值在渲染时现算。
//
// 注册的是「怎么组装这个区块」，不是一份快照：配置在运行中变了，下一页
// 自然就是新值，不需要谁去刷新缓存。
type Settings struct {
	mu      sync.RWMutex
	entries []sectionEntry
	index   map[string]int
}

type sectionEntry struct {
	id    string
	build func() Section
	save  func(changes map[string]any) error
}

// settingRequest 是 POST /api/settings 的请求体。
type settingRequest struct {
	Section string         `json:"section"`
	Changes map[string]any `json:"changes"`
}

type settingErr struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// NewSettings 建一个空注册表。
func NewSettings() *Settings {
	return &Settings{index: make(map[string]int)}
}

// Add 注册一个字段值固定的区块。
func (s *Settings) Add(sec Section, save func(changes map[string]any) error) error {
	id := strings.TrimSpace(sec.ID)
	if id == "" {
		return fmt.Errorf("设置区块缺少 ID")
	}
	return s.AddFunc(id, func() Section { return sec }, save)
}

// AddFunc 注册一个动态区块：build 在每次渲染时调用，返回该区块的当前值。
func (s *Settings) AddFunc(id string, build func() Section, save func(changes map[string]any) error) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return fmt.Errorf("设置区块缺少 ID")
	}
	if build == nil {
		return fmt.Errorf("设置区块 %s 缺少组装函数", id)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.index == nil {
		s.index = make(map[string]int)
	}
	if _, dup := s.index[id]; dup {
		return fmt.Errorf("设置区块 %s 重复注册", id)
	}
	s.index[id] = len(s.entries)
	s.entries = append(s.entries, sectionEntry{id: id, build: build, save: save})
	return nil
}

// Sections 按注册顺序组装当前所有区块。
func (s *Settings) Sections() []Section {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	entries := append([]sectionEntry(nil), s.entries...)
	s.mu.RUnlock()
	out := make([]Section, 0, len(entries))
	for _, e := range entries {
		sec := e.build()
		// 以注册名为准：组装函数把 ID 写错时，保存请求仍然能落到正确区块。
		sec.ID = e.id
		out = append(out, sec)
	}
	return out
}

// Page 返回可直接交给模板的视图。
func (s *Settings) Page() *SettingsPage {
	return &SettingsPage{Sections: s.Sections()}
}

// Save 把一次改动分派给所属区块的保存函数；未知区块直接报错。
func (s *Settings) Save(section string, changes map[string]any) error {
	section = strings.TrimSpace(section)
	s.mu.RLock()
	i, ok := s.index[section]
	var e sectionEntry
	if ok {
		e = s.entries[i]
	}
	s.mu.RUnlock()
	if !ok {
		return fmt.Errorf("未知设置区块: %s", section)
	}
	if e.save == nil {
		return fmt.Errorf("设置区块 %s 没有保存实现", section)
	}
	return e.save(changes)
}

// Mount 挂保存端点。一个进程只应挂一次。
func (s *Settings) Mount(mux *http.ServeMux, path string) {
	path = strings.TrimSpace(path)
	if path == "" {
		path = "/api/settings"
	}
	mux.HandleFunc("POST "+path, func(w http.ResponseWriter, r *http.Request) {
		in, ok := readSettingRequest(w, r)
		if !ok {
			return
		}
		if err := s.Save(in.Section, in.Changes); err != nil {
			writeSettingErr(w, http.StatusBadRequest, "save_failed", err.Error())
			return
		}
		writeSettingJSON(w, http.StatusOK, map[string]any{"ok": true})
	})
}

// MountSettings 是旧形状的兼容层：整页一个保存回调。
//
// Deprecated: 新代码用 NewSettings + AddFunc + Mount；产品与插件只追加区块，
// 不再构造整页。
func MountSettings(mux *http.ServeMux, page *SettingsPage) {
	if page == nil {
		return
	}
	reg := NewSettings()
	for _, sec := range page.Sections {
		sec := sec
		_ = reg.Add(sec, func(changes map[string]any) error {
			if page.Save == nil {
				return fmt.Errorf("本页没有接保存回调")
			}
			return page.Save(sec.ID, changes)
		})
	}
	reg.Mount(mux, page.URL())
}

// readSettingRequest 解析并校验 POST /api/settings 的请求体。
func readSettingRequest(w http.ResponseWriter, r *http.Request) (settingRequest, bool) {
	var in settingRequest
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeSettingErr(w, http.StatusBadRequest, "read_failed", err.Error())
		return in, false
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		writeSettingErr(w, http.StatusBadRequest, "bad_json", "请求体不是合法的 JSON")
		return in, false
	}
	in.Section = strings.TrimSpace(in.Section)
	if in.Section == "" {
		writeSettingErr(w, http.StatusBadRequest, "bad_section", "缺少设置区块名")
		return in, false
	}
	if len(in.Changes) == 0 {
		writeSettingErr(w, http.StatusBadRequest, "empty_changes", "没有要保存的字段")
		return in, false
	}
	return in, true
}

func writeSettingJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeSettingErr(w http.ResponseWriter, code int, kind, msg string) {
	var body settingErr
	body.Error.Code = kind
	body.Error.Message = msg
	writeSettingJSON(w, code, body)
}

// AsString / AsBool / AsInt 是产品侧取值助手：JSON 解出来是 float64，
// 每个产品各写一遍类型断言只会写错，不如平台统一给。
func AsString(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case bool:
		if t {
			return "true"
		}
		return "false"
	case float64:
		return trimFloat(t)
	case json.Number:
		return t.String()
	default:
		return ""
	}
}

func trimFloat(f float64) string {
	raw, _ := json.Marshal(f)
	return string(raw)
}

// AsBool 只认布尔与 "true"/"1" 这类明确写法，避免把任意字符串当开关。
func AsBool(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case string:
		s := strings.ToLower(strings.TrimSpace(t))
		return s == "true" || s == "1" || s == "on"
	case float64:
		return t != 0
	default:
		return false
	}
}

// AsInt 取整数；解析不出来时返回 def。
func AsInt(v any, def int) int {
	switch t := v.(type) {
	case float64:
		return int(t)
	case json.Number:
		if n, err := t.Int64(); err == nil {
			return int(n)
		}
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(t)); err == nil {
			return n
		}
	}
	return def
}
