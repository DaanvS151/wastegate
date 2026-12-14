package main

import (
	"os"
	"os/exec"
	"syscall"
	"time"
	"unsafe"
)

var kernel32 = syscall.NewLazyDLL("kernel32.dll")

// attachConsole lets the windowed (GUI-subsystem) build print when it is started
// from a terminal: such an exe gets no console of its own, so it borrows the
// parent's. It does nothing when output already goes somewhere (a console
// build, or output redirected to a file or pipe), and when started by
// double-click, where there is no console to borrow.
func attachConsole() {
	defer hideChildConsoles()
	if h, err := syscall.GetStdHandle(syscall.STD_ERROR_HANDLE); err == nil && h != 0 && h != syscall.InvalidHandle {
		return
	}
	const attachParent = ^uintptr(0) // ATTACH_PARENT_PROCESS
	if r, _, _ := kernel32.NewProc("AttachConsole").Call(attachParent); r == 0 {
		return
	}
	if f, err := os.OpenFile("CONOUT$", os.O_WRONLY, 0); err == nil {
		os.Stdout, os.Stderr = f, f
	}
}

// hideChildConsoles gives a process without a console one that has no window.
// Console programs it starts then share that invisible console instead of each
// opening a window. That matters for sign-in: the Azure SDK gets tokens from
// the Azure CLI, Azure Developer CLI and Azure PowerShell by running cmd.exe,
// which would otherwise flash a console window (or a Windows Terminal window)
// at sign-in and at every token renewal.
func hideChildConsoles() {
	if hasConsole() {
		return // a terminal's console, shared already: nothing new opens
	}
	// Windows 11 24H2 and later: a console without a window, directly.
	// WASTEGATE_CONSOLE_HELPER=1 skips it, to check the other way works.
	if p := kernel32.NewProc("AllocConsoleWithOptions"); p.Find() == nil && os.Getenv("WASTEGATE_CONSOLE_HELPER") == "" {
		opts := struct {
			mode          uint32 // ALLOC_CONSOLE_MODE_NO_WINDOW
			useShowWindow int32
			showWindow    uint16
		}{mode: 2}
		var result uint32
		if hr, _, _ := p.Call(uintptr(unsafe.Pointer(&opts)), uintptr(unsafe.Pointer(&result))); hr == 0 && hasConsole() {
			return
		}
	}
	// Earlier Windows: borrow the console of a helper started without a window.
	const createNoWindow = 0x08000000
	helper := exec.Command(os.Getenv("SystemRoot")+`\System32\cmd.exe`, "/d", "/k")
	helper.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
	in, err := helper.StdinPipe() // cmd /k waits on it until we close it
	if err != nil {
		return
	}
	if helper.Start() != nil {
		return
	}
	// The helper makes its console as it starts up, a moment after Start returns.
	attach := kernel32.NewProc("AttachConsole")
	for i := 0; i < 200; i++ {
		if r, _, _ := attach.Call(uintptr(helper.Process.Pid)); r != 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	in.Close()
	go helper.Wait()
}

// hasConsole says whether this process has a console, visible or not.
func hasConsole() bool {
	cp, _, _ := kernel32.NewProc("GetConsoleCP").Call()
	return cp != 0
}
