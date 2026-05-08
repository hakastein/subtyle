# Silent Crash Hardening Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Eliminate every silent-crash path in the subtitle-extract pipeline; when the app does die, surface the crash via a system popup and a next-launch dialog.

**Architecture:** Three layers — process-level recover + stderr redirect in `main()`, per-method `guard()` on every Wails-bound method, and a `sync.RWMutex` over `App.parsedFiles` to remove the concurrent-map fatal source. Crashes leave a dump in `<dataDir>/crash.log`; runtime fatals go to `<dataDir>/stderr.log` (rotated to `stderr.prev.log` on next start). On the next launch the frontend shows a blocking dialog pointing at the dump.

**Tech Stack:** Go 1.25, Wails v2, Vue 3 + Naive UI, `golang.org/x/sys/windows` for MessageBoxW + SetStdHandle.

**Spec:** [`2026-05-08-silent-crash-hardening-design.md`](../specs/2026-05-08-silent-crash-hardening-design.md)

---

## File Structure

**Modify:**
- `internal/crashlog/crashlog.go` — add `WriteFatal`, `SetContext`/`ClearContext`, `LastUnacknowledged`, `Acknowledge`, `RedirectStderr`, `CrashInfo` type
- `main.go` — move `crashlog.Init` out of startup, add deferred recover, replace `log.Fatal`
- `app.go` — add `parsedFilesMu`, `getParsed`/`setParsed`/`mutateParsed`, `guardLog`, surface scan errors, add `GetLastCrash`/`AckCrash` bindings, plumb `SetContext` in extract paths
- `frontend/src/wails.d.ts` — add new method signatures + `CrashInfo` type
- `frontend/src/services/project.ts` — wrappers for `getLastCrash`, `ackCrash`
- `frontend/src/main.ts` — remove the existing `app:error` listener (moves to MainView)
- `frontend/src/views/MainView.vue` — visible `app:error` toast + previous-run-crashed dialog
- `frontend/src/i18n/en.json` — add `crash.previousRun.*` strings
- `frontend/src/i18n/ru.json` — add `crash.previousRun.*` strings

**Create:**
- `internal/crashlog/showmsg_windows.go` — `ShowFatalMessage` via `windows.MessageBoxW`
- `internal/crashlog/showmsg_other.go` — `ShowFatalMessage` no-op stub (writes to stderr)
- `internal/crashlog/redirect_windows.go` — Windows-side `windows.SetStdHandle` for child-process inheritance
- `internal/crashlog/redirect_other.go` — no-op stub
- `internal/crashlog/crashlog_test.go` — tests for context, last/ack, write-fatal, redirect
- `app_concurrency_test.go` — race-detector test for parsedFiles helpers

**Why this layout:** crashlog stays self-contained — every new platform-specific concern is a build-tagged sibling file, matching the existing `hidewindow_{windows,other}.go` pattern in `internal/ffmpeg`. App-level changes stay in `app.go` to keep one place for the Wails surface.

---

## Task 1: Add SetContext / ClearContext to crashlog

**Files:**
- Modify: `internal/crashlog/crashlog.go`
- Create: `internal/crashlog/crashlog_test.go`

- [ ] **Step 1: Write the failing tests**

Create `internal/crashlog/crashlog_test.go`:

```go
package crashlog

import (
	"strings"
	"sync"
	"testing"
)

func TestSetContextIncludedInDump(t *testing.T) {
	dir := t.TempDir()
	resetForTest(t, dir)

	SetContext("ExtractTrack foo.mkv track=2")
	defer ClearContext()

	err := RecoverFrom("ExtractTrack", "boom")
	if err == nil {
		t.Fatal("expected error from RecoverFrom")
	}

	got := readCrashLog(t)
	if !strings.Contains(got, "ExtractTrack foo.mkv track=2") {
		t.Fatalf("dump missing context, got:\n%s", got)
	}
}

func TestClearContextRemovesIt(t *testing.T) {
	dir := t.TempDir()
	resetForTest(t, dir)

	SetContext("temp")
	ClearContext()

	_ = RecoverFrom("X", "boom")
	got := readCrashLog(t)
	if strings.Contains(got, "Operation: temp") {
		t.Fatalf("dump leaked cleared context: %s", got)
	}
}

func TestSetContextRaceClean(t *testing.T) {
	dir := t.TempDir()
	resetForTest(t, dir)

	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			SetContext("ctx")
			ClearContext()
		}(i)
	}
	wg.Wait()
}

// resetForTest re-inits crashlog state for an isolated test.
func resetForTest(t *testing.T, dir string) {
	t.Helper()
	mu.Lock()
	logPath = ""
	mu.Unlock()
	ctxMu.Lock()
	currentContext = ""
	ctxMu.Unlock()
	Init(dir)
}

func readCrashLog(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(Path())
	if err != nil {
		t.Fatalf("read crash log: %v", err)
	}
	return string(b)
}
```

Note: `os` import is missing. Add it.

```go
import (
	"os"
	"strings"
	"sync"
	"testing"
)
```

- [ ] **Step 2: Run the tests; expect compile failures**

```bash
cd /home/hakastein/work/subtitles && go test ./internal/crashlog/...
```

Expected: build errors — `SetContext` / `ClearContext` / `ctxMu` / `currentContext` undefined.

- [ ] **Step 3: Implement context functions**

In `internal/crashlog/crashlog.go`:

Add to the `var` block at the top (alongside existing `logPath`, `mu`):

```go
var (
	logPath string
	mu      sync.Mutex

	ctxMu          sync.RWMutex
	currentContext string
)
```

Add after `Path()`:

```go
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
```

Modify `RecoverFrom` to include the context. Replace its `entry := fmt.Sprintf(...)` block with:

```go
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
```

(Remove the duplicated `time.Now()` line that was redundant in the original.)

- [ ] **Step 4: Run the tests; expect pass**

```bash
cd /home/hakastein/work/subtitles && go test -race ./internal/crashlog/...
```

Expected: all three tests pass under `-race`.

- [ ] **Step 5: Commit**

```bash
cd /home/hakastein/work/subtitles && git add internal/crashlog/crashlog.go internal/crashlog/crashlog_test.go && git commit -m "$(cat <<'EOF'
feat(crashlog): SetContext / ClearContext for richer dumps

Lets callers tag the current operation (e.g. "ExtractTrack foo.mkv
track=2") so panic dumps say what we were doing when it blew up.

Co-Authored-By: Claude Opus 4.7 (1M context) <noreply@anthropic.com>
EOF
)"
```

