package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const (
	initialBackoff = 30 * time.Second
	maxBackoff     = 600 * time.Second
)

// MountProcess represents a managed rclone mount OS process.
type MountProcess interface {
	PID() int
	Wait() error
	Kill() error
}

type osMountProcess struct {
	cmd *exec.Cmd
}

func (p *osMountProcess) PID() int {
	if p.cmd != nil && p.cmd.Process != nil {
		return p.cmd.Process.Pid
	}
	return 0
}

func (p *osMountProcess) Wait() error {
	return p.cmd.Wait()
}

func (p *osMountProcess) Kill() error {
	if p.cmd != nil && p.cmd.Process != nil {
		return p.cmd.Process.Kill()
	}
	return nil
}

// MountRuntime captures the live state and telemetry for a single configured mount.
type MountRuntime struct {
	Config        MountConfig        `json:"config"`
	State         HealthState        `json:"state"`
	Reason        string             `json:"reason,omitempty"`
	CheckScope    string             `json:"checkScope,omitempty"`
	PID           int                `json:"pid,omitempty"`
	ProcessSeq    uint64             `json:"processSeq"`
	BackoffUntil  time.Time          `json:"backoffUntil,omitempty"`
	BackoffStep   time.Duration      `json:"-"`
	Stale         bool               `json:"stale"`
	LastUpdated   time.Time          `json:"lastUpdated,omitempty"`
	LatencyMS     int64              `json:"latencyMs,omitempty"`
	VFSStats      *VFSStatsResponse  `json:"vfsStats,omitempty"`
	CoreStats     *CoreStatsResponse `json:"coreStats,omitempty"`
	Queue         []QueueItem        `json:"queue,omitempty"`
	PausedCount   int                `json:"pausedCount"`
	NeedsRestart  bool               `json:"needsRestart,omitempty"`

	proc   MountProcess
	rc     *RCClient
	doneCh chan struct{}
}

// AggregateSummary describes the overall Tray color and banner state.
type AggregateSummary struct {
	Color         string `json:"color"` // red, yellow, blue, green, gray
	Label         string `json:"label"`
	Reason        string `json:"reason,omitempty"`
	Uploading     int    `json:"uploading"`
	Queued        int    `json:"queued"`
	Paused        int    `json:"paused"`
	ActiveMounts  int    `json:"activeMounts"`
	Seq           uint64 `json:"seq"`
}

// Manager coordinates mount lifecycles, health monitoring, queue actions, and config updates.
type Manager struct {
	mu             sync.RWMutex
	configPath     string
	rclonePath     string
	rcloneConfPath string
	cfg            *Config
	mounts         map[string]*MountRuntime
	order          []string
	supportedFlags map[string]bool
	checker        *HealthChecker
	auth           *PKCEAuthManager
	seq            uint64
	subs           map[chan uint64]struct{}
	dedup          map[string]time.Time
	rcUser         string
	rcPass         string

	rcFactory      func(cfg MountConfig, mgr ManagerConfig) *RCClient
	processStarter func(ctx context.Context, rclonePath string, args []string) (MountProcess, error)
	nowFn          func() time.Time
}

// NewManager initializes a Manager from a validated Config and file path.
func NewManager(configPath string, cfg *Config, rclonePath, rcloneConfPath string) (*Manager, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if rclonePath == "" {
		rclonePath = "rclone"
	}
	cfgCopy := *cfg
	cfgCopy.Mounts = append([]MountConfig(nil), cfg.Mounts...)

	var m *Manager
	m = &Manager{
		configPath:     configPath,
		rclonePath:     rclonePath,
		rcloneConfPath: rcloneConfPath,
		cfg:            &cfgCopy,
		mounts:         make(map[string]*MountRuntime, len(cfg.Mounts)),
		order:          make([]string, 0, len(cfg.Mounts)),
		checker:        NewHealthChecker(false),
		auth:           NewPKCEAuthManager(rclonePath, rcloneConfPath),
		subs:           make(map[chan uint64]struct{}),
		dedup:          make(map[string]time.Time),
		nowFn:          time.Now,
		rcFactory: func(mc MountConfig, mgr ManagerConfig) *RCClient {
			return NewRCClient(mc.RCAddr, m.rcUser, m.rcPass)
		},
		processStarter: func(ctx context.Context, bin string, args []string) (MountProcess, error) {
			cmd := exec.Command(bin, args...)
			hideConsoleWindow(cmd)
			if err := cmd.Start(); err != nil {
				return nil, err
			}
			return &osMountProcess{cmd: cmd}, nil
		},
	}
	if err := m.ensureRCCredentialsLocked(); err != nil {
		return nil, err
	}
	for _, mc := range cfgCopy.Mounts {
		m.order = append(m.order, mc.ID)
		m.mounts[mc.ID] = &MountRuntime{
			Config: mc,
			State:  StateStopped,
			rc:     m.rcFactory(mc, cfgCopy.Manager),
		}
	}
	return m, nil
}

