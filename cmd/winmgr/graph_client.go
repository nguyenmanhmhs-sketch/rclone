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
	"path"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/rclone/rclone/fs/config/obscure"
	"golang.org/x/oauth2"
)

const (
	defaultOneDriveClientID        = "b15665d9-eda6-4092-8539-0eec376afd59"
	defaultOneDriveEncryptedSecret = "_JUdzh3LnKNqSPcf4Wu5fgMFIQOI8glZu_akYgR8yf6egowNBg-R"
	maxGraphBodyBytes              = 8 << 20
	maxAvatarBytes                 = 512 << 10
)

var (
	graphEndpointByRegion = map[string]string{
		"":       "https://graph.microsoft.com/v1.0",
		"global": "https://graph.microsoft.com/v1.0",
		"us":     "https://graph.microsoft.us/v1.0",
		"de":     "https://graph.microsoft.de/v1.0",
		"cn":     "https://microsoftgraph.chinacloudapi.cn/v1.0",
	}
	authEndpointByRegion = map[string]string{
		"":       "https://login.microsoftonline.com/common/oauth2/v2.0",
		"global": "https://login.microsoftonline.com/common/oauth2/v2.0",
		"us":     "https://login.microsoftonline.us/common/oauth2/v2.0",
		"de":     "https://login.microsoftonline.de/common/oauth2/v2.0",
		"cn":     "https://login.chinacloudapi.cn/common/oauth2/v2.0",
	}
	sharePointSitePathRe = regexp.MustCompile(`^/(sites|teams)/([^/]+)`)
	guidDriveNameRe      = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
)

func defaultOneDriveClientSecret() string {
	if s, err := obscure.Reveal(defaultOneDriveEncryptedSecret); err == nil && s != "" {
		return s
	}
	return obscure.MustReveal(defaultOneDriveEncryptedSecret)
}

// DriveQuota summarizes cloud storage consumption for display without sensitive identifiers.
type DriveQuota struct {
	Used      int64  `json:"used"`
	Total     int64  `json:"total"`
	Remaining int64  `json:"remaining"`
	Percent   int    `json:"percent"`
	State     string `json:"state,omitempty"`
}

// CloudDriveItem represents one OneDrive drive or SharePoint document library returned by Graph.
type CloudDriveItem struct {
	ID           string      `json:"id"`
	Name         string      `json:"name"`
	DriveType    string      `json:"driveType"`
	WebURL       string      `json:"webUrl,omitempty"`
	SiteID       string      `json:"siteId,omitempty"`
	SiteName     string      `json:"siteName,omitempty"`
	Quota        *DriveQuota `json:"quota,omitempty"`
	MountedDrive string      `json:"mountedDrive,omitempty"`
	MountID      string      `json:"mountId,omitempty"`
	Enabled      bool        `json:"enabled,omitempty"`
}

// SharePointSiteItem represents one SharePoint site discoverable by the signed-in account.
type SharePointSiteItem struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	DisplayName string `json:"displayName"`
	WebURL      string `json:"webUrl"`
	Description string `json:"description,omitempty"`
	Followed    bool   `json:"followed,omitempty"`
}

// CloudFolderItem represents one subfolder inside a OneDrive or SharePoint document library.
type CloudFolderItem struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	ChildCount int    `json:"childCount"`
	WebURL     string `json:"webUrl,omitempty"`
}

// AccountSnapshot is the UI-safe view of a connected Microsoft account (never includes tokens or secrets).
type AccountSnapshot struct {
	ID          string      `json:"id"`
	DisplayName string      `json:"displayName"`
	Email       string      `json:"email"`
	Region      string      `json:"region,omitempty"`
	Status      string      `json:"status"` // up_to_date | syncing | needs_auth | offline | warning
	StatusLabel string      `json:"statusLabel"`
	Quota       *DriveQuota `json:"quota,omitempty"`
	WebURL      string      `json:"webUrl,omitempty"`
	HasAvatar   bool        `json:"hasAvatar"`
	Remotes     []string    `json:"remotes"`
	MountIDs    []string    `json:"mountIds"`
	Hydrated    bool        `json:"hydrated"`
}

// GraphUser holds normalized profile fields returned by GET /me.
type GraphUser struct {
	ID                string `json:"id"`
	DisplayName       string `json:"displayName"`
	Mail              string `json:"mail"`
	UserPrincipalName string `json:"userPrincipalName"`
}

func (u GraphUser) primaryEmail() string {
	if m := strings.TrimSpace(u.Mail); m != "" {
		return m
	}
	return strings.TrimSpace(u.UserPrincipalName)
}

// GraphError captures HTTP errors returned by Microsoft Graph without leaking bearer tokens.
type GraphError struct {
	StatusCode int
	Code       string
	Message    string
}

func (e *GraphError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("Microsoft Graph HTTP %d (%s): %s", e.StatusCode, e.Code, e.Message)
	}
	return fmt.Sprintf("Microsoft Graph HTTP %d: %s", e.StatusCode, e.Message)
}

// GraphClient talks to Microsoft Graph API for account profile, avatar, OneDrive drives, and SharePoint sites.
type GraphClient struct {
	httpCli      *http.Client
	graphBaseURL string
	authBaseURL  string
}

// NewGraphClient creates a GraphClient using production Microsoft endpoints by default.
func NewGraphClient() *GraphClient {
	return &GraphClient{
		httpCli: &http.Client{Timeout: 15 * time.Second},
	}
}

