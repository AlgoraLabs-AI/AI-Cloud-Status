//go:build windows

package ui

import (
	"syscall"

	"fyne.io/fyne/v2"
)

// detachedSysProcAttr makes the replacement instance independent of this
// process so it survives our os.Exit. DETACHED_PROCESS gives the GUI child no
// inherited console; CREATE_NEW_PROCESS_GROUP keeps it clear of any Ctrl+C/close
// signals aimed at the departing instance's group.
func detachedSysProcAttr() *syscall.SysProcAttr {
	const (
		detachedProcess       = 0x00000008
		createNewProcessGroup = 0x00000200
	)
	return &syscall.SysProcAttr{CreationFlags: detachedProcess | createNewProcessGroup}
}

// notifyOffLoop sends a toast without the Fyne event loop. On Windows Fyne
// shows a notification by running a PowerShell script on its own goroutine
// (fyne app_windows.go SendNotification), so it does not need the loop the
// watchdog has just found stuck.
func notifyOffLoop(a fyne.App, n *fyne.Notification) {
	a.SendNotification(n)
}
