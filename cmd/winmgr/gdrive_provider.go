package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

const (
	defaultGoogleDriveAPIBase = "https://www.googleapis.com/drive/v3"
	googleFolderMimeType      = "application/vnd.google-apps.folder"
	googleShortcutMimeType    = "application/vnd.google-apps.shortcut"
	maxGoogleDriveBodyBytes   = 8 << 20
	maxGoogleListPages        = 20
)

var googleDriveIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,200}$`)

// GoogleDriveUser represents basic Google user metadata returned by drive.about.get.
type GoogleDriveUser struct {
	PermissionID string `json:"permissionId"`
	DisplayName  string `json:"displayName"`
	EmailAddress string `json:"emailAddress"`
}

// GoogleDriveStorageQuota keeps raw Google quota bytes as optional pointers so omitted limits remain distinct from 0.
type GoogleDriveStorageQuota struct {
	Limit             *int64 `json:"limit,omitempty"`
	Usage             *int64 `json:"usage,omitempty"`
	UsageInDrive      *int64 `json:"usageInDrive,omitempty"`
	UsageInDriveTrash *int64 `json:"usageInDriveTrash,omitempty"`
}

// GoogleDriveAbout is the subset of GET /drive/v3/about used for identity and quota display.
type GoogleDriveAbout struct {
	User         GoogleDriveUser         `json:"user"`
	StorageQuota GoogleDriveStorageQuota `json:"storageQuota"`
}

// GoogleSharedDriveItem describes one Google Shared Drive returned by drives.list.
type GoogleSharedDriveItem struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	MountedDrive string `json:"mountedDrive,omitempty"`
	MountID      string `json:"mountId,omitempty"`
}

// GoogleDriveFolderItem describes one subfolder returned by files.list.
type GoogleDriveFolderItem struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	DriveID      string `json:"driveId,omitempty"`
	WebViewLink  string `json:"webViewLink,omitempty"`
	MountedDrive string `json:"mountedDrive,omitempty"`
	MountID      string `json:"mountId,omitempty"`
}

// GoogleDriveFolderListPage represents one page of files.list subfolder results.
type GoogleDriveFolderListPage struct {
	Items            []GoogleDriveFolderItem `json:"items"`
	NextPageToken    string                  `json:"nextPageToken,omitempty"`
	IncompleteSearch bool                    `json:"incompleteSearch,omitempty"`
}

// GoogleDriveDiscovery summarizes My Drive and Shared Drives for one connected Google account.
type GoogleDriveDiscovery struct {
	Account           GoogleDriveAccountSnapshot `json:"account"`
	MyDriveMounted    string                     `json:"myDriveMounted,omitempty"`
	MyDriveMountID    string                     `json:"myDriveMountId,omitempty"`
	SharedDrives      []GoogleSharedDriveItem    `json:"sharedDrives"`
	SharedDrivesError string                     `json:"sharedDrivesError,omitempty"`
}

// AttachGoogleDriveRequest requests mounting My Drive, a Shared Drive, or a subfolder by ID.
type AttachGoogleDriveRequest struct {
	AccountID    string `json:"accountId"`
	DriveID      string `json:"driveId,omitempty"`
	RootFolderID string `json:"rootFolderId,omitempty"`
	Label        string `json:"label,omitempty"`
	DriveLetter  string `json:"driveLetter,omitempty"`
	Enabled      *bool  `json:"enabled,omitempty"`
}

// GoogleDriveAccountRecord stores non-secret Google Drive account metadata in gdrive-accounts.json.
type GoogleDriveAccountRecord struct {
	ID           string      `json:"id"`
	PermissionID string      `json:"permissionId"`
	RemoteName   string      `json:"remoteName"`
	DisplayName  string      `json:"displayName"`
	Email        string      `json:"email"`
	ClientID     string      `json:"clientId,omitempty"`
	Generation   uint64      `json:"generation"`
	Quota        *DriveQuota `json:"quota,omitempty"`
	MountWarning string      `json:"mountWarning,omitempty"`
	UpdatedAt    string      `json:"updatedAt,omitempty"`
}

// GoogleDriveAccountSnapshot is the UI-safe redacted view of a connected Google Drive account.
type GoogleDriveAccountSnapshot struct {
	ID           string      `json:"id"`
	DisplayName  string      `json:"displayName"`
	Email        string      `json:"email"`
	Status       string      `json:"status"` // up_to_date | syncing | needs_auth | offline | warning
	Quota        *DriveQuota `json:"quota,omitempty"`
	WebURL       string      `json:"webUrl"`
	MountIDs     []string    `json:"mountIds"`
	MountWarning string      `json:"mountWarning,omitempty"`
}

// GoogleDriveClient performs bounded, retried read-only Google Drive v3 API calls.
type GoogleDriveClient struct {
	apiBaseURL string
	httpCli    *http.Client
	endpoint   *oauth2.Endpoint
}

// NewGoogleDriveClient returns a client configured for the official Google Drive v3 API.
func NewGoogleDriveClient() *GoogleDriveClient {
	return &GoogleDriveClient{
		apiBaseURL: defaultGoogleDriveAPIBase,
		httpCli:    &http.Client{Timeout: 30 * time.Second},
	}
}

func parseOptInt64(raw string) *int64 {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return nil
	}
	return &v
}

func driveQuotaFromGoogle(q GoogleDriveStorageQuota) *DriveQuota {
	var used, total, remaining int64
	if q.Usage != nil {
		used = *q.Usage
	} else if q.UsageInDrive != nil {
		used = *q.UsageInDrive
	}
	if q.Limit != nil && *q.Limit > 0 {
		total = *q.Limit
		if total > used {
			remaining = total - used
		}
	}
	if used <= 0 && total <= 0 {
		return nil
	}
	pct := 0
	if total > 0 {
		pct = int((used * 100) / total)
		if pct > 100 {
			pct = 100
		}
		if pct < 0 {
			pct = 0
		}
	}
	state := "normal"
	if total > 0 {
		if pct >= 90 {
			state = "critical"
		} else if pct >= 80 {
			state = "nearing"
		}
	}
	return &DriveQuota{
		Used:      used,
		Total:     total,
		Remaining: remaining,
		Percent:   pct,
		State:     state,
	}
}

func validateGoogleDriveID(id string) (string, error) {
	trimmed := strings.TrimSpace(id)
	if trimmed == "" || !googleDriveIDRe.MatchString(trimmed) {
		return "", fmt.Errorf("mã thư mục/ổ Google Drive không hợp lệ: %q", id)
	}
	return trimmed, nil
}

func escapeDriveQueryLiteral(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	return strings.ReplaceAll(s, `'`, `\'`)
}