---

## Task 2: Add CrashInfo type, WriteFatal, LastUnacknowledged, Acknowledge

**Files:**
- Modify: `internal/crashlog/crashlog.go`
- Modify: `internal/crashlog/crashlog_test.go`

- [ ] **Step 1: Write failing tests**

Append to `internal/crashlog/crashlog_test.go`:

```go
func TestWriteFatalCreatesDump(t *testing.T) {
	dir := t.TempDir()
	resetForTest(t, dir)

	WriteFatal("main", "kaboom", []byte("goroutine 1 [running]:\nmain.main()\n"))

	got := readCrashLog(t)
	if !strings.Contains(got, "Label: main") || !strings.Contains(got, "kaboom") {
		t.Fatalf("dump missing fields:\n%s", got)
	}
	if !strings.Contains(got, "goroutine 1 [running]") {
		t.Fatalf("dump missing stack:\n%s", got)
	}
}

func TestLastUnacknowledged_NoCrashLog(t *testing.T) {
	dir := t.TempDir()
	resetForTest(t, dir)

	if got := LastUnacknowledged(); got != nil {
		t.Fatalf("expected nil, got %+v", got)
	}
}

func TestLastUnacknowledged_CrashLogPresent(t *testing.T) {
	dir := t.TempDir()
	resetForTest(t, dir)

	WriteFatal("ExtractTrack", "boom", []byte("stack"))

	got := LastUnacknowledged()
	if got == nil {
		t.Fatal("expected CrashInfo, got nil")
	}
	if got.Label != "ExtractTrack" {
		t.Errorf("label: got %q", got.Label)
	}
	if got.Path == "" {
		t.Error("path empty")
	}
}

func TestLastUnacknowledged_StderrFatal(t *testing.T) {
	dir := t.TempDir()
	resetForTest(t, dir)

	prevPath := filepath.Join(dir, "stderr.prev.log")
	if err := os.WriteFile(prevPath,
		[]byte("some output\nfatal error: concurrent map writes\nmore stack\n"),
		0644); err != nil {
		t.Fatal(err)
	}

	got := LastUnacknowledged()
	if got == nil {
		t.Fatal("expected CrashInfo, got nil")
	}
	if !strings.Contains(got.StderrTail, "fatal error:") {
		t.Errorf("stderrTail: %q", got.StderrTail)
	}
	if got.Label != "runtime fatal" {
		t.Errorf("label: got %q", got.Label)
	}
}

func TestAcknowledgeRotatesFiles(t *testing.T) {
	dir := t.TempDir()
	resetForTest(t, dir)

	WriteFatal("X", "boom", nil)
	prevPath := filepath.Join(dir, "stderr.prev.log")
	if err := os.WriteFile(prevPath, []byte("fatal error: x"), 0644); err != nil {
		t.Fatal(err)
	}

	if err := Acknowledge(); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(filepath.Join(dir, "crash.log")); !os.IsNotExist(err) {
		t.Error("crash.log should be rotated away")
	}
	if _, err := os.Stat(prevPath); !os.IsNotExist(err) {
		t.Error("stderr.prev.log should be deleted")
	}
	matches, _ := filepath.Glob(filepath.Join(dir, "crash.*.log"))
	if len(matches) == 0 {
		t.Error("expected rotated crash.<ts>.log")
	}

	if got := LastUnacknowledged(); got != nil {
		t.Fatalf("after Ack expected nil, got %+v", got)
	}

	if err := Acknowledge(); err != nil {
		t.Fatalf("second Ack should be idempotent: %v", err)
	}
}
```

Add `path/filepath` to the test imports.

- [ ] **Step 2: Run tests; expect compile failures**

```bash
cd /home/hakastein/work/subtitles && go test ./internal/crashlog/...
```

Expected: `WriteFatal`, `LastUnacknowledged`, `Acknowledge`, `CrashInfo` undefined.

- [ ] **Step 3: Implement WriteFatal, CrashInfo, LastUnacknowledged, Acknowledge**

Add to `internal/crashlog/crashlog.go`:

```go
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
```

Add `"strings"` to the imports if not already present.

- [ ] **Step 4: Run tests; expect pass**

```bash
cd /home/hakastein/work/subtitles && go test -race ./internal/crashlog/...
```

Expected: all tests pass.

- [ ] **Step 5: Commit**

```bash
cd /home/hakastein/work/subtitles && git add internal/crashlog/ && git commit -m "$(cat <<'EOF'
feat(crashlog): WriteFatal + LastUnacknowledged + Acknowledge

WriteFatal lets main()'s deferred recover and the post-wails.Run
error branch produce dumps without an active recover. The pair
LastUnacknowledged/Acknowledge powers the next-launch dialog,
covering both guarded panics (crash.log) and runtime fatals
(stderr.prev.log).

Co-Authored-By: Claude Opus 4.7 (1M context) <noreply@anthropic.com>
EOF
)"
```

---

## Task 3: Add ShowFatalMessage (build-tagged)

**Files:**
- Create: `internal/crashlog/showmsg_windows.go`
- Create: `internal/crashlog/showmsg_other.go`
- Modify: `go.mod` (promote `golang.org/x/sys` from indirect to direct require)

- [ ] **Step 1: Create the non-Windows stub**

Create `internal/crashlog/showmsg_other.go`:

```go
//go:build !windows

package crashlog

import (
	"fmt"
	"os"
)

// ShowFatalMessage writes a final message to stderr on non-Windows platforms.
// On the Windows GUI build, the sibling file pops a system MessageBox.
func ShowFatalMessage(title, body string) {
	fmt.Fprintf(os.Stderr, "\n[%s]\n%s\n", title, body)
}
```

- [ ] **Step 2: Create the Windows implementation**

Create `internal/crashlog/showmsg_windows.go`:

```go
package crashlog

import (
	"golang.org/x/sys/windows"
)

// ShowFatalMessage opens a modal Windows MessageBox with an error icon.
// Blocks until the user dismisses it, so the user has a chance to read the
// message before the process exits.
func ShowFatalMessage(title, body string) {
	t, err := windows.UTF16PtrFromString(title)
	if err != nil {
		return
	}
	b, err := windows.UTF16PtrFromString(body)
	if err != nil {
		return
	}
	const flags = windows.MB_OK | windows.MB_ICONERROR | windows.MB_SYSTEMMODAL
	_, _ = windows.MessageBox(0, b, t, flags)
}
```

