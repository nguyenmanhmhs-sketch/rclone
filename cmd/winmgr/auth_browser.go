package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"html"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/rclone/rclone/fs/config/obscure"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

const (
	defaultOAuthRedirectURI = "http://localhost:53682/"
	googleDriveScope        = "https://www.googleapis.com/auth/drive"
)

var (
	defaultScopes = []string{"Files.Read", "Files.ReadWrite", "Files.Read.All", "Files.ReadWrite.All", "Sites.Read.All", "offline_access"}
	minimalScopes = []string{"Files.Read", "Files.ReadWrite", "offline_access"}

	// Built-in rclone Google Drive Desktop OAuth client (matching backend/drive); overridable via -ldflags.
	defaultGDriveClientID              = "202264815644.apps.googleusercontent.com"
	defaultGDriveClientSecret          = ""
	defaultGDriveEncryptedClientSecret = "eX8GpZTVx3vxMWVkuuBdDWmAUE6rGhTwVrvG9GhllYccSdj2-mvHVg"

	// ErrOAuthFlowBusy indicates another OAuth browser flow is still waiting for completion.
	ErrOAuthFlowBusy = errors.New("đang có phiên đăng nhập chờ xác nhận; vui lòng hoàn tất hoặc bấm Hủy trước")
	// ErrForbiddenOAuthSession indicates a different Dashboard session attempted to inspect or cancel an OAuth flow.
	ErrForbiddenOAuthSession = errors.New("chỉ phiên đã khởi tạo mới được thao tác phiên đăng nhập này")
)

func resolveDefaultGDriveClientSecret() string {
	if s := strings.TrimSpace(defaultGDriveClientSecret); s != "" {
		return s
	}
	if s, err := obscure.Reveal(defaultGDriveEncryptedClientSecret); err == nil && s != "" {
		return s
	}
	return ""
}

// OAuthLoginRequest describes a browser OAuth sign-in request triggered from the UI.
type OAuthLoginRequest struct {
	Provider      string `json:"provider,omitempty"` // "" / "onedrive" | "gdrive"
	Mode          string `json:"mode"`               // "default" | "pkce"
	Remote        string `json:"remote,omitempty"`
	AccountID     string `json:"accountId,omitempty"`
	Region        string `json:"region,omitempty"`
	Tenant        string `json:"tenant,omitempty"`
	ClientID      string `json:"clientId,omitempty"`
	ClientSecret  string `json:"clientSecret,omitempty"`
	ForceConsent  bool   `json:"forceConsent,omitempty"`
	MinimalScopes bool   `json:"minimalScopes,omitempty"`
	OpenBrowser   *bool  `json:"openBrowser,omitempty"`
	RedirectURI   string `json:"redirectUri,omitempty"`
}

// PKCEChallenge holds one active or completed OAuth2 browser authorization flow.
type PKCEChallenge struct {
	FlowID        string    `json:"flowId"`
	Provider      string    `json:"provider,omitempty"`
	Remote        string    `json:"remote,omitempty"`
	Mode          string    `json:"mode,omitempty"`
	State         string    `json:"-"`
	CodeVerifier  string    `json:"-"`
	CodeChallenge string    `json:"codeChallenge,omitempty"`
	RedirectURI   string    `json:"redirectUri"`
	AuthorizeURL  string    `json:"authorizeUrl,omitempty"`
	BrowserOpened bool      `json:"browserOpened"`
	AccountID     string    `json:"accountId,omitempty"`
	AccountEmail  string    `json:"accountEmail,omitempty"`
	AccountName   string    `json:"accountName,omitempty"`
	CreatedAt     time.Time `json:"createdAt"`
	ExpiresAt     time.Time `json:"expiresAt"`
	Status        string    `json:"status"` // pending | completed | error | cancelled
	Error         string    `json:"error,omitempty"`

	oauthCfg     *oauth2.Config
	clientID     string
	clientSecret string
	region       string
	tenant       string
	usePKCE      bool
	minimal      bool
	forceConsent bool
	ownerSession string
	handled      bool
	cancelCtx    context.CancelFunc
}

