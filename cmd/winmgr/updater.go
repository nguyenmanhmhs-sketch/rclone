package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	// appReleaseVersion is stamped at release build time via -ldflags "-X main.appReleaseVersion=v1.0.0".
	appReleaseVersion = "v1.0.0"
	appUpdateRepo     = "nguyenmanhmhs-sketch/rclone"
)

type ghReleaseAsset struct {
	Name               string `json:"name"`
	Size               int64  `json:"size"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

type ghReleasePayload struct {
	TagName     string           `json:"tag_name"`
	Name        string           `json:"name"`
	Body        string           `json:"body"`
	Draft       bool             `json:"draft"`
	Prerelease  bool             `json:"prerelease"`
	PublishedAt string           `json:"published_at"`
	HTMLURL     string           `json:"html_url"`
	Assets      []ghReleaseAsset `json:"assets"`
}

// UpdateStatus describes the latest release check and download/apply state for the UI.
type UpdateStatus struct {
	OS             string `json:"os"`
	CurrentVersion string `json:"currentVersion"`
	LatestVersion  string `json:"latestVersion,omitempty"`
	HasUpdate      bool   `json:"hasUpdate"`
	ReleaseName    string `json:"releaseName,omitempty"`
	Notes          string `json:"notes,omitempty"`
	PublishedAt    string `json:"publishedAt,omitempty"`
	ReleaseURL     string `json:"releaseUrl,omitempty"`
	AssetName      string `json:"assetName,omitempty"`
	AssetURL       string `json:"assetUrl,omitempty"`
	AssetSize      int64  `json:"assetSize,omitempty"`
	SumsURL        string `json:"sumsUrl,omitempty"`
	Status         string `json:"status"` // idle, checking, available, upto_date, downloading, verifying, applying, applied, error
	Progress       int    `json:"progress"`
	Error          string `json:"error,omitempty"`
	CheckedAt      string `json:"checkedAt,omitempty"`
}

// UpdateManager checks GitHub Releases for newer installers, verifies SHA256, and triggers upgrades.
type UpdateManager struct {
	mu          sync.RWMutex
	httpCli     *http.Client
	apiBaseURL  string
	repo        string
	currentVer  string
	goos        string
	cacheTTL    time.Duration
	lastChecked time.Time
	status      UpdateStatus
	applying    bool
	onChange    func()
	applyFn     func(installerPath string) error
	busyCheckFn func(ctx context.Context) (bool, string)
}

// NewUpdateManager constructs an UpdateManager using official GitHub Releases API.
func NewUpdateManager(onChange func()) *UpdateManager {
	return &UpdateManager{
		httpCli:    &http.Client{Timeout: 30 * time.Second},
		apiBaseURL: "https://api.github.com",
		repo:       appUpdateRepo,
		currentVer: appReleaseVersion,
		goos:       runtime.GOOS,
		cacheTTL:   2 * time.Hour,
		status: UpdateStatus{
			OS:             runtime.GOOS,
			CurrentVersion: appReleaseVersion,
			Status:         "idle",
		},
		onChange: onChange,
		applyFn:  launchDownloadedUpdater,
	}
}

// Snapshot returns a thread-safe copy of current UpdateStatus.
func (u *UpdateManager) Snapshot() UpdateStatus {
	u.mu.RLock()
	defer u.mu.RUnlock()
	return u.status
}

func (u *UpdateManager) emitChange() {
	if u.onChange != nil {
		u.onChange()
	}
}

// Check queries GitHub Releases latest endpoint (honoring cacheTTL unless force is true).
func (u *UpdateManager) Check(ctx context.Context, force bool) UpdateStatus {
	u.mu.Lock()
	if !force && !u.lastChecked.IsZero() && time.Since(u.lastChecked) < u.cacheTTL && u.status.Status != "error" {
		snap := u.status
		u.mu.Unlock()
		return snap
	}
	if u.applying {
		snap := u.status
		u.mu.Unlock()
		return snap
	}
	u.status.Status = "checking"
	u.status.Error = ""
	u.mu.Unlock()

	relURL := fmt.Sprintf("%s/repos/%s/releases/latest", strings.TrimRight(u.apiBaseURL, "/"), u.repo)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, relURL, nil)
	if err != nil {
		return u.setCheckError(err.Error())
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "rClone-Cloud-Drive/"+u.currentVer)

	resp, err := u.httpCli.Do(req)
	if err != nil {
		return u.setCheckError("Không kết nối được GitHub Releases: " + err.Error())
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusNotFound {
		u.mu.Lock()
		u.lastChecked = time.Now()
		u.status.HasUpdate = false
		u.status.Status = "upto_date"
		u.status.CheckedAt = time.Now().UTC().Format(time.RFC3339)
		snap := u.status
		u.mu.Unlock()
		u.emitChange()
		return snap
	}
	if resp.StatusCode != http.StatusOK {
		return u.setCheckError(fmt.Sprintf("GitHub trả mã HTTP %d", resp.StatusCode))
	}

	var rel ghReleasePayload
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&rel); err != nil {
		return u.setCheckError("Lỗi đọc dữ liệu phát hành: " + err.Error())
	}

	instAsset, sumsAsset := selectReleaseAsset(rel.Assets, u.goos)
	if instAsset != nil && !isAllowedReleaseURL(instAsset.BrowserDownloadURL, u.apiBaseURL) {
		instAsset = nil
	}
	if sumsAsset != nil && !isAllowedReleaseURL(sumsAsset.BrowserDownloadURL, u.apiBaseURL) {
		sumsAsset = nil
	}

	newer := compareSemVer(rel.TagName, u.currentVer) > 0 && instAsset != nil && !rel.Draft

	u.mu.Lock()
	u.lastChecked = time.Now()
	u.status.LatestVersion = strings.TrimSpace(rel.TagName)
	u.status.ReleaseName = strings.TrimSpace(rel.Name)
	u.status.Notes = strings.TrimSpace(rel.Body)
	u.status.PublishedAt = rel.PublishedAt
	if isAllowedReleaseURL(rel.HTMLURL, u.apiBaseURL) {
		u.status.ReleaseURL = rel.HTMLURL
	}
	u.status.HasUpdate = newer
	if instAsset != nil {
		u.status.AssetName = instAsset.Name
		u.status.AssetURL = instAsset.BrowserDownloadURL
		u.status.AssetSize = instAsset.Size
	} else {
		u.status.AssetName = ""
		u.status.AssetURL = ""
		u.status.AssetSize = 0
	}
	if sumsAsset != nil {
		u.status.SumsURL = sumsAsset.BrowserDownloadURL
	} else {
		u.status.SumsURL = ""
	}
	u.status.CheckedAt = time.Now().UTC().Format(time.RFC3339)
	if newer {
		u.status.Status = "available"
	} else {
		u.status.Status = "upto_date"
	}
	u.status.Error = ""
	snap := u.status
	u.mu.Unlock()
	u.emitChange()
	return snap
}

func (u *UpdateManager) setCheckError(msg string) UpdateStatus {
	u.mu.Lock()
	u.status.Status = "error"
	u.status.Error = msg
	u.status.CheckedAt = time.Now().UTC().Format(time.RFC3339)
	snap := u.status
	u.mu.Unlock()
	u.emitChange()
	return snap
}

// SetBusyCheck registers a callback checked before applying an in-app upgrade.
func (u *UpdateManager) SetBusyCheck(fn func(ctx context.Context) (bool, string)) {
	u.mu.Lock()
	u.busyCheckFn = fn
	u.mu.Unlock()
}

// StartApply checks for updates if needed, downloads the verified installer, and triggers upgrade in background.
func (u *UpdateManager) StartApply(ctx context.Context) (UpdateStatus, error) {
	u.mu.RLock()
	busyFn := u.busyCheckFn
	u.mu.RUnlock()
	if busyFn != nil {
		if busy, reason := busyFn(ctx); busy {
			u.mu.RLock()
			snap := u.status
			u.mu.RUnlock()
			return snap, fmt.Errorf("không thể cập nhật lúc này (%s); vui lòng đóng tệp và chờ đồng bộ xong", reason)
		}
	}

	u.mu.Lock()
	if u.applying {
		snap := u.status
		u.mu.Unlock()
		return snap, nil
	}
	hasUpdate := u.status.HasUpdate && u.status.AssetURL != ""
	u.mu.Unlock()

	if !hasUpdate {
		snap := u.Check(ctx, true)
		if !snap.HasUpdate || snap.AssetURL == "" {
			if snap.Error != "" {
				return snap, errors.New(snap.Error)
			}
			return snap, errors.New("bạn đang sử dụng phiên bản mới nhất")
		}
	}

	u.mu.Lock()
	if u.applying {
		snap := u.status
		u.mu.Unlock()
		return snap, nil
	}
	u.applying = true
	u.status.Status = "downloading"
	u.status.Progress = 0
	u.status.Error = ""
	assetName := u.status.AssetName
	assetURL := u.status.AssetURL
	assetSize := u.status.AssetSize
	sumsURL := u.status.SumsURL
	snap := u.status
	u.mu.Unlock()
	u.emitChange()

	go func() {
		defer func() {
			u.mu.Lock()
			u.applying = false
			u.mu.Unlock()
		}()
		u.downloadVerifyAndRun(assetName, assetURL, assetSize, sumsURL)
	}()

	return snap, nil
}

func (u *UpdateManager) downloadVerifyAndRun(assetName, assetURL string, expectedSize int64, sumsURL string) {
	if !isAllowedReleaseURL(assetURL, u.apiBaseURL) {
		u.setCheckError("đường dẫn tải bản cập nhật không hợp lệ")
		return
	}

	tmpDir, err := os.MkdirTemp("", "rclone-clouddrive-upd-*")
	if err != nil {
		u.setCheckError(err.Error())
		return
	}
	safeName := filepath.Base(assetName)
	if safeName == "" || safeName == "." || safeName == ".." {
		u.setCheckError("tên tệp cập nhật không hợp lệ")
		return
	}
	dstPath := filepath.Join(tmpDir, safeName)

	dlCli := &http.Client{Timeout: 10 * time.Minute}
	req, err := http.NewRequest(http.MethodGet, assetURL, nil)
	if err != nil {
		u.setCheckError(err.Error())
		return
	}
	req.Header.Set("User-Agent", "rClone-Cloud-Drive/"+u.currentVer)
	resp, err := dlCli.Do(req)
	if err != nil {
		u.setCheckError("Tải bản cập nhật thất bại: " + err.Error())
		return
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		u.setCheckError(fmt.Sprintf("Tải bản cập nhật thất bại (HTTP %d)", resp.StatusCode))
		return
	}

	total := resp.ContentLength
	if total <= 0 {
		total = expectedSize
	}
	outFile, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755)
	if err != nil {
		u.setCheckError(err.Error())
		return
	}

	hasher := sha256.New()
	mw := io.MultiWriter(outFile, hasher)
	buf := make([]byte, 64*1024)
	var written int64
	lastPct := -1
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			if _, wErr := mw.Write(buf[:n]); wErr != nil {
				_ = outFile.Close()
				u.setCheckError(wErr.Error())
				return
			}
			written += int64(n)
			if total > 0 {
				pct := int((written * 100) / total)
				if pct > 100 {
					pct = 100
				}
				if pct-lastPct >= 5 || pct == 100 {
					lastPct = pct
					u.mu.Lock()
					u.status.Progress = pct
					u.mu.Unlock()
					u.emitChange()
				}
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			_ = outFile.Close()
			u.setCheckError("Lỗi mạng khi tải bản cập nhật: " + readErr.Error())
			return
		}
	}
	if err := outFile.Close(); err != nil {
		u.setCheckError(err.Error())
		return
	}

	if sumsURL != "" && isAllowedReleaseURL(sumsURL, u.apiBaseURL) {
		u.mu.Lock()
		u.status.Status = "verifying"
		u.status.Progress = 100
		u.mu.Unlock()
		u.emitChange()

		gotSum := hex.EncodeToString(hasher.Sum(nil))
		if err := u.verifyDownloadedChecksum(dlCli, sumsURL, safeName, gotSum); err != nil {
			_ = os.RemoveAll(tmpDir)
			u.setCheckError(err.Error())
			return
		}
	}

	u.mu.Lock()
	u.status.Status = "applying"
	u.status.Progress = 100
	u.mu.Unlock()
	u.emitChange()

	if err := u.applyFn(dstPath); err != nil {
		u.setCheckError("Không thể khởi chạy bộ cài cập nhật: " + err.Error())
		return
	}

	u.mu.Lock()
	u.status.Status = "applied"
	u.status.Error = ""
	u.mu.Unlock()
	u.emitChange()
}

func (u *UpdateManager) verifyDownloadedChecksum(cli *http.Client, sumsURL, fileName, gotHex string) error {
	req, err := http.NewRequest(http.MethodGet, sumsURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "rClone-Cloud-Drive/"+u.currentVer)
	resp, err := cli.Do(req)
	if err != nil {
		return fmt.Errorf("không kiểm tra được SHA256SUMS.txt: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("tải SHA256SUMS.txt thất bại (HTTP %d)", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if err != nil {
		return err
	}
	wantHex, ok := parseSHA256Sums(string(raw), fileName)
	if !ok {
		return fmt.Errorf("SHA256SUMS.txt không chứa mã băm cho %s", fileName)
	}
	if !strings.EqualFold(wantHex, gotHex) {
		return fmt.Errorf("tệp tải về không khớp SHA256 (%s != %s)", gotHex, wantHex)
	}
	return nil
}

func selectReleaseAsset(assets []ghReleaseAsset, goos string) (installer *ghReleaseAsset, sums *ghReleaseAsset) {
	var fallback *ghReleaseAsset
	for i := range assets {
		a := &assets[i]
		lower := strings.ToLower(a.Name)
		if lower == "sha256sums.txt" {
			sums = a
			continue
		}
		switch goos {
		case "windows":
			if strings.HasSuffix(lower, "setup.exe") {
				installer = a
			} else if fallback == nil && strings.HasSuffix(lower, ".exe") && !strings.Contains(lower, "uninstall") {
				fallback = a
			}
		case "linux":
			if strings.HasSuffix(lower, "_amd64.deb") {
				installer = a
			} else if fallback == nil && strings.HasSuffix(lower, ".deb") {
				fallback = a
			}
		}
	}
	if installer == nil {
		installer = fallback
	}
	return installer, sums
}

func isAllowedReleaseURL(raw, apiBaseURL string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return false
	}
	if baseURL, bErr := url.Parse(apiBaseURL); bErr == nil && baseURL.Host != "" && strings.EqualFold(u.Host, baseURL.Host) {
		// Allow matching apiBaseURL host for unit tests running against httptest.
		return strings.EqualFold(u.Scheme, "https") || strings.HasPrefix(baseURL.Host, "127.0.0.1:") || strings.HasPrefix(baseURL.Host, "localhost:")
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	switch host {
	case "github.com", "api.github.com", "objects.githubusercontent.com", "release-assets.githubusercontent.com":
		return true
	default:
		return false
	}
}

func normalizeAssetNameForHash(name string) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(filepath.Base(name))), " ", ".")
}

func parseSHA256Sums(content, targetFile string) (string, bool) {
	wantNorm := normalizeAssetNameForHash(targetFile)
	for _, rawLine := range strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(rawLine)
		if len(line) < 66 {
			continue
		}
		hexPart := line[:64]
		if _, err := hex.DecodeString(hexPart); err != nil {
			continue
		}
		if line[64] != ' ' && line[64] != '\t' {
			continue
		}
		name := strings.TrimSpace(line[64:])
		name = strings.TrimPrefix(name, "*")
		name = filepath.Base(name)
		if strings.EqualFold(name, targetFile) || normalizeAssetNameForHash(name) == wantNorm {
			return strings.ToLower(hexPart), true
		}
	}
	return "", false
}

func compareSemVer(a, b string) int {
	pa, preA := parseSemVer(a)
	pb, preB := parseSemVer(b)
	for i := range 3 {
		if pa[i] > pb[i] {
			return 1
		}
		if pa[i] < pb[i] {
			return -1
		}
	}
	if preA == preB {
		return 0
	}
	if preA == "" && preB != "" {
		return 1
	}
	if preA != "" && preB == "" {
		return -1
	}
	return strings.Compare(preA, preB)
}

func parseSemVer(raw string) ([3]int, string) {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(strings.TrimPrefix(s, "v"), "V")
	pre := ""
	if idx := strings.IndexAny(s, "-+"); idx >= 0 {
		pre = s[idx:]
		s = s[:idx]
	}
	var out [3]int
	parts := strings.Split(s, ".")
	for i := 0; i < len(parts) && i < 3; i++ {
		n, err := strconv.Atoi(parts[i])
		if err == nil && n >= 0 {
			out[i] = n
		}
	}
	return out, pre
}
