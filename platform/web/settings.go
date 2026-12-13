// 设置页的通用形状：产品只声明「数据 + schema + 保存端点」。
//
// 页面 HTML、渲染与「改动即保存」的交互都在平台这一份实现里；
// 产品（US、USN 以及后续产品）不再自带设置页模板，也不写保存脚本。
package web

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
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

// SettingsPage 是一份完整的设置页描述。
type SettingsPage struct {
	Sections []Section
	// SaveURL 是保存端点，默认 /api/settings；只有产品确实需要别名时才改。
	SaveURL string
	// Save 收到「哪个区块的哪些字段变成了什么值」。平台保证一次只带改动过的字段。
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

// MountSettings 把保存端点挂到 mux 上。
//
// 两个产品都只写这一行，路由实现不落进产品：路径固定 /api/settings，
// 保存逻辑由 SettingsPage.Save 提供。
func MountSettings(mux *http.ServeMux, page *SettingsPage) {
	mux.HandleFunc("POST "+page.URL(), func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			writeSettingErr(w, http.StatusBadRequest, "read_failed", err.Error())
			return
		}
		var in settingRequest
		if err := json.Unmarshal(raw, &in); err != nil {
			writeSettingErr(w, http.StatusBadRequest, "bad_json", "请求体不是合法的 JSON")
			return
		}
		in.Section = strings.TrimSpace(in.Section)
		if in.Section == "" {
			writeSettingErr(w, http.StatusBadRequest, "bad_section", "缺少设置区块名")
			return
		}
		if len(in.Changes) == 0 {
			writeSettingErr(w, http.StatusBadRequest, "empty_changes", "没有要保存的字段")
			return
		}
		if page.Save == nil {
			writeSettingErr(w, http.StatusNotImplemented, "save_off", "本页没有接保存回调")
			return
		}
		if err := page.Save(in.Section, in.Changes); err != nil {
			writeSettingErr(w, http.StatusBadRequest, "save_failed", err.Error())
			return
		}
		writeSettingJSON(w, http.StatusOK, map[string]any{"ok": true})
	})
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