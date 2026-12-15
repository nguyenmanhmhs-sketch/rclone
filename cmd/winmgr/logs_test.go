package main

import (
	"archive/zip"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReadLogsUTF8AndRedaction(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "emc-va.log")

	content := append([]byte{}, utf8BOM...)
	content = append(content, []byte(
		"2026/12/14 09:00:00 ERROR : Tài liệu kiểm tra đánh giá.docx: Authorization: Bearer supersecrettoken123\n"+
			"2026/12/14 09:01:00 WARNING : https://tenant.sharepoint.com/upload?tempauth=abc123xyz&sig=sig999\n",
	)...)
	require.NoError(t, os.WriteFile(logPath, content, 0600))

	lines, err := ReadLogs(logPath, 50, "ERROR", "đánh giá")
	require.NoError(t, err)
	require.Len(t, lines, 1)
	assert.Contains(t, lines[0], "Tài liệu kiểm tra đánh giá.docx")
	assert.NotContains(t, lines[0], "supersecrettoken123")

	// Rotated sibling file with BOM is read in order and included under the maxLines cap.
	rotPath := filepath.Join(dir, "emc-va-2026-12-14T08-00-00.000.log")
	rotContent := append([]byte{}, utf8BOM...)
	rotContent = append(rotContent, []byte("2026/12/14 08:00:00 ERROR : Tài liệu kiểm tra đánh giá cũ.docx\n")...)
	require.NoError(t, os.WriteFile(rotPath, rotContent, 0600))

	rotLines, err := ReadLogs(logPath, 50, "ERROR", "đánh giá")
	require.NoError(t, err)
	require.Len(t, rotLines, 2)
	assert.Contains(t, rotLines[0], "cũ.docx")
	assert.Contains(t, rotLines[1], "đánh giá.docx")
}

func TestExportDiagnosticZIPAllowlistAndRedaction(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "mount.log")
	confPath := filepath.Join(dir, "rclone.conf")
	zipPath := filepath.Join(dir, "diag.zip")

	require.NoError(t, os.WriteFile(logPath, []byte(
		"{\n  \"nested\": {\n    \"access_token\": \"secret_access_999\",\n    \"refresh_token\": \"secret_refresh_888\"\n  }\n}\n",
	), 0600))
	require.NoError(t, os.WriteFile(confPath, []byte("[onedrive]\ntoken = should_never_be_included\n"), 0600))

	state := []byte(`{"mounts":[{"id":"x"}],"client_secret":"topsecret_value"}`)
	err := ExportDiagnosticZIP(zipPath, []string{logPath, confPath}, state)
	require.NoError(t, err)

	zr, err := zip.OpenReader(zipPath)
	require.NoError(t, err)
	defer func() { _ = zr.Close() }()

	var names []string
	for _, f := range zr.File {
		names = append(names, f.Name)
		rc, err := f.Open()
		require.NoError(t, err)
		b, err := io.ReadAll(rc)
		_ = rc.Close()
		require.NoError(t, err)
		assert.NotContains(t, string(b), "secret_access_999")
		assert.NotContains(t, string(b), "secret_refresh_888")
		assert.NotContains(t, string(b), "topsecret_value")
	}
	assert.ElementsMatch(t, []string{"state.json", "logs/mount.log"}, names)
}

func TestConfigValidationAndBuildArgs(t *testing.T) {
	cfg := &Config{
		Version: 1,
		Manager: ManagerConfig{
			ListenAddr:     "127.0.0.1:5588",
			RCHtpasswdPath: `C:\winmgr\rc.htpasswd`,
		},
		Mounts: []MountConfig{{
			ID:                "y",
			Remote:            "emc-va:",
			DriveLetter:       "Y:",
			RCAddr:            "127.0.0.1:5573",
			WriteBackMaxTries: 10,
			RecycleBin:        true,
			LogUTF8BOM:        true,
		}},
	}
	require.NoError(t, cfg.Validate())

	args, err := BuildMountArgs(cfg.Mounts[0], cfg.Manager, `C:\rclone\rclone.conf`, map[string]bool{
		"--vfs-write-back-max-tries": true,
	})
	require.NoError(t, err)
	assert.Contains(t, args, "--rc-htpasswd")
	assert.Contains(t, args, "--vfs-write-back-max-tries")
	assert.NotContains(t, args, "--vfs-recycle-bin")
	assert.NotContains(t, args, "--log-file-utf8-bom")

	cfg.Mounts[0].HardDelete = true
	require.Error(t, cfg.Validate())
}

func TestEnsureDefaultConfigFirstRunAndPreservesExisting(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "nested", "mounts.json")

	createdCfg, created, err := EnsureDefaultConfig(cfgPath)
	require.NoError(t, err)
	assert.True(t, created)
	assert.Equal(t, "127.0.0.1:5588", createdCfg.Manager.ListenAddr)
	assert.Empty(t, createdCfg.Mounts)

	// Re-loading preserves the existing file and reports created=false.
	loadedCfg, created2, err := EnsureDefaultConfig(cfgPath)
	require.NoError(t, err)
	assert.False(t, created2)
	assert.Equal(t, createdCfg.Version, loadedCfg.Version)
	assert.Equal(t, createdCfg.Manager.RCHtpasswdPath, loadedCfg.Manager.RCHtpasswdPath)
}