// PKCEAuthManager coordinates loopback OAuth2 browser flows outside the Dashboard listener.
type PKCEAuthManager struct {
	mu                 sync.Mutex
	active             *PKCEChallenge
	listener           net.Listener
	server             *http.Server
	rclonePath         string
	rcloneConfig       string
	graph              *GraphClient
	gdrive             *GoogleDriveClient
	googleEndpoint     *oauth2.Endpoint
	openURLFn          func(string) error
	callbackFn         func(ctx context.Context, remote, code, verifier, redirectURI string) error
	onCompleteFn       func(ctx context.Context, ch *PKCEChallenge, tok *oauth2.Token, user GraphUser, drives []CloudDriveItem, avatar []byte, avatarCT string) (AccountSnapshot, error)
	onGoogleCompleteFn func(ctx context.Context, ch *PKCEChallenge, tok *oauth2.Token, about *GoogleDriveAbout) (GoogleDriveAccountSnapshot, error)
	onChangeFn         func()
}

// NewPKCEAuthManager constructs a PKCEAuthManager bound to a specific rclone binary and config file.
func NewPKCEAuthManager(rclonePath, rcloneConfig string) *PKCEAuthManager {
	if rclonePath == "" {
		rclonePath = "rclone"
	}
	return &PKCEAuthManager{
		rclonePath:   rclonePath,
		rcloneConfig: rcloneConfig,
		graph:        NewGraphClient(),
		openURLFn:    OpenApprovedURL,
	}
}

func randomBase64URL(nBytes int) (string, error) {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func loopbackListenAddr(u *url.URL) (string, error) {
	host := u.Hostname()
	if host != "127.0.0.1" && host != "localhost" && host != "::1" {
		return "", fmt.Errorf("redirect URI must use loopback host, got %q", host)
	}
	port := u.Port()
	if port == "" {
		port = "53682"
	}
	listenHost := "127.0.0.1"
	if host == "::1" {
		listenHost = "::1"
	}
	return net.JoinHostPort(listenHost, port), nil
}

// Start begins a legacy PKCE S256 authorization challenge (without auto-opening a browser).
func (am *PKCEAuthManager) Start(remote, clientID, authEndpoint, redirectURI string, scopes []string) (*PKCEChallenge, error) {
	if remote == "" {
		return nil, errors.New("remote is required")
	}
	if redirectURI == "" {
		redirectURI = defaultOAuthRedirectURI
	}
	u, err := url.Parse(redirectURI)
	if err != nil {
		return nil, fmt.Errorf("invalid redirect URI: %w", err)
	}
	listenAddr, err := loopbackListenAddr(u)
	if err != nil {
		return nil, err
	}
	if authEndpoint == "" {
		authEndpoint = "https://login.microsoftonline.com/common/oauth2/v2.0/authorize"
	}

	verifier, err := randomBase64URL(32)
	if err != nil {
		return nil, err
	}
	state, err := randomBase64URL(24)
	if err != nil {
		return nil, err
	}
	flowID, err := randomBase64URL(12)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	am.mu.Lock()
	defer am.mu.Unlock()
	if am.active != nil && am.active.Status == "pending" && time.Now().Before(am.active.ExpiresAt) {
		return nil, errors.New("đang có một cửa sổ đăng nhập Microsoft chưa hoàn tất")
	}
	am.stopListenerLocked()

	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return nil, fmt.Errorf("OAuth callback port %s unavailable: %w", listenAddr, err)
	}

	q := url.Values{}
	q.Set("response_type", "code")
	if clientID != "" {
		q.Set("client_id", clientID)
	}
	q.Set("redirect_uri", redirectURI)
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	q.Set("state", state)
	if len(scopes) > 0 {
		q.Set("scope", joinSpace(scopes))
	}

	authURL := authEndpoint + "?" + q.Encode()
	now := time.Now()
	ch := &PKCEChallenge{
		FlowID:        flowID,
		Remote:        remote,
		Mode:          "pkce",
		State:         state,
		CodeVerifier:  verifier,
		CodeChallenge: challenge,
		RedirectURI:   redirectURI,
		AuthorizeURL:  authURL,
		CreatedAt:     now,
		ExpiresAt:     now.Add(5 * time.Minute),
		Status:        "pending",
		clientID:      clientID,
		usePKCE:       true,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", am.handleCallback)
	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}

	am.active = ch
	am.listener = ln
	am.server = srv

	go func() {
		_ = srv.Serve(ln)
	}()

	return am.redactLocked(ch), nil
}

