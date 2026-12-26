package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/oauth2"
)

func TestGoogleDriveClientAboutRetryAndPagination(t *testing.T) {
	var aboutCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/about":
			if aboutCalls.Add(1) == 1 {
				w.Header().Set("Retry-After", "1")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"error":{"message":"rate limit"}}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"user": map[string]any{
					"permissionId": "perm-123",
					"displayName":  "Test User",
					"emailAddress": "test@example.com",
				},
				"storageQuota": map[string]any{
					"limit": "10737418240",
					"usage": "5368709120",
				},
			})
		case "/drives":
			pt := r.URL.Query().Get("pageToken")
			if pt == "" {
				// Empty page with nextPageToken must still advance.
				_ = json.NewEncoder(w).Encode(map[string]any{
					"nextPageToken": "p2",
					"drives":        []any{},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"drives": []map[string]any{
					{"id": "sd_1", "name": "Team Drive 1"},
				},
			})
		case "/files/folder_ok":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":       "folder_ok",
				"name":     "Docs",
				"mimeType": googleFolderMimeType,
				"trashed":  false,
				"driveId":  "",
			})
		case "/files/shortcut_bad":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":       "shortcut_bad",
				"name":     "Link",
				"mimeType": googleShortcutMimeType,
				"trashed":  false,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cli := NewGoogleDriveClient()
	cli.apiBaseURL = srv.URL
	ts := oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "fake-token"})

	about, err := cli.GetAbout(context.Background(), ts)
	if err != nil {
		t.Fatalf("GetAbout failed: %v", err)
	}
	if about.User.PermissionID != "perm-123" || about.User.EmailAddress != "test@example.com" {
		t.Fatalf("unexpected user: %+v", about.User)
	}
	q := driveQuotaFromGoogle(about.StorageQuota)
	if q == nil || q.Percent != 50 {
		t.Fatalf("unexpected quota: %+v", q)
	}

	drives, err := cli.ListSharedDrives(context.Background(), ts, "")
	if err != nil {
		t.Fatalf("ListSharedDrives failed: %v", err)
	}
	if len(drives) != 1 || drives[0].ID != "sd_1" {
		t.Fatalf("unexpected shared drives: %+v", drives)
	}

	if _, err := cli.VerifyFolder(context.Background(), ts, "folder_ok", ""); err != nil {
		t.Fatalf("VerifyFolder valid failed: %v", err)
	}
	if _, err := cli.VerifyFolder(context.Background(), ts, "shortcut_bad", ""); err == nil {
		t.Fatal("expected shortcut rejection")
	}
}