- [ ] **Step 3: Promote golang.org/x/sys to a direct dependency**

```bash
cd /home/hakastein/work/subtitles && go mod tidy
```

Verify `go.mod` now lists `golang.org/x/sys` in the direct `require` block (without `// indirect`). If not, run:

```bash
cd /home/hakastein/work/subtitles && go get golang.org/x/sys/windows
```

- [ ] **Step 4: Verify the package builds for both platforms**

```bash
cd /home/hakastein/work/subtitles && go build ./internal/crashlog/...
GOOS=windows GOARCH=amd64 go build ./internal/crashlog/...
```

Expected: both succeed silently.

- [ ] **Step 5: Commit**

```bash
cd /home/hakastein/work/subtitles && git add internal/crashlog/showmsg_windows.go internal/crashlog/showmsg_other.go go.mod go.sum && git commit -m "$(cat <<'EOF'
feat(crashlog): ShowFatalMessage system popup on Windows

Build-tagged: Windows uses MessageBoxW with an error icon; other
platforms write to stderr. Lets main()'s deferred recover put a
visible message on the user's screen before exiting, instead of
dying into a void on a GUI build.

Co-Authored-By: Claude Opus 4.7 (1M context) <noreply@anthropic.com>
EOF
)"
```

---

## Task 4: Add RedirectStderr (build-tagged)

**Files:**
- Modify: `internal/crashlog/crashlog.go`
- Create: `internal/crashlog/redirect_windows.go`
- Create: `internal/crashlog/redirect_other.go`
- Modify: `internal/crashlog/crashlog_test.go`

- [ ] **Step 1: Write failing test**

Append to `internal/crashlog/crashlog_test.go`:

```go
func TestRedirectStderrRotatesPrev(t *testing.T) {
	dir := t.TempDir()
	resetForTest(t, dir)

	stderrPath := filepath.Join(dir, "stderr.log")
	if err := os.WriteFile(stderrPath, []byte("old run output\n"), 0644); err != nil {
		t.Fatal(err)
	}

	origStderr := os.Stderr
	t.Cleanup(func() { os.Stderr = origStderr })

	if err := RedirectStderr(); err != nil {
		t.Fatalf("RedirectStderr: %v", err)
	}

	prev, err := os.ReadFile(filepath.Join(dir, "stderr.prev.log"))
	if err != nil {
		t.Fatalf("stderr.prev.log not created: %v", err)
	}
	if !strings.Contains(string(prev), "old run output") {
		t.Errorf("prev: %q", prev)
	}

	st, err := os.Stat(stderrPath)
	if err != nil {
		t.Fatalf("fresh stderr.log not created: %v", err)
	}
	if st.Size() != 0 {
		t.Errorf("fresh stderr.log should be empty, size=%d", st.Size())
	}

	_ = os.Stderr.Close()
}
```

- [ ] **Step 2: Run; expect compile failure**

```bash
cd /home/hakastein/work/subtitles && go test ./internal/crashlog/...
```

Expected: `RedirectStderr` undefined.

- [ ] **Step 3: Implement core RedirectStderr in crashlog.go**

Add to `internal/crashlog/crashlog.go`:

```go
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
```

- [ ] **Step 4: Create the Windows handle helper**

Create `internal/crashlog/redirect_windows.go`:

```go
package crashlog

import (
	"os"

	"golang.org/x/sys/windows"
)

// osSetStderrHandle redirects the OS-level STD_ERROR_HANDLE so child processes
// (e.g. ffmpeg) inherit the same target as the Go runtime's os.Stderr.
func osSetStderrHandle(f *os.File) {
	_ = windows.SetStdHandle(windows.STD_ERROR_HANDLE, windows.Handle(f.Fd()))
}
```

- [ ] **Step 5: Create the non-Windows stub**

Create `internal/crashlog/redirect_other.go`:

```go
//go:build !windows

package crashlog

import "os"

// osSetStderrHandle is a no-op on non-Windows platforms; setting os.Stderr
// is sufficient for the Go runtime to direct fatals at the file.
func osSetStderrHandle(_ *os.File) {}
```

- [ ] **Step 6: Run the test**

```bash
cd /home/hakastein/work/subtitles && go test -race ./internal/crashlog/...
```

Expected: pass.

- [ ] **Step 7: Verify Windows build still compiles**

```bash
cd /home/hakastein/work/subtitles && GOOS=windows GOARCH=amd64 go build ./...
```

Expected: success.

- [ ] **Step 8: Commit**

```bash
cd /home/hakastein/work/subtitles && git add internal/crashlog/ && git commit -m "$(cat <<'EOF'
feat(crashlog): RedirectStderr captures Go runtime fatals

Rotates stderr.log -> stderr.prev.log on each launch and assigns
os.Stderr to a fresh file. Captures runtime fatals (concurrent
map access, stack overflow, unrecovered panics in goroutines) that
recover() cannot catch. On Windows, also sets STD_ERROR_HANDLE so
ffmpeg child processes inherit the same target.

Co-Authored-By: Claude Opus 4.7 (1M context) <noreply@anthropic.com>
EOF
)"
```

---

## Task 5: Wire process-level recover into main.go

**Files:**
- Modify: `main.go`
- Modify: `app.go` (extract dataDir resolution into a helper)

- [ ] **Step 1: Extract `resolveDataDir()` from `newApp`**

In `app.go`, replace the body of `newApp` (currently lines 65-78) with:

```go
// resolveDataDir picks the directory for crash logs, autosaves, and the
// downloaded ffmpeg binary. Falls back to "." if UserConfigDir fails.
func resolveDataDir() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		dir = "."
	}
	return filepath.Join(dir, "subtitles-editor")
}

// newApp creates a new App with all managers initialized.
func newApp() *App {
	return newAppWithDataDir(resolveDataDir())
}

func newAppWithDataDir(dataDir string) *App {
	return &App{
		dataDir:     dataDir,
		ffmpegMgr:   ffmpeg.NewManager(dataDir),
		projectMgr:  project.NewManager(dataDir),
		parsedFiles: make(map[string]*parser.SubtitleFile),
	}
}
```

Also remove `crashlog.Init(a.dataDir)` from `app.startup` (line 84). Replace its body with:

```go
// startup is called when the app starts. The context is stored and ffmpeg
// initialization is launched in a goroutine so the UI is not blocked.
func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
	go crashlog.Guard("initFFmpeg", a.initFFmpeg)
}
```

- [ ] **Step 2: Rewrite main.go with deferred recover**