func isRetryableGoogleStatus(status int, body []byte) bool {
	if status >= 500 && status <= 599 {
		return true
	}
	return isGoogleRateLimitError(status, body)
}

func isGoogleRateLimitError(status int, body []byte) bool {
	if status == http.StatusTooManyRequests {
		return true
	}
	if status == http.StatusForbidden {
		lower := strings.ToLower(string(body))
		return strings.Contains(lower, "userratelimitexceeded") ||
			strings.Contains(lower, "ratelimitexceeded") ||
			strings.Contains(lower, "rate_limit_exceeded") ||
			strings.Contains(lower, "quota exceeded")
	}
	return false
}

func formatGoogleAPIError(status int, body []byte) error {
	if isGoogleRateLimitError(status, body) {
		return fmt.Errorf("Google Drive API đang bị giới hạn hạn mức (HTTP %d, quá nhiều yêu cầu trên phút từ client dùng chung). Vui lòng đợi khoảng 1 phút rồi thử lại, hoặc bấm \"Dùng OAuth Client riêng\" để dùng hạn mức riêng của bạn", status)
	}
	return fmt.Errorf("Google Drive API HTTP %d: %s", status, RedactSensitive(strings.TrimSpace(string(body))))
}

func googleRetryDelay(attempt int, retryAfter string, rateLimited bool) time.Duration {
	if secs, err := strconv.Atoi(strings.TrimSpace(retryAfter)); err == nil && secs > 0 && secs <= 15 {
		return time.Duration(secs) * time.Second
	}
	baseUnit := 250 * time.Millisecond
	if rateLimited {
		baseUnit = time.Second
	}
	base := baseUnit * time.Duration(1<<uint(attempt))
	jitter := time.Duration(0)
	if n, err := rand.Int(rand.Reader, big.NewInt(150)); err == nil {
		jitter = time.Duration(n.Int64()) * time.Millisecond
	}
	return base + jitter
}

func (c *GoogleDriveClient) doGETJSONWithRetry(ctx context.Context, ts oauth2.TokenSource, pathAndQuery string, out any) error {
	if ts == nil {
		return errors.New("thiếu token Google Drive")
	}
	base := strings.TrimRight(c.apiBaseURL, "/")
	fullURL := base + pathAndQuery
	cli := c.httpCli
	if cli == nil {
		cli = &http.Client{Timeout: 30 * time.Second}
	}

	var lastErr error
	for attempt := 0; attempt < 4; attempt++ {
		tok, err := ts.Token()
		if err != nil {
			return fmt.Errorf("không làm mới được phiên Google Drive: %s", RedactSensitive(err.Error()))
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, fullURL, nil)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
		req.Header.Set("Accept", "application/json")

		resp, err := cli.Do(req)
		if err != nil {
			lastErr = err
			if attempt < 3 && ctx.Err() == nil {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(googleRetryDelay(attempt, "", false)):
				}
				continue
			}
			return fmt.Errorf("lỗi kết nối Google Drive API: %s", RedactSensitive(err.Error()))
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxGoogleDriveBodyBytes))
		_ = resp.Body.Close()
		if readErr != nil {
			return readErr
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			if out == nil {
				return nil
			}
			return json.Unmarshal(body, out)
		}
		if isRetryableGoogleStatus(resp.StatusCode, body) && attempt < 3 {
			delay := googleRetryDelay(attempt, resp.Header.Get("Retry-After"), isGoogleRateLimitError(resp.StatusCode, body))
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(delay):
			}
			lastErr = formatGoogleAPIError(resp.StatusCode, body)
			continue
		}
		return formatGoogleAPIError(resp.StatusCode, body)
	}
	if lastErr != nil {
		return lastErr
	}
	return errors.New("Google Drive API failed after retries")
}

// GetAbout fetches Google user identity (permissionId, displayName, emailAddress) and storageQuota.
func (c *GoogleDriveClient) GetAbout(ctx context.Context, ts oauth2.TokenSource) (*GoogleDriveAbout, error) {
	var raw struct {
		User         GoogleDriveUser `json:"user"`
		StorageQuota struct {
			Limit             string `json:"limit"`
			Usage             string `json:"usage"`
			UsageInDrive      string `json:"usageInDrive"`
			UsageInDriveTrash string `json:"usageInDriveTrash"`
		} `json:"storageQuota"`
	}
	q := "/about?fields=" + url.QueryEscape("user(permissionId,displayName,emailAddress),storageQuota(limit,usage,usageInDrive,usageInDriveTrash)")
	if err := c.doGETJSONWithRetry(ctx, ts, q, &raw); err != nil {
		return nil, err
	}
	return &GoogleDriveAbout{
		User: raw.User,
		StorageQuota: GoogleDriveStorageQuota{
			Limit:             parseOptInt64(raw.StorageQuota.Limit),
			Usage:             parseOptInt64(raw.StorageQuota.Usage),
			UsageInDrive:      parseOptInt64(raw.StorageQuota.UsageInDrive),
			UsageInDriveTrash: parseOptInt64(raw.StorageQuota.UsageInDriveTrash),
		},
	}, nil
}

