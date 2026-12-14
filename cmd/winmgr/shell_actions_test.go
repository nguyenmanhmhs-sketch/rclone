package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildShareLinkArgs(t *testing.T) {
	base, withExp, eff := buildShareLinkArgs("onedrive:VA/test.docx", "view", "anonymous", "", "")
	assert.Equal(t, "7d", eff)
	assert.Contains(t, base, "--onedrive-link-web-url")
	assert.Contains(t, base, "anonymous")
	assert.Contains(t, withExp, "--expire")
	assert.Contains(t, withExp, "7d")

	baseOrg, withExpOrg, effOrg := buildShareLinkArgs("emc-va:Docs/a.pdf", "edit", "organization", "", `C:\conf\rclone.conf`)
	assert.Empty(t, effOrg)
	assert.NotContains(t, baseOrg, "--expire")
	assert.Equal(t, baseOrg, withExpOrg)
	assert.Contains(t, baseOrg, "--config")
	assert.Contains(t, baseOrg, "--onedrive-link-web-url")
	assert.Contains(t, baseOrg, "edit")
}

func TestResolveMountForLocalPath(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "mounts.json")
	raw := `{
		"version": 1,
		"manager": { "listen_addr": "127.0.0.1:5588" },
		"mounts": [
			{ "id": "x", "remote": "onedrive:", "drive_letter": "X:", "rc_addr": "127.0.0.1:5572" },
			{ "id": "y", "remote": "emc-va:", "drive_letter": "Y:", "rc_addr": "127.0.0.1:5573" }
		]
	}`
	require.NoError(t, os.WriteFile(cfgPath, []byte(raw), 0600))

	// Using a missing path must return an error.
	_, _, _, err := resolveMountForLocalPath(cfgPath, filepath.Join(tmp, "missing.txt"))
	require.Error(t, err)

	// Non-mount local drive path must be rejected cleanly.
	sample := filepath.Join(tmp, "sample.txt")
	require.NoError(t, os.WriteFile(sample, []byte("ok"), 0600))
	_, _, _, err = resolveMountForLocalPath(cfgPath, sample)
	require.Error(t, err)
}
