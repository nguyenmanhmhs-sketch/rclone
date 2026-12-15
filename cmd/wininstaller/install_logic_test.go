package main

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func makeBundleZipInMemory(entries map[string][]byte) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range entries {
		w, err := zw.Create(name)
		if err != nil {
			return nil, err
		}
		if _, err := w.Write(content); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func TestExtractBundleZipPreservesUserDataAndBlocksTraversal(t *testing.T) {
	bundle, err := makeBundleZipInMemory(map[string][]byte{
		"rclone-winmgr.exe":                 []byte("new-winmgr"),
		"rclone.exe":                        []byte("new-rclone"),
		"rclone.ico":                        []byte("new-ico"),
		"winfsp.msi":                        []byte("msi-bytes"),
		"rClone Cloud Drive Uninstall.exe":  []byte("uninst"),
		"mounts.json":                       []byte("should-never-overwrite"),
	})
	require.NoError(t, err)

	dir := t.TempDir()
	existingMounts := `{"version":9,"mounts":[{"id":"x"}]}`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "mounts.json"), []byte(existingMounts), 0600))

	skip := map[string]bool{
		"winfsp.msi":  true,
		"mounts.json": true,
		"rclone.conf": true,
	}
	written, err := ExtractBundleZip(bytes.NewReader(bundle), int64(len(bundle)), dir, skip)
	require.NoError(t, err)
	assert.Greater(t, written, uint64(0))

	gotMgr, err := os.ReadFile(filepath.Join(dir, "rclone-winmgr.exe"))
	require.NoError(t, err)
	assert.Equal(t, "new-winmgr", string(gotMgr))

	gotMounts, err := os.ReadFile(filepath.Join(dir, "mounts.json"))
	require.NoError(t, err)
	assert.Equal(t, existingMounts, string(gotMounts))

	_, err = os.Stat(filepath.Join(dir, "winfsp.msi"))
	assert.True(t, os.IsNotExist(err))

	msiTmp := filepath.Join(t.TempDir(), "winfsp.msi")
	require.NoError(t, ExtractSingleFileFromZip(bytes.NewReader(bundle), int64(len(bundle)), "winfsp.msi", msiTmp))
	gotMSI, err := os.ReadFile(msiTmp)
	require.NoError(t, err)
	assert.Equal(t, "msi-bytes", string(gotMSI))

	badBundle, err := makeBundleZipInMemory(map[string][]byte{
		"../../evil.exe": []byte("oops"),
	})
	require.NoError(t, err)
	_, err = ExtractBundleZip(bytes.NewReader(badBundle), int64(len(badBundle)), dir, nil)
	require.Error(t, err)
}

func TestBuildExplorerAndUninstallMetadata(t *testing.T) {
	dir := `C:\Users\Demo\AppData\Local\rclone-winmgr`
	verbs := BuildExplorerContextEntries(dir)
	require.Len(t, verbs, 4)
	assert.Equal(t, "RcloneShareView", verbs[0].KeyName)
	assert.Contains(t, verbs[0].Command, "--action share")
	assert.Contains(t, verbs[3].Command, "--action trash")

	info := BuildUninstallRegInfo(dir, 140*1024*1024)
	assert.Equal(t, "rCloneCloudDrive", info.KeyName)
	assert.Equal(t, "rClone Cloud Drive", info.DisplayName)
	assert.Contains(t, info.UninstallString, "--uninstall")
	assert.Equal(t, uint32(140*1024), info.EstimatedSizeKB)
}

func TestEmbeddedBundleStubDoesNotPanic(t *testing.T) {
	// Without build_windows_installer.ps1 packing bundle.zip, embeddedPayloadFS only holds .gitkeep.
	data, err := loadEmbeddedBundle()
	if err == nil {
		assert.NotEmpty(t, data)
	} else {
		assert.ErrorIs(t, err, errNoEmbeddedBundle)
	}
}
