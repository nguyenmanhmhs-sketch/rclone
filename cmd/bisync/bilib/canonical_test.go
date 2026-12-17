package bilib

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/rclone/rclone/fs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stubFs struct {
	fs.Fs
	name string
	root string
}

func (s stubFs) Name() string { return s.name }
func (s stubFs) Root() string { return s.root }

func TestTruncateSessionNamePreservesShortNames(t *testing.T) {
	short := "local_C__sync..onedrive_work"
	assert.Equal(t, short, truncateSessionName(`C:\Users\u\AppData\Local\rclone\bisync`, short, 200, 232))
}

func TestTruncateSessionNameComponentAndWindowsPathLimits(t *testing.T) {
	long := strings.Repeat("a", 150) + ".." + strings.Repeat("b", 150)
	got := truncateSessionName(`C:\bisync`, long, 200, 0)
	assert.LessOrEqual(t, len(got), 200)
	assert.Equal(t, got, truncateSessionName(`C:\bisync`, long, 200, 0), "truncation must be deterministic")

	diff := strings.Repeat("a", 150) + ".." + strings.Repeat("b", 149) + "c"
	assert.NotEqual(t, got, truncateSessionName(`C:\bisync`, diff, 200, 0), "hash suffix must distinguish long tails")

	// Windows MAX_PATH budget: workDir + "/" + name <= 241 so + ".path1.lst-dry-new" (18 chars) stays < 260.
	winWorkDir := `C:\Users\SomeUserName\AppData\Local\rclone\bisync`
	winName := truncateSessionName(winWorkDir, long, 220, 241)
	full := filepath.Join(winWorkDir, winName) + ".path1.lst-dry-new"
	assert.Less(t, utf16Len(full), 260)

	// Deep workDir falls back to 16-char hash without panicking.
	deepWorkDir := strings.Repeat(`C:\deep\`, 32)
	assert.Len(t, truncateSessionName(deepWorkDir, long, 220, 241), 16)
}

func TestTruncateSessionNamePreservesUTF8Boundaries(t *testing.T) {
	viet := strings.Repeat("tieng_viet_có_dấu_", 20)
	got := truncateSessionName(`C:\bisync`, viet, 60, 0)
	assert.LessOrEqual(t, len(got), 60)
	assert.True(t, utf8.ValidString(got))

	emoji := strings.Repeat("folder_😀_tiếng_việt_", 15)
	gotEmoji := truncateSessionName(`C:\bisync`, emoji, 60, 241)
	assert.LessOrEqual(t, len(gotEmoji), 60)
	assert.True(t, utf8.ValidString(gotEmoji))
	assert.Equal(t, 4, utf16Len("a😀b"))

	for _, maxB := range []int{0, 1, 2, 3} {
		p := sliceUTF8Prefix("😀abc", maxB)
		assert.LessOrEqual(t, len(p), maxB)
		assert.True(t, utf8.ValidString(p))
	}
}

func TestBasePathLongRemoteFitsWindowsLimit(t *testing.T) {
	workDir := t.TempDir()
	longSub := strings.Repeat("folder_segment_", 18)
	f1 := stubFs{name: "local", root: filepath.Join(workDir, longSub)}
	f2 := stubFs{name: "sharepoint", root: "Shared Documents/" + longSub}

	base := BasePath(context.Background(), workDir, f1, f2)
	assert.NotEmpty(t, base)
	assert.Less(t, len(filepath.Base(base)+".path1.lst-dry-new"), 255)
	if runtime.GOOS == "windows" {
		assert.Less(t, utf16Len(base+".path1.lst-dry-new"), 260)
	}
	for _, suf := range []string{".path1.lst-dry-new", ".lck"} {
		p := base + suf
		require.NoError(t, os.WriteFile(p, []byte("ok"), 0600))
		require.NoError(t, os.Remove(p))
	}
}
