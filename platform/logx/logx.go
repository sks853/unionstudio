// Package logx 是平台的运行日志：一份人可读写到标准输出，一份 JSON 行落盘。
//
// 它只承担「进程自己的日志」——谁在什么时候启动、配置被谁改了、插件探测
// 为什么失败、某个后台循环是不是还在跑。业务级审计（每个请求的输入输出）
// 不属于平台：平台不知道产品在代理什么，写出来的东西也只能靠猜。
//
// 几条硬约束：
//   - 分级：debug/info/warn/error，级别可热改，低于级别的直接丢弃；
//   - 结构化：组件名 + 键值字段，落盘是 JSON 行，直接能被 jq 或日志系统消费；
//   - 不阻塞：写盘失败或磁盘满时降级为只写标准输出，进程继续跑；
//   - 不泄密：键名命中 key/token/secret/password/cookie/authorization 的，
//     值一律打码，形似令牌的值也打码；
//   - 可回溯：内存里留最近 500 条，供 /api/logs 直接读，不必去翻文件。
package logx

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"time"
)

// Level 是日志级别。数值越大越严重，低于当前级别的记录直接丢弃。
type Level int8

const (
	// Debug 是排查细节：端口探测、路径解析、配置来源。
	Debug Level = iota
	// Info 是正常运转：启动、停止、扫描完成、配置生效。
	Info
	// Warn 是能继续跑但不对劲：目录不可写、插件启动失败一次、更新检查失败。
	Warn
	// Error 是已经影响功能：模块启动失败、收尾异常、panic。
	Error
)

// String 返回小写级别名，与配置文件里的取值一致。
func (l Level) String() string {
	switch l {
	case Debug:
		return "debug"
	case Warn:
		return "warn"
	case Error:
		return "error"
	default:
		return "info"
	}
}

// ParseLevel 解析配置里的级别字符串。空串或无法识别时按 info 处理：
// 宁可多记，也不要因为写错一个词就丢掉整段日志。
func ParseLevel(s string) Level {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return Debug
	case "warn", "warning":
		return Warn
	case "error":
		return Error
	default:
		return Info
	}
}

// Entry 是一条日志，也是 /api/logs 返回的元素。键名刻意用短名：
// 落盘后一行一条、一眼能扫，也省得每行重复 "timestamp" 这种长键。
type Entry struct {
	Time   time.Time      `json:"ts"`
	Level  string         `json:"level"`
	Comp   string         `json:"comp,omitempty"`
	Msg    string         `json:"msg"`
	Fields map[string]any `json:"fields,omitempty"`
}

// Options 是日志器的初始参数。零值可用：目录为空时只写标准输出。
type Options struct {
	Dir       string
	Enabled   bool
	MaxSizeMB int // 单文件上限；<=0 表示不按大小滚动
	KeepDays  int // 保留天数；<=0 表示不清理
	Level     Level
	Ring      int // 内存里保留的条数；<=0 用默认 500
}

const defaultRing = 500

// Logger 是进程级日志器，实现 io.Writer，可以直接交给 log.SetOutput。
type Logger struct {
	mu       sync.Mutex
	dir      string
	maxBytes int64
	keepDays int
	enabled  bool
	level    Level

	file *os.File
	size int64
	day  string
	// failed 记录连续失败次数：第一次失败时喊一声，之后静默，
	// 免得磁盘满的时候每一行日志都跟着一条"日志写入失败"。
	failed int

	ring    []Entry
	ringCap int

	// out 是标准输出，测试时可以换掉。
	out io.Writer

	// enc / encBuf 是落盘用的 JSON 编码器与复用缓冲，只在持 l.mu 时使用。
	enc    *json.Encoder
	encBuf bytes.Buffer
}

// Open 创建日志器。目录建不出来时不返回错误：调用方拿到一个只写标准输出的
// 日志器仍然能启动，比因为日志目录不可写而起不来要好。
func Open(o Options) (*Logger, error) {
	ringCap := o.Ring
	if ringCap <= 0 {
		ringCap = defaultRing
	}
	l := &Logger{
		dir:      o.Dir,
		maxBytes: int64(o.MaxSizeMB) << 20,
		keepDays: o.KeepDays,
		enabled:  o.Enabled,
		level:    o.Level,
		ringCap:  ringCap,
		ring:     make([]Entry, 0, ringCap),
		out:      os.Stdout,
	}
	if !o.Enabled {
		// 关掉常规日志时不预建目录与文件：error 落盘时再按需打开，
		// 免得关掉开关还每天留一个空文件。
		return l, nil
	}
	if err := l.rotateLocked(); err != nil {
		l.enabled = false
		return l, err
	}
	return l, nil
}