// ListSharedDrives lists accessible Google Shared Drives following nextPageToken including empty pages.
func (c *GoogleDriveClient) ListSharedDrives(ctx context.Context, ts oauth2.TokenSource, query string) ([]GoogleSharedDriveItem, error) {
	seen := make(map[string]bool)
	out := make([]GoogleSharedDriveItem, 0)
	pageToken := ""
	qFilter := strings.TrimSpace(query)

	for page := 0; page < maxGoogleListPages; page++ {
		params := url.Values{}
		params.Set("pageSize", "100")
		params.Set("fields", "nextPageToken,drives(id,name)")
		if qFilter != "" {
			params.Set("q", fmt.Sprintf("name contains '%s'", escapeDriveQueryLiteral(qFilter)))
		}
		if pageToken != "" {
			params.Set("pageToken", pageToken)
		}
		var raw struct {
			NextPageToken string                  `json:"nextPageToken"`
			Drives        []GoogleSharedDriveItem `json:"drives"`
		}
		if err := c.doGETJSONWithRetry(ctx, ts, "/drives?"+params.Encode(), &raw); err != nil {
			return out, err
		}
		for _, d := range raw.Drives {
			id := strings.TrimSpace(d.ID)
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			out = append(out, GoogleSharedDriveItem{ID: id, Name: d.Name})
		}
		if raw.NextPageToken == "" {
			break
		}
		pageToken = raw.NextPageToken
	}
	return out, nil
}

// ListFolders lists immediate child folders inside My Drive or a Shared Drive.
func (c *GoogleDriveClient) ListFolders(ctx context.Context, ts oauth2.TokenSource, driveID, parentID, pageToken string) (*GoogleDriveFolderListPage, error) {
	cleanDrive := strings.TrimSpace(driveID)
	cleanParent := strings.TrimSpace(parentID)
	if cleanDrive != "" {
		var err error
		cleanDrive, err = validateGoogleDriveID(cleanDrive)
		if err != nil {
			return nil, err
		}
		if cleanParent == "" || cleanParent == "root" {
			cleanParent = cleanDrive
		} else {
			cleanParent, err = validateGoogleDriveID(cleanParent)
			if err != nil {
				return nil, err
			}
		}
	} else {
		if cleanParent == "" {
			cleanParent = "root"
		} else if cleanParent != "root" {
			var err error
			cleanParent, err = validateGoogleDriveID(cleanParent)
			if err != nil {
				return nil, err
			}
		}
	}

	query := fmt.Sprintf("'%s' in parents and trashed = false and mimeType = '%s'", escapeDriveQueryLiteral(cleanParent), googleFolderMimeType)
	params := url.Values{}
	params.Set("q", query)
	params.Set("spaces", "drive")
	params.Set("supportsAllDrives", "true")
	params.Set("pageSize", "100")
	params.Set("orderBy", "name")
	params.Set("fields", "nextPageToken,incompleteSearch,files(id,name,driveId,webViewLink)")
	if cleanDrive != "" {
		params.Set("corpora", "drive")
		params.Set("driveId", cleanDrive)
		params.Set("includeItemsFromAllDrives", "true")
	} else {
		params.Set("corpora", "user")
	}
	if pt := strings.TrimSpace(pageToken); pt != "" {
		params.Set("pageToken", pt)
	}

	var raw struct {
		NextPageToken    string                  `json:"nextPageToken"`
		IncompleteSearch bool                    `json:"incompleteSearch"`
		Files            []GoogleDriveFolderItem `json:"files"`
	}
	if err := c.doGETJSONWithRetry(ctx, ts, "/files?"+params.Encode(), &raw); err != nil {
		return nil, err
	}
	return &GoogleDriveFolderListPage{
		Items:            raw.Files,
		NextPageToken:    raw.NextPageToken,
		IncompleteSearch: raw.IncompleteSearch,
	}, nil
}

// VerifyFolder validates that folderID is a real non-trashed non-shortcut folder belonging to expectedDriveID.
func (c *GoogleDriveClient) VerifyFolder(ctx context.Context, ts oauth2.TokenSource, folderID, expectedDriveID string) (*GoogleDriveFolderItem, error) {
	cleanID, err := validateGoogleDriveID(folderID)
	if err != nil {
		return nil, err
	}
	cleanExpectedDrive := strings.TrimSpace(expectedDriveID)
	if cleanExpectedDrive != "" {
		cleanExpectedDrive, err = validateGoogleDriveID(cleanExpectedDrive)
		if err != nil {
			return nil, err
		}
	}
	var raw struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		MimeType    string `json:"mimeType"`
		Trashed     bool   `json:"trashed"`
		DriveID     string `json:"driveId"`
		WebViewLink string `json:"webViewLink"`
	}
	path := "/files/" + url.PathEscape(cleanID) + "?supportsAllDrives=true&fields=" + url.QueryEscape("id,name,mimeType,trashed,driveId,webViewLink")
	if err := c.doGETJSONWithRetry(ctx, ts, path, &raw); err != nil {
		return nil, err
	}
	if raw.MimeType == googleShortcutMimeType {
		return nil, errors.New("không hỗ trợ gắn trực tiếp lối tắt (shortcut) trên Google Drive")
	}
	if raw.MimeType != googleFolderMimeType {
		return nil, errors.New("mục được chọn không phải là thư mục Google Drive")
	}
	if raw.Trashed {
		return nil, errors.New("thư mục đã nằm trong Thùng rác Google Drive")
	}
	if cleanExpectedDrive != "" && !strings.EqualFold(raw.DriveID, cleanExpectedDrive) {
		return nil, errors.New("thư mục không thuộc Shared Drive đã chọn")
	}
	if cleanExpectedDrive == "" && strings.TrimSpace(raw.DriveID) != "" {
		return nil, errors.New("thư mục thuộc Shared Drive, không phải My Drive")
	}
	return &GoogleDriveFolderItem{
		ID:          raw.ID,
		Name:        raw.Name,
		DriveID:     raw.DriveID,
		WebViewLink: raw.WebViewLink,
	}, nil
}

