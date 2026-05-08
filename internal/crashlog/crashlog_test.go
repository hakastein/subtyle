package crashlog

import (
	"os"
	"path/filepath"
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