// StartInteractiveLogin initiates a browser OAuth2 login flow without session scoping.
func (am *PKCEAuthManager) StartInteractiveLogin(req OAuthLoginRequest) (*PKCEChallenge, error) {
	return am.StartInteractiveLoginForSession(req, "")
}

// StartInteractiveLoginForSession initiates a browser OAuth2 login flow bound to ownerSession.
func (am *PKCEAuthManager) StartInteractiveLoginForSession(req OAuthLoginRequest, ownerSession string) (*PKCEChallenge, error) {
	provider := strings.ToLower(strings.TrimSpace(req.Provider))
	switch provider {
	case "", "onedrive":
		provider = "onedrive"
	case "gdrive":
	default:
		return nil, fmt.Errorf("nhà cung cấp OAuth không được hỗ trợ: %q", req.Provider)
	}

	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode != "pkce" {
		mode = "default"
	}

	var redirectURI, listenAddr string
	var clientID, clientSecret string
	var usePKCE bool
	var scopes []string

	if provider == "gdrive" {
		mode = "pkce"
		usePKCE = true
		listenAddr = "127.0.0.1:0"
		scopes = []string{googleDriveScope}
		clientID = strings.TrimSpace(req.ClientID)
		clientSecret = strings.TrimSpace(req.ClientSecret)
		if clientID == "" && clientSecret == "" {
			clientID = strings.TrimSpace(defaultGDriveClientID)
			clientSecret = resolveDefaultGDriveClientSecret()
		}
		if clientID == "" || clientSecret == "" {
			return nil, errors.New("cần nhập đủ Google Client ID và Client Secret (Desktop app) trước khi mở trình duyệt")
		}
	} else {
		redirectURI = strings.TrimSpace(req.RedirectURI)
		if redirectURI == "" {
			redirectURI = defaultOAuthRedirectURI
		}
		u, err := url.Parse(redirectURI)
		if err != nil {
			return nil, fmt.Errorf("redirect URI không hợp lệ: %w", err)
		}
		var lErr error
		listenAddr, lErr = loopbackListenAddr(u)
		if lErr != nil {
			return nil, lErr
		}
		scopes = append([]string(nil), defaultScopes...)
		if req.MinimalScopes {
			scopes = append([]string(nil), minimalScopes...)
		}
		clientID = strings.TrimSpace(req.ClientID)
		usePKCE = mode == "pkce"
		if mode == "default" && clientID == "" {
			clientID = defaultOneDriveClientID
			clientSecret = defaultOneDriveClientSecret()
		}
	}

	state, err := randomBase64URL(24)
	if err != nil {
		return nil, err
	}
	flowID, err := randomBase64URL(12)
	if err != nil {
		return nil, err
	}
	verifier := ""
	challenge := ""
	if usePKCE {
		if provider == "gdrive" {
			verifier = oauth2.GenerateVerifier()
			sum := sha256.Sum256([]byte(verifier))
			challenge = base64.RawURLEncoding.EncodeToString(sum[:])
		} else {
			verifier, err = randomBase64URL(32)
			if err != nil {
				return nil, err
			}
			sum := sha256.Sum256([]byte(verifier))
			challenge = base64.RawURLEncoding.EncodeToString(sum[:])
		}
	}

	am.mu.Lock()
	if am.active != nil && am.active.Status == "pending" && !time.Now().After(am.active.ExpiresAt) {
		am.mu.Unlock()
		return nil, ErrOAuthFlowBusy
	}
	am.stopListenerLocked()

	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		am.mu.Unlock()
		return nil, fmt.Errorf("cổng xác thực %s đang bận: %w", listenAddr, err)
	}
	if provider == "gdrive" {
		_, actualPort, _ := net.SplitHostPort(ln.Addr().String())
		redirectURI = fmt.Sprintf("http://127.0.0.1:%s/", actualPort)
	} else {
		u, _ := url.Parse(redirectURI)
		if u != nil && u.Port() == "0" {
			_, actualPort, _ := net.SplitHostPort(ln.Addr().String())
			u.Host = net.JoinHostPort(u.Hostname(), actualPort)
			redirectURI = u.String()
		}
	}

	var oauthCfg *oauth2.Config
	var authOpts []oauth2.AuthCodeOption
	if provider == "gdrive" {
		ep := google.Endpoint
		if am.googleEndpoint != nil {
			ep = *am.googleEndpoint
		}
		oauthCfg = &oauth2.Config{
			ClientID:     clientID,
			ClientSecret: clientSecret,
			RedirectURL:  redirectURI,
			Scopes:       scopes,
			Endpoint:     ep,
		}
		prompt := "select_account"
		if req.ForceConsent {
			prompt = "select_account consent"
		}
		authOpts = append(authOpts,
			oauth2.AccessTypeOffline,
			oauth2.SetAuthURLParam("prompt", prompt),
			oauth2.S256ChallengeOption(verifier),
		)
	} else {
		oauthCfg = am.graph.oauthConfigFor(req.Region, req.Tenant, clientID, clientSecret, redirectURI, scopes)
		authOpts = append(authOpts, oauth2.SetAuthURLParam("prompt", "select_account"))
		if usePKCE {
			authOpts = append(authOpts,
				oauth2.SetAuthURLParam("code_challenge", challenge),
				oauth2.SetAuthURLParam("code_challenge_method", "S256"),
			)
		}
	}
	authURL := oauthCfg.AuthCodeURL(state, authOpts...)

	now := time.Now()
	ch := &PKCEChallenge{
		FlowID:        flowID,
		Provider:      provider,
		Remote:        strings.TrimSpace(req.Remote),
		Mode:          mode,
		State:         state,
		CodeVerifier:  verifier,
		CodeChallenge: challenge,
		RedirectURI:   redirectURI,
		AuthorizeURL:  authURL,
		AccountID:     strings.TrimSpace(req.AccountID),
		CreatedAt:     now,
		ExpiresAt:     now.Add(5 * time.Minute),
		Status:        "pending",
		oauthCfg:      oauthCfg,
		clientID:      clientID,
		clientSecret:  clientSecret,
		region:        strings.TrimSpace(req.Region),
		tenant:        strings.TrimSpace(req.Tenant),
		usePKCE:       usePKCE,
		minimal:       req.MinimalScopes,
		forceConsent:  req.ForceConsent,
		ownerSession:  ownerSession,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", am.handleCallback)
	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}

	am.active = ch
	am.listener = ln
	am.server = srv
	openFn := am.openURLFn
	changeFn := am.onChangeFn
	am.mu.Unlock()

	go func() {
		_ = srv.Serve(ln)
	}()

	shouldOpen := req.OpenBrowser == nil || *req.OpenBrowser
	opened := false
	if shouldOpen && openFn != nil {
		if openErr := openFn(authURL); openErr == nil {
			opened = true
		}
	}

	am.mu.Lock()
	if am.active == ch {
		ch.BrowserOpened = opened
	}
	snap := am.redactLocked(ch)
	am.mu.Unlock()

	if changeFn != nil {
		changeFn()
	}
	return snap, nil
}

