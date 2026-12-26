package main

import (
	"context"
	"errors"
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
	"golang.org/x/oauth2"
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
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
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

	mgr.drainRCFn = nil
	mgr.prepareMountPointFn = func(string, string) error { return nil }
	mgr.cleanupMountPointFn = func(string) {}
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
	mgr.freeDrivesFn = func(reserved []string) ([]string, error) {
		used := map[string]bool{"C:": true}
		for _, r := range reserved {
			used[strings.ToUpper(r)] = true
		}
		var out []string
		for ch := byte('Z'); ch >= 'D'; ch-- {
			dl := string([]byte{ch, ':'})
			if !used[dl] {
				out = append(out, dl)
			}
		}
		return out, nil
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

func TestAttachRemoveDisconnectAccountLifecycle(t *testing.T) {
	mgr, _, servers := newTestManagerFixture(t)
	ctx := context.Background()

	require.NoError(t, mgr.StartMount(ctx, "x"))
	mgr.PollOnce(ctx)

	// Add dynamic server handler for new Z: / V: mount RC calls so StopMount works.
	dynProcs := make(map[string]*fakeMountProc)
	var dynMu sync.Mutex
	oldStarter := mgr.processStarter
	mgr.processStarter = func(c context.Context, bin string, args []string) (MountProcess, error) {
		for _, a := range args {
			if a == "Z:" || a == "V:" {
				p := newFakeProc(2002)
				dynMu.Lock()
				dynProcs[strings.ToLower(strings.TrimSuffix(a, ":"))] = p
				dynMu.Unlock()
				return p, nil
			}
		}
		return oldStarter(c, bin, args)
	}
	zSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/vfs/stats":
			_, _ = w.Write([]byte(`{"fs":"z","inUse":1,"diskCache":{"bytesUsed":0,"files":0,"uploadsInProgress":0,"uploadsQueued":0,"uploadsPaused":0}}`))
		case "/vfs/queue":
			_, _ = w.Write([]byte(`{"queue":[]}`))
		case "/core/stats":
			_, _ = w.Write([]byte(`{"speed":0}`))
		case "/core/quit":
			dynMu.Lock()
			for _, p := range dynProcs {
				_ = p.Kill()
			}
			dynMu.Unlock()
			_, _ = w.Write([]byte(`{}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer zSrv.Close()

	oldFactory := mgr.rcFactory
	mgr.drainRCFn = nil
	mgr.prepareMountPointFn = func(string, string) error { return nil }
	mgr.cleanupMountPointFn = func(string) {}
	mgr.rcFactory = func(mc MountConfig, mgrCfg ManagerConfig) *RCClient {
		if _, ok := servers[mc.ID]; ok {
			return oldFactory(mc, mgrCfg)
		}
		return &RCClient{baseURL: zSrv.URL, httpCli: zSrv.Client()}
	}

	graphSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sites/sp-site-1/drives":
			_, _ = w.Write([]byte(`{"value":[{"id":"drv-sp-proj","name":"Project Docs","driveType":"documentLibrary","webUrl":"https://contoso.sharepoint.com/sites/proj/Shared%20Documents"}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer graphSrv.Close()
	mgr.graph.graphBaseURL = graphSrv.URL

	tok := &oauth2.Token{AccessToken: "live-access", RefreshToken: "live-refresh", Expiry: time.Now().Add(time.Hour)}
	accSnap := mgr.accounts.RegisterAuthenticatedAccount(
		ctx, tok,
		GraphUser{ID: "uid-attach", DisplayName: "Alice", Mail: "alice@contoso.com"},
		[]CloudDriveItem{{ID: "drv-personal", Name: "OneDrive", DriveType: "business", Quota: &DriveQuota{Used: 10, Total: 100, Percent: 10}}},
		nil, "", defaultOneDriveClientID, "", "", "", false, false, "", nil,
	)

	// Attach SharePoint documentLibrary onto Z:
	rt, err := mgr.AttachCloudDrive(ctx, AttachMountRequest{
		AccountID:    accSnap.ID,
		Label:        "Project Docs",
		DriveLetter:  "Z:",
		DriveID:      "drv-sp-proj",
		DriveType:    "documentLibrary",
		RootFolderID: "folder-sub",
		WebURL:       "https://contoso.sharepoint.com/sites/proj/Shared%20Documents",
	})
	require.NoError(t, err)
	assert.Equal(t, "Z:", rt.Config.DriveLetter)
	assert.True(t, rt.Config.IgnoreSize, "SharePoint mounts must auto-enable ignore_size")
	assert.True(t, rt.Config.RecycleBin)
	assert.False(t, rt.Config.HardDelete)
	assert.Equal(t, "alice@contoso.com", rt.Config.AccountEmail)

	// Existing running mount X: must NOT be flagged NeedsRestart just because Z: was added.
	_, list, _ := mgr.Snapshot()
	require.Len(t, list, 3)
	assert.False(t, list[0].NeedsRestart)

	// Remote exists in rclone.conf with drive_id & root_folder_id.
	remName := NormalizeRemoteSection(rt.Config.Remote)
	stored, err := mgr.store.GetRemote(remName)
	require.NoError(t, err)
	assert.Equal(t, "drv-sp-proj", stored.DriveID)
	assert.Equal(t, "folder-sub", stored.RootFolderID)

	// Discover site drives annotates mounted library when root folder matches (without root_folder_id it checks driveID).
	siteDrives, err := mgr.ListSiteDrives(ctx, accSnap.ID, "sp-site-1", "Project")
	require.NoError(t, err)
	require.Len(t, siteDrives, 1)

	// RemoveMount cleanly unmounts, deletes remote section, and removes from mounts.json.
	require.NoError(t, mgr.RemoveMount(ctx, rt.Config.ID, false, true, true))
	assert.False(t, mgr.store.HasRemote(remName))
	_, listAfter, _ := mgr.Snapshot()
	assert.Len(t, listAfter, 2)

	// Re-attach without root folder and disconnect whole account cleanly.
	_, err = mgr.AttachCloudDrive(ctx, AttachMountRequest{
		AccountID:   accSnap.ID,
		Label:       "Project Root",
		DriveLetter: "V:",
		DriveID:     "drv-sp-proj",
		DriveType:   "documentLibrary",
	})
	require.NoError(t, err)
	require.NoError(t, mgr.DisconnectAccount(ctx, accSnap.ID, false))
	for _, a := range mgr.Accounts(ctx, false) {
		assert.NotEqual(t, accSnap.ID, a.ID)
	}
}

func TestHealthCheckerVFSStatsTimeoutFallsBackToCoreStats(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/vfs/stats":
			select {
			case <-r.Context().Done():
			case <-time.After(300 * time.Millisecond):
			}
			_, _ = w.Write([]byte(`{}`))
		case "/core/stats":
			_, _ = w.Write([]byte(`{"speed":0,"bytes":0}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	hc := NewHealthChecker(false)
	hc.CheckTimeout = 60 * time.Millisecond
	hc.StatPathFn = func(string) error { return nil }
	rc := NewRCClient(strings.TrimPrefix(srv.URL, "http://"), "", "")

	res := hc.Check(context.Background(), MountConfig{ID: "y", DriveLetter: "Y:"}, rc)
	assert.Equal(t, StateHealthy, res.State)
	assert.True(t, res.RCReachable)
	assert.True(t, res.DriveVisible)
}

func TestChangeMountDriveLetterPermanentAndConflictCheck(t *testing.T) {
	mgr, _, _ := newTestManagerFixture(t)
	mgr.freeDrivesFn = func(reserved []string) ([]string, error) {
		used := map[string]bool{"C:": true}
		for _, r := range reserved {
			used[strings.ToUpper(r)] = true
		}
		var out []string
		for ch := byte('Z'); ch >= 'D'; ch-- {
			dl := string([]byte{ch, ':'})
			if !used[dl] {
				out = append(out, dl)
			}
		}
		return out, nil
	}
	ctx := context.Background()
	require.NoError(t, mgr.StartMount(ctx, "x"))
	require.NoError(t, mgr.StartMount(ctx, "y"))

	// Change Y: -> G: permanently while preserving X:.
	updated, err := mgr.ChangeMountDriveLetter(ctx, "y", "G", false)
	require.NoError(t, err)
	assert.Equal(t, "G:", updated.Config.DriveLetter)
	assert.False(t, updated.NeedsRestart)

	// Verify G: persisted into mounts.json across config reloads.
	reloaded, err := LoadConfig(mgr.configPath)
	require.NoError(t, err)
	assert.Equal(t, "G:", reloaded.Mounts[1].DriveLetter)

	// Assigning X: to occupied G: or C: must fail cleanly.
	_, err = mgr.ChangeMountDriveLetter(ctx, "x", "G:", false)
	require.Error(t, err)
	_, err = mgr.ChangeMountDriveLetter(ctx, "x", "C:", false)
	require.Error(t, err)
}

func TestHealthCheckerRecentSyncedAndRedaction(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/vfs/stats":
			_, _ = w.Write([]byte(`{"fs":"x","inUse":0,"diskCache":{"bytesUsed":10}}`))
		case "/vfs/queue":
			_, _ = w.Write([]byte(`{"queue":[]}`))
		case "/core/stats":
			_, _ = w.Write([]byte(`{"speed":0,"bytes":100}`))
		case "/core/transferred":
			_, _ = w.Write([]byte(`{"transferred":[{"name":"docs/a.docx","size":512,"bytes":512,"what":"transferring","timestamp":1000},{"name":"docs/bad.docx","size":128,"bytes":0,"what":"transferring","timestamp":2000,"error":"failed Bearer secret123"}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	hc := NewHealthChecker(false)
	hc.StatPathFn = func(string) error { return nil }
	rc := NewRCClient(strings.TrimPrefix(srv.URL, "http://"), "", "")

	res := hc.Check(context.Background(), MountConfig{ID: "x", DriveLetter: "X:"}, rc)
	assert.Equal(t, StateHealthy, res.State)
	require.Len(t, res.Transferred, 2)
	assert.Equal(t, "docs/bad.docx", res.Transferred[0].Name)
	assert.NotContains(t, res.Transferred[0].Error, "secret123")
	assert.Equal(t, "docs/a.docx", res.Transferred[1].Name)
}

func TestMountRenameHideAndReorderNoRestartAndPersistence(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "mounts.json")
	cfg := &Config{
		Version: 1,
		Manager: ManagerConfig{
			ListenAddr:     "127.0.0.1:5589",
			RCHtpasswdPath: filepath.Join(dir, "rc.htpasswd"),
		},
		Mounts: []MountConfig{
			{ID: "x", Label: "OneDrive", Remote: "onedrive:", DriveLetter: "X:", RCAddr: "127.0.0.1:5572", Enabled: true, LogFile: filepath.Join(dir, "x.log")},
			{ID: "y", Label: "SharePoint", Remote: "sp:", DriveLetter: "Y:", RCAddr: "127.0.0.1:5573", Enabled: true, LogFile: filepath.Join(dir, "y.log")},
			{ID: "z", Label: "Personal", Remote: "pers:", DriveLetter: "Z:", RCAddr: "127.0.0.1:5574", Enabled: true, LogFile: filepath.Join(dir, "z.log")},
		},
	}
	require.NoError(t, SaveConfigAtomic(cfgPath, 0, cfg))
	loaded, err := LoadConfig(cfgPath)
	require.NoError(t, err)

	mgr, err := NewManager(cfgPath, loaded, "rclone", filepath.Join(dir, "rclone.conf"))
	require.NoError(t, err)
	mgr.checker.StatPathFn = func(string) error { return nil }
	mgr.processStarter = func(ctx context.Context, bin string, args []string) (MountProcess, error) {
		return newFakeProc(2001), nil
	}
	require.NoError(t, mgr.StartMount(context.Background(), "x"))

	// Rename X: updates label persistently and does not mark running mount as needing restart.
	rt, err := mgr.RenameMount("x", "  Hồ sơ Quan trọng  ")
	require.NoError(t, err)
	assert.Equal(t, "Hồ sơ Quan trọng", rt.Config.Label)
	assert.False(t, rt.NeedsRestart)

	_, err = mgr.RenameMount("x", "   ")
	assert.Error(t, err)

	// Hide Y: persistently without disturbing X or requiring restart.
	rt, err = mgr.SetMountHidden("y", true)
	require.NoError(t, err)
	assert.True(t, rt.Config.Hidden)

	// Move Z up with skipHidden=true swaps visible Z past X over hidden Y -> [Z, Y, X].
	runtimes, err := mgr.MoveMountOrder("z", "up", true)
	require.NoError(t, err)
	require.Len(t, runtimes, 3)
	assert.Equal(t, []string{"z", "y", "x"}, []string{runtimes[0].Config.ID, runtimes[1].Config.ID, runtimes[2].Config.ID})
	assert.False(t, runtimes[2].NeedsRestart)

	// Verify changes persisted cleanly to mounts.json.
	persisted, err := LoadConfig(cfgPath)
	require.NoError(t, err)
	assert.Equal(t, "z", persisted.Mounts[0].ID)
	assert.True(t, persisted.Mounts[1].Hidden)
	assert.Equal(t, "Hồ sơ Quan trọng", persisted.Mounts[2].Label)

	// HydrateAccountsBackground must throttle rapid /api/state triggers so SSE never feedback-loops.
	_, _, before := mgr.Snapshot()
	for range 10 {
		mgr.HydrateAccountsBackground()
	}
	time.Sleep(50 * time.Millisecond)
	_, _, after := mgr.Snapshot()
	assert.LessOrEqual(t, after.Seq-before.Seq, uint64(1))
}

func TestBuildMountArgsAndConnectMegaMount(t *testing.T) {
	mgr, _, _ := newTestManagerFixture(t)
	cfg, _, _ := mgr.Snapshot()

	// BuildMountArgs must omit OneDrive-specific flags for Provider="mega".
	megaMC := cfg.Mounts[0]
	megaMC.Provider = "mega"
	megaMC.RecycleBin = true
	megaMC.NoVersions = true
	megaMC.Delta = true
	args, err := BuildMountArgs(megaMC, cfg.Manager, mgr.store.ResolvePath(), nil)
	require.NoError(t, err)
	assert.NotContains(t, args, "--onedrive-no-versions")
	assert.NotContains(t, args, "--onedrive-delta")
	assert.Contains(t, args, "--vfs-recycle-bin")

	rcSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	}))
	defer rcSrv.Close()
	mgr.drainRCFn = nil
	mgr.prepareMountPointFn = func(string, string) error { return nil }
	mgr.cleanupMountPointFn = func(string) {}
	mgr.rcFactory = func(mc MountConfig, mgrCfg ManagerConfig) *RCClient {
		return NewRCClient(strings.TrimPrefix(rcSrv.URL, "http://"), "", "")
	}

	mgr.freeDrivesFn = func(reserved []string) ([]string, error) {
		used := map[string]bool{}
		for _, r := range reserved {
			used[strings.ToUpper(r)] = true
		}
		var out []string
		for _, cand := range []string{"M:", "N:", "P:"} {
			if !used[cand] {
				out = append(out, cand)
			}
		}
		return out, nil
	}
	mgr.processStarter = func(ctx context.Context, bin string, args []string) (MountProcess, error) {
		return newFakeProc(4501), nil
	}

	// Probe failure must roll back remote creation cleanly.
	mgr.megaProbeFn = func(ctx context.Context, remote string) (*AboutResponse, error) {
		return nil, errors.New("EACCESS invalid password")
	}
	_, err = mgr.ConnectMegaMount(context.Background(), MegaConnectRequest{
		Email:       "fail@mega.test",
		Password:    "wrong-pass",
		DriveLetter: "M:",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "sai email hoặc mật khẩu MEGA")
	megasAfterFail, err := mgr.store.ListMegaRemotes()
	require.NoError(t, err)
	assert.Empty(t, megasAfterFail)

	// Happy path populates quota, clears one-time 2FA, and mounts the drive.
	total := int64(20 << 30)
	used := int64(5 << 30)
	free := int64(15 << 30)
	mgr.megaProbeFn = func(ctx context.Context, remote string) (*AboutResponse, error) {
		return &AboutResponse{Total: &total, Used: &used, Free: &free}, nil
	}
	rt, err := mgr.ConnectMegaMount(context.Background(), MegaConnectRequest{
		Email:       "manh@mega.test",
		Password:    "StrongPass#2026",
		TwoFA:       "654321",
		Label:       "MEGA Công việc",
		DriveLetter: "M:",
	})
	require.NoError(t, err)
	require.NotNil(t, rt)
	assert.Equal(t, "mega", rt.Config.Provider)
	assert.Equal(t, "M:", rt.Config.DriveLetter)
	assert.Equal(t, "MEGA Công việc", rt.Config.Label)
	assert.Equal(t, "https://mega.nz/fm", rt.Config.WebURL)
	require.NotNil(t, rt.Quota)
	assert.Equal(t, 25, rt.Quota.Percent)

	megasOK, err := mgr.store.ListMegaRemotes()
	require.NoError(t, err)
	require.Len(t, megasOK, 1)
	assert.Empty(t, megasOK[0].TwoFA)

	// Verify HealthChecker keeps StateStarting cleanly while RC reports "no VFS active" during mount startup.
	noVFSSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"no VFS active and \"fs\" parameter not supplied"}`, http.StatusInternalServerError)
	}))
	defer noVFSSrv.Close()
	hc := NewHealthChecker(false)
	hc.StatPathFn = nil
	res := hc.Check(context.Background(), rt.Config, NewRCClient(strings.TrimPrefix(noVFSSrv.URL, "http://"), "", ""))
	assert.Equal(t, StateStarting, res.State)
	assert.True(t, res.RCReachable)
	assert.Empty(t, res.Reason)
}

func TestConflictStrategyAndQuarantineDirtyCache(t *testing.T) {
	mgr, _, _ := newTestManagerFixture(t)
	cfg, _, _ := mgr.Snapshot()

	// BuildMountArgs must enable conflict-copy when supported, and omit when unsupported.
	argsWith, err := BuildMountArgs(cfg.Mounts[0], cfg.Manager, mgr.store.ResolvePath(), map[string]bool{"--vfs-conflict-strategy": true})
	require.NoError(t, err)
	assert.Contains(t, argsWith, "--vfs-conflict-strategy")
	assert.Contains(t, argsWith, "conflict-copy")

	argsWithout, err := BuildMountArgs(cfg.Mounts[0], cfg.Manager, mgr.store.ResolvePath(), map[string]bool{})
	require.NoError(t, err)
	assert.NotContains(t, argsWithout, "--vfs-conflict-strategy")

	// QuarantineDirtyCache rescues dirty files and skips clean ones before cache removal.
	cacheDir := filepath.Join(t.TempDir(), "cache_x")
	dirtyMeta := filepath.Join(cacheDir, "vfsMeta", "docs", "unsynced.docx")
	dirtyData := filepath.Join(cacheDir, "vfs", "docs", "unsynced.docx")
	cleanMeta := filepath.Join(cacheDir, "vfsMeta", "docs", "synced.docx")
	cleanData := filepath.Join(cacheDir, "vfs", "docs", "synced.docx")
	for _, p := range []string{dirtyMeta, dirtyData, cleanMeta, cleanData} {
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0700))
	}
	require.NoError(t, os.WriteFile(dirtyMeta, []byte(`{"Dirty":true}`), 0600))
	require.NoError(t, os.WriteFile(dirtyData, []byte("important-unsynced-bytes"), 0600))
	require.NoError(t, os.WriteFile(cleanMeta, []byte(`{"Dirty":false}`), 0600))
	require.NoError(t, os.WriteFile(cleanData, []byte("already-on-cloud"), 0600))

	destBase := filepath.Join(t.TempDir(), "quarantine")
	destRoot, rescued, err := QuarantineDirtyCache(cacheDir, "SharePoint EMC", destBase)
	require.NoError(t, err)
	assert.Equal(t, 1, rescued)
	require.NotEmpty(t, destRoot)

	got, err := os.ReadFile(filepath.Join(destRoot, "docs", "unsynced.docx"))
	require.NoError(t, err)
	assert.Equal(t, "important-unsynced-bytes", string(got))
	_, err = os.Stat(filepath.Join(destRoot, "docs", "synced.docx"))
	assert.True(t, os.IsNotExist(err))
}

func TestFlushAndShutdownAllAndLiveBusyCheck(t *testing.T) {
	mgr, _, servers := newTestManagerFixture(t)
	var xExpiryCalls, xQuitCalls atomic.Int32
	var xBusy atomic.Bool
	xBusy.Store(true)

	xProc := newFakeProc(5001)
	yProc := newFakeProc(5002)
	mgr.processStarter = func(ctx context.Context, bin string, args []string) (MountProcess, error) {
		for _, a := range args {
			if a == "X:" {
				return xProc, nil
			}
		}
		return yProc, nil
	}
	servers["x"].Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/vfs/stats":
			if xBusy.Load() {
				_, _ = w.Write([]byte(`{"inUse":0,"diskCache":{"uploadsInProgress":0,"uploadsQueued":1,"uploadsPaused":0}}`))
			} else {
				_, _ = w.Write([]byte(`{"inUse":0,"diskCache":{"uploadsInProgress":0,"uploadsQueued":0,"uploadsPaused":0}}`))
			}
		case "/vfs/queue":
			_, _ = w.Write([]byte(`{"queue":[{"id":77,"name":"draft.docx","expiry":4.2,"paused":false},{"id":78,"name":"locked.docx","expiry":10,"paused":true}]}`))
		case "/vfs/queue-set-expiry":
			xExpiryCalls.Add(1)
			xBusy.Store(false)
			_, _ = w.Write([]byte(`{}`))
		case "/core/quit":
			xQuitCalls.Add(1)
			_ = xProc.Kill()
			_, _ = w.Write([]byte(`{}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	})
	servers["y"].Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/core/quit" {
			_ = yProc.Kill()
		}
		_, _ = w.Write([]byte(`{"inUse":0,"diskCache":{"uploadsInProgress":0,"uploadsQueued":0,"uploadsPaused":0}}`))
	})

	require.NoError(t, mgr.StartMount(context.Background(), "x"))
	require.NoError(t, mgr.StartMount(context.Background(), "y"))

	busy, reason := mgr.HasLiveBusyFiles(context.Background())
	assert.True(t, busy)
	assert.Contains(t, reason, "X:")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	errs := mgr.FlushAndShutdownAll(ctx, true)
	assert.Empty(t, errs)
	assert.Equal(t, int32(1), xExpiryCalls.Load())
	assert.GreaterOrEqual(t, xQuitCalls.Load(), int32(1))

	_, list, _ := mgr.Snapshot()
	for _, rt := range list {
		assert.Equal(t, StateStopped, rt.State)
	}
}

func TestLowCacheDiskSpaceWarningAndMegaReconnect(t *testing.T) {
	mgr, _, servers := newTestManagerFixture(t)
	driveRoot := t.TempDir()
	servers["x"].Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/vfs/stats":
			_, _ = w.Write([]byte(`{"inUse":0,"diskCache":{"uploadsInProgress":0,"uploadsQueued":0,"uploadsPaused":0}}`))
		case "/vfs/queue":
			_, _ = w.Write([]byte(`{"queue":[]}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	})

	hc := NewHealthChecker(false)
	hc.StatPathFn = func(string) error { return nil }
	hc.MinCacheFreeBytes = 2 << 30
	hc.DiskFreeBytesFn = func(string) (uint64, error) { return 512 << 20, nil }

	cfg, _, _ := mgr.Snapshot()
	mc := cfg.Mounts[0]
	mc.DriveLetter = driveRoot
	mc.CacheDir = t.TempDir()
	res := hc.Check(context.Background(), mc, NewRCClient(strings.TrimPrefix(servers["x"].URL, "http://"), "", ""))
	assert.Equal(t, StateDegraded, res.State)
	assert.Contains(t, res.Reason, "sắp đầy")

	// Verify MEGA auth error detection (ESID) triggers StateNeedsAuth.
	servers["x"].Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/vfs/stats":
			_, _ = w.Write([]byte(`{"inUse":0,"diskCache":{"uploadsInProgress":0,"uploadsQueued":0,"uploadsPaused":1}}`))
		case "/vfs/queue":
			_, _ = w.Write([]byte(`{"queue":[{"id":1,"name":"doc.txt","paused":true,"lastError":"ESID invalid session"}]}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	})
	hc.DiskFreeBytesFn = func(string) (uint64, error) { return 50 << 30, nil }
	resAuth := hc.Check(context.Background(), mc, NewRCClient(strings.TrimPrefix(servers["x"].URL, "http://"), "", ""))
	assert.Equal(t, StateNeedsAuth, resAuth.State)

	// ReconnectMegaMount rolls back on failed probe and updates credentials + restarts on success.
	var curProc MountProcess
	rcSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/core/quit" && curProc != nil {
			_ = curProc.Kill()
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer rcSrv.Close()
	mgr.rcFactory = func(MountConfig, ManagerConfig) *RCClient {
		return NewRCClient(strings.TrimPrefix(rcSrv.URL, "http://"), "", "")
	}
	mgr.freeDrivesFn = func(reserved []string) ([]string, error) { return []string{"M:"}, nil }
	mgr.processStarter = func(ctx context.Context, bin string, args []string) (MountProcess, error) {
		curProc = newFakeProc(5101)
		return curProc, nil
	}
	total := int64(20 << 30)
	used := int64(4 << 30)
	mgr.megaProbeFn = func(ctx context.Context, remote string) (*AboutResponse, error) {
		return &AboutResponse{Total: &total, Used: &used}, nil
	}
	rt, err := mgr.ConnectMegaMount(context.Background(), MegaConnectRequest{
		Email:       "old@mega.test",
		Password:    "OldPass#1",
		DriveLetter: "M:",
	})
	require.NoError(t, err)

	mgr.megaProbeFn = func(ctx context.Context, remote string) (*AboutResponse, error) {
		return nil, errors.New("EACCESS bad password")
	}
	_, err = mgr.ReconnectMegaMount(context.Background(), rt.Config.ID, MegaConnectRequest{Password: "WrongNewPass"})
	require.Error(t, err)
	megasAfterRollback, err := mgr.store.ListMegaRemotes()
	require.NoError(t, err)
	require.Len(t, megasAfterRollback, 1)
	assert.Equal(t, "old@mega.test", megasAfterRollback[0].User)

	mgr.megaProbeFn = func(ctx context.Context, remote string) (*AboutResponse, error) {
		return &AboutResponse{Total: &total, Used: &used}, nil
	}
	rt2, err := mgr.ReconnectMegaMount(context.Background(), rt.Config.ID, MegaConnectRequest{
		Email:    "new@mega.test",
		Password: "NewValidPass#2",
		TwoFA:    "999111",
	})
	require.NoError(t, err)
	assert.Equal(t, "new@mega.test", rt2.Config.AccountEmail)

	// ListMegaFolders uses active healthy RC operations/list and AttachMegaSubpath shares the remote cleanly.
	servers["mega_rc"] = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/vfs/stats":
			_, _ = w.Write([]byte(`{"inUse":0,"diskCache":{"uploadsInProgress":0,"uploadsQueued":0,"uploadsPaused":0}}`))
		case "/vfs/queue":
			_, _ = w.Write([]byte(`{"queue":[]}`))
		case "/operations/list":
			_, _ = w.Write([]byte(`{"list":[{"Name":"Dropbox","Path":"Dropbox","IsDir":true},{"Name":"Obsidian","Path":"Obsidian","IsDir":true},{"Name":"readme.txt","Path":"readme.txt","IsDir":false}]}`))
		case "/core/quit":
			if curProc != nil {
				_ = curProc.Kill()
			}
			_, _ = w.Write([]byte(`{}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer servers["mega_rc"].Close()
	mgr.rcFactory = func(MountConfig, ManagerConfig) *RCClient {
		return NewRCClient(strings.TrimPrefix(servers["mega_rc"].URL, "http://"), "", "")
	}
	mgr.mu.Lock()
	mgr.mounts[rt2.Config.ID].State = StateHealthy
	mgr.mounts[rt2.Config.ID].rc = mgr.rcFactory(rt2.Config, ManagerConfig{})
	mgr.mu.Unlock()

	mgr.freeDrivesFn = func(reserved []string) ([]string, error) { return []string{"W:"}, nil }
	subRT, err := mgr.AttachMegaSubpath(context.Background(), AttachMegaSubpathRequest{
		Remote:      NormalizeRemoteSection(rt2.Config.Remote),
		Subpath:     "Dropbox",
		DriveLetter: "W:",
	})
	require.NoError(t, err)
	assert.Equal(t, NormalizeRemoteSection(rt2.Config.Remote)+":Dropbox", subRT.Config.Remote)
	assert.Equal(t, "W:", subRT.Config.DriveLetter)

	mgr.mu.Lock()
	mgr.mounts[rt2.Config.ID].State = StateHealthy
	mgr.mounts[rt2.Config.ID].rc = mgr.rcFactory(rt2.Config, ManagerConfig{})
	mgr.mu.Unlock()

	folders, err := mgr.ListMegaFolders(context.Background(), NormalizeRemoteSection(rt2.Config.Remote), "")
	require.NoError(t, err)
	require.Len(t, folders, 2)
	assert.Equal(t, "Dropbox", folders[0].Path)
	assert.Equal(t, "W:", folders[0].MountedDrive)
	assert.Empty(t, folders[1].MountedDrive)

	// Attaching duplicate root ("") fails cleanly so UI cannot double-mount the same root remote.
	_, dupErr := mgr.AttachMegaSubpath(context.Background(), AttachMegaSubpathRequest{
		Remote: NormalizeRemoteSection(rt2.Config.Remote),
	})
	require.Error(t, dupErr)
}

func TestStartupGraceAndTransientPollDebounce(t *testing.T) {
	mgr, _, servers := newTestManagerFixture(t)
	ctx := context.Background()

	// Closed server simulates TCP connectex while rclone is still booting RC during startup grace.
	servers["y"].Close()
	require.NoError(t, mgr.StartMount(ctx, "y"))
	mgr.PollOnce(ctx)
	_, list, summary := mgr.Snapshot()
	require.Len(t, list, 2)
	assert.Equal(t, StateStarting, list[1].State)
	assert.False(t, list[1].Stale)
	assert.Empty(t, list[1].Reason)
	assert.False(t, summary.CriticalAlert)

	// Rebind healthy RC server (also covering "no vfs active" on /vfs/queue -> StateStarting first).
	var qPhase atomic.Int32
	newSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/vfs/stats":
			_, _ = w.Write([]byte(`{"inUse":0,"diskCache":{"uploadsInProgress":0,"uploadsQueued":0,"uploadsPaused":0}}`))
		case "/vfs/queue":
			if qPhase.Load() == 0 {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"error":"no VFS active and \"fs\" parameter not supplied"}`))
				return
			}
			_, _ = w.Write([]byte(`{"queue":[]}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer newSrv.Close()
	addr := strings.TrimPrefix(newSrv.URL, "http://")
	mgr.mu.Lock()
	mgr.mounts["y"].Config.RCAddr = addr
	mgr.mounts["y"].rc = NewRCClient(addr, "", "")
	mgr.mu.Unlock()

	mgr.PollOnce(ctx)
	_, list, _ = mgr.Snapshot()
	assert.Equal(t, StateStarting, list[1].State)

	qPhase.Store(1)
	mgr.PollOnce(ctx)
	_, list, _ = mgr.Snapshot()
	assert.Equal(t, StateHealthy, list[1].State)

	// First transient poll failure while healthy stays StateHealthy (no noisy single-tick flash).
	newSrv.Close()
	mgr.PollOnce(ctx)
	_, list, _ = mgr.Snapshot()
	assert.Equal(t, StateHealthy, list[1].State)

	// Second consecutive failure promotes to StateDegraded with non-critical friendly tray text.
	mgr.PollOnce(ctx)
	_, list, summary = mgr.Snapshot()
	assert.Equal(t, StateDegraded, list[1].State)
	assert.True(t, list[1].Stale)
	assert.False(t, summary.CriticalAlert)
	assert.Contains(t, summary.TrayReason, "Y:")
}

func TestIsAuthErrorTextStrictMatching(t *testing.T) {
	assert.True(t, isAuthErrorText("ESID session invalid"))
	assert.True(t, isAuthErrorText("EBADSID"))
	assert.True(t, isAuthErrorText("HTTP 401 Unauthorized"))
	assert.True(t, isAuthErrorText("error: invalid_grant"))
	assert.True(t, isAuthErrorText("token has been expired or revoked"))

	// Substrings inside normal filenames or words must NOT trigger NEEDS_AUTH.
	assert.False(t, isAuthErrorText("president_report_4012.docx: conflict detected"))
	assert.False(t, isAuthErrorText("file_401.docx: upload canceled"))
	assert.False(t, isAuthErrorText("beside/doc.txt: network timeout"))
}

func TestStopMountRequiresLiveStats(t *testing.T) {
	for _, reply := range []string{"unavailable", "{}", `{"diskCache":{"uploadsPaused":1}}`, `{"diskCache":{"erroredFiles":1}}`, `{"busy":true,"diskCache":{}}`} {
		t.Run(reply, func(t *testing.T) {
			mgr, _, servers := newTestManagerFixture(t)
			var quits atomic.Int32
			servers["x"].Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/core/quit" {
					quits.Add(1)
				}
				if reply == "unavailable" {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				_, _ = w.Write([]byte(reply))
			})
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			require.NoError(t, mgr.StartMount(ctx, "x"))
			require.Error(t, mgr.StopMount(ctx, "x", false))
			assert.Zero(t, quits.Load())
			_, list, _ := mgr.Snapshot()
			assert.NotEqual(t, StateStopping, list[0].State)
		})
	}
}

func TestRemoveMountPreservesUnverifiedCache(t *testing.T) {
	for _, meta := range []string{"broken", "{}", "null", "missing", "dirty without data"} {
		t.Run(meta, func(t *testing.T) {
			mgr, _, _ := newTestManagerFixture(t)
			dir := t.TempDir()
			mgr.quarantineBaseDir = t.TempDir()
			mgr.mounts["x"].Config.CacheDir = dir
			mgr.cfg.Mounts[0].CacheDir = dir
			for _, sub := range []string{"vfs", "vfsMeta"} {
				require.NoError(t, os.MkdirAll(filepath.Join(dir, sub), 0700))
			}
			data := filepath.Join(dir, "vfs", "sample")
			if meta != "dirty without data" {
				require.NoError(t, os.WriteFile(data, []byte("draft"), 0600))
			} else {
				meta = `{"Dirty":true}`
			}
			if meta != "missing" {
				require.NoError(t, os.WriteFile(filepath.Join(dir, "vfsMeta", "sample"), []byte(meta), 0600))
			}
			require.Error(t, mgr.RemoveMount(context.Background(), "x", false, false, true))
			cfg, _, _ := mgr.Snapshot()
			require.Len(t, cfg.Mounts, 2)
			require.DirExists(t, dir)
		})
	}
}

func TestCompleteGoogleDriveOAuthPreservesBusyMount(t *testing.T) {
	mgr, _, _ := newTestManagerFixture(t)
	mgr.supportedFlags = map[string]bool{
		"--vfs-recycle-bin":       true,
		"--vfs-conflict-strategy": true,
		"--drive-use-trash":       true,
	}

	var quits atomic.Int32
	gdProc := newFakeProc(4001)
	oldStarter := mgr.processStarter
	mgr.processStarter = func(ctx context.Context, bin string, args []string) (MountProcess, error) {
		for _, a := range args {
			if strings.HasPrefix(a, "gd_") || strings.Contains(a, "Google") || a == "Z:" {
				return gdProc, nil
			}
		}
		return oldStarter(ctx, bin, args)
	}
	gdSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/vfs/stats":
			_, _ = w.Write([]byte(`{"fs":"gd","inUse":1,"diskCache":{"bytesUsed":10,"files":1,"uploadsInProgress":0,"uploadsQueued":1,"uploadsPaused":0}}`))
		case "/core/quit":
			quits.Add(1)
			_ = gdProc.Kill()
			_, _ = w.Write([]byte(`{}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(gdSrv.Close)
	oldFactory := mgr.rcFactory
	mgr.rcFactory = func(mc MountConfig, mgrCfg ManagerConfig) *RCClient {
		if strings.EqualFold(mc.Provider, "gdrive") {
			return &RCClient{baseURL: gdSrv.URL, httpCli: gdSrv.Client()}
		}
		return oldFactory(mc, mgrCfg)
	}

	tok := &oauth2.Token{
		AccessToken:  "acc-1",
		RefreshToken: "ref-1",
		TokenType:    "Bearer",
		Expiry:       time.Now().Add(time.Hour),
	}
	about := &GoogleDriveAbout{}
	about.User.PermissionID = "perm-busy-1"
	about.User.DisplayName = "Busy User"
	about.User.EmailAddress = "busy@example.com"

	ch := &PKCEChallenge{clientID: "cid", clientSecret: "csec"}
	ctx := context.Background()
	_, err := mgr.CompleteGoogleDriveOAuth(ctx, ch, tok, about)
	require.NoError(t, err)

	// Re-auth with queued upload must NOT send core/quit.
	ch2 := &PKCEChallenge{clientID: "cid", clientSecret: "csec", AccountID: hashGoogleAccountID("perm-busy-1")}
	tok2 := &oauth2.Token{
		AccessToken:  "acc-2",
		RefreshToken: "ref-2",
		TokenType:    "Bearer",
		Expiry:       time.Now().Add(time.Hour),
	}
	_, err = mgr.CompleteGoogleDriveOAuth(ctx, ch2, tok2, about)
	assert.Error(t, err)
	assert.Zero(t, quits.Load(), "re-auth must not kill a Google Drive mount with queued uploads")
}

func TestDisconnectGoogleDriveChecksAllBeforeStopping(t *testing.T) {
	mgr, _, _ := newTestManagerFixture(t)
	mgr.supportedFlags = map[string]bool{
		"--vfs-recycle-bin":       true,
		"--vfs-conflict-strategy": true,
		"--drive-use-trash":       true,
	}

	accID := hashGoogleAccountID("perm-two-mounts")
	var quitA, quitB atomic.Int32
	procA := newFakeProc(5001)
	procB := newFakeProc(5002)
	oldStarter := mgr.processStarter
	mgr.processStarter = func(ctx context.Context, bin string, args []string) (MountProcess, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "gd-a"):
			return procA, nil
		case strings.Contains(joined, "gd-b"):
			return procB, nil
		default:
			return oldStarter(ctx, bin, args)
		}
	}
	srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/core/quit" {
			quitA.Add(1)
			_ = procA.Kill()
			_, _ = w.Write([]byte(`{}`))
			return
		}
		_, _ = w.Write([]byte(`{"fs":"a","inUse":0,"diskCache":{"bytesUsed":0,"files":0,"uploadsInProgress":0,"uploadsQueued":0,"uploadsPaused":0}}`))
	}))
	srvB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/core/quit" {
			quitB.Add(1)
			_ = procB.Kill()
			_, _ = w.Write([]byte(`{}`))
			return
		}
		_, _ = w.Write([]byte(`{"fs":"b","inUse":1,"diskCache":{"bytesUsed":10,"files":1,"uploadsInProgress":0,"uploadsQueued":1,"uploadsPaused":0}}`))
	}))
	t.Cleanup(srvA.Close)
	t.Cleanup(srvB.Close)
	oldFactory := mgr.rcFactory
	mgr.rcFactory = func(mc MountConfig, mgrCfg ManagerConfig) *RCClient {
		switch mc.ID {
		case "gd-a":
			return &RCClient{baseURL: srvA.URL, httpCli: srvA.Client()}
		case "gd-b":
			return &RCClient{baseURL: srvB.URL, httpCli: srvB.Client()}
		default:
			return oldFactory(mc, mgrCfg)
		}
	}

	mgr.gdrive.mu.Lock()
	mgr.gdrive.records[accID] = &GoogleDriveAccountRecord{
		ID:           accID,
		PermissionID: "perm-two-mounts",
		RemoteName:   accID,
		DisplayName:  "Two Mounts",
		Email:        "two@example.com",
		Generation:   1,
	}
	require.NoError(t, mgr.gdrive.saveLocked())
	mgr.gdrive.mu.Unlock()

	mgr.mu.Lock()
	for _, id := range []string{"gd-a", "gd-b"} {
		mc := MountConfig{
			ID:          id,
			Label:       id,
			Remote:      accID + ":",
			DriveLetter: strings.ToUpper(string(rune('K' + len(mgr.order))) + ":"),
			Provider:    "gdrive",
			AccountID:   accID,
			Enabled:     true,
			LogFile:     filepath.Join(t.TempDir(), id+".log"),
		}
		mgr.cfg.Mounts = append(mgr.cfg.Mounts, mc)
		mgr.order = append(mgr.order, id)
		mgr.mounts[id] = &MountRuntime{
			Config: mc,
			State:  StateHealthy,
			rc:     mgr.rcFactory(mc, mgr.cfg.Manager),
		}
	}
	mgr.mu.Unlock()

	err := mgr.DisconnectGoogleDrive(context.Background(), accID, false)
	require.Error(t, err)
	assert.Zero(t, quitA.Load(), "mount A must not be stopped when mount B is busy")
	assert.Zero(t, quitB.Load(), "mount B must not be stopped when busy")
	assert.NotEmpty(t, mgr.GoogleDriveAccounts(), "account must remain intact when disconnect fails")
}

func TestStopMountForceKillsHungProcess(t *testing.T) {
	mgr, _, servers := newTestManagerFixture(t)
	servers["x"].Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Simulate hung rclone process that acknowledges /core/quit without exiting.
		_, _ = w.Write([]byte(`{}`))
	})
	startCtx := context.Background()
	require.NoError(t, mgr.StartMount(startCtx, "x"))

	stopCtx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer cancel()
	require.NoError(t, mgr.StopMount(stopCtx, "x", true))

	_, list, _ := mgr.Snapshot()
	assert.Equal(t, StateStopped, list[0].State)
}
