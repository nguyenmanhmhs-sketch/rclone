//go:build windows

package main

import (
	"strings"

	"golang.org/x/sys/windows"
)

// ListFreeDriveLetters returns unused Windows drive letters (e.g. "Z:", "V:") preferring Z down to D.
func ListFreeDriveLetters(reserved []string) ([]string, error) {
	mask, err := windows.GetLogicalDrives()
	if err != nil {
		return nil, err
	}
	used := make(map[string]bool, len(reserved)+4)
	used["A:"] = true
	used["B:"] = true
	used["C:"] = true
	for _, r := range reserved {
		norm := strings.ToUpper(strings.TrimSpace(r))
		if len(norm) >= 2 && norm[1] == ':' {
			used[norm[:2]] = true
		}
	}

	var free []string
	for ch := byte('Z'); ch >= 'D'; ch-- {
		if mask&(1<<uint(ch-'A')) != 0 {
			continue
		}
		dl := string([]byte{ch, ':'})
		if used[dl] {
			continue
		}
		free = append(free, dl)
	}
	return free, nil
}
