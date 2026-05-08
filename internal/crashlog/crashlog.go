// Package crashlog handles panic recovery and writes crash dumps to disk.
// Goal: never let an unhandled panic kill the app silently.
package crashlog

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"time"
)

var (
	logPath string
	mu      sync.Mutex

	ctxMu          sync.RWMutex
	currentContext string
)

// Init sets up the crash log path. Subsequent Recover calls write there.
func Init(dataDir string) {
	mu.Lock()
	defer mu.Unlock()
	logPath = filepath.Join(dataDir, "crash.log")
}

// Path returns the configured crash log path (may be empty if Init not called).
func Path() string {
	mu.Lock()
	defer mu.Unlock()
	return logPath
}

// SetContext records a free-form description of the current operation.
// It is included in the next dump produced via Recover/RecoverFrom/WriteFatal.
// Latest set wins; concurrent writers may clobber each other (advisory).
func SetContext(s string) {
	ctxMu.Lock()
	currentContext = s
	ctxMu.Unlock()
}

// ClearContext erases the operation description.
func ClearContext() {
	ctxMu.Lock()
	currentContext = ""
	ctxMu.Unlock()
}

// snapshotContext returns a copy of the current context for safe inclusion in dumps.
func snapshotContext() string {
	ctxMu.RLock()
	defer ctxMu.RUnlock()
	return currentContext
}

// Recover is meant to be deferred at the top of goroutines and Wails-bound
// methods. It recovers panics, writes a dump to crash.log, and returns the
// panic value as an error. Pass a label identifying the call site.
//
// Usage:
//
//	defer func() {
//		if err := crashlog.Recover("ParseFile"); err != nil {
//			// handle or re-raise
//		}
//	}()
func Recover(label string) error {
	r := recover()
	if r == nil {
		return nil
	}
	return RecoverFrom(label, r)
}

// RecoverFrom writes the crash log for an already-recovered panic value.
// Use when the caller needs to do additional work before/after recovery.
func RecoverFrom(label string, r interface{}) error {
	trace := debug.Stack()
	ctx := snapshotContext()
	operationLine := ""
	if ctx != "" {
		operationLine = fmt.Sprintf("Operation: %s\n", ctx)
	}
	entry := fmt.Sprintf(
		"\n=== PANIC at %s ===\nLabel: %s\n%sValue: %v\nStack:\n%s\n",
		time.Now().Format(time.RFC3339),
		label,
		operationLine,
		r,
		trace,
	)

	// Always print to stderr — helps when launched from terminal
	fmt.Fprint(os.Stderr, entry)

	// Best-effort write to crash log
	mu.Lock()
	path := logPath
	mu.Unlock()
	if path != "" {
		_ = os.MkdirAll(filepath.Dir(path), 0755)
		if f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644); err == nil {
			_, _ = f.WriteString(entry)
			_ = f.Close()
		}
	}

	return fmt.Errorf("panic in %s: %v", label, r)
}

// Guard wraps a no-argument function with panic recovery. Useful for goroutines
// where you don't need the error back.
func Guard(label string, fn func()) {
	defer func() {
		_ = Recover(label)
	}()
	fn()
}

// CrashInfo describes a crash discovered from the previous run.
type CrashInfo struct {
	Time       string `json:"time"`       // RFC3339
	Label      string `json:"label"`      // e.g. "ExtractTrack" or "runtime fatal"
	Path       string `json:"path"`       // path to the file the user should open
	StderrTail string `json:"stderrTail"` // filtered tail of stderr.prev.log; may be empty
}

// WriteFatal writes a panic-like dump without requiring an active recover().
// stack may be nil if the caller doesn't have one (e.g. wails.Run returned an error).
func WriteFatal(label string, value interface{}, stack []byte) {
	ctx := snapshotContext()
	operationLine := ""
	if ctx != "" {
		operationLine = fmt.Sprintf("Operation: %s\n", ctx)
	}
	stackBlock := ""
	if len(stack) > 0 {
		stackBlock = "Stack:\n" + string(stack) + "\n"
	}
	entry := fmt.Sprintf(
		"\n=== FATAL at %s ===\nLabel: %s\n%sValue: %v\n%s",
		time.Now().Format(time.RFC3339),
		label,
		operationLine,
		value,
		stackBlock,
	)
	fmt.Fprint(os.Stderr, entry)

	mu.Lock()
	path := logPath
	mu.Unlock()
	if path == "" {
		return
	}
	_ = os.MkdirAll(filepath.Dir(path), 0755)
	if f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644); err == nil {
		_, _ = f.WriteString(entry)
		_ = f.Close()
	}
}

