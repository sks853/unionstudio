// Package session 提供控制台的登录与会话：默认关闭，开启后未登录的请求
// 只能访问登录页与静态资源。
//
// 设计取舍：
//   - 单账号即可：这类工具通常一个运维用，多账号的收益不抵配置成本；
//   - 密码只存 PBKDF2 风格的哈希（sha256 迭代 + 盐），配置里不出现明文；
//   - 会话是 HMAC 签名 cookie，服务端不存会话表，重启不会踢掉已登录的人；
//   - 签名密钥落在实例目录 session.key（0600），换机器即失效，属预期行为。
//
// 本包只依赖标准库，也不认识插件：插件授权在 license 包里。
package session

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// CookieName 是会话 cookie 名。
const CookieName = "us_session"

// hashRounds 是密码哈希的迭代次数。刻意选一个「登录时几十毫秒」的量级，
// 既不拖慢交互，也不至于被离线暴力破解得太轻松。
const hashRounds = 120000

// DefaultTTL 是会话默认有效期。
const DefaultTTL = 12 * time.Hour

// Manager 持有签名密钥与当前账号配置。零值不可用，用 Open 构造。
type Manager struct {
	mu sync.RWMutex

	secret []byte // HMAC 密钥

	enabled  bool
	user     string
	passHash string // hex(sha256^N(salt+password))
	salt     string
	ttl      time.Duration

	now func() time.Time
}

// Open 读取（或创建）实例目录下的签名密钥。
func Open(dir string) (*Manager, error) {
	m := &Manager{ttl: DefaultTTL, now: time.Now}
	path := filepath.Join(dir, "session.key")
	raw, err := os.ReadFile(path)
	if err == nil && len(raw) >= 32 {
		m.secret = raw
		return m, nil
	}
	if err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("读取会话密钥失败: %w", err)
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return nil, fmt.Errorf("生成会话密钥失败: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, secret, 0o600); err != nil {
		return nil, fmt.Errorf("写入会话密钥失败: %w", err)
	}
	m.secret = secret
	return m, nil
}

// Configure 应用当前配置。enabled 为假时一切放行。
func (m *Manager) Configure(enabled bool, user, passHash, salt string, ttl time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.enabled = enabled
	m.user = strings.TrimSpace(user)
	m.passHash = strings.TrimSpace(passHash)
	m.salt = strings.TrimSpace(salt)
	if ttl > 0 {
		m.ttl = ttl
	}
}

// Enabled 报告登录验证是否启用。
func (m *Manager) Enabled() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.enabled
}

// HasPassword 报告是否已经设过密码：界面据此决定是否要求先设密码才能开启。
func (m *Manager) HasPassword() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.user != "" && m.passHash != ""
}

// HashPassword 用给定盐算出哈希。盐由调用方生成并随配置保存。
func HashPassword(password, salt string) string {
	sum := sha256.Sum256([]byte(salt + password))
	buf := sum[:]
	for i := 1; i < hashRounds; i++ {
		h := sha256.New()
		h.Write(buf)
		h.Write([]byte(salt))
		buf = h.Sum(nil)
	}
	return hex.EncodeToString(buf)
}

// NewSalt 生成一个随机盐（16 字节 hex）。
func NewSalt() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// Verify 校验用户名密码。未设密码时一律失败，避免空密码误开通。
func (m *Manager) Verify(user, password string) bool {
	m.mu.RLock()
	wantUser, wantHash, salt := m.user, m.passHash, m.salt
	m.mu.RUnlock()

	if wantUser == "" || wantHash == "" || salt == "" {
		return false
	}
	if subtle.ConstantTimeCompare([]byte(strings.TrimSpace(user)), []byte(wantUser)) != 1 {
		return false
	}
	got := HashPassword(password, salt)
	return subtle.ConstantTimeCompare([]byte(got), []byte(wantHash)) == 1
}

// claim 是 cookie 里携带的载荷。
type claim struct {
	Sub string `json:"sub"`
	Exp int64  `json:"exp"`
}

// Issue 签发一个会话令牌。
func (m *Manager) Issue(user string) (string, time.Time) {
	m.mu.RLock()
	ttl := m.ttl
	m.mu.RUnlock()
	exp := m.now().Add(ttl)

	raw, _ := json.Marshal(claim{Sub: user, Exp: exp.Unix()})
	body := base64.RawURLEncoding.EncodeToString(raw)
	return body + "." + m.sign(body), exp
}

// Check 校验令牌，返回用户名。
func (m *Manager) Check(token string) (string, bool) {
	body, sig, ok := strings.Cut(token, ".")
	if !ok || body == "" || sig == "" {
		return "", false
	}
	if subtle.ConstantTimeCompare([]byte(sig), []byte(m.sign(body))) != 1 {
		return "", false
	}
	raw, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil {
		return "", false
	}
	var c claim
	if err := json.Unmarshal(raw, &c); err != nil {
		return "", false
	}
	if c.Exp == 0 || m.now().Unix() > c.Exp {
		return "", false
	}
	return c.Sub, true
}

