package log

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/rclone/rclone/fs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOpenLogFileWriterUTF8BOMPlainAndAppend(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "plain.log")

	opt := Options{
		File:    logPath,
		MaxSize: fs.SizeSuffix(-1),
		UTF8BOM: true,
	}
	w, err := openLogFileWriter(&opt, false)
	require.NoError(t, err)
	if c, ok := w.(io.Closer); ok {
		defer func() { _ = c.Close() }()
	}

	_, err = w.Write([]byte("Dòng tiếng Việt 1\n"))
	require.NoError(t, err)
	_, err = w.Write([]byte("Dòng tiếng Việt 2\n"))
	require.NoError(t, err)

	// Re-opening existing non-empty file must not insert a duplicate BOM.
	w2, err := openLogFileWriter(&opt, false)
	require.NoError(t, err)
	if c, ok := w2.(io.Closer); ok {
		defer func() { _ = c.Close() }()
	}
	_, err = w2.Write([]byte("Dòng tiếng Việt 3\n"))
	require.NoError(t, err)

	raw, err := os.ReadFile(logPath)
	require.NoError(t, err)
	assert.True(t, bytes.HasPrefix(raw, utf8BOMBytes))
	assert.Equal(t, 1, bytes.Count(raw, utf8BOMBytes))
	assert.Contains(t, string(raw), "Dòng tiếng Việt 3")
}

func TestOpenLogFileWriterUTF8BOMRotationAndJSONSkip(t *testing.T) {
	dir := t.TempDir()
	rotPath := filepath.Join(dir, "rotated.log")

	opt := Options{
		File:       rotPath,
		MaxSize:    fs.Mebi,
		MaxBackups: 2,
		UTF8BOM:    true,
	}
	w, err := openLogFileWriter(&opt, false)
	require.NoError(t, err)

	bw, ok := w.(*utf8BOMWriter)
	require.True(t, ok)
	defer func() { _ = bw.Close() }()

	_, err = bw.Write([]byte("Dòng đầu tiên\n"))
	require.NoError(t, err)
	raw1, err := os.ReadFile(rotPath)
	require.NoError(t, err)
	assert.True(t, bytes.HasPrefix(raw1, utf8BOMBytes))

	// Simulate rotation and verify new active log file starts with a single BOM.
	require.NoError(t, bw.rotator.Rotate())
	_, err = bw.Write([]byte("Sau khi rotate\n"))
	require.NoError(t, err)

	raw2, err := os.ReadFile(rotPath)
	require.NoError(t, err)
	assert.True(t, bytes.HasPrefix(raw2, utf8BOMBytes))
	assert.Equal(t, 1, bytes.Count(raw2, utf8BOMBytes))
	assert.Equal(t, "Sau khi rotate\n", string(bytes.TrimPrefix(raw2, utf8BOMBytes)))

	// JSON log must never write UTF-8 BOM.
	jsonPath := filepath.Join(dir, "json.log")
	jsonOpt := Options{
		File:    jsonPath,
		MaxSize: fs.SizeSuffix(-1),
		Format:  logFormatJSON,
		UTF8BOM: true,
	}
	jw, err := openLogFileWriter(&jsonOpt, true)
	require.NoError(t, err)
	if c, ok := jw.(io.Closer); ok {
		defer func() { _ = c.Close() }()
	}
	_, err = jw.Write([]byte("{\"msg\":\"ok\"}\n"))
	require.NoError(t, err)

	rawJSON, err := os.ReadFile(jsonPath)
	require.NoError(t, err)
	assert.False(t, bytes.HasPrefix(rawJSON, utf8BOMBytes))
}
