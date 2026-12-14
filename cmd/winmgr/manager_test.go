package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

type fakeMountProc struct {
	pid    int
	stopCh chan struct{}
	once   sync.Once
}

func newFakeProc(pid int) *fakeMountProc {
	return &fakeMountProc{pid: pid, stopCh: make(chan struct{})}
}

func (p *fakeMountProc) PID() int { return p.pid }
func (p *fakeMountProc) Wait() error {
	<-p.stopCh
	return nil
}
func (p *fakeMountProc) Kill() error {
	p.once.Do(func() { close(p.stopCh) })
	return nil
}

func newTestManagerFixture(t *testing.T) (*Manager, map[string]*fakeMountProc, map[string]*httptest.Server) {
	t.Helper()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "mounts.json")
	cfg := &Config{
		Version: 1,
		Manager: ManagerConfig{
			ListenAddr:     "127.0.0.1:5588",
			RCHtpasswdPath: filepath.Join(dir, "rc.htpasswd"),
		},
		Mounts: []MountConfig{
			{ID: "x", Label: "OneDrive", Remote: "onedrive:", DriveLetter: "X:", RCAddr: "127.0.0.1:5572", Enabled: true, LogFile: filepath.Join(dir, "x.log")},
			{ID: "y", Label: "SharePoint", Remote: "emc-va:", DriveLetter: "Y:", RCAddr: "127.0.0.1:5573", Enabled: true, LogFile: filepath.Join(dir, "y.log")},
		},
	}

	mgr, err := NewManager(cfgPath, cfg, "rclone", filepath.Join(dir, "rclone.conf"))
	require.NoError(t, err)
	mgr.checker.StatPathFn = func(string) error { return nil }

	procs := make(map[string]*fakeMountProc)
	var procsMu sync.Mutex
	var pidSeq atomic.Int32
	pidSeq.Store(1000)

	servers := make(map[string]*httptest.Server)
	for _, mc := range cfg.Mounts {
		id := mc.ID
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/vfs/stats":
				_, _ = w.Write([]byte(`{"fs":"` + id + `","inUse":1,"diskCache":{"bytesUsed":1024,"files":2,"uploadsInProgress":0,"uploadsQueued":0,"uploadsPaused":0}}`))
			case "/vfs/queue":
				_, _ = w.Write([]byte(`{"queue":[]}`))
			case "/core/stats":
				_, _ = w.Write([]byte(`{"speed":1280,"bytes":1024,"totalBytes":1024,"errors":0}`))
			case "/core/quit":
				procsMu.Lock()
				if p := procs[id]; p != nil {
					_ = p.Kill()
				}
				procsMu.Unlock()
				_, _ = w.Write([]byte(`{}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(srv.Close)
		servers[id] = srv
	}

	mgr.rcFactory = func(mc MountConfig, mgrCfg ManagerConfig) *RCClient {
		return &RCClient{
			baseURL: servers[mc.ID].URL,
			httpCli: servers[mc.ID].Client(),
		}
	}
	mgr.processStarter = func(ctx context.Context, bin string, args []string) (MountProcess, error) {
		p := newFakeProc(int(pidSeq.Add(1)))
		procsMu.Lock()
		for _, a := range args {
			if a == "X:" {
				procs["x"] = p
			} else if a == "Y:" {
				procs["y"] = p
			}
		}
		procsMu.Unlock()
		return p, nil
	}
	return mgr, procs, servers
}

func TestManagerBackoffProgressionAndCap(t *testing.T) {
	d := nextBackoff(0)
	assert.Equal(t, 30*time.Second, d)
	d = nextBackoff(d)
	assert.Equal(t, 60*time.Second, d)
	d = nextBackoff(d)
	assert.Equal(t, 120*time.Second, d)
	d = nextBackoff(d)
	assert.Equal(t, 240*time.Second, d)
	d = nextBackoff(d)
	assert.Equal(t, 480*time.Second, d)
	d = nextBackoff(d)
	assert.Equal(t, 600*time.Second, d)
	d = nextBackoff(d)
	assert.Equal(t, 600*time.Second, d)
}

func TestManagerIndependentStopAndQueueRetrySafety(t *testing.T) {
	mgr, procs, servers := newTestManagerFixture(t)
	ctx := context.Background()

	require.NoError(t, mgr.StartMount(ctx, "x"))
	require.NoError(t, mgr.StartMount(ctx, "y"))
	mgr.PollOnce(ctx)

	_, list, summary := mgr.Snapshot()
	require.Len(t, list, 2)
	assert.Equal(t, StateHealthy, list[0].State)
	assert.Equal(t, StateHealthy, list[1].State)
	assert.Equal(t, "green", summary.Color)

	// Override mount Y RC to report locked + transient paused queue entries + auth check.
	var expiryCalls atomic.Int32
	servers["y"].Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/vfs/stats":
			_, _ = w.Write([]byte(`{"fs":"y","inUse":1,"diskCache":{"bytesUsed":2048,"files":3,"uploadsInProgress":0,"uploadsQueued":0,"uploadsPaused":2}}`))
		case "/vfs/queue":
			_, _ = w.Write([]byte(`{"queue":[{"name":"a.docx","id":11,"size":10,"tries":10,"paused":true,"errorKind":"locked"},{"name":"b.bin","id":12,"size":20,"tries":10,"paused":true,"errorKind":"transient"}]}`))
		case "/vfs/queue-set-expiry":
			expiryCalls.Add(1)
			_, _ = w.Write([]byte(`{}`))
		case "/vfs/refresh":
			_, _ = w.Write([]byte(`{}`))
		case "/core/quit":
			_ = procs["y"].Kill()
			_, _ = w.Write([]byte(`{}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	})

	mgr.PollOnce(ctx)
	_, list, summary = mgr.Snapshot()
	assert.Equal(t, StateHealthy, list[0].State)
	assert.Equal(t, StateDegraded, list[1].State)
	assert.Equal(t, "yellow", summary.Color)

	// Stale processSeq must be rejected.
	err := mgr.RetryQueueItem(ctx, "y", 12, 99999, false)
	require.Error(t, err)

	// Locked item requires explicit override.
	err = mgr.RetryQueueItem(ctx, "y", 11, list[1].ProcessSeq, false)
	require.Error(t, err)

	// RetryEligiblePaused skips locked item 11 and retries transient item 12 only.
	retried, skipped, err := mgr.RetryEligiblePaused(ctx, "y", list[1].ProcessSeq)
	require.NoError(t, err)
	assert.Equal(t, 1, retried)
	assert.Equal(t, 1, skipped)
	assert.Equal(t, int32(1), expiryCalls.Load())

	// Non-forced StopMount on busy mount Y is refused and leaves mount X healthy.
	err = mgr.StopMount(ctx, "y", false)
	require.Error(t, err)

	// Forced stop shuts down Y only without affecting X.
	require.NoError(t, mgr.StopMount(ctx, "y", true))
	require.Eventually(t, func() bool {
		_, rts, _ := mgr.Snapshot()
		return rts[1].State == StateStopped && rts[0].State == StateHealthy
	}, time.Second, 10*time.Millisecond)

	// BenchRefresh runs cleanly without toggling config.
	benchRes, err := mgr.BenchRefresh(ctx, "y", "")
	require.NoError(t, err)
	assert.False(t, benchRes.DeltaFlag)

	// Non-forced StopMount succeeds when inUse >= 1 (normal mounted root on Windows) and no uploads are pending.
	require.NoError(t, mgr.StopMount(ctx, "x", false))
}