// Reconfigure 在配置热加载后调用，切换开停、目录、滚动、保留与级别。
// 切不过去不报错：保持只写标准输出，下一次写入会再试。
func (l *Logger) Reconfigure(enabled bool, dir string, maxSizeMB, keepDays int, level Level) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.enabled = enabled
	l.dir = dir
	l.maxBytes = int64(maxSizeMB) << 20
	l.keepDays = keepDays
	l.level = level
	if l.file != nil {
		_ = l.file.Close()
		l.file = nil
	}
	l.size = 0
	l.day = ""
	l.failed = 0
	if !enabled {
		// 开关关掉：不预先打开文件，等真的来了 error 再按需落盘。
		return
	}
	_ = l.rotateLocked()
}

// ---------- 记录 ----------

// Debug/Info/Warn/Error 是结构化入口：comp 是组件名（app、config、plugin…），
// kv 交替给出键与值，值是任意类型，落盘时按 JSON 编码。
func (l *Logger) Debug(comp, msg string, kv ...any) { l.emit(Debug, comp, msg, kv...) }
func (l *Logger) Info(comp, msg string, kv ...any)  { l.emit(Info, comp, msg, kv...) }
func (l *Logger) Warn(comp, msg string, kv ...any)  { l.emit(Warn, comp, msg, kv...) }
func (l *Logger) Error(comp, msg string, kv ...any) { l.emit(Error, comp, msg, kv...) }

// Logf 是带格式的便捷入口，给迁移期的调用点用：不产生字段，只把整句当 msg。
func (l *Logger) Logf(lv Level, comp, format string, args ...any) {
	l.emit(lv, comp, fmt.Sprintf(format, args...))
}

// Debugf / Infof / Warnf / Errorf 是 Logf 的语法糖。
func (l *Logger) Debugf(comp, format string, args ...any) { l.Logf(Debug, comp, format, args...) }
func (l *Logger) Infof(comp, format string, args ...any)  { l.Logf(Info, comp, format, args...) }
func (l *Logger) Warnf(comp, format string, args ...any)  { l.Logf(Warn, comp, format, args...) }
func (l *Logger) Errorf(comp, format string, args ...any) { l.Logf(Error, comp, format, args...) }

// Printf 保留旧签名：等价于 info 级别、无组件。新代码请直接用 Info。
func (l *Logger) Printf(format string, args ...any) { l.Logf(Info, "", format, args...) }

// Write 实现 io.Writer，交给 log.SetOutput 后标准库的每一行都按 info 记录。
func (l *Logger) Write(p []byte) (int, error) {
	line := strings.TrimRight(string(p), "\r\n")
	if line != "" {
		l.emit(Info, "std", line)
	}
	return len(p), nil
}

// emit 是唯一的写入路径：过滤级别 → 脱敏 → 记内存 → 写标准输出与文件。
func (l *Logger) emit(lv Level, comp, msg string, kv ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if lv < l.level {
		return
	}
	e := Entry{
		Time:  time.Now(),
		Level: lv.String(),
		Comp:  comp,
		Msg:   msg,
	}
	if len(kv) > 0 {
		e.Fields = sanitize(kv)
	}
	l.pushRingLocked(e)
	fmt.Fprintln(l.out, humanLine(e))
	l.writeFileLocked(e)
}

// pushRingLocked 维护固定容量的环形缓冲：满了覆盖最旧的一条。
func (l *Logger) pushRingLocked(e Entry) {
	if l.ringCap <= 0 {
		return
	}
	if len(l.ring) < l.ringCap {
		l.ring = append(l.ring, e)
		return
	}
	copy(l.ring, l.ring[1:])
	l.ring[len(l.ring)-1] = e
}

// humanLine 是标准输出那一份：时间 级别 [组件] 消息 键=值。
func humanLine(e Entry) string {
	var b strings.Builder
	b.WriteString(e.Time.Format("2006-01-02 15:04:05.000"))
	b.WriteByte(' ')
	b.WriteString(padRight(strings.ToUpper(e.Level), 5))
	if e.Comp != "" {
		b.WriteString(" [")
		b.WriteString(e.Comp)
		b.WriteString("]")
	}
	b.WriteByte(' ')
	b.WriteString(e.Msg)
	keys := make([]string, 0, len(e.Fields))
	for k := range e.Fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		b.WriteByte(' ')
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(fmt.Sprintf("%v", e.Fields[k]))
	}
	return b.String()
}

