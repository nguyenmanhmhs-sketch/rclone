package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var (
	authTokenErrRe = regexp.MustCompile(`(?i)\b(esid|ebadsid|eaccess|invalid_grant|invalid_credentials|invalid_client|expired_token)\b`)
	http401ErrRe   = regexp.MustCompile(`(?i)(?:status|http|error|code)[^0-9\n]{0,6}\b401\b|\b401\s+unauthorized\b`)
)

// HealthState identifies the operational state of one managed rclone mount.
type HealthState string

const (
	StateStopped   HealthState = "STOPPED"
	StateStarting  HealthState = "STARTING"
	StateHealthy   HealthState = "HEALTHY"
	StateDegraded  HealthState = "DEGRADED"
	StateFailed    HealthState = "FAILED"
	StateBackoff   HealthState = "BACKOFF"
	StateNeedsAuth HealthState = "NEEDS_AUTH"
	StateStopping  HealthState = "STOPPING"
	StateUnknown   HealthState = "UNKNOWN"
)

// HealthResult captures the outcome and scope of one per-mount health check.
type HealthResult struct {
	State        HealthState `json:"state"`
	Reason       string      `json:"reason,omitempty"`
	CheckScope   string      `json:"checkScope"`
	LatencyMS    int64       `json:"latencyMs"`
	DriveVisible bool        `json:"driveVisible"`
	RCReachable  bool        `json:"rcReachable"`
	VFSStats     *VFSStatsResponse
	CoreStats    *CoreStatsResponse
	Queue        []QueueItem
	Transferred  []TransferredItem
	PausedCount  int
	AuthErrors   int
	LockedErrors int
	CheckedAt    time.Time
}

const defaultMinCacheFreeBytes uint64 = 2 << 30 // 2 GiB

// HealthChecker validates drive health via RC stats, queue state, drive root visibility, and optional isolated probe.
type HealthChecker struct {
	EnableWriteProbe  bool
	ProbeTimeout      time.Duration
	CheckTimeout      time.Duration
	MinCacheFreeBytes uint64
	StatPathFn        func(string) error
	DiskFreeBytesFn   func(string) (uint64, error)
}

// NewHealthChecker constructs a HealthChecker with read-only verification enabled by default.
func NewHealthChecker(enableWriteProbe bool) *HealthChecker {
	return &HealthChecker{
		EnableWriteProbe:  enableWriteProbe,
		ProbeTimeout:      20 * time.Second,
		MinCacheFreeBytes: defaultMinCacheFreeBytes,
		StatPathFn: func(p string) error {
			_, err := os.Stat(p)
			return err
		},
		DiskFreeBytesFn: getDiskFreeSpaceBytes,
	}
}

func isAuthErrorText(msg string) bool {
	if msg == "" {
		return false
	}
	lower := strings.ToLower(msg)
	return authTokenErrRe.MatchString(lower) ||
		http401ErrRe.MatchString(lower) ||
		strings.Contains(lower, "session expired") ||
		strings.Contains(lower, "token has been expired or revoked") ||
		strings.Contains(lower, "invalid password") ||
		strings.Contains(lower, "unauthenticated") ||
		strings.Contains(lower, "unauthorized")
}