func TestGoogleDriveStoreAndIsolatedConfig(t *testing.T) {
	dir := t.TempDir()
	masterPath := filepath.Join(dir, "gdrive-rclone.conf")
	store := NewRcloneConfStore(masterPath, "")
	rem := RcloneGoogleDriveRemote{
		Name:         "gd_test",
		TokenJSON:    `{"access_token":"a","refresh_token":"r","token_type":"Bearer"}`,
		Scope:        "drive",
		ClientID:     "cid.apps.googleusercontent.com",
		ClientSecret: "csec-123",
		UseTrash:     true,
	}
	if err := store.UpsertGoogleDriveRemote(rem); err != nil {
		t.Fatalf("UpsertGoogleDriveRemote failed: %v", err)
	}
	got, err := store.GetGoogleDriveRemote("gd_test")
	if err != nil {
		t.Fatalf("GetGoogleDriveRemote failed: %v", err)
	}
	if got.ClientID != rem.ClientID || got.ClientSecret != rem.ClientSecret || !got.UseTrash {
		t.Fatalf("unexpected remote roundtrip: %+v", got)
	}

	isoPath := filepath.Join(dir, "gdrive-mounts", "m1.conf")
	rem.TeamDrive = "sd_abc"
	rem.RootFolderID = "folder_xyz"
	if err := WriteIsolatedGoogleDriveConfig(isoPath, rem); err != nil {
		t.Fatalf("WriteIsolatedGoogleDriveConfig failed: %v", err)
	}
	if _, err := os.Stat(isoPath); err != nil {
		t.Fatalf("isolated config missing: %v", err)
	}

	mc := MountConfig{
		ID:                 "m1",
		Label:              "GD Test",
		Remote:             "gd_test:",
		DriveLetter:        "G:",
		Provider:           "gdrive",
		ConfigPath:         isoPath,
		ReadOnly:           true,
		CacheDir:           filepath.Join(dir, "cache"),
		LogFile:            filepath.Join(dir, "m1.log"),
		LogLevel:           "NOTICE",
		LogMaxSize:         "10M",
		LogMaxBackups:      2,
		CacheMode:          "full",
		CacheMaxSize:       "10G",
		CacheMaxAge:        "24h",
		CachePollInterval:  "1m",
		WriteBack:          "5s",
		RecycleBin:         true,
		RCAddr:             "127.0.0.1:5599",
		DirCacheTime:       "5m",
		PollInterval:       "30s",
		AttrTimeout:        "1s",
		ReadChunkSize:      "32M",
		ReadChunkSizeLimit: "1G",
		LowLevelRetries:    10,
		RetriesSleep:       "10s",
	}
	mgrCfg := ManagerConfig{RCHtpasswdPath: filepath.Join(dir, "rc.htpasswd")}
	args, err := BuildMountArgs(mc, mgrCfg, masterPath, map[string]bool{
		"--vfs-recycle-bin":               true,
		"--vfs-conflict-strategy":         true,
		"--drive-use-trash":               true,
		"--drive-skip-dangling-shortcuts": true,
		"--volname":                       true,
		"--devname":                       true,
	})
	if err != nil {
		t.Fatalf("BuildMountArgs failed: %v", err)
	}
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, isoPath) {
		t.Fatalf("expected isolated config path %q in args: %s", isoPath, joined)
	}
	if !strings.Contains(joined, "--read-only") {
		t.Fatalf("expected --read-only in args: %s", joined)
	}
	if !strings.Contains(joined, "--drive-use-trash=true") {
		t.Fatalf("expected --drive-use-trash=true in args: %s", joined)
	}
	if !strings.Contains(joined, "--drive-skip-dangling-shortcuts") {
		t.Fatalf("expected --drive-skip-dangling-shortcuts in args: %s", joined)
	}
	if !strings.Contains(joined, "--devname "+mc.Label) || !strings.Contains(joined, "--volname "+mc.Label) {
		t.Fatalf("expected --devname and --volname %q in args: %s", mc.Label, joined)
	}

	// Writable gdrive must fail closed if --drive-use-trash is unsupported.
	mc.ReadOnly = false
	if _, err := BuildMountArgs(mc, mgrCfg, masterPath, map[string]bool{
		"--vfs-recycle-bin":       true,
		"--vfs-conflict-strategy": true,
		"--drive-use-trash":       false,
	}); err == nil {
		t.Fatal("expected BuildMountArgs to fail when --drive-use-trash is unsupported for writable gdrive")
	}
}