func (gc *GraphClient) graphURL(region, endpointPath string) string {
	base := strings.TrimRight(gc.graphBaseURL, "/")
	if base == "" {
		base = graphEndpointByRegion[strings.ToLower(strings.TrimSpace(region))]
		if base == "" {
			base = graphEndpointByRegion["global"]
		}
	}
	if !strings.HasPrefix(endpointPath, "/") {
		endpointPath = "/" + endpointPath
	}
	return base + endpointPath
}

func (gc *GraphClient) oauthConfigFor(region, tenant, clientID, clientSecret, redirectURI string, scopes []string) *oauth2.Config {
	authBase := strings.TrimRight(gc.authBaseURL, "/")
	if authBase == "" {
		rKey := strings.ToLower(strings.TrimSpace(region))
		if tenant != "" {
			host := "https://login.microsoftonline.com"
			switch rKey {
			case "us":
				host = "https://login.microsoftonline.us"
			case "de":
				host = "https://login.microsoftonline.de"
			case "cn":
				host = "https://login.chinacloudapi.cn"
			}
			authBase = host + "/" + strings.Trim(tenant, "/") + "/oauth2/v2.0"
		} else {
			authBase = authEndpointByRegion[rKey]
			if authBase == "" {
				authBase = authEndpointByRegion["global"]
			}
		}
	}
	if clientID == "" {
		clientID = defaultOneDriveClientID
		clientSecret = defaultOneDriveClientSecret()
	} else if clientSecret != "" {
		if revealed, err := obscure.Reveal(clientSecret); err == nil {
			clientSecret = revealed
		}
	}
	if len(scopes) == 0 {
		scopes = append([]string(nil), defaultScopes...)
	}
	style := oauth2.AuthStyleInParams
	return &oauth2.Config{
		ClientID:     clientID,
		ClientSecret: clientSecret,
		RedirectURL:  redirectURI,
		Scopes:       scopes,
		Endpoint: oauth2.Endpoint{
			AuthURL:   authBase + "/authorize",
			TokenURL:  authBase + "/token",
			AuthStyle: style,
		},
	}
}

func (gc *GraphClient) doJSON(ctx context.Context, ts oauth2.TokenSource, region, method, endpointPath string, out any) error {
	if ts == nil {
		return errors.New("tài khoản chưa có phiên OAuth hợp lệ")
	}
	tok, err := ts.Token()
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, method, gc.graphURL(region, endpointPath), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	req.Header.Set("Accept", "application/json")

	resp, err := gc.httpCli.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxGraphBodyBytes))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var errPayload struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.Unmarshal(body, &errPayload)
		msg := strings.TrimSpace(errPayload.Error.Message)
		if msg == "" {
			msg = RedactSensitive(strings.TrimSpace(string(body)))
		}
		return &GraphError{
			StatusCode: resp.StatusCode,
			Code:       errPayload.Error.Code,
			Message:    msg,
		}
	}
	if out != nil && len(body) > 0 {
		if err := json.Unmarshal(body, out); err != nil {
			return fmt.Errorf("decode Graph response: %w", err)
		}
	}
	return nil
}

// GetMe fetches the signed-in Microsoft account profile, falling back to /me/drive owner metadata
// when the token only grants Files.* scopes (such as OneDrive Personal MSA accounts without User.Read).
func (gc *GraphClient) GetMe(ctx context.Context, ts oauth2.TokenSource, region string) (GraphUser, error) {
	var u GraphUser
	err := gc.doJSON(ctx, ts, region, http.MethodGet, "/me?$select=id,displayName,mail,userPrincipalName", &u)
	if err == nil {
		return u, nil
	}
	var drive rawGraphDrive
	if dErr := gc.doJSON(ctx, ts, region, http.MethodGet, "/me/drive", &drive); dErr == nil && (drive.ID != "" || drive.Owner != nil) {
		var out GraphUser
		if drive.Owner != nil && drive.Owner.User != nil {
			out.ID = strings.TrimSpace(drive.Owner.User.ID)
			out.DisplayName = strings.TrimSpace(drive.Owner.User.DisplayName)
			out.Mail = strings.TrimSpace(drive.Owner.User.Email)
		}
		if out.ID == "" && drive.ID != "" {
			out.ID = "drive:" + drive.ID
		}
		if out.DisplayName == "" {
			if strings.EqualFold(drive.DriveType, "personal") {
				out.DisplayName = "OneDrive Cá nhân"
			} else {
				out.DisplayName = "OneDrive"
			}
		}
		return out, nil
	}
	return u, err
}

// GetAvatar fetches the Microsoft profile photo bytes if available (returns ok=false when absent).
func (gc *GraphClient) GetAvatar(ctx context.Context, ts oauth2.TokenSource, region string) ([]byte, string, bool) {
	if ts == nil {
		return nil, "", false
	}
	tok, err := ts.Token()
	if err != nil {
		return nil, "", false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, gc.graphURL(region, "/me/photo/$value"), nil)
	if err != nil {
		return nil, "", false
	}
	req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	resp, err := gc.httpCli.Do(req)
	if err != nil {
		return nil, "", false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, "", false
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxAvatarBytes))
	if err != nil || len(data) == 0 {
		return nil, "", false
	}
	ctype := resp.Header.Get("Content-Type")
	if !strings.HasPrefix(strings.ToLower(ctype), "image/") {
		ctype = "image/jpeg"
	}
	return data, ctype, true
}