// gdriveTokenSource persists refreshed Google OAuth tokens back to gdrive-rclone.conf with generation guarding.
type gdriveTokenSource struct {
	mu           sync.Mutex
	base         oauth2.TokenSource
	lastToken    *oauth2.Token
	accountID    string
	remoteName   string
	generation   uint64
	persistFn    func(accountID, remoteName string, gen uint64, tok *oauth2.Token) error
}

func (s *gdriveTokenSource) Token() (*oauth2.Token, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tok, err := s.base.Token()
	if err != nil {
		return nil, err
	}
	changed := s.lastToken == nil || tok.AccessToken != s.lastToken.AccessToken || tok.RefreshToken != s.lastToken.RefreshToken
	if changed && s.persistFn != nil {
		if pErr := s.persistFn(s.accountID, s.remoteName, s.generation, tok); pErr != nil {
			return nil, fmt.Errorf("không lưu được token Google Drive mới: %w", pErr)
		}
		cp := *tok
		s.lastToken = &cp
	}
	return tok, nil
}

// GoogleDriveRegistry manages connected Google Drive accounts and isolated config paths.
type GoogleDriveRegistry struct {
	mu        sync.Mutex
	metaPath  string
	masterDir string
	store     *RcloneConfStore
	client    *GoogleDriveClient
	records   map[string]*GoogleDriveAccountRecord
	sources   map[string]*gdriveTokenSource
}

func newGoogleDriveRegistry(configPath string, client *GoogleDriveClient) *GoogleDriveRegistry {
	baseDir := filepath.Dir(configPath)
	if baseDir == "" || baseDir == "." {
		baseDir = os.TempDir()
	}
	masterConf := filepath.Join(baseDir, "gdrive-rclone.conf")
	reg := &GoogleDriveRegistry{
		metaPath:  filepath.Join(baseDir, "gdrive-accounts.json"),
		masterDir: filepath.Join(baseDir, "gdrive-mounts"),
		store:     NewRcloneConfStore(masterConf, ""),
		client:    client,
		records:   make(map[string]*GoogleDriveAccountRecord),
		sources:   make(map[string]*gdriveTokenSource),
	}
	reg.loadLocked()
	return reg
}

func (r *GoogleDriveRegistry) loadLocked() {
	raw, err := os.ReadFile(r.metaPath)
	if err != nil {
		return
	}
	var list []*GoogleDriveAccountRecord
	if err := json.Unmarshal(raw, &list); err != nil {
		return
	}
	for _, rec := range list {
		if rec != nil && rec.ID != "" {
			r.records[rec.ID] = rec
		}
	}
}