func padRight(s string, n int) string {
	for len(s) < n {
		s += " "
	}
	return s
}

// sanitize 把 kv 转成字段表，并对敏感键与形似令牌的值打码。
func sanitize(kv []any) map[string]any {
	out := make(map[string]any, (len(kv)+1)/2)
	for i := 0; i+1 < len(kv); i += 2 {
		k, ok := kv[i].(string)
		if !ok || k == "" {
			k = fmt.Sprint(kv[i])
		}
		if secretKey(k) {
			out[k] = "***"
			continue
		}
		// error 必须落成字符串：直接交给 json.Marshal 只会得到 {}，
		// 排查时最需要的失败原因反而丢了。
		v := kv[i+1]
		if err, ok := v.(error); ok {
			v = err.Error()
		}
		out[k] = maskValue(v)
	}
	return out
}

// secretKey 判断键名是否属于凭据类。宁可多打码，也不要把 api_key 写进日志。
func secretKey(k string) bool {
	k = strings.ToLower(k)
	for _, bad := range []string{"password", "passwd", "secret", "token", "apikey", "api_key", "authorization", "cookie", "license_key", "private"} {
		if strings.Contains(k, bad) {
			return true
		}
	}
	return false
}

// maskValue 对形似令牌的值打码：github_pat_、ghp_、sk-、Bearer 开头的一律替换。
func maskValue(v any) any {
	s, ok := v.(string)
	if !ok {
		return v
	}
	lower := strings.ToLower(s)
	for _, p := range []string{"github_pat_", "ghp_", "gho_", "ghu_", "sk-", "bearer "} {
		if strings.HasPrefix(lower, p) {
			return "***"
		}
	}
	if len(s) > 40 && !strings.ContainsAny(s, " /\\") {
		// 超长且没有任何分隔符的串，多半是密钥或 base64，不猜了直接打码。
		// 反斜杠要算分隔符：Windows 路径天然超过 40 字符，不能被当成令牌。
		return "***"
	}
	return v
}

// ---------- 文件 ----------

// writeFileLocked 负责按天分文件与按大小滚动。
//
// 开关只在「常规流水」上生效：error 及以上无条件落盘。日志可以嫌吵，
// 但不能把已经出事的事实一起关掉——一次 panic 只剩顶栏一条通知、
// 堆栈随着进程退出消失，是没法排查的。
func (l *Logger) writeFileLocked(e Entry) {
	if strings.TrimSpace(l.dir) == "" {
		return
	}
	if !l.enabled && ParseLevel(e.Level) < Error {
		return
	}
	day := e.Time.Format("2006-01-02")
	if l.file == nil || l.day != day {
		if err := l.rotateLockedAt(day); err != nil {
			l.noteFailureLocked(err)
			return
		}
	}
	// JSON 编码关掉 HTML 转义：日志是给人读的，路径里的 & < > 不该变成 \u0026。
	// 编码器与缓冲区常驻在 Logger 上，每条日志复用一次，不额外分配。
	if l.enc == nil {
		l.enc = json.NewEncoder(&l.encBuf)
		l.enc.SetEscapeHTML(false)
	}
	l.encBuf.Reset()
	if err := l.enc.Encode(e); err != nil {
		return
	}
	raw := l.encBuf.Bytes()
	if l.maxBytes > 0 && l.size+int64(len(raw)) > l.maxBytes {
		if err := l.rollLocked(); err != nil {
			l.noteFailureLocked(err)
			return
		}
	}
	n, err := l.file.Write(raw)
	l.size += int64(n)
	if err != nil {
		l.noteFailureLocked(err)
		return
	}
	// 落盘后立刻 Flush 到文件系统：一是进程被强杀时最后几条记录还在，
	// 二是 Windows 上句柄打开期间目录里的文件长度可能不是最新值，
	// 日志页按长度回读会读到 0 字节。平台日志量很小，这个代价可以接受。
	if err := l.file.Sync(); err != nil {
		l.noteFailureLocked(err)
		return
	}
	l.failed = 0
}

// rotateLocked 按开关打开当天文件；关掉日志时什么都不做。
// 需要「即使关掉也要写」的路径（error 落盘）直接调 rotateLockedAt。
func (l *Logger) rotateLocked() error {
	if !l.enabled {
		return nil
	}
	return l.rotateLockedAt(time.Now().Format("2006-01-02"))
}