func (m *Manager) ensureRCCredentialsLocked() error {
	envUser := strings.TrimSpace(os.Getenv("RCLONE_WINMGR_RC_USER"))
	envPass := os.Getenv("RCLONE_WINMGR_RC_PASS")
	htPath := strings.TrimSpace(m.cfg.Manager.RCHtpasswdPath)

	if envUser != "" && envPass != "" {
		if htPath != "" {
			if _, err := os.Stat(htPath); err == nil {
				m.rcUser = envUser
				m.rcPass = envPass
				return nil
			}
		}
	}
	if m.rcUser != "" && m.rcPass != "" && htPath != "" {
		if _, err := os.Stat(htPath); err == nil {
			return nil
		}
	}

	if htPath == "" {
		if m.configPath != "" {
			htPath = filepath.Join(filepath.Dir(m.configPath), "rc.htpasswd")
		} else {
			htPath = filepath.Join(os.TempDir(), "winmgr-rc.htpasswd")
		}
		m.cfg.Manager.RCHtpasswdPath = htPath
	}

	user := envUser
	if user == "" {
		user = "winmgr"
	}
	pass := envPass
	if pass == "" {
		var err error
		pass, err = randomHex(24)
		if err != nil {
			return fmt.Errorf("generate rc password: %w", err)
		}
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(pass), bcrypt.DefaultCost)
	if err != nil {
		return fmt.Errorf("hash rc password: %w", err)
	}
	dir := filepath.Dir(htPath)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return fmt.Errorf("create htpasswd dir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, "rc-*.htpasswd.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := fmt.Fprintf(tmp, "%s:%s\n", user, string(hash)); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, htPath); err != nil {
		return err
	}
	cleanup = false
	m.rcUser = user
	m.rcPass = pass
	return nil
}

// ProbeSupportedFlags checks which patch flags the configured rclone binary understands.
func (m *Manager) ProbeSupportedFlags(ctx context.Context) map[string]bool {
	supported := map[string]bool{
		"--vfs-write-back-max-tries": false,
		"--vfs-recycle-bin":          false,
		"--log-file-utf8-bom":        false,
	}
	var combined strings.Builder
	cmdMount := exec.CommandContext(ctx, m.rclonePath, "mount", "--help")
	hideConsoleWindow(cmdMount)
	if out, err := cmdMount.CombinedOutput(); err == nil {
		combined.Write(out)
		combined.WriteByte('\n')
	}
	cmdFlags := exec.CommandContext(ctx, m.rclonePath, "help", "flags")
	hideConsoleWindow(cmdFlags)
	if out, err := cmdFlags.CombinedOutput(); err == nil {
		combined.Write(out)
	}
	text := combined.String()
	for flag := range supported {
		supported[flag] = strings.Contains(text, flag)
	}
	m.mu.Lock()
	m.supportedFlags = supported
	m.mu.Unlock()
	return supported
}

// Subscribe returns a channel receiving sequence bumps whenever manager telemetry changes.
func (m *Manager) Subscribe() chan uint64 {
	ch := make(chan uint64, 4)
	m.mu.Lock()
	m.subs[ch] = struct{}{}
	m.mu.Unlock()
	return ch
}

// Unsubscribe removes a previously subscribed sequence channel.
func (m *Manager) Unsubscribe(ch chan uint64) {
	m.mu.Lock()
	delete(m.subs, ch)
	close(ch)
	m.mu.Unlock()
}

func (m *Manager) notifyLocked() {
	m.seq++
	seq := m.seq
	for ch := range m.subs {
		select {
		case ch <- seq:
		default:
		}
	}
}

