//go:build !windows

package main

import "strings"

// ListFreeDriveLetters returns unreserved drive letters in Z-to-D order on non-Windows platforms (for tests).
func ListFreeDriveLetters(reserved []string) ([]string, error) {
	used := map[string]bool{"A:": true, "B:": true, "C:": true}
	for _, r := range reserved {
		norm := strings.ToUpper(strings.TrimSpace(r))
		if len(norm) >= 2 && norm[1] == ':' {
			used[norm[:2]] = true
		}
	}
	var free []string
	for ch := byte('Z'); ch >= 'D'; ch-- {
		dl := string([]byte{ch, ':'})
		if !used[dl] {
			free = append(free, dl)
		}
	}
	return free, nil
}