func (r *GoogleDriveRegistry) saveLocked() error {
	dir := filepath.Dir(r.metaPath)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	list := make([]*GoogleDriveAccountRecord, 0, len(r.records))
	for _, rec := range r.records {
		cp := *rec
		list = append(list, &cp)
	}
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "gdrive-accounts.*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	_ = tmp.Sync()
	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, r.metaPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func (r *GoogleDriveRegistry) mountConfigPath(mountID string) string {
	return filepath.Join(r.masterDir, mountID+".conf")
}

func (r *GoogleDriveRegistry) tokenSourceFor(ctx context.Context, accountID string) (*GoogleDriveAccountRecord, oauth2.TokenSource, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec, ok := r.records[accountID]
	if !ok {
		return nil, nil, fmt.Errorf("không tìm thấy tài khoản Google Drive %q", accountID)
	}
	recCopy := *rec
	if existing, ok := r.sources[accountID]; ok && existing.generation == rec.Generation {
		return &recCopy, existing, nil
	}
	rem, err := r.store.GetGoogleDriveRemote(rec.RemoteName)
	if err != nil {
		return nil, nil, fmt.Errorf("không đọc được cấu hình Google Drive: %w", err)
	}
	tok, err := ParseOAuth2Token(rem.TokenJSON)
	if err != nil {
		return nil, nil, fmt.Errorf("token Google Drive không hợp lệ: %w", err)
	}
	ep := google.Endpoint
	if r.client != nil && r.client.endpoint != nil {
		ep = *r.client.endpoint
	}
	oauthCfg := &oauth2.Config{
		ClientID:     rem.ClientID,
		ClientSecret: rem.ClientSecret,
		Scopes:       []string{googleDriveScope},
		Endpoint:     ep,
	}
	src := &gdriveTokenSource{
		base:       oauthCfg.TokenSource(context.Background(), tok),
		lastToken:  tok,
		accountID:  rec.ID,
		remoteName: rec.RemoteName,
		generation: rec.Generation,
		persistFn: func(accID, remName string, gen uint64, updated *oauth2.Token) error {
			r.mu.Lock()
			defer r.mu.Unlock()
			cur, ok := r.records[accID]
			if !ok || cur.Generation != gen {
				return errors.New("bỏ qua token cũ do tài khoản đã đăng nhập lại hoặc bị ngắt")
			}
			curRem, gErr := r.store.GetGoogleDriveRemote(remName)
			if gErr != nil {
				return gErr
			}
			if updated.RefreshToken == "" {
				if prevTok, pErr := ParseOAuth2Token(curRem.TokenJSON); pErr == nil && prevTok.RefreshToken != "" {
					cp := *updated
					cp.RefreshToken = prevTok.RefreshToken
					updated = &cp
				}
			}
			encoded, eErr := EncodeOAuth2Token(updated)
			if eErr != nil {
				return eErr
			}
			curRem.TokenJSON = encoded
			return r.store.UpsertGoogleDriveRemote(*curRem)
		},
	}
	_ = ctx
	r.sources[accountID] = src
	return &recCopy, src, nil
}

func hashGoogleAccountID(permissionID string) string {
	sum := sha256.Sum256([]byte("gdrive:" + strings.TrimSpace(permissionID)))
	return "gd_" + hex.EncodeToString(sum[:6])
}

func buildGoogleDriveMountConfig(baseDir, mountID, label, remoteRef, confPath, driveLetter, email, accountID, driveID, rootFolderID, rcAddr string, readOnly, autoStart bool) MountConfig {
	webURL := "https://drive.google.com/drive/my-drive"
	if driveID != "" {
		webURL = "https://drive.google.com/drive/folders/" + url.PathEscape(driveID)
	}
	if rootFolderID != "" {
		webURL = "https://drive.google.com/drive/folders/" + url.PathEscape(rootFolderID)
	}
	return MountConfig{
		ID:                 mountID,
		Label:              label,
		Remote:             remoteRef,
		DriveLetter:        driveLetter,
		AccountEmail:       email,
		AccountID:          accountID,
		DriveID:            driveID,
		RootFolderID:       rootFolderID,
		WebURL:             webURL,
		Provider:           "gdrive",
		ConfigPath:         confPath,
		ReadOnly:           readOnly,
		Enabled:            autoStart,
		RCAddr:             rcAddr,
		CacheDir:           filepath.Join(baseDir, "cache", mountID),
		LogFile:            filepath.Join(baseDir, "logs", mountID+".log"),
		LogLevel:           "NOTICE",
		LogMaxSize:         "10M",
		LogMaxBackups:      3,
		LogUTF8BOM:         true,
		CacheMode:          "full",
		CacheMaxSize:       "20G",
		CacheMaxAge:        "72h",
		CachePollInterval:  "1m",
		WriteBack:          "5s",
		WriteBackMaxTries:  10,
		RecycleBin:         true,
		NoVersions:         false,
		HardDelete:         false,
		Delta:              false,
		IgnoreSize:         false,
		IgnoreChecksum:     false,
		Transfers:          4,
		Checkers:           8,
		TPSLimit:           10,
		TPSLimitBurst:      20,
		ConTimeout:         "30s",
		Timeout:            "5m",
		DirCacheTime:       "72h",
		PollInterval:       "30s",
		AttrTimeout:        "30s",
		ReadChunkSize:      "16M",
		ReadChunkSizeLimit: "1G",
		LowLevelRetries:    20,
		RetriesSleep:       "30s",
	}
}

// HasDefaultGoogleDriveClient reports whether built-in or build-time Google OAuth credentials are available.
func HasDefaultGoogleDriveClient() bool {
	return strings.TrimSpace(defaultGDriveClientID) != "" && resolveDefaultGDriveClientSecret() != ""
}

// GoogleDriveAccounts returns redacted snapshots of all connected Google Drive accounts.
func (m *Manager) GoogleDriveAccounts() []GoogleDriveAccountSnapshot {
	if m.gdrive == nil {
		return []GoogleDriveAccountSnapshot{}
	}
	_, runtimes, _ := m.Snapshot()
	m.gdrive.mu.Lock()
	defer m.gdrive.mu.Unlock()
	out := make([]GoogleDriveAccountSnapshot, 0, len(m.gdrive.records))
	for _, rec := range m.gdrive.records {
		mountIDs := make([]string, 0)
		hasAuth := false
		hasSync := false
		hasWarn := false
		hasRunning := false
		for _, rt := range runtimes {
			if !strings.EqualFold(rt.Config.Provider, "gdrive") || rt.Config.AccountID != rec.ID {
				continue
			}
			mountIDs = append(mountIDs, rt.Config.ID)
			switch rt.State {
			case StateNeedsAuth:
				hasAuth = true
			case StateDegraded, StateFailed, StateBackoff:
				hasWarn = true
			case StateHealthy:
				hasRunning = true
				if rt.VFSStats != nil && rt.VFSStats.DiskCache != nil && (rt.VFSStats.DiskCache.UploadsInProgress > 0 || rt.VFSStats.DiskCache.UploadsQueued > 0) {
					hasSync = true
				}
			}
		}
		status := "offline"
		switch {
		case hasAuth:
			status = "needs_auth"
		case hasWarn:
			status = "warning"
		case hasSync:
			status = "syncing"
		case hasRunning:
			status = "up_to_date"
		}
		out = append(out, GoogleDriveAccountSnapshot{
			ID:           rec.ID,
			DisplayName:  rec.DisplayName,
			Email:        rec.Email,
			Status:       status,
			Quota:        rec.Quota,
			WebURL:       "https://drive.google.com/drive/my-drive",
			MountIDs:     mountIDs,
			MountWarning: rec.MountWarning,
		})
	}
	return out
}

// CompleteGoogleDriveOAuth saves a verified Google Drive OAuth login, auto-mounting My Drive for new accounts.
func (m *Manager) CompleteGoogleDriveOAuth(ctx context.Context, ch *PKCEChallenge, tok *oauth2.Token, about *GoogleDriveAbout) (GoogleDriveAccountSnapshot, error) {
	if m.gdrive == nil {
		return GoogleDriveAccountSnapshot{}, errors.New("Google Drive registry chưa sẵn sàng")
	}
	if about == nil || strings.TrimSpace(about.User.PermissionID) == "" {
		return GoogleDriveAccountSnapshot{}, errors.New("thiếu permissionId từ Google Drive")
	}
	accID := hashGoogleAccountID(about.User.PermissionID)
	if ch.AccountID != "" && ch.AccountID != accID {
		return GoogleDriveAccountSnapshot{}, errors.New("tài khoản Google vừa chọn không khớp tài khoản cần đăng nhập lại")
	}

	m.gdrive.mu.Lock()
	existing := m.gdrive.records[accID]
	var prevRemote *RcloneGoogleDriveRemote
	if existing != nil {
		prevRemote, _ = m.gdrive.store.GetGoogleDriveRemote(existing.RemoteName)
	}
	tokToSave := *tok
	if tokToSave.RefreshToken == "" {
		sameClient := existing != nil && existing.ClientID == ch.clientID && prevRemote != nil
		if sameClient {
			if oldTok, err := ParseOAuth2Token(prevRemote.TokenJSON); err == nil && oldTok.RefreshToken != "" {
				tokToSave.RefreshToken = oldTok.RefreshToken
			}
		}
	}
	if tokToSave.RefreshToken == "" {
		m.gdrive.mu.Unlock()
		return GoogleDriveAccountSnapshot{}, errors.New("Google chưa cấp refresh token; vui lòng bật tùy chọn cấp lại quyền (consent) và thử lại")
	}
	tokJSON, err := EncodeOAuth2Token(&tokToSave)
	if err != nil {
		m.gdrive.mu.Unlock()
		return GoogleDriveAccountSnapshot{}, err
	}

	isNew := existing == nil
	remName := accID
	var gen uint64 = 1
	if existing != nil {
		remName = existing.RemoteName
		gen = existing.Generation + 1
	}
	remoteCfg := RcloneGoogleDriveRemote{
		Name:         remName,
		TokenJSON:    tokJSON,
		Scope:        "drive",
		ClientID:     ch.clientID,
		ClientSecret: ch.clientSecret,
		UseTrash:     true,
	}
	if err := m.gdrive.store.UpsertGoogleDriveRemote(remoteCfg); err != nil {
		m.gdrive.mu.Unlock()
		return GoogleDriveAccountSnapshot{}, fmt.Errorf("không lưu được thông tin xác thực Google Drive: %w", err)
	}
	rec := &GoogleDriveAccountRecord{
		ID:           accID,
		PermissionID: strings.TrimSpace(about.User.PermissionID),
		RemoteName:   remName,
		DisplayName:  strings.TrimSpace(about.User.DisplayName),
		Email:        strings.TrimSpace(about.User.EmailAddress),
		ClientID:     ch.clientID,
		Generation:   gen,
		Quota:        driveQuotaFromGoogle(about.StorageQuota),
		UpdatedAt:    time.Now().UTC().Format(time.RFC3339),
	}
	m.gdrive.records[accID] = rec
	delete(m.gdrive.sources, accID)
	if err := m.gdrive.saveLocked(); err != nil {
		m.gdrive.mu.Unlock()
		return GoogleDriveAccountSnapshot{}, err
	}
	m.gdrive.mu.Unlock()

	if isNew {
		if _, attachErr := m.AttachGoogleDrive(ctx, AttachGoogleDriveRequest{AccountID: accID}); attachErr != nil {
			m.gdrive.mu.Lock()
			if cur := m.gdrive.records[accID]; cur != nil {
				cur.MountWarning = attachErr.Error()
				_ = m.gdrive.saveLocked()
			}
			m.gdrive.mu.Unlock()
		}
	} else {
		_, runtimes, _ := m.Snapshot()
		var reloadErrs []string
		for _, rt := range runtimes {
			if !strings.EqualFold(rt.Config.Provider, "gdrive") || rt.Config.AccountID != accID {
				continue
			}
			perMount := remoteCfg
			perMount.TeamDrive = rt.Config.DriveID
			perMount.RootFolderID = rt.Config.RootFolderID
			if rt.Config.ConfigPath != "" {
				if wErr := WriteIsolatedGoogleDriveConfig(rt.Config.ConfigPath, perMount); wErr != nil {
					reloadErrs = append(reloadErrs, fmt.Sprintf("%s (ghi cấu hình: %v)", rt.Config.DriveLetter, wErr))
					continue
				}
			}
			if rt.Config.Enabled || rt.State == StateNeedsAuth {
				if sErr := m.StopMount(ctx, rt.Config.ID, false); sErr != nil {
					reloadErrs = append(reloadErrs, fmt.Sprintf("%s (giữ nguyên hàng đợi do chưa thể dừng an toàn: %v)", rt.Config.DriveLetter, sErr))
					continue
				}
				if stErr := m.StartMount(ctx, rt.Config.ID); stErr != nil {
					reloadErrs = append(reloadErrs, fmt.Sprintf("%s (khởi động lại lỗi: %v)", rt.Config.DriveLetter, stErr))
				}
			}
		}
		if len(reloadErrs) > 0 {
			m.BumpSeq()
			return GoogleDriveAccountSnapshot{ID: accID, DisplayName: rec.DisplayName, Email: rec.Email, Quota: rec.Quota, WebURL: "https://drive.google.com/drive/my-drive"},
				fmt.Errorf("đã lưu phiên đăng nhập mới nhưng chưa thể tải lại an toàn: %s", strings.Join(reloadErrs, "; "))
		}
	}

	m.BumpSeq()
	for _, snap := range m.GoogleDriveAccounts() {
		if snap.ID == accID {
			return snap, nil
		}
	}
	return GoogleDriveAccountSnapshot{ID: accID, DisplayName: rec.DisplayName, Email: rec.Email, Quota: rec.Quota, WebURL: "https://drive.google.com/drive/my-drive"}, nil
}

// DiscoverGoogleDrive fetches My Drive mount status and Shared Drives independently.
func (m *Manager) DiscoverGoogleDrive(ctx context.Context, accountID string) (*GoogleDriveDiscovery, error) {
	if m.gdrive == nil {
		return nil, errors.New("Google Drive chưa sẵn sàng")
	}
	rec, ts, err := m.gdrive.tokenSourceFor(ctx, accountID)
	if err != nil {
		return nil, err
	}
	if about, aErr := m.gdrive.client.GetAbout(ctx, ts); aErr == nil {
		m.gdrive.mu.Lock()
		if cur := m.gdrive.records[accountID]; cur != nil {
			cur.Quota = driveQuotaFromGoogle(about.StorageQuota)
			cur.DisplayName = strings.TrimSpace(about.User.DisplayName)
			cur.Email = strings.TrimSpace(about.User.EmailAddress)
			_ = m.gdrive.saveLocked()
		}
		m.gdrive.mu.Unlock()
	}

	_, runtimes, _ := m.Snapshot()
	disc := &GoogleDriveDiscovery{
		SharedDrives: []GoogleSharedDriveItem{},
	}
	mountedByDrive := make(map[string]MountConfig)
	for _, rt := range runtimes {
		if !strings.EqualFold(rt.Config.Provider, "gdrive") || rt.Config.AccountID != rec.ID {
			continue
		}
		if rt.Config.DriveID == "" && rt.Config.RootFolderID == "" {
			disc.MyDriveMounted = rt.Config.DriveLetter
			disc.MyDriveMountID = rt.Config.ID
		} else if rt.Config.DriveID != "" && rt.Config.RootFolderID == "" {
			mountedByDrive[rt.Config.DriveID] = rt.Config
		}
	}

	sDrives, sErr := m.gdrive.client.ListSharedDrives(ctx, ts, "")
	if sErr != nil {
		disc.SharedDrivesError = sErr.Error()
	} else {
		for i := range sDrives {
			if mc, ok := mountedByDrive[sDrives[i].ID]; ok {
				sDrives[i].MountedDrive = mc.DriveLetter
				sDrives[i].MountID = mc.ID
			}
		}
		disc.SharedDrives = sDrives
	}

	for _, snap := range m.GoogleDriveAccounts() {
		if snap.ID == accountID {
			disc.Account = snap
			break
		}
	}
	return disc, nil
}

// ListGoogleDriveFolders returns one page of child folders for My Drive or a Shared Drive.
func (m *Manager) ListGoogleDriveFolders(ctx context.Context, accountID, driveID, parentID, pageToken string) (*GoogleDriveFolderListPage, error) {
	if m.gdrive == nil {
		return nil, errors.New("Google Drive chưa sẵn sàng")
	}
	rec, ts, err := m.gdrive.tokenSourceFor(ctx, accountID)
	if err != nil {
		return nil, err
	}
	page, err := m.gdrive.client.ListFolders(ctx, ts, driveID, parentID, pageToken)
	if err != nil {
		return nil, err
	}
	_, runtimes, _ := m.Snapshot()
	for i := range page.Items {
		for _, rt := range runtimes {
			if strings.EqualFold(rt.Config.Provider, "gdrive") && rt.Config.AccountID == rec.ID && rt.Config.DriveID == strings.TrimSpace(driveID) && rt.Config.RootFolderID == page.Items[i].ID {
				page.Items[i].MountedDrive = rt.Config.DriveLetter
				page.Items[i].MountID = rt.Config.ID
				break
			}
		}
	}
	return page, nil
}

// AttachGoogleDrive mounts My Drive, a Shared Drive, or a subfolder with duplicate & overlap protection.
func (m *Manager) AttachGoogleDrive(ctx context.Context, req AttachGoogleDriveRequest) (*MountRuntime, error) {
	if m.gdrive == nil {
		return nil, errors.New("Google Drive chưa sẵn sàng")
	}
	rec, ts, err := m.gdrive.tokenSourceFor(ctx, req.AccountID)
	if err != nil {
		return nil, err
	}
	driveID := strings.TrimSpace(req.DriveID)
	if driveID != "" {
		driveID, err = validateGoogleDriveID(driveID)
		if err != nil {
			return nil, err
		}
	}
	rootFolderID := strings.TrimSpace(req.RootFolderID)
	verifiedName := ""
	if rootFolderID != "" {
		info, vErr := m.gdrive.client.VerifyFolder(ctx, ts, rootFolderID, driveID)
		if vErr != nil {
			return nil, vErr
		}
		rootFolderID = info.ID
		verifiedName = info.Name
	}

	cfg, _, _ := m.Snapshot()
	readOnly := false
	for _, existing := range cfg.Mounts {
		if !strings.EqualFold(existing.Provider, "gdrive") || existing.AccountID != rec.ID {
			continue
		}
		if existing.DriveID == driveID && existing.RootFolderID == rootFolderID {
			return nil, fmt.Errorf("đích Google Drive này đã được gắn ở ổ %s", existing.DriveLetter)
		}
		// Avoid two writable mounts covering overlapping trees inside the same drive.
		if existing.DriveID == driveID && !existing.ReadOnly {
			readOnly = true
		}
	}

	label := strings.TrimSpace(req.Label)
	if label == "" {
		switch {
		case verifiedName != "":
			label = "Google Drive — " + verifiedName
		case driveID != "":
			label = "Shared Drive (" + rec.Email + ")"
		default:
			label = "Google Drive (" + rec.Email + ")"
		}
	}
	dl, mountID, rcAddr, cfg, err := m.resolveNewMountSlot(label, req.DriveLetter)
	if err != nil {
		return nil, err
	}

	masterRem, err := m.gdrive.store.GetGoogleDriveRemote(rec.RemoteName)
	if err != nil {
		return nil, err
	}
	perMountRem := *masterRem
	perMountRem.Name = rec.RemoteName
	perMountRem.TeamDrive = driveID
	perMountRem.RootFolderID = rootFolderID
	perMountRem.UseTrash = true

	confPath := m.gdrive.mountConfigPath(mountID)
	if err := WriteIsolatedGoogleDriveConfig(confPath, perMountRem); err != nil {
		return nil, fmt.Errorf("không tạo được cấu hình Google Drive riêng: %w", err)
	}

	autoStart := true
	if req.Enabled != nil {
		autoStart = *req.Enabled
	}
	baseDir := filepath.Dir(m.configPath)
	if baseDir == "" || baseDir == "." {
		baseDir = os.TempDir()
	}
	newMC := buildGoogleDriveMountConfig(baseDir, mountID, label, rec.RemoteName+":", confPath, dl, rec.Email, rec.ID, driveID, rootFolderID, rcAddr, readOnly, autoStart)

	cfg.Mounts = append(cfg.Mounts, newMC)
	if _, err := m.UpdateConfig(cfg.Version, &cfg); err != nil {
		_ = os.Remove(confPath)
		return nil, err
	}
	if autoStart {
		if err := m.StartMount(ctx, mountID); err != nil {
			m.gdrive.mu.Lock()
			if cur := m.gdrive.records[rec.ID]; cur != nil {
				cur.MountWarning = err.Error()
				_ = m.gdrive.saveLocked()
			}
			m.gdrive.mu.Unlock()
			return nil, err
		}
	}

	m.gdrive.mu.Lock()
	if cur := m.gdrive.records[rec.ID]; cur != nil && cur.MountWarning != "" {
		cur.MountWarning = ""
		_ = m.gdrive.saveLocked()
	}
	m.gdrive.mu.Unlock()
	m.BumpSeq()
	_, runtimes, _ := m.Snapshot()
	return findMountRuntime(runtimes, mountID)
}

// DisconnectGoogleDrive safely removes all mounts and credentials for one Google Drive account.
func (m *Manager) DisconnectGoogleDrive(ctx context.Context, accountID string, force bool) error {
	if m.gdrive == nil {
		return errors.New("Google Drive chưa sẵn sàng")
	}
	_, runtimes, _ := m.Snapshot()
	var targets []MountRuntime
	for _, rt := range runtimes {
		if strings.EqualFold(rt.Config.Provider, "gdrive") && rt.Config.AccountID == accountID {
			targets = append(targets, rt)
		}
	}
	// Pre-flight check every mount before stopping any mount; never bypass dirty-cache protection.
	for _, rt := range targets {
		if rt.State == StateHealthy || rt.State == StateDegraded || rt.State == StateStarting || rt.State == StateStopping {
			m.mu.RLock()
			var rc *RCClient
			if live := m.mounts[rt.Config.ID]; live != nil {
				rc = live.rc
			}
			m.mu.RUnlock()
			if rc == nil {
				return fmt.Errorf("không thể ngắt tài khoản vì không kiểm tra được trạng thái ổ %s", rt.Config.DriveLetter)
			}
			if reason, busy := checkStatsBusy(ctx, rc); busy {
				return fmt.Errorf("không thể ngắt tài khoản vì ổ %s đang bận hoặc chưa xác minh được (%s)", rt.Config.DriveLetter, reason)
			}
		}
	}
	for _, rt := range targets {
		if rt.State == StateHealthy || rt.State == StateDegraded || rt.State == StateStarting || rt.State == StateStopping {
			if err := m.StopMount(ctx, rt.Config.ID, false); err != nil {
				return fmt.Errorf("không thể ngắt tài khoản vì ổ %s đang bận: %w", rt.Config.DriveLetter, err)
			}
		}
	}
	for _, rt := range targets {
		if err := m.RemoveMount(ctx, rt.Config.ID, false, false, true); err != nil {
			return err
		}
		if rt.Config.ConfigPath != "" {
			if err := os.Remove(rt.Config.ConfigPath); err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("không xóa được cấu hình riêng của ổ %s: %w", rt.Config.DriveLetter, err)
			}
		}
	}
	m.gdrive.mu.Lock()
	if rec, ok := m.gdrive.records[accountID]; ok {
		_ = m.gdrive.store.DeleteRemote(rec.RemoteName)
		delete(m.gdrive.records, accountID)
		delete(m.gdrive.sources, accountID)
		_ = m.gdrive.saveLocked()
	}
	m.gdrive.mu.Unlock()
	m.BumpSeq()
	return nil
}