// CheckAndRecordRequest rejects duplicate idempotency keys within the retention window.
func (m *Manager) CheckAndRecordRequest(key string) bool {
	if key == "" {
		return true
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.nowFn()
	for k, exp := range m.dedup {
		if now.After(exp) {
			delete(m.dedup, k)
		}
	}
	if exp, exists := m.dedup[key]; exists && !now.After(exp) {
		return false
	}
	m.dedup[key] = now.Add(2 * time.Minute)
	return true
}

// StartMount starts one configured mount independently.
func (m *Manager) StartMount(ctx context.Context, id string) error {
	m.mu.Lock()
	rt, ok := m.mounts[id]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("unknown mount %q", id)
	}
	if rt.State == StateHealthy || rt.State == StateStarting || rt.State == StateDegraded {
		m.mu.Unlock()
		return nil
	}
	if err := m.ensureRCCredentialsLocked(); err != nil {
		rt.State = StateFailed
		rt.Reason = err.Error()
		m.notifyLocked()
		m.mu.Unlock()
		return err
	}
	args, err := BuildMountArgs(rt.Config, m.cfg.Manager, m.rcloneConfPath, m.supportedFlags)
	if err != nil {
		rt.State = StateFailed
		rt.Reason = err.Error()
		m.notifyLocked()
		m.mu.Unlock()
		return err
	}

	rt.State = StateStarting
	rt.Reason = ""
	rt.ProcessSeq++
	rt.Stale = false
	rt.LastUpdated = m.nowFn()
	rt.rc = m.rcFactory(rt.Config, m.cfg.Manager)
	m.notifyLocked()
	starter := m.processStarter
	bin := m.rclonePath
	seqAtStart := rt.ProcessSeq
	m.mu.Unlock()

	proc, err := starter(ctx, bin, args)

	m.mu.Lock()
	defer m.mu.Unlock()
	if err != nil {
		rt.BackoffStep = nextBackoff(rt.BackoffStep)
		rt.BackoffUntil = m.nowFn().Add(rt.BackoffStep)
		rt.State = StateBackoff
		rt.Reason = fmt.Sprintf("start failed: %v", err)
		m.notifyLocked()
		return err
	}

	rt.proc = proc
	rt.PID = proc.PID()
	doneCh := make(chan struct{})
	rt.doneCh = doneCh

	go m.waitProcess(id, seqAtStart, proc, doneCh)
	return nil
}

func (m *Manager) waitProcess(id string, seqAtStart uint64, proc MountProcess, doneCh chan struct{}) {
	err := proc.Wait()
	close(doneCh)

	m.mu.Lock()
	defer m.mu.Unlock()
	rt, ok := m.mounts[id]
	if !ok || rt.ProcessSeq != seqAtStart {
		return
	}
	rt.proc = nil
	rt.PID = 0
	if rt.State == StateStopping {
		rt.State = StateStopped
		rt.Reason = ""
		rt.BackoffStep = 0
		rt.BackoffUntil = time.Time{}
	} else {
		rt.BackoffStep = nextBackoff(rt.BackoffStep)
		rt.BackoffUntil = m.nowFn().Add(rt.BackoffStep)
		rt.State = StateBackoff
		if err != nil {
			rt.Reason = fmt.Sprintf("process exited: %v", err)
		} else {
			rt.Reason = "process exited unexpectedly"
		}
	}
	m.notifyLocked()
}

// StopMount gracefully drains and stops one mount independently without touching mounts.json Enabled.
func (m *Manager) StopMount(ctx context.Context, id string, force bool) error {
	m.mu.Lock()
	rt, ok := m.mounts[id]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("unknown mount %q", id)
	}
	if rt.State == StateStopped {
		m.mu.Unlock()
		return nil
	}
	rt.State = StateStopping
	rt.Reason = "draining active handles and queue"
	m.notifyLocked()
	rc := rt.rc
	proc := rt.proc
	doneCh := rt.doneCh
	m.mu.Unlock()

	if !force && rc != nil {
		stats, statsErr := rc.VFSStats(ctx)
		if statsErr == nil && stats != nil {
			inProgress, queued, paused := 0, 0, 0
			if stats.DiskCache != nil {
				inProgress = stats.DiskCache.UploadsInProgress
				queued = stats.DiskCache.UploadsQueued
				paused = stats.DiskCache.UploadsPaused
			}
			if stats.InUse > 0 || inProgress > 0 || queued > 0 || paused > 0 {
				m.mu.Lock()
				if rt.State == StateStopping {
					rt.State = StateDegraded
					rt.Reason = fmt.Sprintf("stop deferred: inUse=%d uploading=%d queued=%d paused=%d", stats.InUse, inProgress, queued, paused)
					m.notifyLocked()
				}
				m.mu.Unlock()
				return fmt.Errorf("mount %s still busy (inUse=%d uploading=%d queued=%d paused=%d)", id, stats.InUse, inProgress, queued, paused)
			}
		}
	}

	if rc != nil {
		_ = rc.CoreQuit(ctx)
	}

	if proc != nil && doneCh != nil {
		select {
		case <-doneCh:
		case <-ctx.Done():
			return fmt.Errorf("mount %s timed out waiting to exit cleanly: %w", id, ctx.Err())
		}
	} else {
		m.mu.Lock()
		rt.State = StateStopped
		rt.PID = 0
		rt.Reason = ""
		m.notifyLocked()
		m.mu.Unlock()
	}
	return nil
}