Replace the entire contents of `main.go`:

```go
package main

import (
	"embed"
	"runtime/debug"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"

	"subtitles-editor/internal/crashlog"
)

//go:embed all:frontend/dist
var assets embed.FS

func main() {
	dataDir := resolveDataDir()
	crashlog.Init(dataDir)
	if err := crashlog.RedirectStderr(); err != nil {
		// Non-fatal: stderr stays attached to whatever it was. We can still
		// produce a crash.log via WriteFatal.
		crashlog.WriteFatal("RedirectStderr", err, nil)
	}

	defer func() {
		if r := recover(); r != nil {
			crashlog.WriteFatal("main", r, debug.Stack())
			crashlog.ShowFatalMessage(
				"Subtitle Editor crashed",
				"The application crashed unexpectedly.\n\nDetails:\n"+crashlog.Path(),
			)
			// Force exit with non-zero code; deferred fns above us already ran.
			osExit(2)
		}
	}()

	app := newAppWithDataDir(dataDir)

	err := wails.Run(&options.App{
		Title:  "Subtitle Style Editor",
		Width:  1280,
		Height: 800,
		AssetServer: &assetserver.Options{
			Assets: assets,
		},
		OnStartup: app.startup,
		Bind: []interface{}{
			app,
		},
	})
	if err != nil {
		crashlog.WriteFatal("wails.Run", err, nil)
		crashlog.ShowFatalMessage(
			"Subtitle Editor failed to start",
			"The UI did not start.\n\nDetails:\n"+crashlog.Path(),
		)
		osExit(1)
	}
}
```

Add a small `osExit` indirection (so future tests can swap it) at the bottom of `main.go`:

```go
import "os"

var osExit = os.Exit
```

But Go doesn't allow two `import` blocks; merge it. The final imports section:

```go
import (
	"embed"
	"os"
	"runtime/debug"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"

	"subtitles-editor/internal/crashlog"
)
```

And declare at the bottom:

```go
var osExit = os.Exit
```

- [ ] **Step 3: Build to verify nothing broke**

```bash
cd /home/hakastein/work/subtitles && go build ./...
GOOS=windows GOARCH=amd64 go build ./...
```

Expected: both succeed.

- [ ] **Step 4: Run all existing tests**

```bash
cd /home/hakastein/work/subtitles && go test ./...
```

Expected: pass (no behavior regressions).

- [ ] **Step 5: Commit**

```bash
cd /home/hakastein/work/subtitles && git add main.go app.go && git commit -m "$(cat <<'EOF'
feat: process-level recover in main() + early stderr redirect

main() now installs a deferred recover that writes a fatal dump
and pops a system MessageBox before exiting. wails.Run errors take
the same path instead of going to log.Fatal. crashlog.Init is
moved out of startup so it runs before any wails machinery.

Co-Authored-By: Claude Opus 4.7 (1M context) <noreply@anthropic.com>
EOF
)"
```

---

## Task 6: Thread-safe parsedFiles

**Files:**
- Modify: `app.go`
- Create: `app_concurrency_test.go`

- [ ] **Step 1: Write failing race-detector test**

Create `app_concurrency_test.go`:

```go
package main

import (
	"sync"
	"testing"

	"subtitles-editor/internal/parser"
)

func TestParsedFilesHelpersRaceClean(t *testing.T) {
	a := newAppWithDataDir(t.TempDir())

	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			a.setParsed(&parser.SubtitleFile{ID: "id"})
		}(i)
		go func() {
			defer wg.Done()
			_, _ = a.getParsed("id")
		}()
	}
	wg.Wait()
}

func TestMutateParsedFound(t *testing.T) {
	a := newAppWithDataDir(t.TempDir())
	a.setParsed(&parser.SubtitleFile{ID: "x", Source: "embedded"})

	ok := a.mutateParsed("x", func(sf *parser.SubtitleFile) {
		sf.Source = "external"
	})
	if !ok {
		t.Fatal("expected mutateParsed to return true")
	}
	got, _ := a.getParsed("x")
	if got.Source != "external" {
		t.Errorf("got Source=%q", got.Source)
	}
}

func TestMutateParsedNotFound(t *testing.T) {
	a := newAppWithDataDir(t.TempDir())
	if ok := a.mutateParsed("missing", func(_ *parser.SubtitleFile) {}); ok {
		t.Error("expected false for missing id")
	}
}
```

- [ ] **Step 2: Run tests; expect compile failures**

```bash
cd /home/hakastein/work/subtitles && go test -race -run TestParsedFiles -run TestMutateParsed .
```

Expected: undefined `getParsed`, `setParsed`, `mutateParsed`.

- [ ] **Step 3: Add the mutex and helpers**

In `app.go`, add to the `App` struct (after `parsedFiles` field):

```go
type App struct {
	ctx         context.Context
	ffmpegMgr   *ffmpeg.Manager
	extractor   *ffmpeg.Extractor
	previewGen  *preview.Generator
	projectMgr  *project.Manager
	dataDir     string
	parsedFiles map[string]*parser.SubtitleFile

	parsedFilesMu sync.RWMutex   // guards parsedFiles

	ffmpegStateMu sync.Mutex
	ffmpegState   FfmpegState

	lastFolderMu sync.Mutex
	lastFolder   string
}
```

Add the helpers (place them after `setFfmpegState`):

```go
// getParsed returns a previously-loaded subtitle file by id.
func (a *App) getParsed(id string) (*parser.SubtitleFile, bool) {
	a.parsedFilesMu.RLock()
	sf, ok := a.parsedFiles[id]
	a.parsedFilesMu.RUnlock()
	return sf, ok
}

// setParsed inserts or replaces a parsed file by its ID.
func (a *App) setParsed(sf *parser.SubtitleFile) {
	a.parsedFilesMu.Lock()
	a.parsedFiles[sf.ID] = sf
	a.parsedFilesMu.Unlock()
}

// mutateParsed runs fn under the write lock so look-up + modify is atomic.
// Returns false if no file with that id exists.
func (a *App) mutateParsed(id string, fn func(*parser.SubtitleFile)) bool {
	a.parsedFilesMu.Lock()
	defer a.parsedFilesMu.Unlock()
	sf, ok := a.parsedFiles[id]
	if !ok {
		return false
	}
	fn(sf)
	return true
}
```

- [ ] **Step 4: Replace every direct map access**

Search for all `a.parsedFiles[` accesses in `app.go` and replace each with the appropriate helper:

`ParseFile` (around line 299):
```go
sf.ID = ... // existing
a.setParsed(sf)
return sf, nil
```
Was: `a.parsedFiles[sf.ID] = sf`

`ExtractTrack` (around line 366):
```go
a.setParsed(sf)
return sf, nil
```
Was: `a.parsedFiles[sf.ID] = sf`

`EnsureFullTrack` (around line 375): the entire body becomes (keep the existing `defer a.guard(...)` line at the top):

```go
func (a *App) EnsureFullTrack(fileID string, videoPath string) (events []parser.SubtitleEvent, err error) {
	defer a.guard("EnsureFullTrack", &err)
	sf, ok := a.getParsed(fileID)
	if !ok {
		return nil, fmt.Errorf("file %q not loaded", fileID)
	}
	if sf.Source != "embedded" || len(sf.Events) > 0 {
		return sf.Events, nil
	}
	if videoPath == "" {
		return nil, fmt.Errorf("video path required for EnsureFullTrack(%q)", fileID)
	}

	_, fullPath := a.trackCachePaths(videoPath, sf.TrackID)

	if !existsAndFresh(fullPath, videoPath) {
		runtime.EventsEmit(a.ctx, "debug:log", fmt.Sprintf("EnsureFullTrack: full extract %s", filepath.Base(videoPath)))
		if err := mkv.ExtractASSTrack(videoPath, sf.TrackID, fullPath); err != nil {
			runtime.EventsEmit(a.ctx, "debug:log", fmt.Sprintf("EnsureFullTrack: native failed (%v), ffmpeg fallback", err))
			if err := a.extractor.ExtractTrack(context.Background(), videoPath, sf.TrackID, fullPath); err != nil {
				return nil, err
			}
		}
	} else {
		runtime.EventsEmit(a.ctx, "debug:log", fmt.Sprintf("EnsureFullTrack: cache hit %s", filepath.Base(fullPath)))
	}

	full, err := parser.ParseFile(fullPath)
	if err != nil {
		return nil, fmt.Errorf("parse full: %w", err)
	}
	if !a.mutateParsed(fileID, func(sf *parser.SubtitleFile) {
		sf.Events = full.Events
		sf.Path = fullPath
	}) {
		return nil, fmt.Errorf("file %q gone during extract", fileID)
	}
	return full.Events, nil
}
```

`GeneratePreviewFrame` (around lines 443 and 454):
Replace `orig, ok := a.parsedFiles[fileID]` with `orig, ok := a.getParsed(fileID)`.
Replace `orig = a.parsedFiles[fileID]` with `orig, _ = a.getParsed(fileID)`.

`SaveFile` (around lines 482 and 492):
Replace `sf, ok := a.parsedFiles[req.FileID]` with `sf, ok := a.getParsed(req.FileID)`.
Replace `sf = a.parsedFiles[req.FileID]` with `sf, _ = a.getParsed(req.FileID)`.

- [ ] **Step 5: Run the race tests + full suite**

```bash
cd /home/hakastein/work/subtitles && go test -race ./...
```

Expected: all tests pass under `-race`.

- [ ] **Step 6: Commit**

```bash
cd /home/hakastein/work/subtitles && git add app.go app_concurrency_test.go && git commit -m "$(cat <<'EOF'
fix: synchronize parsedFiles to remove concurrent-map fatal

Wails dispatches each bound RPC on its own goroutine, so concurrent
ExtractTrack/EnsureFullTrack/GeneratePreviewFrame/SaveFile calls
were touching the parsedFiles map without a lock. Concurrent map
access is a Go runtime fatal that recover() cannot catch — the
process dies and the window vanishes. RWMutex + helpers eliminate
the source.

Co-Authored-By: Claude Opus 4.7 (1M context) <noreply@anthropic.com>
EOF
)"
```

---

## Task 7: Add guardLog for non-error methods + apply guards everywhere

**Files:**
- Modify: `app.go`

- [ ] **Step 1: Add guardLog helper**

Add to `app.go` after the existing `guard` method:

```go
// guardLog is the no-error-return variant of guard. Use for Wails-bound methods
// that return only values (no error) — we still want to recover panics so the
// process keeps running, but there is nowhere to put the error.
func (a *App) guardLog(name string) {
	if r := recover(); r != nil {
		err := crashlog.RecoverFrom(name, r)
		if a.ctx != nil {
			runtime.EventsEmit(a.ctx, "debug:log", fmt.Sprintf("[PANIC] %s: %v", name, r))
			runtime.EventsEmit(a.ctx, "app:error", err.Error())
		}
	}
}
```

- [ ] **Step 2: Apply guard / guardLog to every Wails-bound method**

For each method below, add `defer a.guard(...)` (returns error) or `defer a.guardLog(...)` (does not).

**`OpenFolder`** (line ~200): replace body opening with
```go
func (a *App) OpenFolder() (path string, err error) {
	defer a.guard("OpenFolder", &err)
	dir, err := runtime.OpenDirectoryDialog(a.ctx, runtime.OpenDialogOptions{})
	if err != nil {
		return "", err
	}
	return dir, nil
}
```

**`IsFfmpegReady`** (line ~166):
```go
func (a *App) IsFfmpegReady() bool {
	defer a.guardLog("IsFfmpegReady")
	return a.extractor != nil
}
```

**`GetFfmpegState`** (line ~180):
```go
func (a *App) GetFfmpegState() FfmpegState {
	defer a.guardLog("GetFfmpegState")
	a.ffmpegStateMu.Lock()
	defer a.ffmpegStateMu.Unlock()
	return a.ffmpegState
}
```

**`GetFfmpegDiag`** (line ~187):
```go
func (a *App) GetFfmpegDiag() *ffmpeg.DiagInfo {
	defer a.guardLog("GetFfmpegDiag")
	if a.extractor == nil {
		return &ffmpeg.DiagInfo{Path: "not found"}
	}
	return a.extractor.Diagnose(a.ctx)
}
```

**`GetLocale`** (line ~195):
```go
func (a *App) GetLocale() string {
	defer a.guardLog("GetLocale")
	return i18nPkg.DetectLocale()
}
```

**`GetCrashLogPath`** (line ~89):
```go
func (a *App) GetCrashLogPath() string {
	defer a.guardLog("GetCrashLogPath")
	return crashlog.Path()
}
```

**`SaveFile`** (line ~481): change signature to `(outPath string, err error)` and add `defer a.guard("SaveFile", &err)` as the first statement. Replace each `return "", X` with `return "", X` (already error-returning). The signature change requires using named returns:

