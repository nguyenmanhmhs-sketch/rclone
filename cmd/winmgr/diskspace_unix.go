//go:build !windows

package main

import (
	"path/filepath"
	"syscall"
)

// getDiskFreeSpaceBytes returns the caller-available free bytes on the volume hosting path.
func getDiskFreeSpaceBytes(path string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(filepath.Clean(path), &st); err != nil {
		return 0, err
	}
	return uint64(st.Bavail) * uint64(st.Bsize), nil
}