func (am *PKCEAuthManager) redactLocked(ch *PKCEChallenge) *PKCEChallenge {
	if ch == nil {
		return nil
	}
	cp := *ch
	cp.State = ""
	cp.CodeVerifier = ""
	cp.clientSecret = ""
	cp.oauthCfg = nil
	cp.ownerSession = ""
	cp.cancelCtx = nil
	if cp.Provider == "gdrive" {
		// Never expose state-bearing authorization URLs back to JavaScript for Google OAuth.
		cp.AuthorizeURL = ""
		cp.CodeChallenge = ""
	}
	return &cp
}

func (am *PKCEAuthManager) canControlLocked(ch *PKCEChallenge, ownerSession string) bool {
	if ch == nil || ch.Provider != "gdrive" || ownerSession == "" || ch.ownerSession == "" {
		return true
	}
	return ch.ownerSession == ownerSession
}

// Status returns a redacted snapshot of the active or most recent OAuth flow.
func (am *PKCEAuthManager) Status() *PKCEChallenge {
	return am.StatusForSession("")
}

// StatusForSession returns a redacted snapshot visible to ownerSession.
func (am *PKCEAuthManager) StatusForSession(ownerSession string) *PKCEChallenge {
	am.mu.Lock()
	defer am.mu.Unlock()
	if am.active == nil || !am.canControlLocked(am.active, ownerSession) {
		return nil
	}
	return am.redactLocked(am.active)
}