// LastUnacknowledged returns CrashInfo for the previous run if either crash.log
// has content or stderr.prev.log shows a runtime fatal. Returns nil otherwise.
func LastUnacknowledged() *CrashInfo {
	mu.Lock()
	path := logPath
	mu.Unlock()
	if path == "" {
		return nil
	}
	dir := filepath.Dir(path)

	stderrTail := readStderrFatalTail(filepath.Join(dir, "stderr.prev.log"))

	if st, err := os.Stat(path); err == nil && !st.IsDir() && st.Size() > 0 {
		return &CrashInfo{
			Time:       st.ModTime().Format(time.RFC3339),
			Label:      lastLabel(path),
			Path:       path,
			StderrTail: stderrTail,
		}
	}

	if stderrTail != "" {
		prevPath := filepath.Join(dir, "stderr.prev.log")
		st, _ := os.Stat(prevPath)
		ts := time.Now().Format(time.RFC3339)
		if st != nil {
			ts = st.ModTime().Format(time.RFC3339)
		}
		return &CrashInfo{
			Time:       ts,
			Label:      "runtime fatal",
			Path:       prevPath,
			StderrTail: stderrTail,
		}
	}

	return nil
}

// Acknowledge rotates crash.log to crash.<RFC3339>.log and removes stderr.prev.log.
// Idempotent.
func Acknowledge() error {
	mu.Lock()
	path := logPath
	mu.Unlock()
	if path == "" {
		return nil
	}
	dir := filepath.Dir(path)
	ts := time.Now().UTC().Format("20060102T150405Z")

	if _, err := os.Stat(path); err == nil {
		rotated := filepath.Join(dir, fmt.Sprintf("crash.%s.log", ts))
		if err := os.Rename(path, rotated); err != nil {
			return fmt.Errorf("rotate crash.log: %w", err)
		}
	}
	prevPath := filepath.Join(dir, "stderr.prev.log")
	if err := os.Remove(prevPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove stderr.prev.log: %w", err)
	}
	return nil
}

// readStderrFatalTail returns up to ~4KB of lines containing fatal-runtime keywords
// from the given file. Returns empty string if the file is missing or has none.
func readStderrFatalTail(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	keywords := []string{"panic:", "fatal error:", "runtime:", "goroutine "}
	var matched []string
	for _, line := range strings.Split(string(b), "\n") {
		for _, k := range keywords {
			if strings.Contains(line, k) {
				matched = append(matched, line)
				break
			}
		}
	}
	if len(matched) == 0 {
		return ""
	}
	out := strings.Join(matched, "\n")
	if len(out) > 4096 {
		out = "..." + out[len(out)-4096:]
	}
	return out
}

// RedirectStderr rotates the previous run's stderr.log to stderr.prev.log,
// opens a fresh stderr.log, assigns os.Stderr to it, and (on Windows) sets
// the OS-level error handle so child processes inherit the same target.
//
// Must be called after Init.
func RedirectStderr() error {
	mu.Lock()
	logp := logPath
	mu.Unlock()
	if logp == "" {
		return fmt.Errorf("crashlog: Init must be called before RedirectStderr")
	}
	dir := filepath.Dir(logp)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("mkdir %s: %w", dir, err)
	}

	stderrPath := filepath.Join(dir, "stderr.log")
	prevPath := filepath.Join(dir, "stderr.prev.log")

	if _, err := os.Stat(stderrPath); err == nil {
		_ = os.Remove(prevPath)
		if err := os.Rename(stderrPath, prevPath); err != nil {
			return fmt.Errorf("rotate stderr.log: %w", err)
		}
	}

	f, err := os.OpenFile(stderrPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		return fmt.Errorf("open stderr.log: %w", err)
	}

	os.Stderr = f
	osSetStderrHandle(f) // platform-specific; no-op on non-Windows
	return nil
}

// lastLabel reads the most recent "Label: X" from crash.log. Best-effort.
func lastLabel(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return "panic"
	}
	lines := strings.Split(string(b), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.HasPrefix(lines[i], "Label: ") {
			return strings.TrimPrefix(lines[i], "Label: ")
		}
	}
	return "panic"
}
