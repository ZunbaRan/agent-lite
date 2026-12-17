// Package applog provides structured, rotating application logging, crash
// capture (via runtime/debug.SetCrashOutput), and MyGo debug/frame-stats log
// integration for Agent Lite.
package applog

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Level represents log severity.
type Level int32

const (
	LevelDebug Level = iota
	LevelInfo
	LevelWarn
	LevelError
)

func (l Level) String() string {
	switch l {
	case LevelDebug:
		return "DEBUG"
	case LevelInfo:
		return "INFO"
	case LevelWarn:
		return "WARN"
	case LevelError:
		return "ERROR"
	default:
		return "INFO"
	}
}

// Options configures applog.Init.
type Options struct {
	Dir          string // directory holding agent-lite.log and crash.log
	MaxBytes     int64  // rotate agent-lite.log above this size (default 5 MiB)
	MaxBackups   int    // keep up to N rotated files (default 5)
	Debug        bool   // emit DEBUG entries
	TeeStderr    bool   // mirror log lines to os.Stderr (useful in dev)
	CaptureCrash bool   // wire runtime/debug.SetCrashOutput -> crash.log
}

// Paths describes the active diagnostic log files on disk.
type Paths struct {
	Dir       string `json:"dir"`
	AppLog    string `json:"app_log"`
	CrashLog  string `json:"crash_log"`
	DebugMode bool   `json:"debug_mode"`
}

const (
	defaultMaxBytes   = 5 << 20 // 5 MiB
	defaultMaxBackups = 5
	ringCapacity      = 512
)

type logger struct {
	mu         sync.Mutex
	dir        string
	appPath    string
	crashPath  string
	appFile    *os.File
	crashFile  *os.File
	appSize    int64
	maxBytes   int64
	maxBackups int
	teeStderr  bool
	ring       []string
	ringPos    int
	ringFull   bool
	minLevel   atomic.Int32
}

var global = &logger{
	maxBytes:   defaultMaxBytes,
	maxBackups: defaultMaxBackups,
	ring:       make([]string, ringCapacity),
}

func init() {
	global.minLevel.Store(int32(LevelInfo))
}

// DefaultLogDir returns the standard per-user log directory for Agent Lite.
func DefaultLogDir() string {
	if d := strings.TrimSpace(os.Getenv("AGENT_LITE_DATA")); d != "" {
		return filepath.Join(d, "logs")
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return filepath.Join(os.TempDir(), "agent-lite-logs")
	}
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(home, "Library", "Logs", "Agent Lite")
	case "windows":
		if appData := os.Getenv("LOCALAPPDATA"); appData != "" {
			return filepath.Join(appData, "Agent Lite", "Logs")
		}
		return filepath.Join(home, "AppData", "Local", "Agent Lite", "Logs")
	default:
		if state := os.Getenv("XDG_STATE_HOME"); state != "" {
			return filepath.Join(state, "agent-lite", "logs")
		}
		return filepath.Join(home, ".local", "state", "agent-lite", "logs")
	}
}

// Init opens the rotating app log and optional crash log, wires Go's standard
// log package (capturing MyGo's MYGO_FRAME_STATS and reactive diagnostics),
// and optionally configures MYGO_FRAME_STATS.
func Init(opts Options) (Paths, error) {
	dir := strings.TrimSpace(opts.Dir)
	if dir == "" {
		dir = DefaultLogDir()
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Paths{}, err
	}
	maxBytes := opts.MaxBytes
	if maxBytes <= 0 {
		maxBytes = defaultMaxBytes
	}
	maxBackups := opts.MaxBackups
	if maxBackups <= 0 {
		maxBackups = defaultMaxBackups
	}

	appPath := filepath.Join(dir, "agent-lite.log")
	crashPath := filepath.Join(dir, "crash.log")

	appFile, err := os.OpenFile(appPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return Paths{}, err
	}
	var curSize int64
	if st, err := appFile.Stat(); err == nil {
		curSize = st.Size()
	}

	var crashFile *os.File
	if opts.CaptureCrash {
		if cf, err := os.OpenFile(crashPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
			crashFile = cf
			_ = debug.SetCrashOutput(cf, debug.CrashOptions{})
		}
	}

	global.mu.Lock()
	if global.appFile != nil {
		_ = global.appFile.Close()
	}
	if global.crashFile != nil {
		_ = global.crashFile.Close()
	}
	global.dir = dir
	global.appPath = appPath
	global.crashPath = crashPath
	global.appFile = appFile
	global.crashFile = crashFile
	global.appSize = curSize
	global.maxBytes = maxBytes
	global.maxBackups = maxBackups
	global.teeStderr = opts.TeeStderr
	global.mu.Unlock()

	if opts.Debug || envTruthy("AGENT_LITE_DEBUG") {
		SetDebug(true)
	} else {
		SetDebug(false)
	}

	// Route Go's standard library log.Print/Printf (which MyGo's MYGO_FRAME_STATS,
	// inspector diagnostics, and internal subsystems write to) into applog.
	log.SetFlags(0)
	log.SetOutput(StdLogWriter("mygo"))

	// MyGo reads memory statistics on every profiled frame. Keep that cost
	// independent of debug logging. Its own setting wins, including "off".
	if strings.TrimSpace(os.Getenv("MYGO_FRAME_STATS")) == "" {
		if v := strings.TrimSpace(os.Getenv("AGENT_LITE_FRAME_STATS")); v != "" && v != "0" {
			_ = os.Setenv("MYGO_FRAME_STATS", v)
		}
	}

	return ActivePaths(), nil
}

