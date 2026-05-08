package crashlog

import (
	"os"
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