// Check evaluates one running mount without masking RC loss or paused queue failures.
func (hc *HealthChecker) Check(ctx context.Context, cfg MountConfig, rc *RCClient) HealthResult {
	start := time.Now()
	scope := "read-only"
	if hc.EnableWriteProbe {
		scope = "read-write-probe"
	}
	res := HealthResult{
		State:      StateUnknown,
		CheckScope: scope,
		CheckedAt:  start,
	}

	if rc == nil {
		res.State = StateFailed
		res.Reason = "missing RC client"
		return res
	}

	timeout := hc.CheckTimeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	checkCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	vfsStats, err := rc.VFSStats(checkCtx)
	if err != nil {
		// Wait cleanly in StateStarting while the backend finishes initializing and registers its VFS.
		if strings.Contains(strings.ToLower(err.Error()), "no vfs active") {
			res.RCReachable = true
			res.LatencyMS = time.Since(start).Milliseconds()
			res.State = StateStarting
			return res
		}
		// When vfs/stats stalls on a remote SharePoint directory walk, fall back to core/stats + root stat
		// so responsive mounts do not flash false RC-unavailable errors.
		if errors.Is(err, context.DeadlineExceeded) || os.IsTimeout(err) {
			coreCtx, cancelCore := context.WithTimeout(ctx, 3*time.Second)
			coreStats, cErr := rc.CoreStats(coreCtx)
			cancelCore()
			if cErr == nil {
				drivePath := cfg.DriveLetter
				if len(drivePath) == 2 && drivePath[1] == ':' {
					drivePath += string(filepath.Separator)
				}
				if hc.StatPathFn == nil || hc.StatPathFn(drivePath) == nil {
					res.RCReachable = true
					res.CoreStats = coreStats
					res.DriveVisible = true
					res.LatencyMS = time.Since(start).Milliseconds()
					res.State = StateHealthy
					return res
				}
			}
		}
		res.LatencyMS = time.Since(start).Milliseconds()
		res.State = StateDegraded
		res.Reason = fmt.Sprintf("RC unavailable: %v", err)
		return res
	}
	res.RCReachable = true
	res.VFSStats = vfsStats

	queue, qErr := rc.VFSQueue(checkCtx)
	if qErr != nil {
		if strings.Contains(strings.ToLower(qErr.Error()), "no vfs active") {
			res.RCReachable = true
			res.LatencyMS = time.Since(start).Milliseconds()
			res.State = StateStarting
			return res
		}
		res.LatencyMS = time.Since(start).Milliseconds()
		res.State = StateDegraded
		res.Reason = fmt.Sprintf("vfs/queue failed: %v", qErr)
		return res
	}
	res.Queue = queue

	coreStats, cErr := rc.CoreStats(checkCtx)
	if cErr == nil {
		res.CoreStats = coreStats
	}

	if transferred, tErr := rc.CoreTransferred(checkCtx); tErr == nil && len(transferred) > 0 {
		recent := make([]TransferredItem, 0, 10)
		for i := len(transferred) - 1; i >= 0 && len(recent) < 10; i-- {
			item := transferred[i]
			if strings.TrimSpace(item.Name) == "" {
				continue
			}
			// Skip noise-only read/metadata checks unless they failed.
			if item.Checked && item.Error == "" && strings.EqualFold(item.What, "checking") {
				continue
			}
			if item.Error != "" {
				item.Error = RedactSensitive(item.Error)
			}
			recent = append(recent, item)
		}
		res.Transferred = recent
	}

	drivePath := cfg.DriveLetter
	if len(drivePath) == 2 && drivePath[1] == ':' {
		drivePath += string(filepath.Separator)
	}
	if hc.StatPathFn != nil {
		if err := hc.StatPathFn(drivePath); err == nil {
			res.DriveVisible = true
		} else {
			res.LatencyMS = time.Since(start).Milliseconds()
			res.State = StateDegraded
			res.Reason = fmt.Sprintf("mount path %s unreadable: %v", cfg.DriveLetter, err)
			return res
		}
	} else {
		res.DriveVisible = true
	}

	for _, item := range queue {
		if item.Paused {
			res.PausedCount++
		}
		kind := strings.ToLower(item.ErrorKind)
		if kind == "auth" || isAuthErrorText(item.LastError) {
			res.AuthErrors++
		} else if kind == "locked" {
			res.LockedErrors++
		}
	}

	if res.AuthErrors > 0 {
		res.LatencyMS = time.Since(start).Milliseconds()
		res.State = StateNeedsAuth
		res.Reason = fmt.Sprintf("%d file(s) paused with authentication error", res.AuthErrors)
		return res
	}
	if vfsStats.DiskCache != nil && vfsStats.DiskCache.OutOfSpace {
		res.LatencyMS = time.Since(start).Milliseconds()
		res.State = StateDegraded
		res.Reason = "VFS disk cache out of space"
		return res
	}
	if res.PausedCount > 0 {
		res.LatencyMS = time.Since(start).Milliseconds()
		res.State = StateDegraded
		res.Reason = fmt.Sprintf("%d paused upload(s) require attention", res.PausedCount)
		return res
	}

	if hc.DiskFreeBytesFn != nil {
		cacheTarget := strings.TrimSpace(cfg.CacheDir)
		if cacheTarget == "" && vfsStats.DiskCache != nil {
			cacheTarget = strings.TrimSpace(vfsStats.DiskCache.Path)
		}
		minFree := hc.MinCacheFreeBytes
		if minFree == 0 {
			minFree = defaultMinCacheFreeBytes
		}
		if cacheTarget != "" {
			if freeBytes, dErr := hc.DiskFreeBytesFn(cacheTarget); dErr == nil && freeBytes < minFree {
				res.LatencyMS = time.Since(start).Milliseconds()
				res.State = StateDegraded
				res.Reason = fmt.Sprintf("ổ đĩa chứa bộ nhớ đệm sắp đầy (còn %d MB); hãy dọn trống ổ đĩa hoặc giảm dung lượng đệm", freeBytes>>20)
				return res
			}
		}
	}

	if hc.EnableWriteProbe {
		if err := hc.runIsolatedWriteProbe(ctx, drivePath); err != nil {
			res.LatencyMS = time.Since(start).Milliseconds()
			res.State = StateDegraded
			res.Reason = fmt.Sprintf("write probe failed: %v", err)
			return res
		}
	}

	res.LatencyMS = time.Since(start).Milliseconds()
	res.State = StateHealthy
	return res
}