// Close flushes and closes active log handles cleanly on shutdown.
func Close() {
	global.mu.Lock()
	defer global.mu.Unlock()
	if global.appFile != nil {
		_ = global.appFile.Sync()
		_ = global.appFile.Close()
		global.appFile = nil
	}
	if global.crashFile != nil {
		_ = global.crashFile.Sync()
		_ = global.crashFile.Close()
		global.crashFile = nil
	}
}

// ActivePaths returns the current log file paths and debug status.
func ActivePaths() Paths {
	global.mu.Lock()
	defer global.mu.Unlock()
	dir := global.dir
	if dir == "" {
		dir = DefaultLogDir()
	}
	appPath := global.appPath
	if appPath == "" {
		appPath = filepath.Join(dir, "agent-lite.log")
	}
	crashPath := global.crashPath
	if crashPath == "" {
		crashPath = filepath.Join(dir, "crash.log")
	}
	return Paths{
		Dir:       dir,
		AppLog:    appPath,
		CrashLog:  crashPath,
		DebugMode: IsDebug(),
	}
}

// FrameStatsMs reports the effective MyGo threshold for the boot log.
// Keep "all" distinct from disabled, which also has a zero threshold.
func FrameStatsMs() string {
	v := strings.ToLower(strings.TrimSpace(os.Getenv("MYGO_FRAME_STATS")))
	switch v {
	case "", "0", "false", "off", "no":
		return "0"
	case "all":
		return "all"
	case "1", "true", "on", "yes":
		return "8"
	}
	if ms, err := strconv.ParseFloat(v, 64); err != nil || ms < 0 {
		return "8" // MyGo's fallback for an invalid setting
	}
	return v
}

// SetDebug enables or disables DEBUG-level logging at runtime.
func SetDebug(on bool) {
	if on {
		global.minLevel.Store(int32(LevelDebug))
	} else {
		global.minLevel.Store(int32(LevelInfo))
	}
}

// IsDebug reports whether DEBUG-level logging is active.
func IsDebug() bool {
	return Level(global.minLevel.Load()) <= LevelDebug
}

// Debug logs a DEBUG entry (skipped when debug mode is off).
func Debug(cat, msg string, kv ...any) { writeEntry(LevelDebug, cat, msg, kv...) }

// Info logs an INFO entry.
func Info(cat, msg string, kv ...any) { writeEntry(LevelInfo, cat, msg, kv...) }

// Warn logs a WARN entry.
func Warn(cat, msg string, kv ...any) { writeEntry(LevelWarn, cat, msg, kv...) }

// Error logs an ERROR entry.
func Error(cat, msg string, kv ...any) { writeEntry(LevelError, cat, msg, kv...) }

// LogPanic records a recovered panic along with its full goroutine stack trace
// into both agent-lite.log and crash.log.
func LogPanic(cat string, recovered any) {
	if recovered == nil {
		return
	}
	stack := string(debug.Stack())
	Error(cat, "panic_recovered", "panic", fmt.Sprint(recovered))

	ts := time.Now().Format("2006-01-02T15:04:05.000Z07:00")
	entry := fmt.Sprintf("\n=== PANIC RECOVERED [%s] [%s] ===\npanic: %v\n%s\n", ts, cat, recovered, stack)

	global.mu.Lock()
	if global.crashFile != nil {
		_, _ = global.crashFile.WriteString(entry)
		_ = global.crashFile.Sync()
	} else if global.crashPath != "" {
		if f, err := os.OpenFile(global.crashPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
			_, _ = f.WriteString(entry)
			_ = f.Close()
		}
	}
	global.mu.Unlock()
}

// SafeGo runs fn in a new goroutine with automatic panic recovery and logging.
func SafeGo(cat string, fn func()) {
	go func() {
		defer func() {
			if r := recover(); r != nil {
				LogPanic(cat, r)
			}
		}()
		fn()
	}()
}

// StdLogWriter returns an io.Writer suitable for log.SetOutput that tags each
// incoming line with cat and routes it through applog.
func StdLogWriter(cat string) io.Writer {
	return &stdBridge{cat: cat}
}