// ReopenBrowser launches the pending flow's authorization URL server-side for ownerSession.
func (am *PKCEAuthManager) ReopenBrowser(ownerSession string) error {
	am.mu.Lock()
	ch := am.active
	if ch == nil || ch.Status != "pending" || time.Now().After(ch.ExpiresAt) {
		am.mu.Unlock()
		return errors.New("không có phiên đăng nhập nào đang chờ")
	}
	if !am.canControlLocked(ch, ownerSession) {
		am.mu.Unlock()
		return ErrForbiddenOAuthSession
	}
	authURL := ch.AuthorizeURL
	openFn := am.openURLFn
	changeFn := am.onChangeFn
	am.mu.Unlock()
	if openFn == nil || authURL == "" {
		return errors.New("không thể mở trình duyệt lúc này")
	}
	if err := openFn(authURL); err != nil {
		return err
	}
	am.mu.Lock()
	if am.active == ch {
		ch.BrowserOpened = true
	}
	am.mu.Unlock()
	if changeFn != nil {
		changeFn()
	}
	return nil
}

// Cancel aborts any pending OAuth challenge and stops its callback listener.
func (am *PKCEAuthManager) Cancel() {
	_ = am.CancelForSession("")
}

// CancelForSession aborts any pending OAuth challenge owned by ownerSession.
func (am *PKCEAuthManager) CancelForSession(ownerSession string) error {
	am.mu.Lock()
	if am.active != nil && !am.canControlLocked(am.active, ownerSession) {
		am.mu.Unlock()
		return ErrForbiddenOAuthSession
	}
	if am.active != nil && am.active.Status == "pending" {
		am.active.Status = "cancelled"
		if am.active.cancelCtx != nil {
			am.active.cancelCtx()
		}
	}
	am.stopListenerLocked()
	changeFn := am.onChangeFn
	am.mu.Unlock()
	if changeFn != nil {
		changeFn()
	}
	return nil
}

func (am *PKCEAuthManager) stopListenerLocked() {
	if am.server != nil {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		_ = am.server.Shutdown(ctx)
		cancel()
		am.server = nil
	}
	if am.listener != nil {
		_ = am.listener.Close()
		am.listener = nil
	}
}

func writeCallbackHTML(w http.ResponseWriter, status int, title, body string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.WriteHeader(status)
	_, _ = w.Write([]byte("<!doctype html><html><head><meta charset='utf-8'><meta name='referrer' content='no-referrer'><title>" + html.EscapeString(title) + "</title></head><body style='font-family:Segoe UI,sans-serif;padding:32px;text-align:center'>" + body + "</body></html>"))
}

