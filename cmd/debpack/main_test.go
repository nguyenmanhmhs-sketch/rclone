package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildDebianPackageStructure(t *testing.T) {
	deb, err := BuildDebianPackage("1.0.0", []byte("winmgr-elf"), []byte("rclone-elf"), []byte("png-icon"), time.Unix(1700000000, 0).UTC())
	require.NoError(t, err)
	require.True(t, bytes.HasPrefix(deb, []byte("!<arch>\n")))

	// Parse the 3 ar members and verify Debian 2.0 format + data.tar.gz contents.
	pos := 8
	members := make(map[string][]byte)
	for pos+60 <= len(deb) {
		hdr := string(deb[pos : pos+60])
		pos += 60
		name := strings.TrimSpace(hdr[0:16])
		sizeStr := strings.TrimSpace(hdr[48:58])
		size, pErr := strconv.Atoi(sizeStr)
		require.NoError(t, pErr)
		members[name] = deb[pos : pos+size]
		pos += size
		if size%2 != 0 {
			pos++
		}
	}

	assert.Equal(t, "2.0\n", string(members["debian-binary"]))
	require.NotEmpty(t, members["control.tar.gz"])
	require.NotEmpty(t, members["data.tar.gz"])

	gr, err := gzip.NewReader(bytes.NewReader(members["data.tar.gz"]))
	require.NoError(t, err)
	tr := tar.NewReader(gr)
	var paths []string
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		require.NoError(t, err)
		paths = append(paths, h.Name)
	}
	assert.Contains(t, paths, "./usr/lib/rclone-cloud-drive/rclone-cloud-drive")
	assert.Contains(t, paths, "./usr/lib/rclone-cloud-drive/rclone")
	assert.Contains(t, paths, "./usr/share/applications/rclone-cloud-drive.desktop")
	assert.Contains(t, paths, "./etc/xdg/autostart/rclone-cloud-drive.desktop")
}