type rawGraphDrive struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	DriveType string `json:"driveType"`
	WebURL    string `json:"webUrl"`
	Owner     *struct {
		User *struct {
			ID          string `json:"id"`
			DisplayName string `json:"displayName"`
			Email       string `json:"email"`
		} `json:"user"`
	} `json:"owner"`
	Quota *struct {
		Used      int64  `json:"used"`
		Total     int64  `json:"total"`
		Remaining int64  `json:"remaining"`
		State     string `json:"state"`
	} `json:"quota"`
}

func graphPathSegment(id string) string {
	return strings.ReplaceAll(url.PathEscape(strings.TrimSpace(id)), "%2C", ",")
}

func isHiddenSystemDrive(d rawGraphDrive) bool {
	name := strings.ToLower(strings.TrimSpace(d.Name))
	switch name {
	case "personalcachelibrary",
		"odcmetadataarchive",
		"preservation hold library",
		"formservertemplates",
		"site assets",
		"siteassets",
		"style library":
		return true
	}
	if guidDriveNameRe.MatchString(name) {
		return true
	}
	lowURL := strings.ToLower(d.WebURL)
	return strings.Contains(lowURL, "/personalcachelibrary") ||
		strings.Contains(lowURL, "/preservationholdlibrary") ||
		strings.Contains(lowURL, "/odcmetadataarchive")
}

func convertRawDrive(d rawGraphDrive, siteID, siteName string) CloudDriveItem {
	item := CloudDriveItem{
		ID:        d.ID,
		Name:      strings.TrimSpace(d.Name),
		DriveType: strings.TrimSpace(d.DriveType),
		WebURL:    strings.TrimSpace(d.WebURL),
		SiteID:    siteID,
		SiteName:  siteName,
	}
	if item.Name == "" {
		item.Name = "OneDrive"
	}
	if strings.EqualFold(item.Name, "OneDrive") {
		switch strings.ToLower(item.DriveType) {
		case "personal":
			item.Name = "OneDrive Cá nhân"
		case "business":
			item.Name = "OneDrive Doanh nghiệp"
		}
	}
	if d.Quota != nil && (d.Quota.Total > 0 || d.Quota.Used > 0) {
		pct := 0
		if d.Quota.Total > 0 {
			pct = int((d.Quota.Used * 100) / d.Quota.Total)
			if pct > 100 {
				pct = 100
			} else if pct < 0 {
				pct = 0
			}
		}
		item.Quota = &DriveQuota{
			Used:      d.Quota.Used,
			Total:     d.Quota.Total,
			Remaining: d.Quota.Remaining,
			Percent:   pct,
			State:     d.Quota.State,
		}
	}
	return item
}

// GetMyDrives returns the signed-in user's OneDrive drives (matching /me/drives + /me/drive fallback).
func (gc *GraphClient) GetMyDrives(ctx context.Context, ts oauth2.TokenSource, region string) ([]CloudDriveItem, error) {
	var primary rawGraphDrive
	primaryErr := gc.doJSON(ctx, ts, region, http.MethodGet, "/me/drive", &primary)

	var listResp struct {
		Value []rawGraphDrive `json:"value"`
	}
	drivesErr := gc.doJSON(ctx, ts, region, http.MethodGet, "/me/drives", &listResp)

	seen := make(map[string]bool)
	out := make([]CloudDriveItem, 0, len(listResp.Value)+1)
	if primaryErr == nil && primary.ID != "" {
		seen[primary.ID] = true
		out = append(out, convertRawDrive(primary, "", ""))
	}
	for _, d := range listResp.Value {
		if d.ID == "" || seen[d.ID] || isHiddenSystemDrive(d) {
			continue
		}
		seen[d.ID] = true
		out = append(out, convertRawDrive(d, "", ""))
	}
	if len(out) == 0 && drivesErr != nil {
		return nil, drivesErr
	}
	if len(out) == 0 && primaryErr != nil {
		return nil, primaryErr
	}
	return out, nil
}

// DiscoverSharePointSites queries followed and searchable SharePoint sites for the account.
func (gc *GraphClient) DiscoverSharePointSites(ctx context.Context, ts oauth2.TokenSource, region, query string) ([]SharePointSiteItem, error) {
	type rawSite struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		DisplayName string `json:"displayName"`
		WebURL      string `json:"webUrl"`
		Description string `json:"description"`
	}

	seen := make(map[string]int)
	var out []SharePointSiteItem
	addSite := func(rs rawSite, followed bool) {
		if rs.ID == "" {
			return
		}
		if idx, ok := seen[rs.ID]; ok {
			if followed {
				out[idx].Followed = true
			}
			return
		}
		disp := strings.TrimSpace(rs.DisplayName)
		if disp == "" {
			disp = strings.TrimSpace(rs.Name)
		}
		seen[rs.ID] = len(out)
		out = append(out, SharePointSiteItem{
			ID:          rs.ID,
			Name:        strings.TrimSpace(rs.Name),
			DisplayName: disp,
			WebURL:      strings.TrimSpace(rs.WebURL),
			Description: strings.TrimSpace(rs.Description),
			Followed:    followed,
		})
	}

	q := strings.TrimSpace(query)
	if q == "" {
		var followed struct {
			Value []rawSite `json:"value"`
		}
		if err := gc.doJSON(ctx, ts, region, http.MethodGet, "/me/followedSites", &followed); err == nil {
			for _, rs := range followed.Value {
				addSite(rs, true)
			}
		}
		q = "*"
	}

	var searched struct {
		Value []rawSite `json:"value"`
	}
	searchErr := gc.doJSON(ctx, ts, region, http.MethodGet, "/sites?search="+url.QueryEscape(q), &searched)
	if searchErr == nil {
		for _, rs := range searched.Value {
			addSite(rs, false)
		}
	}
	if len(out) == 0 && searchErr != nil {
		return nil, searchErr
	}

	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Followed != out[j].Followed {
			return out[i].Followed
		}
		return strings.ToLower(out[i].DisplayName) < strings.ToLower(out[j].DisplayName)
	})
	return out, nil
}