// ToggleMount sets an explicit target state rather than blindly inverting on duplicate clicks.
func (m *Manager) ToggleMount(ctx context.Context, id string, targetEnabled, force bool) error {
	if targetEnabled {
		return m.StartMount(ctx, id)
	}
	return m.StopMount(ctx, id, force)
}

// PollOnce queries live telemetry via RC and runs the HealthChecker for each active mount.
func (m *Manager) PollOnce(ctx context.Context) {
	m.mu.RLock()
	ids := append([]string(nil), m.order...)
	m.mu.RUnlock()

	for _, id := range ids {
		m.mu.RLock()
		rt := m.mounts[id]
		state := rt.State
		cfg := rt.Config
		rc := rt.rc
		backoffUntil := rt.BackoffUntil
		m.mu.RUnlock()

		if state == StateBackoff && !backoffUntil.IsZero() && !m.nowFn().Before(backoffUntil) {
			_ = m.StartMount(ctx, id)
			continue
		}
		if state == StateStopped || state == StateStopping || state == StateBackoff || state == StateFailed {
			continue
		}

		res := m.checker.Check(ctx, cfg, rc)

		m.mu.Lock()
		cur := m.mounts[id]
		if cur.State != StateStopping && cur.State != StateStopped {
			cur.State = res.State
			cur.Reason = res.Reason
			cur.CheckScope = res.CheckScope
			cur.LatencyMS = res.LatencyMS
			cur.VFSStats = res.VFSStats
			cur.CoreStats = res.CoreStats
			cur.Queue = res.Queue
			cur.PausedCount = res.PausedCount
			cur.Stale = !res.RCReachable
			cur.LastUpdated = res.CheckedAt
			if res.State == StateHealthy {
				cur.BackoffStep = 0
				cur.BackoffUntil = time.Time{}
			}
			m.notifyLocked()
		}
		m.mu.Unlock()
	}
}

// RetryQueueItem schedules one paused/queued item if its process generation matches and it is safe.
func (m *Manager) RetryQueueItem(ctx context.Context, mountID string, itemID uint64, expectedProcessSeq uint64, allowLockedOrPermanent bool) error {
	m.mu.RLock()
	rt, ok := m.mounts[mountID]
	if !ok {
		m.mu.RUnlock()
		return fmt.Errorf("unknown mount %q", mountID)
	}
	if expectedProcessSeq != 0 && rt.ProcessSeq != expectedProcessSeq {
		m.mu.RUnlock()
		return errors.New("stale process sequence; refresh queue state before retrying")
	}
	var target *QueueItem
	for i := range rt.Queue {
		if rt.Queue[i].ID == itemID {
			cp := rt.Queue[i]
			target = &cp
			break
		}
	}
	rc := rt.rc
	m.mu.RUnlock()

	if target == nil {
		return fmt.Errorf("queue item %d not found on %s", itemID, mountID)
	}
	if target.Uploading {
		return fmt.Errorf("queue item %d is already uploading", itemID)
	}
	if !allowLockedOrPermanent && (target.ErrorKind == "auth" || target.ErrorKind == "locked" || target.ErrorKind == "permanent") {
		return fmt.Errorf("queue item %d (%s) requires fixing root cause before retry", itemID, target.ErrorKind)
	}
	return rc.VFSQueueSetExpiry(ctx, itemID, -1e9, false)
}

