package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/rclone/rclone/fs/config/obscure"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRcloneConfStoreCRUDSafeAndPreservesOthers(t *testing.T) {
	dir := t.TempDir()
	confPath := filepath.Join(dir, "rclone.conf")

	initial := `[gdrive]
type = drive
scope = drive
token = {"access_token":"abc"}

[onedrive]
type = onedrive
drive_id = drive-123
drive_type = business
token = {"access_token":"old-tok","refresh_token":"old-ref"}
`
	require.NoError(t, os.WriteFile(confPath, []byte(initial), 0600))

	store := NewRcloneConfStore(confPath, "")
	remotes, err := store.ListOneDriveRemotes()
	require.NoError(t, err)
	require.Len(t, remotes, 1)
	assert.Equal(t, "onedrive", remotes[0].Name)
	assert.Equal(t, "drive-123", remotes[0].DriveID)
	assert.Equal(t, "business", remotes[0].DriveType)

	// Upsert a new SharePoint remote and update token on existing remote.
	require.NoError(t, store.UpsertOneDriveRemote(RcloneOneDriveRemote{
		Name:         "sp_team",
		DriveID:      "sp-drive-999",
		DriveType:    "documentLibrary",
		RootFolderID: "folder-abc",
		TokenJSON:    `{"access_token":"sp-tok","refresh_token":"sp-ref"}`,
	}))
	require.NoError(t, store.UpdateRemoteToken("onedrive:", `{"access_token":"new-tok","refresh_token":"new-ref"}`))

	remotes, err = store.ListOneDriveRemotes()
	require.NoError(t, err)
	require.Len(t, remotes, 2)

	gotOD, err := store.GetRemote("onedrive")
	require.NoError(t, err)
	assert.Contains(t, gotOD.TokenJSON, `"new-tok"`)

	gotSP, err := store.GetRemote("sp_team:")
	require.NoError(t, err)
	assert.Equal(t, "documentLibrary", gotSP.DriveType)
	assert.Equal(t, "folder-abc", gotSP.RootFolderID)

	// Delete sp_team and confirm [gdrive] stays completely untouched.
	require.NoError(t, store.DeleteRemote("sp_team"))
	assert.False(t, store.HasRemote("sp_team"))
	assert.True(t, store.HasRemote("gdrive"))

	raw, err := os.ReadFile(confPath)
	require.NoError(t, err)
	assert.Contains(t, string(raw), "[gdrive]")
	assert.NotContains(t, string(raw), "[sp_team]")
}

func TestRcloneConfStoreRejectsEncryptedConfig(t *testing.T) {
	dir := t.TempDir()
	confPath := filepath.Join(dir, "rclone.conf")
	encContent := "# Encrypted rclone configuration File\n\nRCLONE_ENCRYPT_V0:\nYWJjZGVm\n"
	require.NoError(t, os.WriteFile(confPath, []byte(encContent), 0600))

	store := NewRcloneConfStore(confPath, "")
	_, err := store.ListOneDriveRemotes()
	assert.ErrorIs(t, err, ErrEncryptedRcloneConf)

	err = store.UpsertOneDriveRemote(RcloneOneDriveRemote{
		Name:      "x",
		TokenJSON: `{"access_token":"a"}`,
	})
	assert.ErrorIs(t, err, ErrEncryptedRcloneConf)
}

func TestRcloneConfStoreMegaCRUDAndObscuredPassword(t *testing.T) {
	dir := t.TempDir()
	confPath := filepath.Join(dir, "rclone.conf")
	store := NewRcloneConfStore(confPath, "")

	require.NoError(t, store.UpsertMegaRemote(RcloneMegaRemote{
		Name:      "mega_personal",
		User:      "user@mega.test",
		PassPlain: "SuperSecret!123",
		TwoFA:     "123456",
		UseHTTPS:  true,
	}))

	raw, err := os.ReadFile(confPath)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "SuperSecret!123")
	assert.Contains(t, string(raw), "type = mega")
	assert.Contains(t, string(raw), "use_https = true")
	assert.Contains(t, string(raw), "2fa = 123456")

	megas, err := store.ListMegaRemotes()
	require.NoError(t, err)
	require.Len(t, megas, 1)
	assert.Equal(t, "mega_personal", megas[0].Name)
	assert.Equal(t, "user@mega.test", megas[0].User)
	assert.True(t, megas[0].UseHTTPS)

	revealed, err := obscure.Reveal(megas[0].PassObscure)
	require.NoError(t, err)
	assert.Equal(t, "SuperSecret!123", revealed)

	require.NoError(t, store.ClearMegaTwoFA("mega_personal:"))
	megasAfter, err := store.ListMegaRemotes()
	require.NoError(t, err)
	require.Len(t, megasAfter, 1)
	assert.Empty(t, megasAfter[0].TwoFA)
}