func (am *PKCEAuthManager) handleCallback(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet || r.URL.Path != "/" {
		http.Error(w, "Not found", http.StatusNotFound)
		return
	}
	q := r.URL.Query()
	stateVals := q["state"]
	codeVals := q["code"]
	errVals := q["error"]
	if len(stateVals) != 1 || stateVals[0] == "" {
		http.Error(w, "Invalid OAuth state", http.StatusForbidden)
		return
	}
	gotState := stateVals[0]

	am.mu.Lock()
	ch := am.active
	if ch == nil || ch.Status != "pending" || time.Now().After(ch.ExpiresAt) {
		am.mu.Unlock()
		writeCallbackHTML(w, http.StatusGone, "Phiên hết hạn", "<h3>Phiên đăng nhập không còn hiệu lực</h3><p>Vui lòng thử lại từ Cloud Drive.</p>")
		return
	}
	if gotState != ch.State {
		// Reject invalid state without tearing down an active genuine login flow.
		am.mu.Unlock()
		http.Error(w, "OAuth state mismatch", http.StatusForbidden)
		return
	}
	if ch.handled {
		am.mu.Unlock()
		http.Error(w, "OAuth callback already handled", http.StatusGone)
		return
	}
	if len(codeVals) > 1 || len(errVals) > 1 || (len(codeVals) == 1 && len(errVals) == 1) || (len(codeVals) == 0 && len(errVals) == 0) {
		ch.handled = true
		ch.Status = "error"
		ch.Error = "phản hồi OAuth không hợp lệ"
		am.stopListenerLocked()
		changeFn := am.onChangeFn
		am.mu.Unlock()
		if changeFn != nil {
			changeFn()
		}
		http.Error(w, "Invalid OAuth response", http.StatusBadRequest)
		return
	}
	ch.handled = true

	if len(errVals) == 1 && errVals[0] != "" {
		errParam := errVals[0]
		desc := q.Get("error_description")
		ch.Status = "error"
		ch.Error = RedactSensitive(fmt.Sprintf("%s: %s", errParam, desc))
		am.stopListenerLocked()
		changeFn := am.onChangeFn
		am.mu.Unlock()
		if changeFn != nil {
			changeFn()
		}
		writeCallbackHTML(w, http.StatusBadRequest, "Đăng nhập thất bại", "<h3>Đăng nhập chưa hoàn tất</h3><p>"+html.EscapeString(errParam)+"</p><p>Bạn có thể đóng tab này và thử lại trong Cloud Drive.</p>")
		return
	}

	code := codeVals[0]
	if strings.TrimSpace(code) == "" {
		ch.Status = "error"
		ch.Error = "thiếu mã xác thực"
		am.stopListenerLocked()
		changeFn := am.onChangeFn
		am.mu.Unlock()
		if changeFn != nil {
			changeFn()
		}
		http.Error(w, "Missing authorization code", http.StatusBadRequest)
		return
	}

	exchCtx, cancelCtx := context.WithTimeout(context.Background(), 30*time.Second)
	ch.cancelCtx = cancelCtx

	chCopy := *ch
	remote := ch.Remote
	verifier := ch.CodeVerifier
	redirectURI := ch.RedirectURI
	oauthCfg := ch.oauthCfg
	cb := am.callbackFn
	completeFn := am.onCompleteFn
	googleCompleteFn := am.onGoogleCompleteFn
	changeFn := am.onChangeFn
	graph := am.graph
	gdrive := am.gdrive
	am.mu.Unlock()
	defer cancelCtx()

	defer func() {
		am.mu.Lock()
		am.stopListenerLocked()
		am.mu.Unlock()
		if changeFn != nil {
			changeFn()
		}
	}()

	var cbErr error
	var snapID, snapEmail, snapName string

	if cb != nil {
		cbErr = cb(exchCtx, remote, code, verifier, redirectURI)
	} else if oauthCfg != nil {
		var exchOpts []oauth2.AuthCodeOption
		if verifier != "" {
			exchOpts = append(exchOpts, oauth2.VerifierOption(verifier))
		}
		tok, err := oauthCfg.Exchange(exchCtx, code, exchOpts...)
		if err != nil {
			cbErr = fmt.Errorf("không đổi được token OAuth: %s", RedactSensitive(err.Error()))
		} else if chCopy.Provider == "gdrive" {
			if rawScope, ok := tok.Extra("scope").(string); ok && strings.TrimSpace(rawScope) != "" {
				granted := strings.Fields(rawScope)
				if !slices.Contains(granted, googleDriveScope) {
					cbErr = errors.New("tài khoản chưa cấp đủ quyền Google Drive cần thiết")
				}
			}
			if cbErr == nil && gdrive == nil {
				cbErr = errors.New("Google Drive client chưa được khởi tạo")
			}
			var about *GoogleDriveAbout
			if cbErr == nil {
				var aboutErr error
				about, aboutErr = gdrive.GetAbout(exchCtx, oauth2.StaticTokenSource(tok))
				if aboutErr != nil {
					cbErr = fmt.Errorf("không lấy được thông tin tài khoản Google: %v", RedactSensitive(aboutErr.Error()))
				} else if strings.TrimSpace(about.User.PermissionID) == "" {
					cbErr = errors.New("Google không trả mã định danh tài khoản (permissionId)")
				}
			}
			if cbErr == nil && googleCompleteFn != nil {
				am.mu.Lock()
				stillPending := am.active == ch && ch.Status == "pending" && !time.Now().After(ch.ExpiresAt)
				am.mu.Unlock()
				if !stillPending {
					cbErr = errors.New("phiên đăng nhập đã bị hủy hoặc hết hạn")
				} else {
					snap, gErr := googleCompleteFn(exchCtx, &chCopy, tok, about)
					if gErr != nil {
						cbErr = gErr
					} else {
						snapID = snap.ID
						snapEmail = snap.Email
						snapName = snap.DisplayName
					}
				}
			}
		} else if graph != nil {
			ts := oauth2.StaticTokenSource(tok)
			user, userErr := graph.GetMe(exchCtx, ts, chCopy.region)
			if userErr != nil {
				cbErr = fmt.Errorf("không lấy được thông tin tài khoản Microsoft: %v", userErr)
			} else {
				drives, _ := graph.GetMyDrives(exchCtx, ts, chCopy.region)
				avatar, avatarCT, _ := graph.GetAvatar(exchCtx, ts, chCopy.region)
				if completeFn != nil {
					snap, mErr := completeFn(exchCtx, &chCopy, tok, user, drives, avatar, avatarCT)
					if mErr != nil {
						cbErr = mErr
					} else {
						snapID = snap.ID
						snapEmail = snap.Email
						snapName = snap.DisplayName
					}
				}
			}
		}
	}

	am.mu.Lock()
	if am.active == ch && ch.Status == "pending" {
		if cbErr != nil {
			ch.Status = "error"
			ch.Error = RedactSensitive(cbErr.Error())
		} else {
			ch.Status = "completed"
			ch.AccountID = snapID
			ch.AccountEmail = snapEmail
			ch.AccountName = snapName
		}
	}
	finalStatus := ch.Status
	am.mu.Unlock()

	if finalStatus != "completed" || cbErr != nil {
		msg := "phiên đăng nhập đã bị hủy hoặc hết hạn"
		if cbErr != nil {
			msg = cbErr.Error()
		}
		writeCallbackHTML(w, http.StatusInternalServerError, "Xác thực chưa thành công", "<h3>Xác thực chưa thành công</h3><p>"+html.EscapeString(msg)+"</p><p>Bạn có thể đóng tab này và thử lại trong Cloud Drive.</p>")
		return
	}
	display := snapEmail
	if display == "" {
		display = snapName
	}
	heading := "Đăng nhập Microsoft thành công!"
	if chCopy.Provider == "gdrive" {
		heading = "Đăng nhập Google Drive thành công!"
	}
	writeCallbackHTML(w, http.StatusOK, "Đăng nhập thành công", "<h2>"+html.EscapeString(heading)+"</h2><p>"+html.EscapeString(display)+"</p><p>Bạn có thể đóng tab này và quay lại cửa sổ <strong>Cloud Drive</strong>.</p><script>setTimeout(function(){try{window.close();}catch(e){}},1200);</script>")
}

// VerifyRemoteMetadata checks that the configured remote is reachable via rclone about without printing secrets.
func (am *PKCEAuthManager) VerifyRemoteMetadata(ctx context.Context, remote string) error {
	args := []string{"about", "--json", remote}
	if am.rcloneConfig != "" {
		args = append([]string{"--config", am.rcloneConfig}, args...)
	}
	cmd := exec.CommandContext(ctx, am.rclonePath, args...)
	hideConsoleWindow(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("remote metadata verify failed: %s: %w", RedactSensitive(string(out)), err)
	}
	return nil
}

func joinSpace(items []string) string {
	out := ""
	for i, s := range items {
		if i > 0 {
			out += " "
		}
		out += s
	}
	return out
}