// ResolveSharePointSiteByURL resolves a direct SharePoint site URL (e.g. https://tenant.sharepoint.com/sites/Team)
// into a SharePointSiteItem together with its document libraries.
func (gc *GraphClient) ResolveSharePointSiteByURL(ctx context.Context, ts oauth2.TokenSource, region, rawURL string) (*SharePointSiteItem, []CloudDriveItem, error) {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || !strings.EqualFold(parsed.Scheme, "https") || parsed.Hostname() == "" {
		return nil, nil, errors.New("vui lòng dán đường dẫn https://...sharepoint.com/sites/... hợp lệ")
	}
	cleanedPath := path.Clean("/" + strings.TrimSpace(parsed.Path))
	sitePath := ""
	if m := sharePointSitePathRe.FindString(cleanedPath); m != "" {
		sitePath = ":" + m
	} else if cleanedPath == "/" {
		sitePath = ""
	} else {
		// Allow short server-relative paths such as /MySite
		sitePath = ":" + cleanedPath
	}

	endpoint := "/sites/" + url.PathEscape(parsed.Hostname()) + sitePath
	var rs struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		DisplayName string `json:"displayName"`
		WebURL      string `json:"webUrl"`
		Description string `json:"description"`
	}
	if err := gc.doJSON(ctx, ts, region, http.MethodGet, endpoint, &rs); err != nil {
		return nil, nil, err
	}
	disp := strings.TrimSpace(rs.DisplayName)
	if disp == "" {
		disp = strings.TrimSpace(rs.Name)
	}
	site := &SharePointSiteItem{
		ID:          rs.ID,
		Name:        strings.TrimSpace(rs.Name),
		DisplayName: disp,
		WebURL:      strings.TrimSpace(rs.WebURL),
		Description: strings.TrimSpace(rs.Description),
	}
	drives, err := gc.ListSiteDrives(ctx, ts, region, site.ID, site.DisplayName)
	if err != nil {
		return site, nil, err
	}
	return site, drives, nil
}

// ListSiteDrives returns all document libraries inside one SharePoint site.
func (gc *GraphClient) ListSiteDrives(ctx context.Context, ts oauth2.TokenSource, region, siteID, siteName string) ([]CloudDriveItem, error) {
	if strings.TrimSpace(siteID) == "" {
		return nil, errors.New("siteId is required")
	}
	var resp struct {
		Value []rawGraphDrive `json:"value"`
	}
	if err := gc.doJSON(ctx, ts, region, http.MethodGet, "/sites/"+graphPathSegment(siteID)+"/drives", &resp); err != nil {
		return nil, err
	}
	out := make([]CloudDriveItem, 0, len(resp.Value))
	for _, d := range resp.Value {
		if d.ID == "" || isHiddenSystemDrive(d) {
			continue
		}
		out = append(out, convertRawDrive(d, siteID, siteName))
	}
	return out, nil
}

// GetDriveQuota fetches storage quota for one drive ID (or /me/drive when driveID is empty).
func (gc *GraphClient) GetDriveQuota(ctx context.Context, ts oauth2.TokenSource, region, driveID string) (*DriveQuota, error) {
	endpoint := "/me/drive?$select=id,name,driveType,quota"
	if strings.TrimSpace(driveID) != "" {
		endpoint = "/drives/" + graphPathSegment(driveID) + "?$select=id,name,driveType,quota"
	}
	var raw rawGraphDrive
	if err := gc.doJSON(ctx, ts, region, http.MethodGet, endpoint, &raw); err != nil {
		return nil, err
	}
	item := convertRawDrive(raw, "", "")
	return item.Quota, nil
}