```go
func (a *App) SaveFile(req SaveRequest) (outPath string, err error) {
	defer a.guard("SaveFile", &err)
	sf, ok := a.getParsed(req.FileID)
	// ... rest unchanged, except the final line:
	if err := parser.WriteFile(outPath, &modified); err != nil {
		return "", err
	}
	return outPath, nil
}
```

**`SaveAll`** (line ~530):
```go
func (a *App) SaveAll(requests []SaveRequest) (paths []string, err error) {
	defer a.guard("SaveAll", &err)
	for _, req := range requests {
		out, e := a.SaveFile(req)
		if e != nil {
			return paths, fmt.Errorf("saving %q: %w", req.FileID, e)
		}
		paths = append(paths, out)
	}
	return paths, nil
}
```

**`CheckAutosave`** (line ~544):
```go
func (a *App) CheckAutosave() (state *project.ProjectState, err error) {
	defer a.guard("CheckAutosave", &err)
	if !a.projectMgr.HasAutosave() {
		return nil, nil
	}
	state, err = a.projectMgr.Load()
	if err != nil {
		return nil, err
	}
	if !state.Dirty {
		return nil, nil
	}
	return state, nil
}
```

**`RestoreProject`** (line ~559):
```go
func (a *App) RestoreProject() (state *project.ProjectState, err error) {
	defer a.guard("RestoreProject", &err)
	return a.projectMgr.Load()
}
```

**`Autosave`** (line ~564):
```go
func (a *App) Autosave(state *project.ProjectState) (err error) {
	defer a.guard("Autosave", &err)
	state.SavedAt = time.Now()
	return a.projectMgr.Save(state)
}
```

**`DeleteAutosave`** (line ~570):
```go
func (a *App) DeleteAutosave() (err error) {
	defer a.guard("DeleteAutosave", &err)
	return a.projectMgr.Delete()
}
```

**`GetVideoDuration`** (line ~575):
```go
func (a *App) GetVideoDuration(videoPath string) (ms int64, err error) {
	defer a.guard("GetVideoDuration", &err)
	if a.extractor == nil {
		return 0, fmt.Errorf("ffmpeg not available")
	}
	dur, err := a.extractor.VideoDuration(context.Background(), videoPath)
	if err != nil {
		return 0, err
	}
	return dur.Milliseconds(), nil
}
```

- [ ] **Step 3: Build & test**

```bash
cd /home/hakastein/work/subtitles && go build ./... && go test -race ./...
```

Expected: success.

- [ ] **Step 4: Commit**

```bash
cd /home/hakastein/work/subtitles && git add app.go && git commit -m "$(cat <<'EOF'
fix: guard every Wails-bound method against panics

Previously only 5 of 14 bound methods recovered panics. A panic in
SaveFile, Autosave, GetVideoDuration, etc. would crash the entire
process. Adds a guardLog variant for methods that return values
without an error so we can still recover and emit app:error.

Co-Authored-By: Claude Opus 4.7 (1M context) <noreply@anthropic.com>
EOF
)"
```

---

## Task 8: Stop swallowing scan errors + add ListTracks timeout

**Files:**
- Modify: `app.go`

- [ ] **Step 1: Surface scanEmbeddedTracks failures in ScanFolder**

In `app.go`, replace the `if a.extractor != nil { ... }` block inside `ScanFolder` (currently lines 233-238):

```go
if a.extractor != nil {
	if embedErr := a.scanEmbeddedTracks(dir, result); embedErr != nil {
		runtime.EventsEmit(a.ctx, "debug:log",
			fmt.Sprintf("scanEmbeddedTracks failed: %v", embedErr))
		runtime.EventsEmit(a.ctx, "app:error",
			fmt.Sprintf("Embedded subtitle scan failed: %v", embedErr))
		// continue — partial result is still useful to the user
	}
}
```

- [ ] **Step 2: Log per-file ListTracks failures + add 30s timeout**

Replace the loop body inside `scanEmbeddedTracks` (lines 268-288) so the call uses a bounded context and logs failures:

```go
for i, name := range videoFiles {
	runtime.EventsEmit(a.ctx, "progress:scan", map[string]interface{}{
		"stage":   "probing",
		"current": i + 1,
		"total":   len(videoFiles),
		"message": fmt.Sprintf("Probing %s", name),
	})

	videoPath := filepath.Join(dir, name)
	probeCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	tracks, err := a.extractor.ListTracks(probeCtx, videoPath)
	cancel()
	if err != nil {
		runtime.EventsEmit(a.ctx, "debug:log",
			fmt.Sprintf("ListTracks failed for %s: %v", name, err))
		continue
	}
	if len(tracks) == 0 {
		continue
	}

	result.Files = append(result.Files, scan.ScannedFile{
		Path:      videoPath,
		VideoPath: videoPath,
		Type:      "embedded",
		Tracks:    tracks,
	})
}
return nil
```

- [ ] **Step 3: Build & test**

```bash
cd /home/hakastein/work/subtitles && go build ./... && go test ./...
```

Expected: success.

- [ ] **Step 4: Commit**

```bash
cd /home/hakastein/work/subtitles && git add app.go && git commit -m "$(cat <<'EOF'
fix: surface scan errors instead of swallowing them

ScanFolder previously dropped scanEmbeddedTracks failures on the
floor (return result, nil). Per-file ListTracks errors were
continued without logging. Now both paths log to debug:log and
ScanFolder emits app:error so the user actually sees the failure.
ListTracks gets a 30s context timeout so a malformed file cannot
hang the scan.

Co-Authored-By: Claude Opus 4.7 (1M context) <noreply@anthropic.com>
EOF
)"
```

---

## Task 9: Plumb SetContext into extract paths

**Files:**
- Modify: `app.go`

- [ ] **Step 1: Tag operations with SetContext**

Add `SetContext` calls (with `defer ClearContext`) at the top of each risky method.

`ExtractTrack` (after `defer a.guard("ExtractTrack", &err)`):
```go
crashlog.SetContext(fmt.Sprintf("ExtractTrack %s track=%d",
	filepath.Base(videoPath), trackIndex))
defer crashlog.ClearContext()
```

`EnsureFullTrack` (after `defer a.guard("EnsureFullTrack", &err)`):
```go
crashlog.SetContext(fmt.Sprintf("EnsureFullTrack %s id=%s",
	filepath.Base(videoPath), fileID))
defer crashlog.ClearContext()
```

