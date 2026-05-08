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