// ListDriveFolders returns immediate child folders for optional subfolder mounting.
func (gc *GraphClient) ListDriveFolders(ctx context.Context, ts oauth2.TokenSource, region, driveID, parentItemID string) ([]CloudFolderItem, error) {
	if strings.TrimSpace(driveID) == "" {
		return nil, errors.New("driveId is required")
	}
	endpoint := "/drives/" + url.PathEscape(driveID) + "/root/children"
	if strings.TrimSpace(parentItemID) != "" && strings.TrimSpace(parentItemID) != "root" {
		endpoint = "/drives/" + url.PathEscape(driveID) + "/items/" + url.PathEscape(parentItemID) + "/children"
	}
	endpoint += "?$select=id,name,folder,webUrl"

	var resp struct {
		Value []struct {
			ID     string `json:"id"`
			Name   string `json:"name"`
			WebURL string `json:"webUrl"`
			Folder *struct {
				ChildCount int `json:"childCount"`
			} `json:"folder"`
		} `json:"value"`
	}
	if err := gc.doJSON(ctx, ts, region, http.MethodGet, endpoint, &resp); err != nil {
		return nil, err
	}
	out := make([]CloudFolderItem, 0, len(resp.Value))
	for _, item := range resp.Value {
		if item.Folder == nil || item.ID == "" {
			continue
		}
		out = append(out, CloudFolderItem{
			ID:         item.ID,
			Name:       item.Name,
			ChildCount: item.Folder.ChildCount,
			WebURL:     item.WebURL,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, nil
}

type persistingTokenSource struct {
	mu          sync.Mutex
	base        oauth2.TokenSource
	lastAccess  string
	lastRefresh string
	onRefresh   func(*oauth2.Token)
}

func (p *persistingTokenSource) Token() (*oauth2.Token, error) {
	tok, err := p.base.Token()
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	changed := tok.AccessToken != p.lastAccess || tok.RefreshToken != p.lastRefresh
	if changed {
		p.lastAccess = tok.AccessToken
		p.lastRefresh = tok.RefreshToken
	}
	cb := p.onRefresh
	p.mu.Unlock()
	if changed && cb != nil {
		cb(tok)
	}
	return tok, nil
}

type accountRecord struct {
	snapshot    AccountSnapshot
	oauthCfg    *oauth2.Config
	tokenSource oauth2.TokenSource
	lastToken   *oauth2.Token
	clientID    string
	clientSec   string
	usePKCE     bool
	minimal     bool
	tenant      string
	avatarBytes []byte
	avatarCType string
}

// AccountRegistry tracks connected Microsoft accounts in memory without exposing OAuth tokens to clients.
type AccountRegistry struct {
	mu       sync.RWMutex
	graph    *GraphClient
	store    *RcloneConfStore
	accounts map[string]*accountRecord
	order    []string
}

// NewAccountRegistry constructs an AccountRegistry backed by GraphClient and RcloneConfStore.
func NewAccountRegistry(graph *GraphClient, store *RcloneConfStore) *AccountRegistry {
	if graph == nil {
		graph = NewGraphClient()
	}
	return &AccountRegistry{
		graph:    graph,
		store:    store,
		accounts: make(map[string]*accountRecord),
	}
}

func hashAccountID(key string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(key))))
	return "acc_" + hex.EncodeToString(sum[:8])
}

func makeSeedTokenSource(ctx context.Context, gc *GraphClient, store *RcloneConfStore, region, tenant, clientID, clientSec string, scopes []string, tok *oauth2.Token, getRemotes func() []string) (*oauth2.Config, oauth2.TokenSource) {
	if tok == nil {
		return nil, nil
	}
	oauthCfg := gc.oauthConfigFor(region, tenant, clientID, clientSec, defaultOAuthRedirectURI, scopes)
	base := oauth2.ReuseTokenSource(tok, oauthCfg.TokenSource(ctx, tok))
	ts := &persistingTokenSource{
		base:        base,
		lastAccess:  tok.AccessToken,
		lastRefresh: tok.RefreshToken,
		onRefresh: func(newTok *oauth2.Token) {
			if store == nil || newTok == nil {
				return
			}
			encoded, err := EncodeOAuth2Token(newTok)
			if err != nil {
				return
			}
			for _, rem := range getRemotes() {
				_ = store.UpdateRemoteToken(rem, encoded)
			}
		},
	}
	return oauthCfg, ts
}