// RetryEligiblePaused retries only paused items without auth/locked/permanent blockers, returning retried/skipped counts.
func (m *Manager) RetryEligiblePaused(ctx context.Context, mountID string, expectedProcessSeq uint64) (retried int, skipped int, err error) {
	m.mu.RLock()
	rt, ok := m.mounts[mountID]
	if !ok {
		m.mu.RUnlock()
		return 0, 0, fmt.Errorf("unknown mount %q", mountID)
	}
	if expectedProcessSeq != 0 && rt.ProcessSeq != expectedProcessSeq {
		m.mu.RUnlock()
		return 0, 0, errors.New("stale process sequence")
	}
	queue := append([]QueueItem(nil), rt.Queue...)
	rc := rt.rc
	m.mu.RUnlock()

	for _, item := range queue {
		if !item.Paused {
			continue
		}
		if item.Uploading || item.ErrorKind == "auth" || item.ErrorKind == "locked" || item.ErrorKind == "permanent" {
			skipped++
			continue
		}
		if callErr := rc.VFSQueueSetExpiry(ctx, item.ID, -1e9, false); callErr != nil {
			return retried, skipped, callErr
		}
		retried++
	}
	return retried, skipped, nil
}

// RefreshCache triggers vfs/refresh on a single mount without changing mount options.
func (m *Manager) RefreshCache(ctx context.Context, mountID, dir string, recursive bool) error {
	m.mu.RLock()
	rt, ok := m.mounts[mountID]
	if !ok {
		m.mu.RUnlock()
		return fmt.Errorf("unknown mount %q", mountID)
	}
	rc := rt.rc
	m.mu.RUnlock()
	return rc.VFSRefresh(ctx, dir, recursive)
}

// BenchRefreshResult records elapsed time and metadata cache delta of a read-only recursive vfs/refresh run.
type BenchRefreshResult struct {
	MountID     string `json:"mountId"`
	DeltaFlag   bool   `json:"deltaFlag"`
	ElapsedMS   int64  `json:"elapsedMs"`
	BeforeDirs  int    `json:"beforeDirs"`
	BeforeFiles int    `json:"beforeFiles"`
	AfterDirs   int    `json:"afterDirs"`
	AfterFiles  int    `json:"afterFiles"`
}

// BenchRefresh measures vfs/refresh duration and metadata counts without changing mounts.json.
func (m *Manager) BenchRefresh(ctx context.Context, mountID, dir string) (*BenchRefreshResult, error) {
	m.mu.RLock()
	rt, ok := m.mounts[mountID]
	if !ok {
		m.mu.RUnlock()
		return nil, fmt.Errorf("unknown mount %q", mountID)
	}
	delta := rt.Config.Delta
	rc := rt.rc
	m.mu.RUnlock()

	res := &BenchRefreshResult{
		MountID:   mountID,
		DeltaFlag: delta,
	}
	if before, err := rc.VFSStats(ctx); err == nil && before.MetadataCache != nil {
		res.BeforeDirs = before.MetadataCache.Dirs
		res.BeforeFiles = before.MetadataCache.Files
	}
	start := time.Now()
	if err := rc.VFSRefresh(ctx, dir, true); err != nil {
		return nil, err
	}
	res.ElapsedMS = time.Since(start).Milliseconds()
	if after, err := rc.VFSStats(ctx); err == nil && after.MetadataCache != nil {
		res.AfterDirs = after.MetadataCache.Dirs
		res.AfterFiles = after.MetadataCache.Files
	}
	return res, nil
}