`ParseFile` (after `defer a.guard("ParseFile", &err)`):
```go
crashlog.SetContext(fmt.Sprintf("ParseFile %s", filepath.Base(path)))
defer crashlog.ClearContext()
```

`GeneratePreviewFrame` (after `defer a.guard(...)`):
```go
crashlog.SetContext(fmt.Sprintf("GeneratePreviewFrame %s id=%s",
	filepath.Base(videoPath), fileID))
defer crashlog.ClearContext()
```

`SaveFile` (after `defer a.guard("SaveFile", &err)`):
```go
crashlog.SetContext(fmt.Sprintf("SaveFile id=%s", req.FileID))
defer crashlog.ClearContext()
```

- [ ] **Step 2: Build & test**

```bash
cd /home/hakastein/work/subtitles && go build ./... && go test ./...
```

Expected: success.

- [ ] **Step 3: Commit**

```bash
cd /home/hakastein/work/subtitles && git add app.go && git commit -m "$(cat <<'EOF'
feat: tag extract operations with crashlog.SetContext

Panic dumps now include "Operation: ExtractTrack foo.mkv track=2"
so we know which file/track was being processed when it blew up.

Co-Authored-By: Claude Opus 4.7 (1M context) <noreply@anthropic.com>
EOF
)"
```

---

## Task 10: Backend bindings for GetLastCrash / AckCrash

**Files:**
- Modify: `app.go`

- [ ] **Step 1: Add bindings**

Add to `app.go` after `GetCrashLogPath`:

```go
// GetLastCrash returns crash info from the previous run if any. Returns nil
// when the previous run exited cleanly.
func (a *App) GetLastCrash() *crashlog.CrashInfo {
	defer a.guardLog("GetLastCrash")
	return crashlog.LastUnacknowledged()
}

// AckCrash rotates crash.log and removes stderr.prev.log so the dialog
// does not show again. Idempotent.
func (a *App) AckCrash() (err error) {
	defer a.guard("AckCrash", &err)
	return crashlog.Acknowledge()
}
```

- [ ] **Step 2: Build**

```bash
cd /home/hakastein/work/subtitles && go build ./...
```

Expected: success.

- [ ] **Step 3: Commit**

```bash
cd /home/hakastein/work/subtitles && git add app.go && git commit -m "$(cat <<'EOF'
feat: bind GetLastCrash / AckCrash for the next-launch dialog

Co-Authored-By: Claude Opus 4.7 (1M context) <noreply@anthropic.com>
EOF
)"
```

---

## Task 11: Frontend types + service wrappers

**Files:**
- Modify: `frontend/src/wails.d.ts`
- Modify: `frontend/src/services/types.ts`
- Modify: `frontend/src/services/project.ts`

- [ ] **Step 1: Add CrashInfo type**

In `frontend/src/services/types.ts`, append:

```ts
export interface CrashInfo {
  time: string
  label: string
  path: string
  stderrTail: string
}
```

- [ ] **Step 2: Add Wails declarations**

In `frontend/src/wails.d.ts`, add to the `App` block:

```ts
GetLastCrash(): Promise<CrashInfo | null>
AckCrash(): Promise<void>
```

And add `CrashInfo` to the import line at the top:

```ts
import type { FolderScanResult, SubtitleFile, SubtitleStyle, SubtitleEvent, FrameResult, ProjectState, CrashInfo } from './services/types'
```

- [ ] **Step 3: Add service wrappers**

Append to `frontend/src/services/project.ts`:

```ts
import type { ProjectState, CrashInfo } from './types'

export async function getLastCrash(): Promise<CrashInfo | null> {
  return window.go.main.App.GetLastCrash()
}
export async function ackCrash(): Promise<void> {
  return window.go.main.App.AckCrash()
}
```

Make sure the existing `import` line at the top is updated (or merged) so `CrashInfo` is imported only once.

- [ ] **Step 4: Type-check**

```bash
cd /home/hakastein/work/subtitles/frontend && npx vue-tsc --noEmit
```

Expected: no errors.

- [ ] **Step 5: Commit**

```bash
cd /home/hakastein/work/subtitles && git add frontend/src/services/types.ts frontend/src/wails.d.ts frontend/src/services/project.ts && git commit -m "$(cat <<'EOF'
feat(frontend): CrashInfo type + getLastCrash / ackCrash wrappers

Co-Authored-By: Claude Opus 4.7 (1M context) <noreply@anthropic.com>
EOF
)"
```

---

## Task 12: Visible app:error toast in MainView

**Files:**
- Modify: `frontend/src/main.ts`
- Modify: `frontend/src/views/MainView.vue`

- [ ] **Step 1: Remove the debug-only listener from main.ts**

In `frontend/src/main.ts`, delete the entire `if (typeof window !== 'undefined' && ...) { ... }` block at lines 49-58 (the one that calls `EventsOn('app:error', ...)`). Keep everything else.

- [ ] **Step 2: Add the visible-toast listener in MainView**

In `frontend/src/views/MainView.vue`, inside `onMounted` after the `debug:log` listener (around line 140), add:

```ts
window.runtime.EventsOn('app:error', (msg: unknown) => {
  const text = String(msg ?? '')
  message.error(`Ошибка: ${text}`, { duration: 0, closable: true })
  debug.error(`[backend] ${text}`)
})
```

- [ ] **Step 3: Type-check**

```bash
cd /home/hakastein/work/subtitles/frontend && npx vue-tsc --noEmit
```

Expected: no errors.

- [ ] **Step 4: Commit**

```bash
cd /home/hakastein/work/subtitles && git add frontend/src/main.ts frontend/src/views/MainView.vue && git commit -m "$(cat <<'EOF'
fix(frontend): app:error becomes a visible toast, not just debug-store text

Backend panics were silently going into the hidden debug panel.
Now they show a red toast (duration: 0, closable) so the user
actually sees something went wrong.

Co-Authored-By: Claude Opus 4.7 (1M context) <noreply@anthropic.com>
EOF
)"
```

---

## Task 13: Previous-run-crashed dialog + i18n strings

**Files:**
- Modify: `frontend/src/i18n/en.json`
- Modify: `frontend/src/i18n/ru.json`
- Modify: `frontend/src/views/MainView.vue`

- [ ] **Step 1: Add i18n strings (English)**