func isTransientPollDegraded(res HealthResult) bool {
	if res.State != StateDegraded {
		return false
	}
	if !res.RCReachable {
		return true
	}
	return strings.HasPrefix(res.Reason, "vfs/queue failed:") ||
		strings.HasPrefix(res.Reason, "mount path ")
}

func isCriticalDegradedReason(reason string) bool {
	lower := strings.ToLower(reason)
	return strings.Contains(lower, "out of space") ||
		strings.Contains(lower, "bộ nhớ đệm sắp đầy") ||
		strings.Contains(lower, "low disk space")
}

func classifyAlertCategory(reason string) string {
	lower := strings.ToLower(reason)
	switch {
	case strings.Contains(lower, "out of space") || strings.Contains(lower, "bộ nhớ đệm sắp đầy") || strings.Contains(lower, "low disk space"):
		return "disk_space"
	case strings.Contains(lower, "paused upload"):
		return "paused_uploads"
	case strings.Contains(lower, "rc unavailable") || strings.Contains(lower, "vfs/queue failed") || strings.Contains(lower, "connectex") || strings.Contains(lower, "connection refused"):
		return "rc_transient"
	case strings.Contains(lower, "unreadable"):
		return "mount_unreadable"
	default:
		return "degraded"
	}
}

func friendlyTrayReason(state HealthState, reason string) string {
	switch state {
	case StateNeedsAuth:
		return "Phiên đăng nhập hết hạn — mở Cloud Drive để đăng nhập lại."
	case StateFailed:
		return "Ổ đĩa ngừng hoạt động — mở Cloud Drive để bật lại."
	}
	switch classifyAlertCategory(reason) {
	case "disk_space":
		return "Ổ đĩa chứa bộ nhớ đệm sắp đầy — hãy dọn trống ổ đĩa."
	case "paused_uploads":
		return "Có tệp tạm dừng đồng bộ — mở Cloud Drive để kiểm tra."
	case "rc_transient":
		return "Đang kết nối lại bộ nhớ đệm nền..."
	case "mount_unreadable":
		return "Ổ đĩa tạm thời chưa phản hồi — đang kiểm tra lại."
	default:
		if strings.TrimSpace(reason) == "" {
			return "Ổ đĩa đang gặp sự cố tạm thời."
		}
		return reason
	}
}

func (hc *HealthChecker) runIsolatedWriteProbe(ctx context.Context, driveRoot string) error {
	timeout := hc.ProbeTimeout
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return err
	}
	nonce := hex.EncodeToString(b[:])
	dir := filepath.Join(driveRoot, ".rclone-health")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	probeFile := filepath.Join(dir, fmt.Sprintf("probe-%s.tmp", nonce))

	payload := make([]byte, 1024)
	copy(payload, []byte("rclone-winmgr-health:"+nonce))

	if err := probeCtx.Err(); err != nil {
		return err
	}
	if err := os.WriteFile(probeFile, payload, 0600); err != nil {
		return err
	}

	got, err := os.ReadFile(probeFile)
	if err != nil {
		return fmt.Errorf("probe readback failed (left %s for inspection): %w", probeFile, err)
	}
	if !bytes.Equal(got, payload) {
		return errors.New("probe payload mismatch; refusing blind delete")
	}
	if err := probeCtx.Err(); err != nil {
		return errors.New("probe timed out before verified cleanup")
	}
	return os.Remove(probeFile)
}
