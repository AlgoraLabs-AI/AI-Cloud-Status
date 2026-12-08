//go:build !windows

package ui

// systemMemoryAvailablePct is not reported off Windows.
func systemMemoryAvailablePct() (int, bool) { return 0, false }
