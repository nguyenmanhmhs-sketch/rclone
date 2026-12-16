//go:build windows

package main

import (
	"path/filepath"

	"golang.org/x/sys/windows"
)

// getDiskFreeSpaceBytes returns the caller-available free bytes on the volume hosting path.
func getDiskFreeSpaceBytes(path string) (uint64, error) {
	clean := filepath.Clean(path)
	ptr, err := windows.UTF16PtrFromString(clean)
	if err != nil {
		return 0, err
	}
	var freeAvail uint64
	if err := windows.GetDiskFreeSpaceEx(ptr, &freeAvail, nil, nil); err != nil {
		return 0, err
	}
	return freeAvail, nil
}