func TestManagerIsolationSameIDAcrossDrivesAndRCLoss(t *testing.T) {
	mgr, _, servers := newTestManagerFixture(t)
	ctx := context.Background()

	require.NoError(t, mgr.StartMount(ctx, "x"))
	require.NoError(t, mgr.StartMount(ctx, "y"))

	var xExpiryCalls, yExpiryCalls atomic.Int32
	servers["x"].Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/vfs/stats":
			_, _ = w.Write([]byte(`{"fs":"x","inUse":0,"diskCache":{"bytesUsed":100,"files":1,"uploadsInProgress":0,"uploadsQueued":0,"uploadsPaused":1}}`))
		case "/vfs/queue":
			_, _ = w.Write([]byte(`{"queue":[{"name":"x-doc.docx","id":5,"size":10,"tries":10,"paused":true,"errorKind":"transient"}]}`))
		case "/vfs/queue-set-expiry":
			xExpiryCalls.Add(1)
			_, _ = w.Write([]byte(`{}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	})
	servers["y"].Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/vfs/stats":
			_, _ = w.Write([]byte(`{"fs":"y","inUse":0,"diskCache":{"bytesUsed":100,"files":1,"uploadsInProgress":0,"uploadsQueued":0,"uploadsPaused":1}}`))
		case "/vfs/queue":
			_, _ = w.Write([]byte(`{"queue":[{"name":"y-doc.docx","id":5,"size":10,"tries":10,"paused":true,"errorKind":"locked"}]}`))
		case "/vfs/queue-set-expiry":
			yExpiryCalls.Add(1)
			_, _ = w.Write([]byte(`{}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	})

	mgr.PollOnce(ctx)
	_, list, _ := mgr.Snapshot()

	// G04/G05: Same queue item ID=5 exists on X and Y; retrying on X hits only X and never Y.
	require.NoError(t, mgr.RetryQueueItem(ctx, "x", 5, list[0].ProcessSeq, false))
	assert.Equal(t, int32(1), xExpiryCalls.Load())
	assert.Equal(t, int32(0), yExpiryCalls.Load())

	// Explicit unlock retry on Y after user verification (force=true) reaches Y only.
	require.NoError(t, mgr.RetryQueueItem(ctx, "y", 5, list[1].ProcessSeq, true))
	assert.Equal(t, int32(1), yExpiryCalls.Load())

	// G03: Y loses RC -> Y transitions to DEGRADED/Stale while X stays DEGRADED/HEALTHY independently.
	servers["y"].Close()
	mgr.PollOnce(ctx)
	_, list, summary := mgr.Snapshot()
	assert.True(t, list[1].Stale)
	assert.False(t, list[0].Stale)
	assert.Equal(t, StateDegraded, list[1].State)
	assert.Equal(t, "yellow", summary.Color)
}