// InitLocal populates placeholder accounts from existing mounts and rclone.conf without network calls.
func (ar *AccountRegistry) InitLocal(mounts []MountRuntime) {
	var remotes []RcloneOneDriveRemote
	if ar.store != nil {
		if list, err := ar.store.ListOneDriveRemotes(); err == nil {
			remotes = list
		}
	}
	remoteMap := make(map[string]RcloneOneDriveRemote, len(remotes))
	for _, r := range remotes {
		remoteMap[strings.ToLower(r.Name)] = r
	}

	ar.mu.Lock()
	defer ar.mu.Unlock()

	usedRemotes := make(map[string]bool)
	for _, rt := range mounts {
		remName := NormalizeRemoteSection(rt.Config.Remote)
		if remName == "" {
			continue
		}
		usedRemotes[strings.ToLower(remName)] = true
		rem, hasRemote := remoteMap[strings.ToLower(remName)]

		email := strings.TrimSpace(rt.Config.AccountEmail)
		key := "remote:" + remName
		if email != "" {
			key = "email:" + email
		}
		id := hashAccountID(key)

		// Check if an existing hydrated account already owns this email or remote name.
		if existingID := ar.findExistingLocked(email, remName); existingID != "" {
			id = existingID
		}

		rec, ok := ar.accounts[id]
		if !ok {
			disp := rt.Config.Label
			if disp == "" {
				disp = remName
			}
			if email != "" {
				disp = strings.Split(email, "@")[0]
			}
			rec = &accountRecord{
				snapshot: AccountSnapshot{
					ID:          id,
					DisplayName: disp,
					Email:       email,
					Region:      rem.Region,
					Status:      "offline",
					StatusLabel: "Đã cấu hình sẵn",
				},
			}
			ar.accounts[id] = rec
			ar.order = append(ar.order, id)
		}
		addUniqueString(&rec.snapshot.Remotes, remName)
		addUniqueString(&rec.snapshot.MountIDs, rt.Config.ID)
		if hasRemote && rec.tokenSource == nil && rem.TokenJSON != "" {
			if tok, err := ParseOAuth2Token(rem.TokenJSON); err == nil {
				rec.lastToken = tok
				rec.clientID = rem.ClientID
				rec.clientSec = rem.ClientSecret
				rec.usePKCE = rem.UsePKCE
				rec.minimal = rem.MinimalScopes
				rec.tenant = rem.Tenant
				accID := id
				rec.oauthCfg, rec.tokenSource = makeSeedTokenSource(
					context.Background(), ar.graph, ar.store, rem.Region, rem.Tenant, rem.ClientID, rem.ClientSecret,
					strings.Fields(rem.AccessScopes), tok, func() []string { return ar.RemotesForAccount(accID) },
				)
			}
		}
	}

	// Also register orphan authenticated OneDrive remotes in rclone.conf not yet attached to a drive.
	for _, rem := range remotes {
		if usedRemotes[strings.ToLower(rem.Name)] || strings.TrimSpace(rem.TokenJSON) == "" {
			continue
		}
		tok, err := ParseOAuth2Token(rem.TokenJSON)
		if err != nil {
			continue
		}
		id := hashAccountID("remote:" + rem.Name)
		if existingID := ar.findExistingLocked("", rem.Name); existingID != "" {
			id = existingID
		}
		if _, ok := ar.accounts[id]; ok {
			continue
		}
		accID := id
		oauthCfg, ts := makeSeedTokenSource(
			context.Background(), ar.graph, ar.store, rem.Region, rem.Tenant, rem.ClientID, rem.ClientSecret,
			strings.Fields(rem.AccessScopes), tok, func() []string { return ar.RemotesForAccount(accID) },
		)
		ar.accounts[id] = &accountRecord{
			snapshot: AccountSnapshot{
				ID:          id,
				DisplayName: rem.Name,
				Region:      rem.Region,
				Status:      "offline",
				StatusLabel: "Đã kết nối",
				Remotes:     []string{rem.Name},
			},
			oauthCfg:    oauthCfg,
			tokenSource: ts,
			lastToken:   tok,
			clientID:    rem.ClientID,
			clientSec:   rem.ClientSecret,
			usePKCE:     rem.UsePKCE,
			minimal:     rem.MinimalScopes,
			tenant:      rem.Tenant,
		}
		ar.order = append(ar.order, id)
	}

	ar.refreshDerivedStatusesLocked(mounts)
}

func (ar *AccountRegistry) findExistingLocked(email, remoteName string) string {
	for _, id := range ar.order {
		rec := ar.accounts[id]
		if rec == nil {
			continue
		}
		if email != "" && strings.EqualFold(rec.snapshot.Email, email) {
			return id
		}
		for _, rem := range rec.snapshot.Remotes {
			if strings.EqualFold(rem, remoteName) {
				return id
			}
		}
	}
	return ""
}

func addUniqueString(slice *[]string, val string) {
	if val == "" {
		return
	}
	for _, cur := range *slice {
		if strings.EqualFold(cur, val) {
			return
		}
	}
	*slice = append(*slice, val)
}

func (ar *AccountRegistry) refreshDerivedStatusesLocked(mounts []MountRuntime) {
	mountByID := make(map[string]MountRuntime, len(mounts))
	mountByRemote := make(map[string][]MountRuntime)
	for _, rt := range mounts {
		mountByID[rt.Config.ID] = rt
		rem := strings.ToLower(NormalizeRemoteSection(rt.Config.Remote))
		mountByRemote[rem] = append(mountByRemote[rem], rt)
	}
	for _, id := range ar.order {
		rec := ar.accounts[id]
		if rec == nil {
			continue
		}
		rec.snapshot.MountIDs = nil
		for _, rem := range rec.snapshot.Remotes {
			for _, rt := range mountByRemote[strings.ToLower(rem)] {
				addUniqueString(&rec.snapshot.MountIDs, rt.Config.ID)
			}
		}
		if len(rec.snapshot.MountIDs) == 0 {
			if rec.snapshot.Status == "" {
				rec.snapshot.Status = "up_to_date"
				rec.snapshot.StatusLabel = "Đã kết nối"
			}
			continue
		}
		hasAuth := false
		hasSyncing := false
		hasWarn := false
		hasHealthy := false
		for _, mid := range rec.snapshot.MountIDs {
			rt, ok := mountByID[mid]
			if !ok {
				continue
			}
			switch rt.State {
			case StateNeedsAuth:
				hasAuth = true
			case StateFailed, StateDegraded, StateBackoff:
				hasWarn = true
			case StateHealthy:
				hasHealthy = true
			}
			if rt.VFSStats != nil && rt.VFSStats.DiskCache != nil {
				if rt.VFSStats.DiskCache.UploadsInProgress > 0 || rt.VFSStats.DiskCache.UploadsQueued > 0 {
					hasSyncing = true
				}
				if rt.VFSStats.DiskCache.UploadsPaused > 0 {
					hasWarn = true
				}
			}
		}
		switch {
		case hasAuth:
			rec.snapshot.Status = "needs_auth"
			rec.snapshot.StatusLabel = "Cần đăng nhập lại"
		case hasWarn:
			rec.snapshot.Status = "warning"
			rec.snapshot.StatusLabel = "Cần chú ý"
		case hasSyncing:
			rec.snapshot.Status = "syncing"
			rec.snapshot.StatusLabel = "Đang đồng bộ"
		case hasHealthy:
			rec.snapshot.Status = "up_to_date"
			rec.snapshot.StatusLabel = "Đã cập nhật"
		default:
			rec.snapshot.Status = "offline"
			rec.snapshot.StatusLabel = "Đang tạm dừng"
		}
	}
}