// FromRequest 从请求里取当前用户。未启用时返回空串与 false，
// 调用方据此区分「关闭了验证」和「登录了」。
func (m *Manager) FromRequest(r *http.Request) (string, bool) {
	if !m.Enabled() {
		return "", false
	}
	c, err := r.Cookie(CookieName)
	if err != nil {
		return "", false
	}
	return m.Check(c.Value)
}

// SetCookie 写会话 cookie。
func (m *Manager) SetCookie(w http.ResponseWriter, token string, exp time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName,
		Value:    token,
		Path:     "/",
		Expires:  exp,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

// ClearCookie 清掉会话 cookie。
func (m *Manager) ClearCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

// Wrap 是登录中间件。未启用时原样放行；启用后：
//   - /login、/assets/、/api/auth/ 永远可访问；
//   - /api/ 未登录返回 401 JSON；
//   - 页面未登录跳转 /login?next=<原路径>。
func (m *Manager) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !m.Enabled() {
			next.ServeHTTP(w, r)
			return
		}
		p := r.URL.Path
		if p == "/login" || strings.HasPrefix(p, "/assets/") || strings.HasPrefix(p, "/api/auth/") {
			next.ServeHTTP(w, r)
			return
		}
		if _, ok := m.FromRequest(r); ok {
			next.ServeHTTP(w, r)
			return
		}
		if strings.HasPrefix(p, "/api/") || strings.HasPrefix(p, "/plugin/") {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"code":"unauthorized","message":"需要登录"}}`))
			return
		}
		next2 := r.URL.Path
		if r.URL.RawQuery != "" {
			next2 += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, "/login?next="+urlQueryEscape(next2), http.StatusFound)
	})
}

// LoginPage 是一个自足的最小登录页：不依赖渲染器，也不引用产品资源，
// 这样即使页面模板出错，登录仍然可用。
func LoginPage(product string) []byte {
	const tpl = `<!doctype html>
<html lang="zh"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>登录 · %s</title>
<style>
:root{color-scheme:dark}
body{margin:0;min-height:100vh;display:grid;place-items:center;background:#0d1117;color:#e6edf3;
font:14px/1.5 "Segoe UI",system-ui,sans-serif}
form{width:min(340px,90vw);display:grid;gap:12px;padding:26px;border:1px solid #232a33;
border-radius:12px;background:#11161d}
h1{margin:0 0 4px;font-size:16px;font-weight:600}
label{display:grid;gap:6px;font-size:12px;color:#8b949e}
input{height:34px;padding:0 10px;border-radius:8px;border:1px solid #2a323d;background:#0d1117;color:#e6edf3}
button{height:36px;border:0;border-radius:8px;background:#2f81f7;color:#fff;font-weight:600;cursor:pointer}
p{margin:0;min-height:18px;color:#f85149;font-size:12px}
</style></head><body>
<form id="f"><h1>%s</h1>
<label>用户名<input id="u" autocomplete="username" autofocus></label>
<label>密码<input id="p" type="password" autocomplete="current-password"></label>
<button type="submit">登录</button><p id="e"></p></form>
<script>
document.getElementById('f').addEventListener('submit', async function (ev) {
  ev.preventDefault();
  var e = document.getElementById('e'); e.textContent = '';
  try {
    var r = await fetch('/api/auth/login', {method:'POST',headers:{'Content-Type':'application/json'},
      body: JSON.stringify({user: document.getElementById('u').value, password: document.getElementById('p').value})});
    if (!r.ok) { var j = await r.json().catch(function(){return {}}); e.textContent = (j.error && j.error.message) || '登录失败'; return; }
    var next = new URLSearchParams(location.search).get('next') || '/';
    location.replace(next);
  } catch (err) { e.textContent = '无法连接服务'; }
});
</script></body></html>`
	return []byte(fmt.Sprintf(tpl, product, product))
}

// sign 用密钥对载荷做 HMAC-SHA256，返回 base64url。
func (m *Manager) sign(body string) string {
	mac := hmac.New(sha256.New, m.secret)
	mac.Write([]byte(body))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// urlQueryEscape 只处理 next 参数会出现的字符，避免引入 net/url 的整包语义。
func urlQueryEscape(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '/', r == '-', r == '_', r == '.', r == '~':
			b.WriteRune(r)
		case r == '?':
			b.WriteString("%3F")
		case r == '&':
			b.WriteString("%26")
		case r == '=':
			b.WriteString("%3D")
		default:
			b.WriteString(fmt.Sprintf("%%%02X", r))
		}
	}
	return b.String()
}