func TestManagerRCCredentialsEnvAndEphemeralBcrypt(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "mounts.json")
	cfg := &Config{
		Version: 1,
		Manager: ManagerConfig{ListenAddr: "127.0.0.1:5588"},
		Mounts: []MountConfig{
			{ID: "x", Remote: "onedrive:", DriveLetter: "X:", RCAddr: "127.0.0.1:5572"},
		},
	}

	mgr, err := NewManager(cfgPath, cfg, "rclone", filepath.Join(dir, "rclone.conf"))
	require.NoError(t, err)

	expectedHT := filepath.Join(dir, "rc.htpasswd")
	assert.Equal(t, expectedHT, mgr.cfg.Manager.RCHtpasswdPath)
	raw, err := os.ReadFile(expectedHT)
	require.NoError(t, err)
	parts := strings.SplitN(strings.TrimSpace(string(raw)), ":", 2)
	require.Len(t, parts, 2)
	assert.Equal(t, mgr.rcUser, parts[0])
	require.NoError(t, bcrypt.CompareHashAndPassword([]byte(parts[1]), []byte(mgr.rcPass)))

	// RCClient created by default rcFactory must send matching Basic Auth header.
	var gotUser, gotPass string
	var gotAuth bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUser, gotPass, gotAuth = r.BasicAuth()
		_, _ = w.Write([]byte(`{"fs":"x","inUse":0}`))
	}))
	defer srv.Close()
	rc := mgr.rcFactory(MountConfig{RCAddr: strings.TrimPrefix(srv.URL, "http://")}, mgr.cfg.Manager)
	_, err = rc.VFSStats(context.Background())
	require.NoError(t, err)
	assert.True(t, gotAuth)
	assert.Equal(t, mgr.rcUser, gotUser)
	assert.Equal(t, mgr.rcPass, gotPass)

	// Explicit env credentials preserve pre-existing custom htpasswd file untouched.
	customHT := filepath.Join(dir, "custom.htpasswd")
	require.NoError(t, os.WriteFile(customHT, []byte("custom:{SHA}ignored\n"), 0600))
	t.Setenv("RCLONE_WINMGR_RC_USER", "custom")
	t.Setenv("RCLONE_WINMGR_RC_PASS", "env-pass-123")
	cfgCustom := &Config{
		Version: 1,
		Manager: ManagerConfig{ListenAddr: "127.0.0.1:5588", RCHtpasswdPath: customHT},
		Mounts: []MountConfig{
			{ID: "x", Remote: "onedrive:", DriveLetter: "X:", RCAddr: "127.0.0.1:5572"},
		},
	}
	mgrCustom, err := NewManager(cfgPath, cfgCustom, "rclone", "")
	require.NoError(t, err)
	assert.Equal(t, "custom", mgrCustom.rcUser)
	assert.Equal(t, "env-pass-123", mgrCustom.rcPass)
	preserved, err := os.ReadFile(customHT)
	require.NoError(t, err)
	assert.Equal(t, "custom:{SHA}ignored\n", string(preserved))
}