// RegisterAuthenticatedAccount stores/merges a freshly signed-in Microsoft account and returns its AccountSnapshot.
// If two existing remotes (e.g. OneDrive & SharePoint) share the same Microsoft user, they are automatically merged under one account.
func (ar *AccountRegistry) RegisterAuthenticatedAccount(ctx context.Context, tok *oauth2.Token, user GraphUser, drives []CloudDriveItem, avatar []byte, avatarCT string, clientID, clientSecret, region, tenant string, usePKCE, minimal bool, targetRemote string, mounts []MountRuntime) AccountSnapshot {
	email := user.primaryEmail()
	accKey := user.ID
	if accKey == "" {
		accKey = email
	}
	if accKey == "" {
		accKey = "remote:" + targetRemote
	}
	canonicalID := hashAccountID("ms:" + accKey)

	ar.mu.Lock()
	defer ar.mu.Unlock()

	var quota *DriveQuota
	var webURL string
	for _, d := range drives {
		if d.Quota != nil && (quota == nil || d.DriveType == "personal" || d.DriveType == "business") {
			qCopy := *d.Quota
			quota = &qCopy
		}
		if webURL == "" && d.WebURL != "" {
			webURL = d.WebURL
		}
	}

	// Merge any existing placeholder records matching the same email or targetRemote into canonicalID.
	mergedRemotes := []string{}
	if targetRemote != "" {
		addUniqueString(&mergedRemotes, NormalizeRemoteSection(targetRemote))
	}
	var toDelete []string
	for id, existing := range ar.accounts {
		if id == canonicalID {
			continue
		}
		sameEmail := email != "" && strings.EqualFold(existing.snapshot.Email, email)
		sameRemote := targetRemote != "" && sliceContainsFold(existing.snapshot.Remotes, NormalizeRemoteSection(targetRemote))
		if sameEmail || sameRemote {
			for _, rem := range existing.snapshot.Remotes {
				addUniqueString(&mergedRemotes, rem)
			}
			toDelete = append(toDelete, id)
		}
	}
	for _, oldID := range toDelete {
		delete(ar.accounts, oldID)
	}
	if len(toDelete) > 0 {
		filtered := ar.order[:0]
		for _, id := range ar.order {
			if !sliceContainsFold(toDelete, id) {
				filtered = append(filtered, id)
			}
		}
		ar.order = filtered
	}

	rec, exists := ar.accounts[canonicalID]
	if !exists {
		disp := strings.TrimSpace(user.DisplayName)
		if disp == "" {
			disp = email
		}
		if disp == "" {
			disp = "Tài khoản Microsoft"
		}
		rec = &accountRecord{
			snapshot: AccountSnapshot{
				ID:          canonicalID,
				DisplayName: disp,
				Email:       email,
				Region:      region,
				Status:      "up_to_date",
				StatusLabel: "Đã cập nhật",
			},
		}
		ar.accounts[canonicalID] = rec
		ar.order = append(ar.order, canonicalID)
	} else {
		if strings.TrimSpace(user.DisplayName) != "" {
			rec.snapshot.DisplayName = strings.TrimSpace(user.DisplayName)
		}
		if email != "" {
			rec.snapshot.Email = email
		}
		for _, r := range rec.snapshot.Remotes {
			addUniqueString(&mergedRemotes, r)
		}
	}

	rec.snapshot.Remotes = mergedRemotes
	if quota != nil {
		rec.snapshot.Quota = quota
	}
	if webURL != "" {
		rec.snapshot.WebURL = webURL
	}
	if len(avatar) > 0 {
		rec.avatarBytes = avatar
		rec.avatarCType = avatarCT
		rec.snapshot.HasAvatar = true
	}
	rec.snapshot.Hydrated = true
	rec.lastToken = tok
	rec.clientID = clientID
	rec.clientSec = clientSecret
	rec.usePKCE = usePKCE
	rec.minimal = minimal
	rec.tenant = tenant

	rec.oauthCfg, rec.tokenSource = makeSeedTokenSource(
		context.Background(), ar.graph, ar.store, region, tenant, clientID, clientSecret, nil, tok,
		func() []string { return ar.RemotesForAccount(canonicalID) },
	)
	ar.refreshDerivedStatusesLocked(mounts)
	return cloneAccountSnapshot(rec.snapshot)
}

func sliceContainsFold(items []string, target string) bool {
	for _, it := range items {
		if strings.EqualFold(it, target) {
			return true
		}
	}
	return false
}

func cloneAccountSnapshot(s AccountSnapshot) AccountSnapshot {
	cp := s
	cp.Remotes = append([]string(nil), s.Remotes...)
	cp.MountIDs = append([]string(nil), s.MountIDs...)
	if s.Quota != nil {
		q := *s.Quota
		cp.Quota = &q
	}
	return cp
}