// Snapshot returns safe copies of all MountRuntime entries, current Config, and AggregateSummary.
func (m *Manager) Snapshot() (Config, []MountRuntime, AggregateSummary) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	cfgCopy := *m.cfg
	cfgCopy.Mounts = append([]MountConfig(nil), m.cfg.Mounts...)

	list := make([]MountRuntime, 0, len(m.order))
	var summary AggregateSummary
	summary.Seq = m.seq
	hasEnabled := false
	hasRed := false
	hasYellow := false
	hasBlue := false

	for _, id := range m.order {
		rt := m.mounts[id]
		cp := *rt
		cp.proc = nil
		cp.rc = nil
		cp.doneCh = nil
		if rt.Queue != nil {
			cp.Queue = append([]QueueItem(nil), rt.Queue...)
		}
		list = append(list, cp)

		if rt.State != StateStopped {
			hasEnabled = true
			summary.ActiveMounts++
		}
		if rt.VFSStats != nil && rt.VFSStats.DiskCache != nil {
			summary.Uploading += rt.VFSStats.DiskCache.UploadsInProgress
			summary.Queued += rt.VFSStats.DiskCache.UploadsQueued
			summary.Paused += rt.VFSStats.DiskCache.UploadsPaused
		} else {
			summary.Paused += rt.PausedCount
		}

		switch rt.State {
		case StateNeedsAuth, StateFailed:
			hasRed = true
			if summary.Reason == "" {
				summary.Reason = fmt.Sprintf("%s: %s", rt.Config.DriveLetter, rt.Reason)
			}
		case StateDegraded, StateBackoff, StateStarting, StateStopping, StateUnknown:
			hasYellow = true
			if summary.Reason == "" && rt.Reason != "" {
				summary.Reason = fmt.Sprintf("%s: %s", rt.Config.DriveLetter, rt.Reason)
			}
		default:
			if rt.Stale || rt.PausedCount > 0 {
				hasYellow = true
			}
		}
	}

	if summary.Uploading > 0 || summary.Queued > 0 {
		hasBlue = true
	}

	switch {
	case hasRed:
		summary.Color = "red"
		summary.Label = "Cần xử lý lỗi / đăng nhập"
	case hasYellow || summary.Paused > 0:
		summary.Color = "yellow"
		summary.Label = "Cảnh báo hoặc đang chuyển trạng thái"
	case hasBlue:
		summary.Color = "blue"
		summary.Label = "Đang đồng bộ tệp"
	case hasEnabled:
		summary.Color = "green"
		summary.Label = "Ổ đĩa khỏe (đã kiểm tra)"
	default:
		summary.Color = "gray"
		summary.Label = "Các ổ đĩa đang tắt"
	}
	return cfgCopy, list, summary
}

// UpdateConfig saves newCfg with optimistic locking and flags changed mounts as needing restart.
func (m *Manager) UpdateConfig(expectedVersion int, newCfg *Config) (*Config, error) {
	if err := newCfg.Validate(); err != nil {
		return nil, err
	}
	if err := SaveConfigAtomic(m.configPath, expectedVersion, newCfg); err != nil {
		return nil, err
	}
	reloaded, err := LoadConfig(m.configPath)
	if err != nil {
		return nil, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	m.cfg = reloaded
	if err := m.ensureRCCredentialsLocked(); err != nil {
		return nil, err
	}
	nextMounts := make(map[string]*MountRuntime, len(reloaded.Mounts))
	nextOrder := make([]string, 0, len(reloaded.Mounts))
	for _, mc := range reloaded.Mounts {
		nextOrder = append(nextOrder, mc.ID)
		if existing, ok := m.mounts[mc.ID]; ok {
			existing.NeedsRestart = existing.State != StateStopped
			existing.Config = mc
			existing.rc = m.rcFactory(mc, m.cfg.Manager)
			nextMounts[mc.ID] = existing
		} else {
			nextMounts[mc.ID] = &MountRuntime{
				Config: mc,
				State:  StateStopped,
				rc:     m.rcFactory(mc, m.cfg.Manager),
			}
		}
	}
	m.mounts = nextMounts
	m.order = nextOrder
	m.notifyLocked()
	return reloaded, nil
}

// ExportDiagnostics builds an allowlist redacted ZIP covering current redacted manager state and mount logs.
func (m *Manager) ExportDiagnostics(outPath string) error {
	_, runtimes, summary := m.Snapshot()
	payload, err := json.MarshalIndent(map[string]any{
		"summary": summary,
		"mounts":  runtimes,
	}, "", "  ")
	if err != nil {
		return err
	}
	var allowedLogs []string
	for _, rt := range runtimes {
		if rt.Config.LogFile != "" {
			allowedLogs = append(allowedLogs, ResolveLogFiles(rt.Config.LogFile)...)
		}
	}
	return ExportDiagnosticZIP(outPath, allowedLogs, payload)
}

// ShutdownAll requests graceful per-mount shutdown without forcing busy mounts unless requested.
func (m *Manager) ShutdownAll(ctx context.Context, force bool) map[string]error {
	m.mu.RLock()
	ids := append([]string(nil), m.order...)
	m.mu.RUnlock()

	errs := make(map[string]error)
	for _, id := range ids {
		if err := m.StopMount(ctx, id, force); err != nil {
			errs[id] = err
		}
	}
	return errs
}

func nextBackoff(cur time.Duration) time.Duration {
	if cur <= 0 {
		return initialBackoff
	}
	nxt := cur * 2
	if nxt > maxBackoff {
		return maxBackoff
	}
	return nxt
}
