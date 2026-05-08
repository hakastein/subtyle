//go:build !windows

package crashlog

import "os"

// osSetStderrHandle is a no-op on non-Windows platforms; setting os.Stderr
// is sufficient for the Go runtime to direct fatals at the file.
func osSetStderrHandle(_ *os.File) {}
