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
