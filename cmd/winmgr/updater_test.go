package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSemVerAndReleaseAssetSelection(t *testing.T) {
	assert.Equal(t, 1, compareSemVer("v1.0.1", "v1.0.0"))
	assert.Equal(t, 0, compareSemVer("v1.0.0", "1.0.0"))
	assert.Equal(t, -1, compareSemVer("v1.0.0", "v1.1.0"))
	assert.Equal(t, 1, compareSemVer("v1.77.0", "v1.77.0-DEV"))

	assets := []ghReleaseAsset{
		{Name: "SHA256SUMS.txt", BrowserDownloadURL: "https://github.com/org/repo/releases/download/v1.0.1/SHA256SUMS.txt"},
		{Name: "rClone Cloud Drive Setup.exe", Size: 41000000, BrowserDownloadURL: "https://github.com/org/repo/releases/download/v1.0.1/rClone.Cloud.Drive.Setup.exe"},
		{Name: "rclone-cloud-drive_1.0.1_amd64.deb", Size: 38000000, BrowserDownloadURL: "https://github.com/org/repo/releases/download/v1.0.1/rclone-cloud-drive_1.0.1_amd64.deb"},
	}

	winInst, sums := selectReleaseAsset(assets, "windows")
	require.NotNil(t, winInst)
	require.NotNil(t, sums)
	assert.Equal(t, "rClone Cloud Drive Setup.exe", winInst.Name)

	linInst, sums2 := selectReleaseAsset(assets, "linux")
	require.NotNil(t, linInst)
	require.NotNil(t, sums2)
	assert.Equal(t, "rclone-cloud-drive_1.0.1_amd64.deb", linInst.Name)

	assert.True(t, isAllowedReleaseURL("https://github.com/org/repo/file.exe", "https://api.github.com"))
	assert.True(t, isAllowedReleaseURL("https://objects.githubusercontent.com/bucket/file.deb", "https://api.github.com"))
	assert.False(t, isAllowedReleaseURL("https://evil.example.com/setup.exe", "https://api.github.com"))
	assert.False(t, isAllowedReleaseURL("http://github.com/org/repo/file.exe", "https://api.github.com"))

	// GitHub normalizes spaces in uploaded asset filenames to dots.
	sumVal, ok := parseSHA256Sums("679e45fdb42471f23578071add86ef7f988b245f5617a0091487e4f0121cbea8  rClone Cloud Drive Setup.exe\n", "rClone.Cloud.Drive.Setup.exe")
	assert.True(t, ok)
	assert.Equal(t, "679e45fdb42471f23578071add86ef7f988b245f5617a0091487e4f0121cbea8", sumVal)
}

func TestUpdateManagerCheckVerifyAndRejectTamper(t *testing.T) {
	payloadBytes := []byte("fake-installer-binary-content")
	sum := sha256.Sum256(payloadBytes)
	goodHex := hex.EncodeToString(sum[:])

	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/nguyenmanhmhs-sketch/rclone/releases/latest":
			_, _ = fmt.Fprintf(w, `{
				"tag_name": "v1.2.0",
				"name": "rClone Cloud Drive v1.2.0",
				"body": "Bug fixes and Linux support",
				"html_url": "%s/release",
				"assets": [
					{"name": "rClone Cloud Drive Setup.exe", "size": %d, "browser_download_url": "%s/setup.exe"},
					{"name": "SHA256SUMS.txt", "browser_download_url": "%s/SHA256SUMS.txt"}
				]
			}`, srvURL, len(payloadBytes), srvURL, srvURL)
		case "/setup.exe":
			_, _ = w.Write(payloadBytes)
		case "/SHA256SUMS.txt":
			_, _ = fmt.Fprintf(w, "%s  rClone Cloud Drive Setup.exe\n", goodHex)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	um := NewUpdateManager(nil)
	um.apiBaseURL = srv.URL
	um.httpCli = srv.Client()
	um.currentVer = "v1.0.0"
	um.goos = "windows"

	var appliedMu sync.Mutex
	var appliedPath string
	um.applyFn = func(p string) error {
		appliedMu.Lock()
		appliedPath = p
		appliedMu.Unlock()
		return nil
	}

	st := um.Check(context.Background(), true)
	assert.Equal(t, "available", st.Status)
	assert.True(t, st.HasUpdate)
	assert.Equal(t, "v1.2.0", st.LatestVersion)

	_, err := um.StartApply(context.Background())
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		return um.Snapshot().Status == "applied"
	}, 5*time.Second, 20*time.Millisecond)

	appliedMu.Lock()
	gotPath := appliedPath
	appliedMu.Unlock()
	assert.Equal(t, "rClone Cloud Drive Setup.exe", filepath.Base(gotPath))
	gotData, rErr := os.ReadFile(gotPath)
	require.NoError(t, rErr)
	assert.Equal(t, payloadBytes, gotData)
	_ = os.RemoveAll(filepath.Dir(gotPath))

	// Tampered checksum must fail cleanly and delete the bad file without running applyFn.
	badHex := "0000000000000000000000000000000000000000000000000000000000000000"
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/nguyenmanhmhs-sketch/rclone/releases/latest":
			_, _ = fmt.Fprintf(w, `{
				"tag_name": "v1.3.0",
				"assets": [
					{"name": "rClone Cloud Drive Setup.exe", "size": %d, "browser_download_url": "%s/setup.exe"},
					{"name": "SHA256SUMS.txt", "browser_download_url": "%s/SHA256SUMS.txt"}
				]
			}`, len(payloadBytes), srvURL, srvURL)
		case "/setup.exe":
			_, _ = w.Write(payloadBytes)
		case "/SHA256SUMS.txt":
			_, _ = fmt.Fprintf(w, "%s  rClone Cloud Drive Setup.exe\n", badHex)
		}
	})
	called := false
	um2 := NewUpdateManager(nil)
	um2.apiBaseURL = srv.URL
	um2.httpCli = srv.Client()
	um2.currentVer = "v1.0.0"
	um2.goos = "windows"
	um2.applyFn = func(string) error { called = true; return nil }

	_, err = um2.StartApply(context.Background())
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		return um2.Snapshot().Status == "error"
	}, 5*time.Second, 20*time.Millisecond)
	assert.Contains(t, um2.Snapshot().Error, "SHA256")
	assert.False(t, called)
}

func TestUpdateManagerRejectsApplyWhenBusy(t *testing.T) {
	um := NewUpdateManager(nil)
	um.SetBusyCheck(func(ctx context.Context) (bool, string) {
		return true, "ổ X: đang bận (đang mở=1, đang tải=0, chờ=0)"
	})
	_, err := um.StartApply(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "không thể cập nhật lúc này")
	assert.Contains(t, err.Error(), "ổ X: đang bận")
}