// SyncAccounts hydrates local accounts from Microsoft Graph (merging remotes belonging to the same user).
func (ar *AccountRegistry) SyncAccounts(ctx context.Context, mounts []MountRuntime) {
	ar.mu.RLock()
	ids := append([]string(nil), ar.order...)
	type syncTarget struct {
		id     string
		ts     oauth2.TokenSource
		region string
		remote string
	}
	var targets []syncTarget
	for _, id := range ids {
		rec := ar.accounts[id]
		if rec == nil || rec.tokenSource == nil || rec.snapshot.Hydrated {
			continue
		}
		rem := ""
		if len(rec.snapshot.Remotes) > 0 {
			rem = rec.snapshot.Remotes[0]
		}
		targets = append(targets, syncTarget{
			id:     id,
			ts:     rec.tokenSource,
			region: rec.snapshot.Region,
			remote: rem,
		})
	}
	ar.mu.RUnlock()

	for _, t := range targets {
		cctx, cancel := context.WithTimeout(ctx, 12*time.Second)
		user, err := ar.graph.GetMe(cctx, t.ts, t.region)
		if err != nil {
			cancel()
			var gErr *GraphError
			if errors.As(err, &gErr) && (gErr.StatusCode == http.StatusUnauthorized || gErr.StatusCode == http.StatusForbidden) {
				ar.mu.Lock()
				if rec := ar.accounts[t.id]; rec != nil {
					rec.snapshot.Status = "needs_auth"
					rec.snapshot.StatusLabel = "Cần đăng nhập lại"
				}
				ar.mu.Unlock()
			}
			continue
		}
		drives, _ := ar.graph.GetMyDrives(cctx, t.ts, t.region)
		avatar, avatarCT, _ := ar.graph.GetAvatar(cctx, t.ts, t.region)
		tok, _ := t.ts.Token()
		cancel()

		ar.mu.Lock()
		rec := ar.accounts[t.id]
		ar.mu.Unlock()
		if rec == nil {
			continue
		}
		ar.RegisterAuthenticatedAccount(ctx, tok, user, drives, avatar, avatarCT, rec.clientID, rec.clientSec, rec.snapshot.Region, rec.tenant, rec.usePKCE, rec.minimal, t.remote, mounts)
	}

	ar.mu.Lock()
	ar.refreshDerivedStatusesLocked(mounts)
	ar.mu.Unlock()
}

// List returns UI-safe snapshots of all known accounts.
func (ar *AccountRegistry) List(mounts []MountRuntime) []AccountSnapshot {
	ar.mu.Lock()
	defer ar.mu.Unlock()
	ar.refreshDerivedStatusesLocked(mounts)
	out := make([]AccountSnapshot, 0, len(ar.order))
	for _, id := range ar.order {
		if rec, ok := ar.accounts[id]; ok {
			out = append(out, cloneAccountSnapshot(rec.snapshot))
		}
	}
	return out
}

// RemotesForAccount returns the remote names currently associated with accountID.
func (ar *AccountRegistry) RemotesForAccount(accountID string) []string {
	ar.mu.RLock()
	defer ar.mu.RUnlock()
	rec, ok := ar.accounts[accountID]
	if !ok {
		return nil
	}
	return append([]string(nil), rec.snapshot.Remotes...)
}

// GetTokenAndCredentials returns a fresh OAuth2 token + tokenSource + client parameters for internal backend use.
func (ar *AccountRegistry) GetTokenAndCredentials(accountID string) (oauth2.TokenSource, *oauth2.Token, AccountSnapshot, RcloneOneDriveRemote, error) {
	ar.mu.RLock()
	rec, ok := ar.accounts[accountID]
	if !ok {
		ar.mu.RUnlock()
		return nil, nil, AccountSnapshot{}, RcloneOneDriveRemote{}, fmt.Errorf("không tìm thấy tài khoản %q", accountID)
	}
	ts := rec.tokenSource
	snap := cloneAccountSnapshot(rec.snapshot)
	remMeta := RcloneOneDriveRemote{
		Region:        rec.snapshot.Region,
		ClientID:      rec.clientID,
		ClientSecret:  rec.clientSec,
		UsePKCE:       rec.usePKCE,
		MinimalScopes: rec.minimal,
		Tenant:        rec.tenant,
	}
	ar.mu.RUnlock()

	if ts == nil {
		return nil, nil, snap, remMeta, errors.New("tài khoản này chưa có phiên đăng nhập OAuth; vui lòng đăng nhập lại")
	}
	tok, err := ts.Token()
	if err != nil {
		return ts, nil, snap, remMeta, err
	}
	return ts, tok, snap, remMeta, nil
}

// Avatar returns cached avatar bytes and content type for accountID.
func (ar *AccountRegistry) Avatar(accountID string) ([]byte, string, bool) {
	ar.mu.RLock()
	defer ar.mu.RUnlock()
	rec, ok := ar.accounts[accountID]
	if !ok || !rec.snapshot.HasAvatar || len(rec.avatarBytes) == 0 {
		return nil, "", false
	}
	return append([]byte(nil), rec.avatarBytes...), rec.avatarCType, true
}

// RemoveAccount removes an account record from memory.
func (ar *AccountRegistry) RemoveAccount(accountID string) {
	ar.mu.Lock()
	defer ar.mu.Unlock()
	delete(ar.accounts, accountID)
	filtered := ar.order[:0]
	for _, id := range ar.order {
		if id != accountID {
			filtered = append(filtered, id)
		}
	}
	ar.order = filtered
}
