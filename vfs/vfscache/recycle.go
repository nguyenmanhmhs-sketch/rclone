package vfscache

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/rclone/rclone/lib/ranges"
)

var (
	// ErrRecycleUnsupported is returned when the OS recycle bin is not supported.
	ErrRecycleUnsupported = errors.New("vfs recycle: recycle bin not supported on this platform")
	// ErrRecycleBusy is returned when a cached file cannot be recycled because it is open or resetting.
	ErrRecycleBusy = errors.New("vfs recycle: file is open or busy")
	// ErrRecycleIncompleteDirty is returned when a dirty or local-only file is incomplete in cache.
	ErrRecycleIncompleteDirty = errors.New("vfs recycle: dirty or local-only file is incomplete in cache")
	// ErrRecycleAborted is returned when the OS recycle operation was aborted.
	ErrRecycleAborted = errors.New("vfs recycle: operation aborted")
)

var recycleFn = moveToRecycleBinOS

// MoveToRecycleBin moves a local physical file to the OS recycle bin.
func MoveToRecycleBin(localPath string) error {
	return recycleFn(localPath)
}

// SetRecycleFnForTest overrides MoveToRecycleBin in tests and returns a restore function.
func SetRecycleFnForTest(fn func(string) error) func() {
	prev := recycleFn
	recycleFn = fn
	return func() {
		recycleFn = prev
	}
}

func stripUNCPrefixForShell(p string) string {
	// SHFileOperationW rejects \\?\ extended paths on many Windows configurations.
	if strings.HasPrefix(p, `\\?\UNC\`) {
		return `\\` + strings.TrimPrefix(p, `\\?\UNC\`)
	}
	if strings.HasPrefix(p, `\\?\`) {
		return strings.TrimPrefix(p, `\\?\`)
	}
	return p
}

func randomStageDirName() (string, error) {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func copyAndVerifyFile(srcPath, dstPath string, expectedSize int64) error {
	src, err := os.Open(srcPath)
	if err != nil {
		return fmt.Errorf("open cache source: %w", err)
	}
	defer func() { _ = src.Close() }()

	dst, err := os.OpenFile(dstPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return fmt.Errorf("create staging file: %w", err)
	}

	hSrc := sha256.New()
	written, copyErr := io.Copy(io.MultiWriter(dst, hSrc), src)
	syncErr := dst.Sync()
	closeErr := dst.Close()
	if copyErr != nil {
		return fmt.Errorf("copy to staging: %w", copyErr)
	}
	if syncErr != nil {
		return fmt.Errorf("sync staging file: %w", syncErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close staging file: %w", closeErr)
	}
	if written != expectedSize {
		return fmt.Errorf("staged size mismatch: got %d, want %d", written, expectedSize)
	}

	// Re-read the staged copy to confirm the bytes persisted on disk match before deletion.
	verifyFile, err := os.Open(dstPath)
	if err != nil {
		return fmt.Errorf("re-open staging file: %w", err)
	}
	defer func() { _ = verifyFile.Close() }()

	hDst := sha256.New()
	verifiedSize, err := io.Copy(hDst, verifyFile)
	if err != nil {
		return fmt.Errorf("verify staging file: %w", err)
	}
	if verifiedSize != expectedSize || !equalBytes(hSrc.Sum(nil), hDst.Sum(nil)) {
		return errors.New("staged file checksum or size verification failed")
	}
	return nil
}

func equalBytes(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// CancelWriteback cancels any active or queued writeback for name without deleting the cache file.
func (c *Cache) CancelWriteback(name string) bool {
	name = clean(name)
	c.mu.Lock()
	item := c.item[name]
	c.mu.Unlock()
	if item == nil {
		return false
	}
	item.mu.Lock()
	id := item.writeBackID
	item.mu.Unlock()
	if id == 0 {
		return false
	}
	return c.writeback.Remove(id)
}

// StageForRecycle copies a complete cached file to a local staging directory for safe recycling.
//
// It returns empty paths with nil error when the file is clean and incomplete/absent locally
// so cloud-only or sparse clean files can be removed remotely without downloading.
// It returns an error to block removal if a dirty or local-only file is incomplete or open.
func (c *Cache) StageForRecycle(name string, hasRemote bool) (stagedPath string, stagedDir string, err error) {
	name = clean(name)
	c.mu.Lock()
	item := c.item[name]
	c.mu.Unlock()

	if item == nil {
		return "", "", nil
	}

	item.mu.Lock()
	if item.opens != 0 || item.pendingAccesses > 0 || item.beingReset {
		item.mu.Unlock()
		return "", "", ErrRecycleBusy
	}
	if item.graceTimer != nil && item.opens == 0 && !item.info.Dirty {
		item.graceTimer.Stop()
		item.graceTimer = nil
		_ = item._actualClose(nil, false)
		if item.opens != 0 || item.beingReset {
			item.mu.Unlock()
			return "", "", ErrRecycleBusy
		}
	}

	osPath := c.toOSPath(item.name)
	size := item.info.Size
	complete := size == 0 || item.info.Rs.Present(ranges.Range{Pos: 0, Size: size})
	if complete {
		fi, statErr := os.Stat(osPath)
		if statErr != nil || fi.Size() != size {
			complete = false
		}
	}

	if !complete {
		dirty := item.info.Dirty
		item.mu.Unlock()
		if dirty || !hasRemote {
			return "", "", ErrRecycleIncompleteDirty
		}
		return "", "", nil
	}

	item.pendingAccesses++
	item.mu.Unlock()
	defer func() {
		item.mu.Lock()
		item.pendingAccesses--
		if item.pendingAccesses == 0 {
			item.cond.Broadcast()
		}
		item.mu.Unlock()
	}()

	stageID, err := randomStageDirName()
	if err != nil {
		return "", "", fmt.Errorf("vfs recycle: generate stage id: %w", err)
	}
	stagedDir = filepath.Join(c.recycleRoot, stageID)
	if err := os.MkdirAll(stagedDir, 0700); err != nil {
		return "", "", fmt.Errorf("vfs recycle: create staging dir: %w", err)
	}
	base := filepath.Base(osPath)
	if base == "" || base == "." || base == string(filepath.Separator) {
		base = "file"
	}
	stagedPath = filepath.Join(stagedDir, base)
	if err := copyAndVerifyFile(osPath, stagedPath, size); err != nil {
		_ = os.RemoveAll(stagedDir)
		return "", "", fmt.Errorf("vfs recycle: %w", err)
	}
	return stripUNCPrefixForShell(stagedPath), stagedDir, nil
}