func TestSanitizeGoogleDriveWebURL(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"https://drive.google.com/drive/folders/abc", "https://drive.google.com/drive/folders/abc"},
		{"https://docs.google.com/document/d/xyz", "https://docs.google.com/document/d/xyz"},
		{"https://evil.example.com/drive", "https://drive.google.com/drive/my-drive"},
		{"http://drive.google.com/drive/my-drive", "https://drive.google.com/drive/my-drive"},
		{"", "https://drive.google.com/drive/my-drive"},
	}
	for _, tc := range cases {
		if got := sanitizeGoogleDriveWebURL(tc.in); got != tc.want {
			t.Errorf("sanitizeGoogleDriveWebURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestExecuteShareLinkBlocksGoogleDrive(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "mounts.json")
	target := filepath.Join(dir, "file.txt")
	if err := os.WriteFile(target, []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	mountTarget := strings.ToUpper(filepath.VolumeName(target))
	if mountTarget == "" {
		mountTarget = dir
	}
	cfg := Config{
		Version: 1,
		Manager: ManagerConfig{ListenAddr: "127.0.0.1:5588"},
		Mounts: []MountConfig{{
			ID:                 "gd1",
			Label:              "Google Drive",
			Remote:             "gd_test:",
			DriveLetter:        mountTarget,
			Provider:           "gdrive",
			CacheDir:           filepath.Join(dir, "cache"),
			LogFile:            filepath.Join(dir, "gd1.log"),
			LogLevel:           "NOTICE",
			LogMaxSize:         "10M",
			LogMaxBackups:      2,
			CacheMode:          "full",
			CacheMaxSize:       "10G",
			CacheMaxAge:        "24h",
			CachePollInterval:  "1m",
			WriteBack:          "5s",
			RecycleBin:         true,
			RCAddr:             "127.0.0.1:5598",
			DirCacheTime:       "5m",
			PollInterval:       "30s",
			AttrTimeout:        "1s",
			ReadChunkSize:      "32M",
			ReadChunkSizeLimit: "1G",
			LowLevelRetries:    10,
			RetriesSleep:       "10s",
		}},
	}
	raw, _ := json.Marshal(cfg)
	if err := os.WriteFile(cfgPath, raw, 0600); err != nil {
		t.Fatal(err)
	}
	res := executeShareLink(context.Background(), shareRequest{
		ConfigPath: cfgPath,
		TargetPath: target,
		Scope:      "anonymous",
		LinkType:   "view",
	})
	if res.Err == nil || !strings.Contains(res.Err.Error(), "Google Drive") {
		t.Fatalf("expected Google Drive share link block error, got: %v", res.Err)
	}
}

func TestGoogleDriveMultiAccountReauthAndTokenGeneration(t *testing.T) {
	mgr, _, _ := newTestManagerFixture(t)
	mgr.supportedFlags = map[string]bool{
		"--vfs-recycle-bin":       true,
		"--vfs-conflict-strategy": true,
		"--drive-use-trash":       true,
	}
	var gdProcs []*fakeMountProc
	var gdPID int = 7000
	oldStarter := mgr.processStarter
	mgr.processStarter = func(ctx context.Context, bin string, args []string) (MountProcess, error) {
		joined := strings.Join(args, " ")
		if strings.Contains(joined, "gd_") || strings.Contains(joined, "Google") {
			gdPID++
			p := newFakeProc(gdPID)
			gdProcs = append(gdProcs, p)
			return p, nil
		}
		return oldStarter(ctx, bin, args)
	}
	gdRC := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/vfs/stats":
			_, _ = w.Write([]byte(`{"fs":"gd","inUse":0,"diskCache":{"bytesUsed":0,"files":0,"uploadsInProgress":0,"uploadsQueued":0,"uploadsPaused":0}}`))
		case "/core/quit":
			for _, p := range gdProcs {
				_ = p.Kill()
			}
			_, _ = w.Write([]byte(`{}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(gdRC.Close)
	oldFactory := mgr.rcFactory
	mgr.rcFactory = func(mc MountConfig, mgrCfg ManagerConfig) *RCClient {
		if strings.EqualFold(mc.Provider, "gdrive") {
			return &RCClient{baseURL: gdRC.URL, httpCli: gdRC.Client()}
		}
		return oldFactory(mc, mgrCfg)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	makeAbout := func(permID, name, email string) *GoogleDriveAbout {
		a := &GoogleDriveAbout{}
		a.User.PermissionID = permID
		a.User.DisplayName = name
		a.User.EmailAddress = email
		return a
	}

	// Missing refresh token on a brand-new account must be rejected.
	_, err := mgr.CompleteGoogleDriveOAuth(ctx, &PKCEChallenge{clientID: "cid", clientSecret: "csec"}, &oauth2.Token{
		AccessToken: "acc-no-ref",
		Expiry:      time.Now().Add(time.Hour),
	}, makeAbout("perm-a", "User A", "a@example.com"))
	if err == nil {
		t.Fatal("expected error when new Google login lacks refresh token")
	}

	// Add accounts A and B.
	snapA, err := mgr.CompleteGoogleDriveOAuth(ctx, &PKCEChallenge{clientID: "cid", clientSecret: "csec"}, &oauth2.Token{
		AccessToken:  "acc-a-1",
		RefreshToken: "ref-a-1",
		TokenType:    "Bearer",
		Expiry:       time.Now().Add(time.Hour),
	}, makeAbout("perm-a", "User A", "a@example.com"))
	if err != nil {
		t.Fatalf("CompleteGoogleDriveOAuth A: %v", err)
	}
	snapB, err := mgr.CompleteGoogleDriveOAuth(ctx, &PKCEChallenge{clientID: "cid", clientSecret: "csec"}, &oauth2.Token{
		AccessToken:  "acc-b-1",
		RefreshToken: "ref-b-1",
		TokenType:    "Bearer",
		Expiry:       time.Now().Add(time.Hour),
	}, makeAbout("perm-b", "User B", "b@example.com"))
	if err != nil {
		t.Fatalf("CompleteGoogleDriveOAuth B: %v", err)
	}
	if snapA.ID == snapB.ID {
		t.Fatal("expected distinct IDs for accounts A and B")
	}

	// Re-authenticating A with B's permissionId must be rejected.
	_, err = mgr.CompleteGoogleDriveOAuth(ctx, &PKCEChallenge{clientID: "cid", clientSecret: "csec", AccountID: snapA.ID}, &oauth2.Token{
		AccessToken:  "acc-wrong",
		RefreshToken: "ref-wrong",
		TokenType:    "Bearer",
		Expiry:       time.Now().Add(time.Hour),
	}, makeAbout("perm-b", "User B", "b@example.com"))
	if err == nil {
		t.Fatal("expected mismatch error when re-authenticating A with account B")
	}

	// Capture generation-1 token source before re-auth.
	recA, tsOld, err := mgr.gdrive.tokenSourceFor(ctx, snapA.ID)
	if err != nil {
		t.Fatalf("tokenSourceFor A: %v", err)
	}
	gdTS := tsOld.(*gdriveTokenSource)
	oldGen := recA.Generation

	// Re-auth A with same clientID and empty refresh token must preserve ref-a-1 and bump generation.
	_, err = mgr.CompleteGoogleDriveOAuth(ctx, &PKCEChallenge{clientID: "cid", clientSecret: "csec", AccountID: snapA.ID}, &oauth2.Token{
		AccessToken: "acc-a-2",
		TokenType:   "Bearer",
		Expiry:      time.Now().Add(time.Hour),
	}, makeAbout("perm-a", "User A", "a@example.com"))
	if err != nil {
		t.Fatalf("re-auth A: %v", err)
	}

	// Stale token-refresh persistence from old generation must fail and not overwrite new token.
	if err := gdTS.persistFn(snapA.ID, recA.RemoteName, oldGen, &oauth2.Token{
		AccessToken:  "acc-stale",
		RefreshToken: "ref-stale",
		TokenType:    "Bearer",
		Expiry:       time.Now().Add(time.Hour),
	}); err == nil {
		t.Fatal("expected stale generation token persist to be rejected")
	}

	// Verify saved remote retained ref-a-1 and acc-a-2.
	remA, err := mgr.gdrive.store.GetGoogleDriveRemote(recA.RemoteName)
	if err != nil {
		t.Fatalf("GetGoogleDriveRemote A: %v", err)
	}
	savedTok, err := ParseOAuth2Token(remA.TokenJSON)
	if err != nil {
		t.Fatalf("ParseOAuth2Token A: %v", err)
	}
	if savedTok.AccessToken != "acc-a-2" || savedTok.RefreshToken != "ref-a-1" {
		t.Fatalf("unexpected saved token after re-auth: access=%q refresh=%q", savedTok.AccessToken, savedTok.RefreshToken)
	}

	// Simulated restart: fresh registry reloads both accounts without exposing secrets.
	reloaded := newGoogleDriveRegistry(mgr.configPath, NewGoogleDriveClient())
	if len(reloaded.records) != 2 {
		t.Fatalf("expected 2 reloaded Google Drive accounts, got %d", len(reloaded.records))
	}
	rawSnaps, _ := json.Marshal(mgr.GoogleDriveAccounts())
	for _, secret := range []string{"acc-a-2", "ref-a-1", "acc-b-1", "ref-b-1", "csec"} {
		if strings.Contains(string(rawSnaps), secret) {
			t.Fatalf("secret %q leaked in GoogleDriveAccounts snapshot", secret)
		}
	}
}

func TestGoogleDriveFolderPaginationAndVerifyRejections(t *testing.T) {
	ctx := context.Background()
	ts := oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "tok", TokenType: "Bearer"})

	makeItems := func(start, count int) []GoogleDriveFolderItem {
		items := make([]GoogleDriveFolderItem, 0, count)
		for i := 0; i < count; i++ {
			id := "fld_" + strings.Repeat("0", 3) + string(rune('a'+(start+i)%26)) + "_" + strings.ReplaceAll(time.Unix(int64(start+i), 0).UTC().Format("150405"), ":", "")
			items = append(items, GoogleDriveFolderItem{ID: id, Name: "Folder"})
		}
		return items
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/files":
			if r.URL.Query().Get("driveId") == "sd-empty-first" {
				if r.URL.Query().Get("pageToken") == "" {
					_, _ = w.Write([]byte(`{"nextPageToken":"p2","incompleteSearch":true,"files":[]}`))
					return
				}
				_, _ = w.Write([]byte(`{"files":[{"id":"after-empty","name":"Found Later","driveId":"sd-empty-first"}]}`))
				return
			}
			pt := r.URL.Query().Get("pageToken")
			switch pt {
			case "":
				_ = json.NewEncoder(w).Encode(map[string]any{"nextPageToken": "p2", "files": makeItems(0, 100)})
			case "p2":
				_ = json.NewEncoder(w).Encode(map[string]any{"nextPageToken": "p3", "files": makeItems(100, 100)})
			case "p3":
				_ = json.NewEncoder(w).Encode(map[string]any{"files": makeItems(200, 5)})
			}
		case "/files/shortcut1":
			_, _ = w.Write([]byte(`{"id":"shortcut1","name":"Shortcut","mimeType":"application/vnd.google-apps.shortcut","trashed":false}`))
		case "/files/trashed1":
			_, _ = w.Write([]byte(`{"id":"trashed1","name":"Trashed","mimeType":"application/vnd.google-apps.folder","trashed":true}`))
		case "/files/wrongdrive1":
			_, _ = w.Write([]byte(`{"id":"wrongdrive1","name":"Other","mimeType":"application/vnd.google-apps.folder","trashed":false,"driveId":"other-drive"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cli := NewGoogleDriveClient()
	cli.apiBaseURL = srv.URL

	// Collect 205 unique folders across 3 pages.
	seen := make(map[string]bool)
	token := ""
	for {
		page, err := cli.ListFolders(ctx, ts, "sd-main", "", token)
		if err != nil {
			t.Fatalf("ListFolders page %q: %v", token, err)
		}
		for _, it := range page.Items {
			seen[it.ID] = true
		}
		if page.NextPageToken == "" {
			break
		}
		token = page.NextPageToken
	}
	if len(seen) != 205 {
		t.Fatalf("expected 205 unique folders across 3 pages, got %d", len(seen))
	}

	// Empty first page with nextPageToken and incompleteSearch must still advance to page 2.
	p1, err := cli.ListFolders(ctx, ts, "sd-empty-first", "", "")
	if err != nil {
		t.Fatalf("ListFolders empty first page: %v", err)
	}
	if len(p1.Items) != 0 || p1.NextPageToken != "p2" || !p1.IncompleteSearch {
		t.Fatalf("unexpected page 1: %+v", p1)
	}
	p2, err := cli.ListFolders(ctx, ts, "sd-empty-first", "", p1.NextPageToken)
	if err != nil {
		t.Fatalf("ListFolders page 2 after empty first: %v", err)
	}
	if len(p2.Items) != 1 || p2.Items[0].ID != "after-empty" {
		t.Fatalf("unexpected page 2: %+v", p2)
	}

	// VerifyFolder rejects shortcuts, trashed folders, and wrong driveId.
	if _, err := cli.VerifyFolder(ctx, ts, "shortcut1", ""); err == nil {
		t.Fatal("expected shortcut rejection")
	}
	if _, err := cli.VerifyFolder(ctx, ts, "trashed1", ""); err == nil {
		t.Fatal("expected trashed folder rejection")
	}
	if _, err := cli.VerifyFolder(ctx, ts, "wrongdrive1", "expected-drive"); err == nil {
		t.Fatal("expected wrong-drive rejection")
	}
}

func TestGoogleDriveRateLimitFriendlyError(t *testing.T) {
	body := []byte(`{"error":{"code":403,"message":"Quota exceeded for quota metric 'Queries'","errors":[{"reason":"rateLimitExceeded"}],"details":[{"reason":"RATE_LIMIT_EXCEEDED"}]}}`)
	if !isGoogleRateLimitError(http.StatusForbidden, body) {
		t.Fatal("expected 403 RATE_LIMIT_EXCEEDED to be detected as rate limit")
	}
	err := formatGoogleAPIError(http.StatusForbidden, body)
	if err == nil {
		t.Fatal("expected error")
	}
	msg := err.Error()
	if strings.Contains(msg, "quota_metric") || strings.Contains(msg, `"details"`) {
		t.Fatalf("expected friendly error instead of raw JSON, got: %s", msg)
	}
	if !strings.Contains(msg, "OAuth Client riêng") {
		t.Fatalf("expected actionable guidance in message, got: %s", msg)
	}
}
