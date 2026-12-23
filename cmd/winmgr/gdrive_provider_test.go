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
		"--vfs-recycle-bin":       true,
		"--vfs-conflict-strategy": true,
		"--drive-use-trash":       true,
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
	cfg := Config{
		Version: 1,
		Manager: ManagerConfig{ListenAddr: "127.0.0.1:5588"},
		Mounts: []MountConfig{{
			ID:                 "gd1",
			Label:              "Google Drive",
			Remote:             "gd_test:",
			DriveLetter:        strings.ToUpper(filepath.VolumeName(target)),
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
