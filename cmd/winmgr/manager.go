package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/bcrypt"
	"golang.org/x/oauth2"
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
	RecentSynced  []TransferredItem  `json:"recentSynced,omitempty"`
	PausedCount   int                `json:"pausedCount"`
	NeedsRestart  bool               `json:"needsRestart,omitempty"`
	Quota         *DriveQuota        `json:"quota,omitempty"`

	proc                     MountProcess
	rc                       *RCClient
	doneCh                   chan struct{}
	startedAt                time.Time
	consecutiveTransientErrs int
}

// AggregateSummary describes the overall Tray color and banner state.
type AggregateSummary struct {
	Color         string `json:"color"` // red, yellow, blue, green, gray
	Label         string `json:"label"`
	Reason        string `json:"reason,omitempty"`
	TrayReason    string `json:"trayReason,omitempty"`
	CriticalAlert bool   `json:"criticalAlert,omitempty"`
	AlertKey      string `json:"alertKey,omitempty"`
	Uploading     int    `json:"uploading"`
	Queued        int    `json:"queued"`
	Paused        int    `json:"paused"`
	ActiveMounts  int    `json:"activeMounts"`
	Seq           uint64 `json:"seq"`
}

// Manager coordinates mount lifecycles, health monitoring, queue actions, and config updates.
type Manager struct {
	mu             sync.RWMutex
	cfgMu          sync.Mutex
	configPath     string
	rclonePath     string
	rcloneConfPath string
	cfg            *Config
	mounts         map[string]*MountRuntime
	order          []string
	supportedFlags map[string]bool
	checker        *HealthChecker
	auth           *PKCEAuthManager
	store          *RcloneConfStore
	graph          *GraphClient
	accounts       *AccountRegistry
	gdriveClient   *GoogleDriveClient
	gdrive         *GoogleDriveRegistry
	seq            uint64
	subs           map[chan uint64]struct{}
	dedup          map[string]time.Time
	rcUser         string
	rcPass         string
	syncingAcc     atomic.Bool
	lastHydrateNs  atomic.Int64

	freeDrivesFn        func([]string) ([]string, error)
	rcFactory           func(cfg MountConfig, mgr ManagerConfig) *RCClient
	processStarter      func(ctx context.Context, rclonePath string, args []string) (MountProcess, error)
	megaProbeFn         func(ctx context.Context, remote string) (*AboutResponse, error)
	drainRCFn           func(ctx context.Context, mc MountConfig, mgrCfg ManagerConfig)
	prepareMountPointFn func(mountTarget, label string) error
	cleanupMountPointFn func(mountTarget string)
	quarantineBaseDir   string
	nowFn               func() time.Time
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

	store := NewRcloneConfStore(rcloneConfPath, rclonePath)
	graph := NewGraphClient()
	accounts := NewAccountRegistry(graph, store)
	gdriveClient := NewGoogleDriveClient()
	gdrive := newGoogleDriveRegistry(configPath, gdriveClient)
	authMgr := NewPKCEAuthManager(rclonePath, store.ResolvePath())
	authMgr.graph = graph
	authMgr.gdrive = gdriveClient

	var m *Manager
	m = &Manager{
		configPath:     configPath,
		rclonePath:     rclonePath,
		rcloneConfPath: rcloneConfPath,
		cfg:            &cfgCopy,
		mounts:         make(map[string]*MountRuntime, len(cfg.Mounts)),
		order:          make([]string, 0, len(cfg.Mounts)),
		checker:        NewHealthChecker(false),
		auth:           authMgr,
		store:          store,
		graph:          graph,
		accounts:       accounts,
		gdriveClient:   gdriveClient,
		gdrive:         gdrive,
		subs:           make(map[chan uint64]struct{}),
		dedup:          make(map[string]time.Time),
		freeDrivesFn:   ListFreeDriveLetters,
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
	authMgr.onChangeFn = m.BumpSeq
	authMgr.onCompleteFn = m.handleOAuthCompleted
	authMgr.onGoogleCompleteFn = m.CompleteGoogleDriveOAuth
	m.megaProbeFn = m.probeMegaAbout
	m.drainRCFn = m.drainStaleRCListener
	m.prepareMountPointFn = prepareMountPoint
	m.cleanupMountPointFn = cleanupMountPoint
	if err := m.ensureRCCredentialsLocked(); err != nil {
		return nil, err
	}
	initialList := make([]MountRuntime, 0, len(cfgCopy.Mounts))
	for _, mc := range cfgCopy.Mounts {
		rt := &MountRuntime{
			Config: mc,
			State:  StateStopped,
			rc:     m.rcFactory(mc, cfgCopy.Manager),
		}
		m.order = append(m.order, mc.ID)
		m.mounts[mc.ID] = rt
		initialList = append(initialList, *rt)
	}
	m.accounts.InitLocal(initialList)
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
		"--vfs-write-back-max-tries":      false,
		"--vfs-recycle-bin":               false,
		"--vfs-conflict-strategy":         false,
		"--log-file-utf8-bom":             false,
		"--drive-use-trash":               false,
		"--drive-skip-dangling-shortcuts": false,
		"--volname":                       false,
		"--devname":                       false,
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
	if isGoogleDriveProvider(rt.Config.Provider) && m.gdrive != nil && strings.TrimSpace(rt.Config.ConfigPath) != "" {
		if _, statErr := os.Stat(rt.Config.ConfigPath); statErr != nil {
			m.gdrive.mu.Lock()
			rec := m.gdrive.records[rt.Config.AccountID]
			m.gdrive.mu.Unlock()
			if rec == nil {
				err := fmt.Errorf("không tìm thấy thông tin tài khoản Google Drive cho ổ %s", rt.Config.DriveLetter)
				rt.State = StateFailed
				rt.Reason = err.Error()
				m.notifyLocked()
				m.mu.Unlock()
				return err
			}
			masterRem, gErr := m.gdrive.store.GetGoogleDriveRemote(rec.RemoteName)
			if gErr != nil {
				err := fmt.Errorf("không đọc được cấu hình Google Drive: %w", gErr)
				rt.State = StateFailed
				rt.Reason = err.Error()
				m.notifyLocked()
				m.mu.Unlock()
				return err
			}
			perMountRem := *masterRem
			perMountRem.Name = rec.RemoteName
			perMountRem.TeamDrive = rt.Config.DriveID
			perMountRem.RootFolderID = rt.Config.RootFolderID
			perMountRem.UseTrash = true
			if wErr := WriteIsolatedGoogleDriveConfig(rt.Config.ConfigPath, perMountRem); wErr != nil {
				err := fmt.Errorf("không tạo lại được cấu hình Google Drive riêng: %w", wErr)
				rt.State = StateFailed
				rt.Reason = err.Error()
				m.notifyLocked()
				m.mu.Unlock()
				return err
			}
		}
	}
	args, err := BuildMountArgs(rt.Config, m.cfg.Manager, m.rcloneConfPath, m.supportedFlags)
	if err != nil {
		rt.State = StateFailed
		rt.Reason = err.Error()
		m.notifyLocked()
		m.mu.Unlock()
		return err
	}
	if m.prepareMountPointFn != nil {
		if prepErr := m.prepareMountPointFn(rt.Config.DriveLetter, rt.Config.Label); prepErr != nil {
			rt.State = StateFailed
			rt.Reason = prepErr.Error()
			m.notifyLocked()
			m.mu.Unlock()
			return prepErr
		}
	}

	rt.State = StateStarting
	rt.Reason = ""
	rt.ProcessSeq++
	rt.Stale = false
	now := m.nowFn()
	rt.LastUpdated = now
	rt.startedAt = now
	rt.consecutiveTransientErrs = 0
	rcCli := m.rcFactory(rt.Config, m.cfg.Manager)
	rt.rc = rcCli
	mountCfgCopy := rt.Config
	mgrCfgCopy := m.cfg.Manager
	m.notifyLocked()
	starter := m.processStarter
	bin := m.rclonePath
	seqAtStart := rt.ProcessSeq
	m.mu.Unlock()

	if m.drainRCFn != nil {
		m.drainRCFn(ctx, mountCfgCopy, mgrCfgCopy)
	}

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
	mountTarget := rt.Config.DriveLetter
	prevState := rt.State
	prevReason := rt.Reason
	if rt.State == StateStopped {
		m.mu.Unlock()
		if m.cleanupMountPointFn != nil {
			m.cleanupMountPointFn(mountTarget)
		}
		return nil
	}
	rt.State = StateStopping
	rt.Reason = "draining active handles and queue"
	m.notifyLocked()
	rc := rt.rc
	proc := rt.proc
	doneCh := rt.doneCh
	m.mu.Unlock()

	if !force {
		if rc == nil {
			m.mu.Lock()
			if rt.State == StateStopping {
				rt.State = prevState
				rt.Reason = "stop deferred: RC client unavailable"
				m.notifyLocked()
			}
			m.mu.Unlock()
			return fmt.Errorf("mount %s cannot be verified before stopping: RC client unavailable", id)
		}
		if reason, busy := checkStatsBusy(ctx, rc); busy {
			m.mu.Lock()
			if rt.State == StateStopping {
				rt.State = prevState
				if prevState == StateHealthy {
					rt.State = StateDegraded
				}
				rt.Reason = "stop deferred: " + reason
				if prevReason != "" && prevState != StateHealthy {
					rt.Reason = "stop deferred: " + reason
				}
				m.notifyLocked()
			}
			m.mu.Unlock()
			return fmt.Errorf("mount %s cannot be stopped safely (%s)", id, reason)
		}
	}

	if rc != nil {
		_ = rc.CoreQuit(ctx)
	}

	if proc != nil && doneCh != nil {
		select {
		case <-doneCh:
		case <-ctx.Done():
			if force {
				_ = proc.Kill()
				select {
				case <-doneCh:
				case <-time.After(2 * time.Second):
				}
				m.mu.Lock()
				if rt.proc == proc {
					rt.State = StateStopped
					rt.PID = 0
					rt.Reason = ""
					m.notifyLocked()
				}
				m.mu.Unlock()
				if m.cleanupMountPointFn != nil {
					m.cleanupMountPointFn(mountTarget)
				}
				return nil
			}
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
	if m.cleanupMountPointFn != nil {
		m.cleanupMountPointFn(mountTarget)
	}
	return nil
}

func checkStatsBusy(ctx context.Context, rc *RCClient) (string, bool) {
	if rc == nil {
		return "RC client unavailable", true
	}
	stats, statsErr := rc.VFSStats(ctx)
	if statsErr != nil {
		return fmt.Sprintf("unable to verify live stats: %v", statsErr), true
	}
	if stats == nil || stats.DiskCache == nil {
		return "incomplete live stats response", true
	}
	dc := stats.DiskCache
	if stats.Busy || dc.UploadsInProgress > 0 || dc.UploadsQueued > 0 || dc.UploadsPaused > 0 || dc.ErroredFiles > 0 {
		return fmt.Sprintf("busy=%v inUse=%d uploading=%d queued=%d paused=%d errored=%d",
			stats.Busy, stats.InUse, dc.UploadsInProgress, dc.UploadsQueued, dc.UploadsPaused, dc.ErroredFiles), true
	}
	return "", false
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

	var wg sync.WaitGroup
	for _, id := range ids {
		id := id
		wg.Add(1)
		go func() {
			defer wg.Done()
			m.mu.RLock()
			rt := m.mounts[id]
			if rt == nil {
				m.mu.RUnlock()
				return
			}
			state := rt.State
			cfg := rt.Config
			rc := rt.rc
			backoffUntil := rt.BackoffUntil
			startedAt := rt.startedAt
			m.mu.RUnlock()

			if state == StateBackoff && !backoffUntil.IsZero() && !m.nowFn().Before(backoffUntil) {
				_ = m.StartMount(ctx, id)
				return
			}
			if state == StateStopped || state == StateStopping || state == StateBackoff || state == StateFailed {
				return
			}

			res := m.checker.Check(ctx, cfg, rc)
			if res.State == StateStarting && !startedAt.IsZero() && m.nowFn().Sub(startedAt) > 3*time.Minute {
				res.State = StateDegraded
				res.Reason = "khởi tạo ổ đĩa quá lâu; kiểm tra mạng hoặc thử Tạm tháo rồi Bật lại"
			}

			m.mu.Lock()
			cur := m.mounts[id]
			if cur != nil && cur.State != StateStopping && cur.State != StateStopped {
				prevState := cur.State
				prevReason := cur.Reason
				prevStale := cur.Stale
				prevPaused := cur.PausedCount
				prevQueueLen := len(cur.Queue)
				prevRecentLen := len(cur.RecentSynced)
				var prevRecentTop int64
				if prevRecentLen > 0 {
					prevRecentTop = cur.RecentSynced[0].Timestamp
				}
				var prevBytes int64
				var prevInProg, prevQueued int
				if cur.VFSStats != nil && cur.VFSStats.DiskCache != nil {
					prevBytes = cur.VFSStats.DiskCache.BytesUsed
					prevInProg = cur.VFSStats.DiskCache.UploadsInProgress
					prevQueued = cur.VFSStats.DiskCache.UploadsQueued
				}

				const startupRCGrace = 25 * time.Second
				const transientDegradeThreshold = 2
				if cur.State == StateStarting && !startedAt.IsZero() && m.nowFn().Sub(startedAt) < startupRCGrace && cur.proc != nil && isTransientPollDegraded(res) {
					// Wait cleanly in StateStarting while rclone mount binds its local RC HTTP port.
					res.State = StateStarting
					res.Reason = ""
					res.RCReachable = true
				}
				if res.State == StateHealthy || res.State == StateStarting {
					cur.consecutiveTransientErrs = 0
				} else if isTransientPollDegraded(res) {
					cur.consecutiveTransientErrs++
					if prevState == StateHealthy && cur.consecutiveTransientErrs < transientDegradeThreshold {
						res.State = StateHealthy
						res.Reason = ""
						res.RCReachable = true
					}
				} else {
					cur.consecutiveTransientErrs = 0
				}

				cur.State = res.State
				cur.Reason = res.Reason
				cur.CheckScope = res.CheckScope
				cur.LatencyMS = res.LatencyMS
				if res.VFSStats != nil || !res.RCReachable {
					cur.VFSStats = res.VFSStats
				}
				cur.CoreStats = res.CoreStats
				cur.Queue = res.Queue
				if res.Transferred != nil {
					cur.RecentSynced = res.Transferred
				}
				cur.PausedCount = res.PausedCount
				cur.Stale = !res.RCReachable
				cur.LastUpdated = res.CheckedAt
				if res.State == StateHealthy {
					cur.BackoffStep = 0
					cur.BackoffUntil = time.Time{}
				}

				var newRecentTop int64
				if len(cur.RecentSynced) > 0 {
					newRecentTop = cur.RecentSynced[0].Timestamp
				}
				var newBytes int64
				var newInProg, newQueued int
				if cur.VFSStats != nil && cur.VFSStats.DiskCache != nil {
					newBytes = cur.VFSStats.DiskCache.BytesUsed
					newInProg = cur.VFSStats.DiskCache.UploadsInProgress
					newQueued = cur.VFSStats.DiskCache.UploadsQueued
				}
				if cur.State != prevState || cur.Reason != prevReason || cur.Stale != prevStale ||
					cur.PausedCount != prevPaused || len(cur.Queue) != prevQueueLen ||
					len(cur.RecentSynced) != prevRecentLen || newRecentTop != prevRecentTop ||
					newBytes != prevBytes || newInProg != prevInProg || newQueued != prevQueued {
					m.notifyLocked()
				}
			}
			m.mu.Unlock()
		}()
	}
	wg.Wait()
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
				summary.TrayReason = fmt.Sprintf("%s: %s", rt.Config.DriveLetter, friendlyTrayReason(rt.State, rt.Reason))
				summary.CriticalAlert = true
				summary.AlertKey = fmt.Sprintf("red|%s|%s", rt.State, rt.Config.ID)
			}
		case StateDegraded, StateBackoff:
			hasYellow = true
			if summary.Reason == "" && rt.Reason != "" {
				summary.Reason = fmt.Sprintf("%s: %s", rt.Config.DriveLetter, rt.Reason)
				summary.TrayReason = fmt.Sprintf("%s: %s", rt.Config.DriveLetter, friendlyTrayReason(rt.State, rt.Reason))
				if isCriticalDegradedReason(rt.Reason) {
					summary.CriticalAlert = true
				}
				summary.AlertKey = fmt.Sprintf("yellow|%s|%s", classifyAlertCategory(rt.Reason), rt.Config.ID)
			}
		case StateStarting, StateStopping, StateUnknown:
			hasYellow = true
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

// TrayNotificationMode returns the effective tray balloon notification policy.
func (m *Manager) TrayNotificationMode() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.cfg == nil {
		return "critical"
	}
	return m.cfg.Manager.TrayNotificationMode()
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
			if existing.State != StateStopped && mountProcessConfigChanged(existing.Config, mc) {
				existing.NeedsRestart = true
			}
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

func (m *Manager) drainStaleRCListener(ctx context.Context, mc MountConfig, mgrCfg ManagerConfig) {
	addr := strings.TrimSpace(mc.RCAddr)
	if addr == "" {
		return
	}
	conn, err := net.DialTimeout("tcp", addr, 120*time.Millisecond)
	if err != nil {
		return
	}
	_ = conn.Close()

	rc := m.rcFactory(mc, mgrCfg)
	if rc == nil {
		return
	}
	qCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	_ = rc.CoreQuit(qCtx)
	cancel()

	deadline := time.Now().Add(2500 * time.Millisecond)
	for time.Now().Before(deadline) {
		c, dErr := net.DialTimeout("tcp", addr, 100*time.Millisecond)
		if dErr != nil {
			return
		}
		_ = c.Close()
		time.Sleep(100 * time.Millisecond)
	}
}

// FlushQueues immediately triggers writeback upload for non-paused queued items across active mounts.
func (m *Manager) FlushQueues(ctx context.Context) {
	m.mu.RLock()
	type target struct {
		rc *RCClient
	}
	var targets []target
	for _, id := range m.order {
		if rt := m.mounts[id]; rt != nil && rt.State != StateStopped && rt.rc != nil {
			targets = append(targets, target{rc: rt.rc})
		}
	}
	m.mu.RUnlock()

	var wg sync.WaitGroup
	for _, t := range targets {
		t := t
		wg.Add(1)
		go func() {
			defer wg.Done()
			qCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			items, err := t.rc.VFSQueue(qCtx)
			if err != nil {
				return
			}
			for _, it := range items {
				if !it.Paused && !it.Uploading && it.Expiry > 0 {
					_ = t.rc.VFSQueueSetExpiry(qCtx, it.ID, -1e9, false)
				}
			}
		}()
	}
	wg.Wait()
}

// HasLiveBusyFiles queries active mounts for open file handles or pending/in-progress uploads.
func (m *Manager) HasLiveBusyFiles(ctx context.Context) (bool, string) {
	m.mu.RLock()
	type target struct {
		letter string
		rc     *RCClient
		cached *VFSStatsResponse
		state  HealthState
	}
	var targets []target
	for _, id := range m.order {
		if rt := m.mounts[id]; rt != nil && rt.State != StateStopped {
			targets = append(targets, target{
				letter: rt.Config.DriveLetter,
				rc:     rt.rc,
				cached: rt.VFSStats,
				state:  rt.State,
			})
		}
	}
	m.mu.RUnlock()

	type busyHit struct {
		reason string
	}
	ch := make(chan busyHit, len(targets))
	var wg sync.WaitGroup
	for _, t := range targets {
		t := t
		wg.Add(1)
		go func() {
			defer wg.Done()
			st := t.cached
			if t.rc != nil {
				qCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
				live, err := t.rc.VFSStats(qCtx)
				cancel()
				if err == nil && live != nil {
					st = live
				}
			}
			if st == nil {
				return
			}
			inProg, queued := 0, 0
			if st.DiskCache != nil {
				inProg = st.DiskCache.UploadsInProgress
				queued = st.DiskCache.UploadsQueued
			}
			if st.InUse > 0 || inProg > 0 || queued > 0 {
				ch <- busyHit{
					reason: fmt.Sprintf("ổ %s đang bận (đang mở=%d, đang tải=%d, chờ=%d)", t.letter, st.InUse, inProg, queued),
				}
			}
		}()
	}
	wg.Wait()
	close(ch)
	for hit := range ch {
		return true, hit.reason
	}
	return false, ""
}

// FlushAndShutdownAll flushes writeback queues, waits briefly for uploads, and closes all mounts without leaving orphan processes.
func (m *Manager) FlushAndShutdownAll(ctx context.Context, forceOnBusy bool) map[string]error {
	m.FlushQueues(ctx)

	waitDeadline := time.Now().Add(8 * time.Second)
	if dl, ok := ctx.Deadline(); ok && dl.Before(waitDeadline) {
		waitDeadline = dl
	}
	for time.Now().Before(waitDeadline) {
		busy, _ := m.HasLiveBusyFiles(ctx)
		if !busy {
			break
		}
		select {
		case <-ctx.Done():
			break
		case <-time.After(350 * time.Millisecond):
		}
		if ctx.Err() != nil {
			break
		}
	}

	errs := m.ShutdownAll(ctx, false)
	if forceOnBusy && len(errs) > 0 {
		for id := range errs {
			forceCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			if fErr := m.StopMount(forceCtx, id, true); fErr == nil {
				delete(errs, id)
			} else {
				errs[id] = fErr
			}
			cancel()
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

// BumpSeq increments the snapshot sequence counter and notifies SSE listeners.
func (m *Manager) BumpSeq() {
	m.mu.Lock()
	m.notifyLocked()
	m.mu.Unlock()
}

func (m *Manager) handleOAuthCompleted(ctx context.Context, ch *PKCEChallenge, tok *oauth2.Token, user GraphUser, drives []CloudDriveItem, avatar []byte, avatarCT string) (AccountSnapshot, error) {
	_, mounts, _ := m.Snapshot()
	snap := m.accounts.RegisterAuthenticatedAccount(
		ctx, tok, user, drives, avatar, avatarCT,
		ch.clientID, ch.clientSecret, ch.region, ch.tenant, ch.usePKCE, ch.minimal,
		ch.Remote, mounts,
	)

	if tokenJSON, err := EncodeOAuth2Token(tok); err == nil {
		remotesToRefresh := append([]string(nil), snap.Remotes...)
		if ch.Remote != "" && !sliceContainsFold(remotesToRefresh, NormalizeRemoteSection(ch.Remote)) {
			remotesToRefresh = append(remotesToRefresh, NormalizeRemoteSection(ch.Remote))
		}
		for _, rem := range remotesToRefresh {
			if m.store.HasRemote(rem) {
				_ = m.store.UpdateRemoteToken(rem, tokenJSON)
			}
		}
	}

	// Restart any mounts tied to this account that failed or need auth.
	_, mountsAfter, _ := m.Snapshot()
	for _, rt := range mountsAfter {
		isTarget := sliceContainsFold(snap.MountIDs, rt.Config.ID) ||
			(ch.Remote != "" && strings.EqualFold(NormalizeRemoteSection(rt.Config.Remote), NormalizeRemoteSection(ch.Remote)))
		if !isTarget {
			continue
		}
		if rt.State == StateNeedsAuth || rt.State == StateFailed || rt.State == StateBackoff {
			id := rt.Config.ID
			go func() {
				stopCtx, cancelStop := context.WithTimeout(context.Background(), 10*time.Second)
				_ = m.StopMount(stopCtx, id, false)
				cancelStop()
				_ = m.StartMount(context.Background(), id)
			}()
		}
	}
	m.BumpSeq()
	return snap, nil
}

// Accounts returns UI-safe snapshots of connected Microsoft accounts, optionally hydrating from Graph.
func (m *Manager) Accounts(ctx context.Context, syncNow bool) []AccountSnapshot {
	_, mounts, _ := m.Snapshot()
	if syncNow {
		m.accounts.SyncAccounts(ctx, mounts)
		m.hydrateMountQuotas(ctx, true)
	}
	return m.accounts.List(mounts)
}

// HydrateAccountsBackground kicks off non-blocking Microsoft Graph hydration at most once every 30 seconds.
func (m *Manager) HydrateAccountsBackground() {
	now := m.nowFn().UnixNano()
	last := m.lastHydrateNs.Load()
	if last != 0 && now-last < int64(30*time.Second) {
		return
	}
	if !m.syncingAcc.CompareAndSwap(false, true) {
		return
	}
	m.lastHydrateNs.Store(now)
	go func() {
		defer m.syncingAcc.Store(false)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_, mounts, _ := m.Snapshot()
		m.accounts.SyncAccounts(ctx, mounts)
		m.hydrateMountQuotas(ctx, false)
		m.BumpSeq()
	}()
}

func (m *Manager) hydrateMountQuotas(ctx context.Context, force bool) {
	if m.store == nil {
		return
	}
	var remotes []RcloneOneDriveRemote
	if list, err := m.store.ListOneDriveRemotes(); err == nil {
		remotes = list
	}
	remByName := make(map[string]RcloneOneDriveRemote, len(remotes))
	for _, r := range remotes {
		remByName[strings.ToLower(r.Name)] = r
	}
	megaByName := make(map[string]RcloneMegaRemote)
	if mList, err := m.store.ListMegaRemotes(); err == nil {
		for _, mr := range mList {
			megaByName[strings.ToLower(mr.Name)] = mr
		}
	}

	_, runtimes, _ := m.Snapshot()
	accList := m.accounts.List(runtimes)

	type targetMount struct {
		id         string
		accID      string
		driveID    string
		remote     string
		isMega     bool
		rc         *RCClient
		state      HealthState
		curNil     bool
	}
	var targets []targetMount
	for _, rt := range runtimes {
		if !force && rt.Quota != nil {
			continue
		}
		remName := strings.ToLower(NormalizeRemoteSection(rt.Config.Remote))
		_, isMegaRemote := megaByName[remName]
		if strings.EqualFold(rt.Config.Provider, "mega") || isMegaRemote {
			targets = append(targets, targetMount{
				id:     rt.Config.ID,
				remote: rt.Config.Remote,
				isMega: true,
				rc:     rt.rc,
				state:  rt.State,
				curNil: rt.Quota == nil,
			})
			continue
		}
		if m.graph == nil {
			continue
		}
		remMeta := remByName[remName]
		accID := ""
		for _, a := range accList {
			if sliceContainsFold(a.MountIDs, rt.Config.ID) || sliceContainsFold(a.Remotes, remName) {
				accID = a.ID
				break
			}
		}
		if accID == "" {
			continue
		}
		targets = append(targets, targetMount{
			id:      rt.Config.ID,
			accID:   accID,
			driveID: strings.TrimSpace(remMeta.DriveID),
			curNil:  rt.Quota == nil,
		})
	}

	for _, tm := range targets {
		var q *DriveQuota
		if tm.isMega {
			if tm.state == StateStarting {
				continue
			}
			qCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			var about *AboutResponse
			var aErr error
			if tm.rc != nil && tm.state != StateStopped {
				about, aErr = tm.rc.OperationsAbout(qCtx, tm.remote)
			}
			if (aErr != nil || about == nil) && m.megaProbeFn != nil && tm.state == StateStopped {
				about, aErr = m.megaProbeFn(qCtx, tm.remote)
			}
			cancel()
			if aErr == nil && about != nil {
				q = quotaFromAbout(about)
			}
		} else {
			ts, _, snap, remMeta, gErr := m.accounts.GetTokenAndCredentials(tm.accID)
			if gErr != nil || ts == nil {
				continue
			}
			qCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			var qErr error
			q, qErr = m.graph.GetDriveQuota(qCtx, ts, remMeta.Region, tm.driveID)
			cancel()
			if qErr != nil || q == nil {
				q = snap.Quota
			}
		}
		if q == nil {
			continue
		}
		qCopy := *q
		m.mu.Lock()
		if cur := m.mounts[tm.id]; cur != nil {
			cur.Quota = &qCopy
		}
		m.mu.Unlock()
	}
}

// AccountDiscoveryResponse bundles discoverable OneDrive drives and SharePoint sites for one account.
type AccountDiscoveryResponse struct {
	Account        AccountSnapshot     `json:"account"`
	MyDrives       []CloudDriveItem    `json:"myDrives,omitempty"`
	Sites          []SharePointSiteItem `json:"sites,omitempty"`
	ResolvedSite   *SharePointSiteItem `json:"resolvedSite,omitempty"`
	ResolvedDrives []CloudDriveItem    `json:"resolvedDrives,omitempty"`
}

func (m *Manager) annotateMountedDrives(drives []CloudDriveItem) []CloudDriveItem {
	_, runtimes, _ := m.Snapshot()
	type mountHit struct {
		driveLetter string
		mountID     string
		enabled     bool
	}
	byKey := make(map[string]mountHit)
	byDriveID := make(map[string]mountHit)

	remotes, err := m.store.ListOneDriveRemotes()
	if err == nil {
		remByName := make(map[string]RcloneOneDriveRemote, len(remotes))
		for _, r := range remotes {
			remByName[strings.ToLower(r.Name)] = r
		}
		for _, rt := range runtimes {
			remName := strings.ToLower(NormalizeRemoteSection(rt.Config.Remote))
			if r, ok := remByName[remName]; ok && r.DriveID != "" {
				hit := mountHit{
					driveLetter: rt.Config.DriveLetter,
					mountID:     rt.Config.ID,
					enabled:     rt.State != StateStopped,
				}
				byKey[r.DriveID+"|"+r.RootFolderID] = hit
				if r.RootFolderID == "" {
					byDriveID[r.DriveID] = hit
				}
			}
		}
	}

	out := make([]CloudDriveItem, len(drives))
	for i, d := range drives {
		out[i] = d
		if hit, ok := byKey[d.ID+"|"]; ok {
			out[i].MountedDrive = hit.driveLetter
			out[i].MountID = hit.mountID
			out[i].Enabled = hit.enabled
		} else if hit, ok := byDriveID[d.ID]; ok {
			out[i].MountedDrive = hit.driveLetter
			out[i].MountID = hit.mountID
			out[i].Enabled = hit.enabled
		}
	}
	return out
}

// DiscoverAccount lists the account's OneDrive drives and SharePoint sites (or resolves one SharePoint URL).
func (m *Manager) DiscoverAccount(ctx context.Context, accountID, query, siteURL string) (*AccountDiscoveryResponse, error) {
	ts, _, snap, remMeta, err := m.accounts.GetTokenAndCredentials(accountID)
	if err != nil {
		return nil, err
	}

	if strings.TrimSpace(siteURL) != "" {
		site, drives, err := m.graph.ResolveSharePointSiteByURL(ctx, ts, remMeta.Region, siteURL)
		if err != nil {
			return nil, err
		}
		return &AccountDiscoveryResponse{
			Account:        snap,
			ResolvedSite:   site,
			ResolvedDrives: m.annotateMountedDrives(drives),
		}, nil
	}

	myDrives, drivesErr := m.graph.GetMyDrives(ctx, ts, remMeta.Region)
	sites, sitesErr := m.graph.DiscoverSharePointSites(ctx, ts, remMeta.Region, query)
	if drivesErr != nil && sitesErr != nil {
		return nil, drivesErr
	}
	return &AccountDiscoveryResponse{
		Account:  snap,
		MyDrives: m.annotateMountedDrives(myDrives),
		Sites:    sites,
	}, nil
}

// ListSiteDrives lists document libraries inside one SharePoint site with current mount annotations.
func (m *Manager) ListSiteDrives(ctx context.Context, accountID, siteID, siteName string) ([]CloudDriveItem, error) {
	ts, _, _, remMeta, err := m.accounts.GetTokenAndCredentials(accountID)
	if err != nil {
		return nil, err
	}
	drives, err := m.graph.ListSiteDrives(ctx, ts, remMeta.Region, siteID, siteName)
	if err != nil {
		return nil, err
	}
	return m.annotateMountedDrives(drives), nil
}

// ListDriveFolders lists immediate subfolders inside a OneDrive or SharePoint document library.
func (m *Manager) ListDriveFolders(ctx context.Context, accountID, driveID, parentItemID string) ([]CloudFolderItem, error) {
	ts, _, _, remMeta, err := m.accounts.GetTokenAndCredentials(accountID)
	if err != nil {
		return nil, err
	}
	return m.graph.ListDriveFolders(ctx, ts, remMeta.Region, driveID, parentItemID)
}

// AvailableDriveLetters returns free OS drive letters excluding reserved system drives and configured mounts.
func (m *Manager) AvailableDriveLetters() ([]string, error) {
	cfg, _, _ := m.Snapshot()
	reserved := make([]string, 0, len(cfg.Mounts))
	for _, mc := range cfg.Mounts {
		reserved = append(reserved, mc.DriveLetter)
	}
	fn := m.freeDrivesFn
	if fn == nil {
		fn = ListFreeDriveLetters
	}
	return fn(reserved)
}

// AttachMountRequest describes a user-initiated request to mount an OneDrive or SharePoint library.
type AttachMountRequest struct {
	AccountID    string `json:"accountId"`
	Label        string `json:"label"`
	DriveLetter  string `json:"driveLetter"`
	DriveID      string `json:"driveId"`
	DriveType    string `json:"driveType"`
	RootFolderID string `json:"rootFolderId,omitempty"`
	WebURL       string `json:"webUrl,omitempty"`
	Enabled      *bool  `json:"enabled,omitempty"`
	IgnoreSize   *bool  `json:"ignoreSize,omitempty"`
}

func normalizeDriveLetterInput(raw string) string {
	s := strings.ToUpper(strings.TrimSpace(raw))
	s = strings.TrimRight(s, `\/`)
	if len(s) == 1 && s[0] >= 'A' && s[0] <= 'Z' {
		s += ":"
	}
	return s
}

func nextFreeLoopbackRC(cfg Config) (string, error) {
	used := map[string]bool{cfg.Manager.ListenAddr: true}
	for _, mc := range cfg.Mounts {
		used[mc.RCAddr] = true
	}
	for port := 5572; port < 5699; port++ {
		cand := "127.0.0.1:" + strconv.Itoa(port)
		if !used[cand] {
			return cand, nil
		}
	}
	return "", errors.New("không còn cổng RC nội bộ trống")
}

func makeUniqueSlug(base string, used map[string]bool, fallback string) string {
	var b strings.Builder
	for i := 0; i < len(base); i++ {
		c := base[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_' {
			if b.Len() == 0 && (c == '-' || c == '_') {
				continue
			}
			b.WriteByte(c)
		} else if b.Len() > 0 {
			b.WriteByte('_')
		}
	}
	slug := strings.Trim(b.String(), "_-")
	if slug == "" {
		slug = fallback
	}
	if len(slug) > 26 {
		slug = slug[:26]
	}
	cand := slug
	for n := 2; used[cand]; n++ {
		cand = fmt.Sprintf("%s_%d", slug, n)
		if len(cand) > 32 {
			cand = cand[:32]
		}
	}
	return cand
}

func (m *Manager) resolveNewMountSlot(label, requestedDriveLetter string) (string, string, string, Config, error) {
	freeLetters, err := m.AvailableDriveLetters()
	if err != nil {
		return "", "", "", Config{}, err
	}
	cfg, _, _ := m.Snapshot()
	usedTargets := make(map[string]bool, len(cfg.Mounts))
	usedIDs := make(map[string]bool, len(cfg.Mounts))
	for _, mc := range cfg.Mounts {
		usedIDs[mc.ID] = true
		usedTargets[strings.ToLower(mc.DriveLetter)] = true
	}

	dl := ""
	if strings.TrimSpace(requestedDriveLetter) != "" {
		candidate := requestedDriveLetter
		if runtime.GOOS == "windows" || !strings.HasPrefix(strings.TrimSpace(candidate), "/") {
			candidate = normalizeDriveLetterInput(candidate)
		}
		norm, ok := validateMountTargetOS(candidate)
		if !ok {
			return "", "", "", Config{}, fmt.Errorf("đích gắn ổ %q không hợp lệ", requestedDriveLetter)
		}
		if runtime.GOOS == "windows" && !sliceContainsFold(freeLetters, norm) {
			return "", "", "", Config{}, fmt.Errorf("ký tự ổ %s đang được sử dụng hoặc không hợp lệ", norm)
		}
		if usedTargets[strings.ToLower(norm)] {
			return "", "", "", Config{}, fmt.Errorf("đích gắn ổ %s đã tồn tại", norm)
		}
		dl = norm
	} else {
		dl, err = nextDefaultMountTarget(strings.TrimSpace(label), freeLetters, usedTargets)
		if err != nil {
			return "", "", "", Config{}, err
		}
	}

	baseID := strings.ToLower(filepath.Base(strings.TrimSuffix(dl, ":")))
	mountID := makeUniqueSlug(baseID, usedIDs, "drive")
	rcAddr, err := nextFreeLoopbackRC(cfg)
	if err != nil {
		return "", "", "", Config{}, err
	}
	return dl, mountID, rcAddr, cfg, nil
}

// AttachCloudDrive provisions a new remote section in rclone.conf, updates mounts.json safely, and mounts the drive.
func (m *Manager) AttachCloudDrive(ctx context.Context, req AttachMountRequest) (*MountRuntime, error) {
	if strings.TrimSpace(req.AccountID) == "" {
		return nil, errors.New("vui lòng chọn tài khoản Microsoft")
	}
	if strings.TrimSpace(req.DriveID) == "" {
		return nil, errors.New("vui lòng chọn ổ OneDrive hoặc thư viện SharePoint")
	}

	_, tok, accSnap, remMeta, err := m.accounts.GetTokenAndCredentials(req.AccountID)
	if err != nil {
		return nil, err
	}
	tokenJSON, err := EncodeOAuth2Token(tok)
	if err != nil {
		return nil, err
	}

	dl, mountID, rcAddr, cfg, err := m.resolveNewMountSlot(req.Label, req.DriveLetter)
	if err != nil {
		return nil, err
	}

	usedRemotes := make(map[string]bool)
	if remotes, listErr := m.store.ListOneDriveRemotes(); listErr == nil {
		for _, r := range remotes {
			usedRemotes[strings.ToLower(r.Name)] = true
		}
	}
	if megaRemotes, listErr := m.store.ListMegaRemotes(); listErr == nil {
		for _, r := range megaRemotes {
			usedRemotes[strings.ToLower(r.Name)] = true
		}
	}
	for _, mc := range cfg.Mounts {
		usedRemotes[strings.ToLower(NormalizeRemoteSection(mc.Remote))] = true
	}
	remSlug := makeUniqueSlug("od_"+strings.TrimSuffix(mountID, "_")+ "_" + strings.Split(accSnap.Email, "@")[0], usedRemotes, "od_"+mountID)
	for n := 2; usedRemotes[strings.ToLower(remSlug)] || m.store.HasRemote(remSlug); n++ {
		remSlug = fmt.Sprintf("od_%s_%d", mountID, n)
	}

	label := strings.TrimSpace(req.Label)
	if label == "" {
		label = "Cloud Drive " + dl
	}
	driveType := strings.TrimSpace(req.DriveType)
	if driveType == "" {
		driveType = "business"
	}
	isSharePoint := strings.EqualFold(driveType, "documentLibrary") ||
		strings.Contains(strings.ToLower(req.WebURL), ".sharepoint.com/sites/") ||
		strings.Contains(strings.ToLower(req.WebURL), ".sharepoint.com/teams/")

	ignoreFlag := isSharePoint
	if req.IgnoreSize != nil {
		ignoreFlag = *req.IgnoreSize
	}
	transfers, checkers := 4, 8
	if isSharePoint {
		transfers, checkers = 2, 4
	}
	autoStart := true
	if req.Enabled != nil {
		autoStart = *req.Enabled
	}

	baseDir := filepath.Dir(m.configPath)
	if baseDir == "" || baseDir == "." {
		baseDir = os.TempDir()
	}

	remoteCfg := RcloneOneDriveRemote{
		Name:          remSlug,
		TokenJSON:     tokenJSON,
		DriveID:       strings.TrimSpace(req.DriveID),
		DriveType:     driveType,
		RootFolderID:  strings.TrimSpace(req.RootFolderID),
		Region:        remMeta.Region,
		ClientID:      remMeta.ClientID,
		ClientSecret:  remMeta.ClientSecret,
		UsePKCE:       remMeta.UsePKCE,
		MinimalScopes: remMeta.MinimalScopes,
		Tenant:        remMeta.Tenant,
	}
	if err := m.store.UpsertOneDriveRemote(remoteCfg); err != nil {
		return nil, fmt.Errorf("không lưu được remote vào rclone.conf: %w", err)
	}

	newMC := MountConfig{
		ID:                 mountID,
		Label:              label,
		Remote:             remSlug + ":",
		DriveLetter:        dl,
		AccountEmail:       accSnap.Email,
		WebURL:             strings.TrimSpace(req.WebURL),
		Enabled:            autoStart,
		RCAddr:             rcAddr,
		CacheDir:           filepath.Join(baseDir, "cache", mountID),
		LogFile:            filepath.Join(baseDir, "logs", mountID+".log"),
		LogLevel:           "NOTICE",
		LogMaxSize:         "10M",
		LogMaxBackups:      3,
		LogUTF8BOM:         true,
		CacheMode:          "full",
		CacheMaxSize:       "20G",
		CacheMaxAge:        "72h",
		CachePollInterval:  "1m",
		WriteBack:          "5s",
		WriteBackMaxTries:  10,
		RecycleBin:         true,
		NoVersions:         false,
		HardDelete:         false,
		Delta:              false,
		IgnoreSize:         ignoreFlag,
		IgnoreChecksum:     ignoreFlag,
		Transfers:          transfers,
		Checkers:           checkers,
		TPSLimit:           10,
		TPSLimitBurst:      20,
		ConTimeout:         "30s",
		Timeout:            "5m",
		DirCacheTime:       "30s",
		PollInterval:       "10s",
		AttrTimeout:        "1s",
		ReadChunkSize:      "32M",
		ReadChunkSizeLimit: "1G",
		LowLevelRetries:    20,
		RetriesSleep:       "30s",
	}

	cfg.Mounts = append(cfg.Mounts, newMC)
	if _, err := m.UpdateConfig(cfg.Version, &cfg); err != nil {
		_ = m.store.DeleteRemote(remSlug)
		return nil, err
	}

	m.accounts.mu.Lock()
	if rec, ok := m.accounts.accounts[req.AccountID]; ok {
		addUniqueString(&rec.snapshot.Remotes, remSlug)
		addUniqueString(&rec.snapshot.MountIDs, mountID)
	}
	m.accounts.mu.Unlock()

	if err := m.StartMount(ctx, mountID); err != nil {
		return nil, err
	}
	go func() {
		qCtx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		m.hydrateMountQuotas(qCtx, false)
		m.BumpSeq()
	}()
	_, runtimes, _ := m.Snapshot()
	m.accounts.mu.Lock()
	m.accounts.refreshDerivedStatusesLocked(runtimes)
	m.accounts.mu.Unlock()
	m.BumpSeq()

	for i := range runtimes {
		if runtimes[i].Config.ID == mountID {
			cp := runtimes[i]
			return &cp, nil
		}
	}
	return &MountRuntime{Config: newMC, State: StateStarting}, nil
}

// ChangeMountDriveLetter permanently assigns a new Windows drive letter (D:-Z:) to an existing mount,
// persists it to mounts.json, and cleanly remounts if the drive was running.
func (m *Manager) ChangeMountDriveLetter(ctx context.Context, mountID, newLetter string, force bool) (*MountRuntime, error) {
	dl := normalizeDriveLetterInput(newLetter)
	if len(dl) != 2 || dl[0] < 'D' || dl[0] > 'Z' {
		return nil, errors.New("chữ cái ổ đĩa phải nằm từ D: đến Z:")
	}

	m.mu.RLock()
	rt, ok := m.mounts[mountID]
	if !ok {
		m.mu.RUnlock()
		return nil, fmt.Errorf("không tìm thấy ổ đĩa %q", mountID)
	}
	curLetter := strings.ToUpper(strings.TrimSpace(rt.Config.DriveLetter))
	wasRunning := rt.State != StateStopped && rt.State != StateStopping
	m.mu.RUnlock()

	if strings.EqualFold(curLetter, dl) {
		_, runtimes, _ := m.Snapshot()
		for i := range runtimes {
			if runtimes[i].Config.ID == mountID {
				cp := runtimes[i]
				return &cp, nil
			}
		}
		return &MountRuntime{Config: rt.Config, State: rt.State}, nil
	}

	freeLetters, err := m.AvailableDriveLetters()
	if err != nil {
		return nil, err
	}
	if !sliceContainsFold(freeLetters, dl) {
		return nil, fmt.Errorf("chữ cái ổ %s đang được sử dụng trên máy", dl)
	}

	if wasRunning {
		if err := m.StopMount(ctx, mountID, force); err != nil {
			return nil, err
		}
	}

	cfg, _, _ := m.Snapshot()
	updated := false
	for i := range cfg.Mounts {
		if cfg.Mounts[i].ID == mountID {
			cfg.Mounts[i].DriveLetter = dl
			updated = true
			break
		}
	}
	if !updated {
		return nil, fmt.Errorf("không tìm thấy ổ đĩa %q", mountID)
	}
	if _, err := m.UpdateConfig(cfg.Version, &cfg); err != nil {
		return nil, err
	}

	m.mu.Lock()
	if cur := m.mounts[mountID]; cur != nil {
		cur.NeedsRestart = false
	}
	m.mu.Unlock()

	if wasRunning {
		if err := m.StartMount(ctx, mountID); err != nil {
			return nil, err
		}
	}

	_, runtimes, _ := m.Snapshot()
	m.accounts.mu.Lock()
	m.accounts.refreshDerivedStatusesLocked(runtimes)
	m.accounts.mu.Unlock()
	m.BumpSeq()

	for i := range runtimes {
		if runtimes[i].Config.ID == mountID {
			cp := runtimes[i]
			return &cp, nil
		}
	}
	return nil, fmt.Errorf("không tìm thấy ổ đĩa %q", mountID)
}

func mountProcessConfigChanged(a, b MountConfig) bool {
	a.Label = ""
	a.Hidden = false
	b.Label = ""
	b.Hidden = false
	return a != b
}

func (m *Manager) mutateMountConfig(fn func(*Config) (bool, error)) ([]MountRuntime, error) {
	m.cfgMu.Lock()
	defer m.cfgMu.Unlock()

	cfg, _, _ := m.Snapshot()
	changed, err := fn(&cfg)
	if err != nil {
		return nil, err
	}
	if changed {
		if _, err := m.UpdateConfig(cfg.Version, &cfg); err != nil {
			return nil, err
		}
		m.BumpSeq()
	}
	_, runtimes, _ := m.Snapshot()
	return runtimes, nil
}

func findMountRuntime(runtimes []MountRuntime, mountID string) (*MountRuntime, error) {
	for i := range runtimes {
		if runtimes[i].Config.ID == mountID {
			cp := runtimes[i]
			return &cp, nil
		}
	}
	return nil, fmt.Errorf("không tìm thấy ổ đĩa %q", mountID)
}

// RenameMount updates the custom display label of one mount without restarting its rclone process.
func (m *Manager) RenameMount(mountID, newLabel string) (*MountRuntime, error) {
	clean := strings.TrimSpace(newLabel)
	if clean == "" {
		return nil, errors.New("tên hiển thị không được để trống")
	}
	if strings.ContainsAny(clean, "\r\n\x00") {
		return nil, errors.New("tên hiển thị chứa ký tự không hợp lệ")
	}
	if len([]rune(clean)) > 80 {
		return nil, errors.New("tên hiển thị tối đa 80 ký tự")
	}

	runtimes, err := m.mutateMountConfig(func(cfg *Config) (bool, error) {
		for i := range cfg.Mounts {
			if cfg.Mounts[i].ID == mountID {
				if cfg.Mounts[i].Label == clean {
					return false, nil
				}
				cfg.Mounts[i].Label = clean
				return true, nil
			}
		}
		return false, fmt.Errorf("không tìm thấy ổ đĩa %q", mountID)
	})
	if err != nil {
		return nil, err
	}
	return findMountRuntime(runtimes, mountID)
}

// SetMountHidden toggles whether a mount is hidden in the main Home drive list.
func (m *Manager) SetMountHidden(mountID string, hidden bool) (*MountRuntime, error) {
	runtimes, err := m.mutateMountConfig(func(cfg *Config) (bool, error) {
		for i := range cfg.Mounts {
			if cfg.Mounts[i].ID == mountID {
				if cfg.Mounts[i].Hidden == hidden {
					return false, nil
				}
				cfg.Mounts[i].Hidden = hidden
				return true, nil
			}
		}
		return false, fmt.Errorf("không tìm thấy ổ đĩa %q", mountID)
	})
	if err != nil {
		return nil, err
	}
	return findMountRuntime(runtimes, mountID)
}

// MoveMountOrder moves a mount one step "up" or "down" in persistent display order.
// When skipHidden is true, it swaps with the adjacent mount of the same visibility state.
func (m *Manager) MoveMountOrder(mountID, direction string, skipHidden bool) ([]MountRuntime, error) {
	step := 0
	switch strings.ToLower(strings.TrimSpace(direction)) {
	case "up":
		step = -1
	case "down":
		step = 1
	default:
		return nil, errors.New("hướng di chuyển phải là up hoặc down")
	}

	return m.mutateMountConfig(func(cfg *Config) (bool, error) {
		idx := -1
		for i := range cfg.Mounts {
			if cfg.Mounts[i].ID == mountID {
				idx = i
				break
			}
		}
		if idx < 0 {
			return false, fmt.Errorf("không tìm thấy ổ đĩa %q", mountID)
		}
		target := -1
		for i := idx + step; i >= 0 && i < len(cfg.Mounts); i += step {
			if !skipHidden || cfg.Mounts[i].Hidden == cfg.Mounts[idx].Hidden {
				target = i
				break
			}
		}
		if target < 0 {
			return false, nil
		}
		cfg.Mounts[idx], cfg.Mounts[target] = cfg.Mounts[target], cfg.Mounts[idx]
		return true, nil
	})
}

// RemoveMount gracefully unmounts one drive, removes it from mounts.json, and optionally deletes its remote & cache.
func (m *Manager) RemoveMount(ctx context.Context, mountID string, force, deleteRemote, clearCache bool) error {
	m.mu.RLock()
	rt, ok := m.mounts[mountID]
	if !ok {
		m.mu.RUnlock()
		return fmt.Errorf("không tìm thấy ổ đĩa %q", mountID)
	}
	remName := NormalizeRemoteSection(rt.Config.Remote)
	mountLabel := strings.TrimSpace(rt.Config.Label)
	cacheDir := strings.TrimSpace(rt.Config.CacheDir)
	m.mu.RUnlock()

	if err := m.StopMount(ctx, mountID, force); err != nil {
		return err
	}

	// Quarantine dirty or unverifiable cache before mutating mounts.json or deleting remotes.
	if clearCache && cacheDir != "" {
		baseDir := m.quarantineBaseDir
		if baseDir == "" {
			baseDir = defaultQuarantineBaseDir(m.configPath)
		}
		if _, _, qErr := QuarantineDirtyCache(cacheDir, mountLabel, baseDir); qErr != nil {
			return fmt.Errorf("không thể sao lưu bộ nhớ đệm chưa đồng bộ trước khi xoá ổ %s: %w", mountLabel, qErr)
		}
	}

	cfg, _, _ := m.Snapshot()
	remaining := make([]MountConfig, 0, len(cfg.Mounts))
	remoteStillUsed := false
	for _, mc := range cfg.Mounts {
		if mc.ID == mountID {
			continue
		}
		remaining = append(remaining, mc)
		if strings.EqualFold(NormalizeRemoteSection(mc.Remote), remName) {
			remoteStillUsed = true
		}
	}
	cfg.Mounts = remaining
	if _, err := m.UpdateConfig(cfg.Version, &cfg); err != nil {
		return err
	}

	if deleteRemote && !remoteStillUsed && remName != "" {
		if err := m.store.DeleteRemote(remName); err != nil {
			return fmt.Errorf("không xóa được cấu hình remote %s: %w", remName, err)
		}
	}
	if clearCache && cacheDir != "" {
		if err := os.RemoveAll(cacheDir); err != nil {
			return fmt.Errorf("không xóa được bộ nhớ đệm %s: %w", cacheDir, err)
		}
	}

	_, runtimes, _ := m.Snapshot()
	m.accounts.mu.Lock()
	for _, rec := range m.accounts.accounts {
		if !remoteStillUsed {
			filteredRem := make([]string, 0, len(rec.snapshot.Remotes))
			for _, r := range rec.snapshot.Remotes {
				if !strings.EqualFold(r, remName) {
					filteredRem = append(filteredRem, r)
				}
			}
			rec.snapshot.Remotes = filteredRem
		}
	}
	m.accounts.refreshDerivedStatusesLocked(runtimes)
	m.accounts.mu.Unlock()
	m.BumpSeq()
	return nil
}

func defaultQuarantineBaseDir(configPath string) string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		desktop := filepath.Join(home, "Desktop")
		if st, stErr := os.Stat(desktop); stErr == nil && st.IsDir() {
			return filepath.Join(desktop, "Cloud Drive - Tep chua dong bo")
		}
	}
	baseDir := filepath.Dir(configPath)
	if baseDir == "" || baseDir == "." {
		baseDir = os.TempDir()
	}
	return filepath.Join(baseDir, "quarantine")
}

// QuarantineDirtyCache rescues dirty unsynced VFS cache files before cacheDir is deleted.
// Any unreadable, corrupt, incomplete, or mismatched cache metadata fails closed with an error.
func QuarantineDirtyCache(cacheDir, mountLabel, destBaseDir string) (string, int, error) {
	metaRoot := filepath.Join(cacheDir, "vfsMeta")
	dataRoot := filepath.Join(cacheDir, "vfs")
	_, metaStatErr := os.Stat(metaRoot)
	if metaStatErr != nil && !errors.Is(metaStatErr, os.ErrNotExist) {
		return "", 0, fmt.Errorf("không đọc được thư mục metadata cache: %w", metaStatErr)
	}
	_, dataStatErr := os.Stat(dataRoot)
	if dataStatErr != nil && !errors.Is(dataStatErr, os.ErrNotExist) {
		return "", 0, fmt.Errorf("không đọc được thư mục dữ liệu cache: %w", dataStatErr)
	}
	if errors.Is(metaStatErr, os.ErrNotExist) {
		if dataStatErr == nil {
			hasData := false
			err := filepath.WalkDir(dataRoot, func(p string, d os.DirEntry, wErr error) error {
				if wErr != nil {
					return wErr
				}
				if d != nil && !d.IsDir() {
					hasData = true
					return filepath.SkipAll
				}
				return nil
			})
			if err != nil {
				return "", 0, fmt.Errorf("không kiểm tra được dữ liệu cache không có metadata: %w", err)
			}
			if hasData {
				return "", 0, errors.New("thư mục vfs có dữ liệu nhưng thiếu vfsMeta nên không thể xác minh tệp chưa đồng bộ")
			}
		}
		return "", 0, nil
	}

	safeLabel := makeUniqueSlug(mountLabel, nil, "drive")
	destRoot := filepath.Join(destBaseDir, safeLabel+"_"+time.Now().Format("20060102_150405"))
	rescued := 0

	walkErr := filepath.WalkDir(metaRoot, func(metaPath string, d os.DirEntry, err error) error {
		if err != nil {
			return fmt.Errorf("không duyệt được metadata %s: %w", metaPath, err)
		}
		if d == nil || d.IsDir() {
			return nil
		}
		raw, rErr := os.ReadFile(metaPath)
		if rErr != nil {
			return fmt.Errorf("không đọc được metadata %s: %w", metaPath, rErr)
		}
		var meta struct {
			Dirty *bool `json:"Dirty"`
		}
		if err := json.Unmarshal(raw, &meta); err != nil || meta.Dirty == nil {
			return fmt.Errorf("metadata cache không hợp lệ tại %s", metaPath)
		}
		if !*meta.Dirty {
			return nil
		}
		rel, relErr := filepath.Rel(metaRoot, metaPath)
		if relErr != nil || strings.HasPrefix(rel, "..") {
			return fmt.Errorf("đường dẫn metadata không hợp lệ: %s", metaPath)
		}
		srcData := filepath.Join(dataRoot, rel)
		st, stErr := os.Stat(srcData)
		if stErr != nil || st.IsDir() {
			return fmt.Errorf("tệp cache chưa đồng bộ bị thiếu dữ liệu gốc: %s", rel)
		}
		dstData := filepath.Join(destRoot, rel)
		if err := os.MkdirAll(filepath.Dir(dstData), 0700); err != nil {
			return err
		}
		if err := copyFileToPath(srcData, dstData); err != nil {
			return err
		}
		dstSt, dstErr := os.Stat(dstData)
		if dstErr != nil || dstSt.Size() != st.Size() {
			return fmt.Errorf("bản sao cứu dữ liệu không khớp kích thước: %s", rel)
		}
		rescued++
		return nil
	})
	if walkErr != nil {
		return destRoot, rescued, walkErr
	}

	if dataStatErr == nil {
		dataErr := filepath.WalkDir(dataRoot, func(dataPath string, d os.DirEntry, err error) error {
			if err != nil {
				return fmt.Errorf("không duyệt được dữ liệu cache %s: %w", dataPath, err)
			}
			if d == nil || d.IsDir() {
				return nil
			}
			rel, relErr := filepath.Rel(dataRoot, dataPath)
			if relErr != nil || strings.HasPrefix(rel, "..") {
				return fmt.Errorf("đường dẫn dữ liệu cache không hợp lệ: %s", dataPath)
			}
			metaPath := filepath.Join(metaRoot, rel)
			if _, stErr := os.Stat(metaPath); stErr != nil {
				return fmt.Errorf("tệp cache %s thiếu metadata tương ứng", rel)
			}
			return nil
		})
		if dataErr != nil {
			return destRoot, rescued, dataErr
		}
	}

	if rescued == 0 {
		return "", 0, nil
	}
	return destRoot, rescued, nil
}

func copyFileToPath(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// DisconnectAccount safely unmounts all drives owned by accountID and removes its remotes from rclone.conf.
func (m *Manager) DisconnectAccount(ctx context.Context, accountID string, force bool) error {
	_, _, snap, _, err := m.accounts.GetTokenAndCredentials(accountID)
	if err != nil {
		// Allow disconnecting unhydrated local accounts as well.
		list := m.accounts.List(nil)
		found := false
		for _, a := range list {
			if a.ID == accountID {
				snap = a
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("không tìm thấy tài khoản %q", accountID)
		}
	}

	_, runtimes, _ := m.Snapshot()
	var mountIDs []string
	for _, rt := range runtimes {
		if sliceContainsFold(snap.MountIDs, rt.Config.ID) ||
			sliceContainsFold(snap.Remotes, NormalizeRemoteSection(rt.Config.Remote)) {
			mountIDs = append(mountIDs, rt.Config.ID)
			if !force && rt.VFSStats != nil && rt.VFSStats.DiskCache != nil {
				dc := rt.VFSStats.DiskCache
				if dc.UploadsInProgress > 0 || dc.UploadsQueued > 0 || dc.UploadsPaused > 0 {
					return fmt.Errorf("ổ %s đang có tệp chờ đồng bộ; hãy xả hàng đợi trước hoặc chọn ép ngắt kết nối", rt.Config.DriveLetter)
				}
			}
		}
	}

	for _, mid := range mountIDs {
		if err := m.RemoveMount(ctx, mid, force, true, true); err != nil {
			return err
		}
	}
	for _, rem := range snap.Remotes {
		stillUsed := false
		cfg, _, _ := m.Snapshot()
		for _, mc := range cfg.Mounts {
			if strings.EqualFold(NormalizeRemoteSection(mc.Remote), rem) {
				stillUsed = true
				break
			}
		}
		if !stillUsed {
			_ = m.store.DeleteRemote(rem)
		}
	}
	m.accounts.RemoveAccount(accountID)
	m.BumpSeq()
	return nil
}