type stdBridge struct {
	cat string
}

func (b *stdBridge) Write(p []byte) (int, error) {
	text := strings.TrimRight(string(p), "\r\n")
	if text == "" {
		return len(p), nil
	}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		lvl := LevelInfo
		low := strings.ToLower(line)
		switch {
		case strings.Contains(low, "panic") || strings.Contains(low, "fatal") || strings.Contains(low, "error:"):
			lvl = LevelError
		case strings.Contains(low, "warn"):
			lvl = LevelWarn
		}
		writeRawLine(lvl, b.cat, line)
	}
	return len(p), nil
}

func writeEntry(lvl Level, cat, msg string, kv ...any) {
	if int32(lvl) < global.minLevel.Load() {
		return
	}
	var sb strings.Builder
	sb.WriteString(msg)
	for i := 0; i < len(kv); i += 2 {
		k := fmt.Sprint(kv[i])
		var v any = "<missing>"
		if i+1 < len(kv) {
			v = kv[i+1]
		}
		sb.WriteByte(' ')
		sb.WriteString(k)
		sb.WriteByte('=')
		sb.WriteString(formatValue(v))
	}
	writeRawLine(lvl, cat, sb.String())
}

func formatValue(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case string:
		if len(x) > 240 {
			x = x[:240] + "…"
		}
		if x == "" || strings.ContainsAny(x, " \t\n\r\"=") {
			return strconv.Quote(x)
		}
		return x
	case time.Duration:
		return x.Round(time.Microsecond).String()
	case error:
		return strconv.Quote(x.Error())
	default:
		s := fmt.Sprint(x)
		if strings.ContainsAny(s, " \t\n\r\"") {
			return strconv.Quote(s)
		}
		return s
	}
}

func writeRawLine(lvl Level, cat, body string) {
	if int32(lvl) < global.minLevel.Load() {
		return
	}
	if cat == "" {
		cat = "app"
	}
	ts := time.Now().Format("2006-01-02T15:04:05.000Z07:00")
	line := fmt.Sprintf("%s [%s] [%s] %s\n", ts, lvl.String(), cat, body)

	global.mu.Lock()
	defer global.mu.Unlock()

	// Append to in-memory ring buffer.
	global.ring[global.ringPos] = strings.TrimSuffix(line, "\n")
	global.ringPos = (global.ringPos + 1) % len(global.ring)
	if global.ringPos == 0 {
		global.ringFull = true
	}

	if global.appFile != nil {
		if global.appSize+int64(len(line)) > global.maxBytes {
			global.rotateLocked()
		}
		if n, err := global.appFile.WriteString(line); err == nil {
			global.appSize += int64(n)
		}
	}
	if global.teeStderr {
		_, _ = os.Stderr.WriteString(line)
	}
}

func (l *logger) rotateLocked() {
	if l.appFile == nil || l.appPath == "" {
		return
	}
	_ = l.appFile.Sync()
	_ = l.appFile.Close()
	l.appFile = nil

	for i := l.maxBackups; i >= 1; i-- {
		dst := fmt.Sprintf("%s.%d", l.appPath, i)
		var src string
		if i == 1 {
			src = l.appPath
		} else {
			src = fmt.Sprintf("%s.%d", l.appPath, i-1)
		}
		if _, err := os.Stat(src); err == nil {
			_ = os.Rename(src, dst)
		}
	}
	if f, err := os.OpenFile(l.appPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		l.appFile = f
		l.appSize = 0
	}
}

// RecentLines returns up to n most recent in-memory log lines (oldest first).
func RecentLines(n int) []string {
	global.mu.Lock()
	defer global.mu.Unlock()
	total := global.ringPos
	start := 0
	if global.ringFull {
		total = len(global.ring)
		start = global.ringPos
	}
	if total == 0 {
		return nil
	}
	if n <= 0 || n > total {
		n = total
	}
	skip := total - n
	out := make([]string, 0, n)
	for i := skip; i < total; i++ {
		idx := (start + i) % len(global.ring)
		out = append(out, global.ring[idx])
	}
	return out
}

// ReadTail reads up to n trailing lines from either agent-lite.log or crash.log
// in dir (defaulting to ActivePaths().Dir).
func ReadTail(dir string, crash bool, n int) (string, []string, error) {
	if n <= 0 {
		n = 80
	}
	if strings.TrimSpace(dir) == "" {
		dir = ActivePaths().Dir
	}
	name := "agent-lite.log"
	if crash {
		name = "crash.log"
	}
	path := filepath.Join(dir, name)
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return path, nil, nil
		}
		return path, nil, err
	}
	var lines []string
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 64*1024), 2*1024*1024)
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return path, lines, nil
}

func envTruthy(key string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}
