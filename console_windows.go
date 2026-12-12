package main

import (
	"os"
	"syscall"
)

// attachConsole lets the windowed (GUI-subsystem) build print when it is started
// from a terminal: such an exe gets no console of its own, so it borrows the
// parent's. It does nothing when output already goes somewhere (a console
// build, or output redirected to a file or pipe), and when started by
// double-click, where there is no console to borrow.
func attachConsole() {
	if h, err := syscall.GetStdHandle(syscall.STD_ERROR_HANDLE); err == nil && h != 0 && h != syscall.InvalidHandle {
		return
	}
	k := syscall.NewLazyDLL("kernel32.dll")
	const attachParent = ^uintptr(0) // ATTACH_PARENT_PROCESS
	if r, _, _ := k.NewProc("AttachConsole").Call(attachParent); r == 0 {
		return
	}
	if f, err := os.OpenFile("CONOUT$", os.O_WRONLY, 0); err == nil {
		os.Stdout, os.Stderr = f, f
	}
}
