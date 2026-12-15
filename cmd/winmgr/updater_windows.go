//go:build windows

package main

import (
	"os/exec"
	"path/filepath"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var procShellExecuteUpdaterW = modShell32.NewProc("ShellExecuteW")

func launchDownloadedUpdater(installerPath string) error {
	cleaned := filepath.Clean(installerPath)
	dir := filepath.Dir(cleaned)

	verbPtr, _ := windows.UTF16PtrFromString("open")
	exePtr, _ := windows.UTF16PtrFromString(cleaned)
	argPtr, _ := windows.UTF16PtrFromString("--silent")
	dirPtr, _ := windows.UTF16PtrFromString(dir)
	const swShowNormal = 1
	ret, _, _ := procShellExecuteUpdaterW.Call(
		0,
		uintptr(unsafe.Pointer(verbPtr)),
		uintptr(unsafe.Pointer(exePtr)),
		uintptr(unsafe.Pointer(argPtr)),
		uintptr(unsafe.Pointer(dirPtr)),
		swShowNormal,
	)
	if ret > 32 {
		return nil
	}

	cmd := exec.Command(cleaned, "--silent")
	cmd.Dir = dir
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_BREAKAWAY_FROM_JOB,
	}
	return cmd.Start()
}
