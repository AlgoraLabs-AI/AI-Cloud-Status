//go:build !windows

package ui

import (
	"syscall"

	"fyne.io/fyne/v2"
)

// detachedSysProcAttr puts the replacement instance in its own session so it is
// not torn down with the departing process's group. Setsid detaches it from our
// controlling terminal.
func detachedSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true}
}

// notifyOffLoop queues a toast on the Fyne event loop: off Windows the
// platform's notification path is not known to be safe off the main thread,
// so a stuck loop delays it until (if ever) the loop drains again.
func notifyOffLoop(a fyne.App, n *fyne.Notification) {
	fyne.Do(func() { a.SendNotification(n) })
}