In `frontend/src/i18n/en.json`, find the line ending with `"extract": "Extract", "cancel": "Cancel" }` (the `tracks` block — last entry before the file's closing `}`). Add a comma after the closing `}` of `tracks`, then insert this block on the next line:

```json
  "crash": {
    "previousRun": {
      "title": "Previous run crashed",
      "content": "The application crashed during the previous run.\n\nWhen: {time}\nWhat: {label}\n\nThe full crash report can be opened in your default text editor.",
      "openLog": "Open crash log",
      "dismiss": "Dismiss"
    }
  }
```

After editing, run `python3 -c "import json; json.load(open('frontend/src/i18n/en.json'))"` (or equivalent) to confirm the file is valid JSON.

- [ ] **Step 2: Add i18n strings (Russian)**

Same operation on `frontend/src/i18n/ru.json` — comma after the closing `}` of `tracks`, then:

```json
  "crash": {
    "previousRun": {
      "title": "Прошлый запуск упал",
      "content": "Приложение упало во время прошлого запуска.\n\nКогда: {time}\nГде: {label}\n\nПолный отчёт можно открыть в текстовом редакторе.",
      "openLog": "Открыть лог",
      "dismiss": "Закрыть"
    }
  }
```

Validate the JSON before moving on.

- [ ] **Step 3: Wire the dialog into MainView**

In `frontend/src/views/MainView.vue`:

Confirm the script imports `useDialog` from `naive-ui` (add if missing). The setup block typically already has `const message = useMessage()`; add `const dialog = useDialog()`.

Also import the project service: `import * as projectService from '@/services/project'` (if not already imported).

In `onMounted`, after all event listeners are registered, add:

```ts
try {
  const lastCrash = await projectService.getLastCrash()
  if (lastCrash) {
    dialog.error({
      title: t('crash.previousRun.title'),
      content: t('crash.previousRun.content', {
        time: lastCrash.time,
        label: lastCrash.label,
      }),
      positiveText: t('crash.previousRun.openLog'),
      negativeText: t('crash.previousRun.dismiss'),
      onPositiveClick: () => {
        try {
          (window as unknown as { runtime: { BrowserOpenURL?: (u: string) => void } })
            .runtime.BrowserOpenURL?.(`file://${lastCrash.path}`)
        } catch (e) {
          debug.error(`open log failed: ${e}`)
        }
        void projectService.ackCrash()
      },
      onNegativeClick: () => { void projectService.ackCrash() },
      onClose: () => { void projectService.ackCrash() },
    })
  }
} catch (err) {
  debug.error(`getLastCrash failed: ${err}`)
}
```

The `onMounted` callback needs to be `async`; if it isn't already, change `onMounted(() => { ... })` to `onMounted(async () => { ... })`. Also wrap the existing body if it isn't already in an `async` callback.

- [ ] **Step 4: Type-check + build**

```bash
cd /home/hakastein/work/subtitles/frontend && npx vue-tsc --noEmit
```

Expected: no errors.

- [ ] **Step 5: Commit**

```bash
cd /home/hakastein/work/subtitles && git add frontend/src/i18n/ frontend/src/views/MainView.vue && git commit -m "$(cat <<'EOF'
feat(frontend): blocking dialog on next launch after a crash

Reads GetLastCrash on mount; if the previous run produced a dump
(guarded panic in crash.log or runtime fatal in stderr.prev.log)
shows an error dialog with "Open crash log" and "Dismiss" actions.
Both actions call AckCrash so the dialog does not reappear.

Co-Authored-By: Claude Opus 4.7 (1M context) <noreply@anthropic.com>
EOF
)"
```

---

## Task 14: Final Windows build + smoke checklist

**Files:** none (verification only).

- [ ] **Step 1: Rebuild for Windows**

```bash
cd /home/hakastein/work/subtitles && wails build -platform windows/amd64
```

Expected: success.

- [ ] **Step 2: Run on Windows and walk through the smoke list**

The user runs the resulting `build/bin/subtitles-editor.exe` on Windows and verifies:

1. Open the app, open a folder with normal MKV files → embedded scan completes, no toast errors.
2. Open a folder containing a deliberately corrupted file → scan still completes; debug panel shows `ListTracks failed for <name>:`; no spinning forever.
3. Open a normal file, extract embedded subs, generate preview, save → no toasts; everything works.
4. Force a panic (temporarily inject `panic("test")` into one method, e.g. `ParseFile`, build, run, trigger that path) → red toast shows up with the panic message; window stays alive; `<UserConfigDir>/subtitles-editor/crash.log` contains the dump including the operation context. **Revert the test panic.**
5. Force a fatal (temporarily inject concurrent map access on a separate map, build, run, trigger) → window dies. Re-launch the app → modal appears: "Previous run crashed", "Open crash log" opens the file, "Dismiss" closes the modal. Re-launch again → modal does NOT reappear. **Revert the test fatal.**
6. Inspect `<UserConfigDir>/subtitles-editor/`: there should be `stderr.log` (current run, possibly empty), and after the crash test, a rotated `crash.<ts>.log`.

- [ ] **Step 3: If everything passes, commit the final build artifact (per project convention)**

```bash
cd /home/hakastein/work/subtitles && git add build/ && git commit -m "$(cat <<'EOF'
chore: Windows release build for silent-crash hardening

Co-Authored-By: Claude Opus 4.7 (1M context) <noreply@anthropic.com>
EOF
)"
```

(Skip this step if the project does not commit `build/` artifacts. Check `git log build/` to see precedent.)

---

## Self-Review Checklist (run by author after writing the plan)

- ✅ **Spec coverage:** every section of the design doc maps to at least one task.
  - Concurrent map fix → Task 6.
  - main() recover + WriteFatal + ShowFatalMessage → Tasks 3, 5.
  - Stderr redirect → Task 4.
  - guard on remaining methods → Task 7.
  - No-swallow scan errors + 30s timeout → Task 8.
  - SetContext plumbing → Tasks 1, 9.
  - Visible app:error toast → Task 12.
  - Previous-run dialog + i18n → Task 13.
  - Backend bindings → Tasks 10, 11.
  - Manual smoke validation → Task 14.
- ✅ **No placeholders:** every code block is concrete; no "TBD" / "similar to" / "add error handling".
- ✅ **Type consistency:** `CrashInfo` shape matches between Go (Task 2) and TypeScript (Task 11). `getParsed`/`setParsed`/`mutateParsed` signatures match between definition (Task 6) and usage (Task 6 step 4, Task 7).
- ✅ **Frequent commits:** one commit per task = 14 commits, each leaving the tree green.
