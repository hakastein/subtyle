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
