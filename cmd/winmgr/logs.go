package main

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

var redactPatterns = []struct {
	re   *regexp.Regexp
	repl string
}{
	// Run specific token/URL formats before generic key=value patterns so "Authorization: Bearer <tok>" scrubs the token too.
	{regexp.MustCompile(`(?i)(Bearer\s+)[A-Za-z0-9\-._~+/]+=*`), `$1[REDACTED]`},
	{regexp.MustCompile(`(?i)https?://[^\s"']*upload[^\s"']*`), `[REDACTED_UPLOAD_URL]`},
	{regexp.MustCompile(`(?i)((?:tempauth|sig|code|access_token|refresh_token|client_secret)=)([^&\s"']+)`), `$1[REDACTED]`},
	{regexp.MustCompile(`(?i)("?(?:access_token|refresh_token|id_token|client_secret|password|pass|secret|cookie|set-cookie|authorization|uploadurl|upload_url|token)"?\s*[:=]\s*)"[^"]*"`), `$1"[REDACTED]"`},
	{regexp.MustCompile(`(?i)("?(?:access_token|refresh_token|id_token|client_secret|password|pass|secret|cookie|set-cookie|authorization|uploadurl|upload_url)"?\s*[:=]\s*)([^\s,;}\]]+)`), `$1[REDACTED]`},
}

var (
	residualBearerRe   = regexp.MustCompile(`(?i)Bearer\s+([A-Za-z0-9\-._~+/=]{8,})`)
	residualJSONSecRe  = regexp.MustCompile(`(?i)"(access_token|refresh_token|client_secret)"\s*:\s*"([^"]+)"`)
	residualQuerySecRe = regexp.MustCompile(`(?i)(?:tempauth|sig)=([^&\s"'\[]+)`)
)

// RedactSensitive strips tokens, secrets, cookies, authorization headers, and upload URLs.
func RedactSensitive(input string) string {
	out := input
	for _, p := range redactPatterns {
		out = p.re.ReplaceAllString(out, p.repl)
	}
	return out
}

func containsUnredactedSecret(content string) bool {
	for _, m := range residualBearerRe.FindAllStringSubmatch(content, -1) {
		if m[1] != "[REDACTED]" {
			return true
		}
	}
	for _, m := range residualJSONSecRe.FindAllStringSubmatch(content, -1) {
		if m[2] != "[REDACTED]" {
			return true
		}
	}
	for _, m := range residualQuerySecRe.FindAllStringSubmatch(content, -1) {
		if m[1] != "[REDACTED]" {
			return true
		}
	}
	return false
}

// ResolveLogFiles returns existing rotated .log siblings oldest-first followed by the active logPath.
func ResolveLogFiles(logPath string) []string {
	dir := filepath.Dir(logPath)
	base := filepath.Base(logPath)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)

	entries, err := os.ReadDir(dir)
	var rotated []string
	if err == nil && stem != "" {
		prefix := stem + "-"
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			name := e.Name()
			if name == base {
				continue
			}
			if strings.HasPrefix(name, prefix) && strings.EqualFold(filepath.Ext(name), ".log") {
				rotated = append(rotated, filepath.Join(dir, name))
			}
		}
		sort.Strings(rotated)
	}
	if _, err := os.Stat(logPath); err == nil {
		rotated = append(rotated, logPath)
	}
	return rotated
}

// ReadLogs reads UTF-8 log lines across rotated segments (stripping optional BOM), filters by level/query, and redacts secrets.
func ReadLogs(logPath string, maxLines int, levelFilter, query string) ([]string, error) {
	if maxLines <= 0 {
		maxLines = 200
	}
	files := ResolveLogFiles(logPath)
	if len(files) == 0 {
		return nil, os.ErrNotExist
	}

	wantLevel := strings.ToUpper(strings.TrimSpace(levelFilter))
	wantQuery := strings.ToLower(strings.TrimSpace(query))

	var matched []string
	for _, fpath := range files {
		raw, err := os.ReadFile(fpath)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, err
		}
		raw = bytes.TrimPrefix(raw, utf8BOM)
		lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
		for _, line := range lines {
			if line == "" {
				continue
			}
			if wantLevel != "" && !strings.Contains(strings.ToUpper(line), wantLevel) {
				continue
			}
			if wantQuery != "" && !strings.Contains(strings.ToLower(line), wantQuery) {
				continue
			}
			matched = append(matched, RedactSensitive(line))
		}
	}
	if len(matched) > maxLines {
		matched = matched[len(matched)-maxLines:]
	}
	return matched, nil
}

// ExportDiagnosticZIP creates a redacted diagnostic ZIP using an explicit allowlist and verifies every entry.
func ExportDiagnosticZIP(outPath string, allowedLogPaths []string, stateJSON []byte) error {
	tmpFile, err := os.CreateTemp(filepath.Dir(outPath), "diag-*.zip.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	zw := zip.NewWriter(tmpFile)

	redactedState := RedactSensitive(string(stateJSON))
	if err := writeZIPEntry(zw, "state.json", []byte(redactedState)); err != nil {
		_ = zw.Close()
		_ = tmpFile.Close()
		return err
	}

	seenNames := map[string]bool{"state.json": true}
	for _, p := range allowedLogPaths {
		base := filepath.Base(p)
		if !strings.HasSuffix(strings.ToLower(base), ".log") {
			continue
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			_ = zw.Close()
			_ = tmpFile.Close()
			return err
		}
		raw = bytes.TrimPrefix(raw, utf8BOM)
		name := "logs/" + base
		for idx := 1; seenNames[name]; idx++ {
			name = fmt.Sprintf("logs/%d_%s", idx, base)
		}
		seenNames[name] = true
		redacted := RedactSensitive(string(raw))
		if err := writeZIPEntry(zw, name, []byte(redacted)); err != nil {
			_ = zw.Close()
			_ = tmpFile.Close()
			return err
		}
	}

	if err := zw.Close(); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := tmpFile.Close(); err != nil {
		return err
	}

	if err := verifyZIPRedacted(tmpPath); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, outPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func writeZIPEntry(zw *zip.Writer, name string, data []byte) error {
	w, err := zw.Create(name)
	if err != nil {
		return err
	}
	_, err = w.Write(data)
	return err
}

func verifyZIPRedacted(zipPath string) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer func() { _ = zr.Close() }()

	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			return err
		}
		data, readErr := io.ReadAll(rc)
		_ = rc.Close()
		if readErr != nil {
			return readErr
		}
		if containsUnredactedSecret(string(data)) {
			return errors.New("diagnostic zip verification failed: unredacted secret pattern detected")
		}
	}
	return nil
}