func (l *Logger) rotateLockedAt(day string) error {
	if strings.TrimSpace(l.dir) == "" {
		return nil
	}
	if err := os.MkdirAll(l.dir, 0o755); err != nil {
		return err
	}
	path := filepath.Join(l.dir, "unionstudio-"+day+".jsonl")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	if l.file != nil {
		_ = l.file.Close()
	}
	l.file = f
	l.day = day
	if info, err := f.Stat(); err == nil {
		l.size = info.Size()
	} else {
		l.size = 0
	}
	l.cleanupLocked()
	return nil
}

// rollLocked 把当前文件改名成 .1 再新建，只保留一份历史。
func (l *Logger) rollLocked() error {
	if l.file == nil {
		return l.rotateLocked()
	}
	path := l.file.Name()
	_ = l.file.Close()
	l.file = nil
	_ = os.Remove(path + ".1")
	if err := os.Rename(path, path+".1"); err != nil {
		// 改名失败（文件被占用）时直接截断续写，总比丢日志好。
		if f, err2 := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644); err2 == nil {
			l.file = f
			l.size = 0
			return nil
		}
		return err
	}
	return l.rotateLocked()
}

// cleanupLocked 删掉超过保留天数的日志文件。按文件名里的日期判断，
// 而不是 mtime：拷贝过的文件 mtime 会变，日期不会。旧版的 .log 也一并清理。
func (l *Logger) cleanupLocked() {
	if l.keepDays <= 0 {
		return
	}
	des, err := os.ReadDir(l.dir)
	if err != nil {
		return
	}
	cutoff := time.Now().AddDate(0, 0, -l.keepDays)
	var stale []string
	for _, de := range des {
		name := de.Name()
		if de.IsDir() || !strings.HasPrefix(name, "unionstudio-") {
			continue
		}
		ext := ""
		switch {
		case strings.HasSuffix(name, ".jsonl"):
			ext = ".jsonl"
		case strings.HasSuffix(name, ".log"):
			ext = ".log"
		default:
			continue
		}
		day := strings.TrimSuffix(strings.TrimPrefix(name, "unionstudio-"), ext)
		t, err := time.Parse("2006-01-02", day)
		if err != nil {
			continue
		}
		if t.Before(cutoff) {
			stale = append(stale, name)
		}
	}
	sort.Strings(stale)
	for _, name := range stale {
		_ = os.Remove(filepath.Join(l.dir, name))
	}
}

// noteFailureLocked 只在第一次失败时把原因写到标准输出。
func (l *Logger) noteFailureLocked(err error) {
	if l.failed == 0 {
		fmt.Fprintf(l.out, "[日志] 写入 %s 失败，后续只写标准输出: %v\n", l.dir, err)
	}
	l.failed++
	if l.file != nil {
		_ = l.file.Close()
		l.file = nil
	}
}

// ---------- 读取与状态 ----------

// Tail 返回内存里最近的 limit 条，只保留不低于 min 级的记录。
func (l *Logger) Tail(limit int, min Level) []Entry {
	l.mu.Lock()
	defer l.mu.Unlock()
	if limit <= 0 || limit > len(l.ring) {
		limit = len(l.ring)
	}
	out := make([]Entry, 0, limit)
	start := len(l.ring) - limit
	for _, e := range l.ring[start:] {
		if ParseLevel(e.Level) < min {
			continue
		}
		out = append(out, e)
	}
	return out
}

// Dir 返回当前日志目录，供状态页展示。
func (l *Logger) Dir() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.dir
}

// Level 返回当前级别。
func (l *Logger) Level() Level {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.level
}

// Close 关闭文件句柄，可重复调用。
func (l *Logger) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return nil
	}
	err := l.file.Close()
	l.file = nil
	return err
}

// ---------- panic ----------

// Panic 把一次 panic 写成 error 记录，带完整调用栈。
func (l *Logger) Panic(comp, where string, v any) {
	stack := strings.TrimRight(string(debug.Stack()), "\n")
	l.Logf(Error, comp, "panic: %v（%s）\n%s", v, where, stack)
}

// Catch 供 defer 使用：记下 panic 后继续返回，不让一个 goroutine 带走整个进程。
func (l *Logger) Catch(comp, where string) {
	if v := recover(); v != nil {
		l.Panic(comp, where, v)
	}
}

// CatchAndRepanic 记下 panic 后原样抛出，用于必须让进程退出的位置。
func (l *Logger) CatchAndRepanic(comp, where string) {
	if v := recover(); v != nil {
		l.Panic(comp, where, v)
		panic(v)
	}
}
