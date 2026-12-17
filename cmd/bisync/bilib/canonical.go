// Package bilib provides common stuff for bisync and bisync_test
package bilib

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"unicode/utf16"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/operations"
)

// FsPath converts Fs to a suitable rclone argument
func FsPath(f fs.Info) string {
	name, path, slash := f.Name(), f.Root(), "/"
	if name == "local" {
		slash = string(os.PathSeparator)
		if runtime.GOOS == "windows" {
			path = strings.ReplaceAll(path, "/", slash)
			path = strings.TrimPrefix(path, `\\?\`)
		}
	} else {
		path = name + ":" + path
	}
	if !strings.HasSuffix(path, slash) {
		path += slash
	}
	return path
}

// CanonicalPath converts a remote to a suitable base file name
func CanonicalPath(remote string) string {
	trimmed := strings.Trim(remote, `\/`)
	return nonCanonicalChars.ReplaceAllString(trimmed, "_")
}

var nonCanonicalChars = regexp.MustCompile(`[\s\\/:?*]`)

// SessionName makes a unique base name for the sync operation
func SessionName(fs1, fs2 fs.Fs) string {
	return StripHexString(CanonicalPath(FsPath(fs1))) + ".." + StripHexString(CanonicalPath(FsPath(fs2)))
}

// StripHexString strips the (first) canonical {hexstring} suffix
func StripHexString(path string) string {
	open := strings.IndexRune(path, '{')
	close := strings.IndexRune(path, '}')
	if open >= 0 && close > open {
		return path[:open] + path[close+1:] // (trailing underscore)
	}
	return path
}

// HasHexString returns true if path contains at least one canonical {hexstring} suffix
func HasHexString(path string) bool {
	open := strings.IndexRune(path, '{')
	if open >= 0 && strings.IndexRune(path, '}') > open {
		return true
	}
	return false
}

// BasePath joins the workDir with the SessionName, stripping {hexstring} suffix if necessary
func BasePath(ctx context.Context, workDir string, fs1, fs2 fs.Fs) string {
	suffixedSession := CanonicalPath(FsPath(fs1)) + ".." + CanonicalPath(FsPath(fs2))
	suffixedBasePath := filepath.Join(workDir, suffixedSession)
	listing1 := suffixedBasePath + ".path1.lst"
	listing2 := suffixedBasePath + ".path2.lst"

	sessionName := SessionName(fs1, fs2)
	basePath := filepath.Join(workDir, safeSessionFileName(workDir, sessionName))

	// Normalize to non-canonical version for overridden configs
	// to ensure that backend-specific flags don't change the listing filename.
	// For backward-compatibility, we first check if we found a listing file with the suffixed version.
	// If so, we rename it (and overwrite non-suffixed version, if any.)
	// If not, we carry on with the non-suffixed version.
	// We should only find a suffixed version if bisync v1.66 or older created it.
	if HasHexString(suffixedSession) && FileExists(listing1) {
		fs.Infof(listing1, "renaming to: %s", basePath+".path1.lst")
		if !operations.SkipDestructive(ctx, listing1, "rename to "+basePath+".path1.lst") {
			_ = os.Rename(listing1, basePath+".path1.lst")
		}
	}
	if HasHexString(suffixedSession) && FileExists(listing2) {
		fs.Infof(listing2, "renaming to: %s", basePath+".path2.lst")
		if !operations.SkipDestructive(ctx, listing1, "rename to "+basePath+".path2.lst") {
			_ = os.Rename(listing2, basePath+".path2.lst")
		} else {
			return suffixedBasePath
		}
	}
	return basePath
}

const (
	maxSessionComponentLen = 220 // leaves room for bisync suffixes like .path1.lst-dry-new (18 chars)
	maxWindowsBasePathLen  = 241 // keeps BasePath + .path1.lst-dry-new (18 chars) under Windows 260-char MAX_PATH
)

func safeSessionFileName(workDir, sessionName string) string {
	maxFullPath := 0
	if runtime.GOOS == "windows" {
		maxFullPath = maxWindowsBasePathLen
	}
	return truncateSessionName(workDir, sessionName, maxSessionComponentLen, maxFullPath)
}

func truncateSessionName(workDir, sessionName string, maxComponent, maxFullPath int) string {
	maxBytes := maxComponent
	if maxFullPath > 0 {
		// Windows MAX_PATH counts UTF-16 code units, not UTF-8 bytes.
		availUnits := maxFullPath - utf16Len(workDir) - 1
		if availUnits < maxBytes {
			// Cap byte budget to availUnits (ASCII-safe upper bound for UTF-16 count).
			maxBytes = availUnits
		}
	}
	needsTrunc := maxBytes <= 0 || len(sessionName) > maxComponent
	if !needsTrunc && maxFullPath > 0 {
		totalUnits := utf16Len(workDir) + 1 + utf16Len(sessionName)
		needsTrunc = totalUnits > maxFullPath
	}
	if needsTrunc {
		sum := sha256.Sum256([]byte(sessionName))
		hash := hex.EncodeToString(sum[:8])
		suffix := "_" + hash
		if maxBytes <= len(suffix) {
			return hash
		}
		prefix := sliceUTF8Prefix(sessionName, maxBytes-len(suffix))
		return prefix + suffix
	}
	return sessionName
}

func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		if l := utf16.RuneLen(r); l > 0 {
			n += l
		} else {
			n++
		}
	}
	return n
}

func sliceUTF8Prefix(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	cut := 0
	for i := range s {
		if i > maxBytes {
			break
		}
		cut = i
	}
	return s[:cut]
}
