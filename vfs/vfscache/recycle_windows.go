//go:build windows

package vfscache

import (
	"fmt"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	foDelete          = 0x0003
	fofSilent         = 0x0004
	fofNoConfirmation = 0x0010
	fofAllowUndo      = 0x0040
)

var (
	shell32             = windows.NewLazySystemDLL("shell32.dll")
	procSHFileOperation = shell32.NewProc("SHFileOperationW")
)

type shFileOpStructW struct {
	hwnd                  uintptr
	wFunc                 uint32
	pFrom                 *uint16
	pTo                   *uint16
	fFlags                uint16
	fAnyOperationsAborted int32
	hNameMappings         uintptr
	lpszProgressTitle     *uint16
}

func doubleNullUTF16(path string) ([]uint16, error) {
	u16, err := windows.UTF16FromString(path)
	if err != nil {
		return nil, err
	}
	// SHFileOperationW requires a double-NUL terminated list of paths.
	return append(u16, 0), nil
}

func moveToRecycleBinOS(localPath string) error {
	absPath, err := filepath.Abs(stripUNCPrefixForShell(localPath))
	if err != nil {
		return fmt.Errorf("vfs recycle: resolve path: %w", err)
	}
	pFrom, err := doubleNullUTF16(absPath)
	if err != nil {
		return fmt.Errorf("vfs recycle: encode path: %w", err)
	}
	op := shFileOpStructW{
		wFunc:  foDelete,
		pFrom:  &pFrom[0],
		fFlags: fofAllowUndo | fofNoConfirmation | fofSilent,
	}
	r1, _, callErr := procSHFileOperation.Call(uintptr(unsafe.Pointer(&op)))
	if r1 != 0 {
		if callErr != nil && callErr != windows.ERROR_SUCCESS {
			return fmt.Errorf("vfs recycle: SHFileOperationW failed (code 0x%x): %w", r1, callErr)
		}
		return fmt.Errorf("vfs recycle: SHFileOperationW failed with code 0x%x", r1)
	}
	if op.fAnyOperationsAborted != 0 {
		return ErrRecycleAborted
	}
	return nil
}
