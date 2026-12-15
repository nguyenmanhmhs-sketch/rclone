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
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"
)

const defaultOAuthRedirectURI = "http://localhost:53682/"

var (
	defaultScopes = []string{"Files.Read", "Files.ReadWrite", "Files.Read.All", "Files.ReadWrite.All", "Sites.Read.All", "offline_access"}
	minimalScopes = []string{"Files.Read", "Files.ReadWrite", "offline_access"}
)

// OAuthLoginRequest describes a browser OAuth sign-in request triggered from the UI.
type OAuthLoginRequest struct {
	Mode          string `json:"mode"` // "default" | "pkce"
	Remote        string `json:"remote,omitempty"`
	AccountID     string `json:"accountId,omitempty"`
	Region        string `json:"region,omitempty"`
	Tenant        string `json:"tenant,omitempty"`
	ClientID      string `json:"clientId,omitempty"`
	MinimalScopes bool   `json:"minimalScopes,omitempty"`
	OpenBrowser   *bool  `json:"openBrowser,omitempty"`
	RedirectURI   string `json:"redirectUri,omitempty"`
}

// PKCEChallenge holds one active or completed OAuth2 browser authorization flow.
type PKCEChallenge struct {
	FlowID        string    `json:"flowId"`
	Remote        string    `json:"remote,omitempty"`
	Mode          string    `json:"mode,omitempty"`
	State         string    `json:"-"`
	CodeVerifier  string    `json:"-"`
	CodeChallenge string    `json:"codeChallenge,omitempty"`
	RedirectURI   string    `json:"redirectUri"`
	AuthorizeURL  string    `json:"authorizeUrl"`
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
}

// PKCEAuthManager coordinates loopback OAuth2 browser flows outside the Dashboard listener.
type PKCEAuthManager struct {
	mu           sync.Mutex
	active       *PKCEChallenge
	listener     net.Listener
	server       *http.Server
	rclonePath   string
	rcloneConfig string
	graph        *GraphClient
	openURLFn    func(string) error
	callbackFn   func(ctx context.Context, remote, code, verifier, redirectURI string) error
	onCompleteFn func(ctx context.Context, ch *PKCEChallenge, tok *oauth2.Token, user GraphUser, drives []CloudDriveItem, avatar []byte, avatarCT string) (AccountSnapshot, error)
	onChangeFn   func()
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

// StartInteractiveLogin initiates a browser OAuth2 login flow (default client or custom PKCE)
// and automatically opens the user's browser at the Microsoft account picker.
func (am *PKCEAuthManager) StartInteractiveLogin(req OAuthLoginRequest) (*PKCEChallenge, error) {
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode != "pkce" {
		mode = "default"
	}
	redirectURI := strings.TrimSpace(req.RedirectURI)
	if redirectURI == "" {
		redirectURI = defaultOAuthRedirectURI
	}
	u, err := url.Parse(redirectURI)
	if err != nil {
		return nil, fmt.Errorf("redirect URI không hợp lệ: %w", err)
	}
	listenAddr, err := loopbackListenAddr(u)
	if err != nil {
		return nil, err
	}

	scopes := append([]string(nil), defaultScopes...)
	if req.MinimalScopes {
		scopes = append([]string(nil), minimalScopes...)
	}

	clientID := strings.TrimSpace(req.ClientID)
	clientSecret := ""
	usePKCE := mode == "pkce"
	if mode == "default" && clientID == "" {
		clientID = defaultOneDriveClientID
		clientSecret = defaultOneDriveClientSecret()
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
		verifier, err = randomBase64URL(32)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256([]byte(verifier))
		challenge = base64.RawURLEncoding.EncodeToString(sum[:])
	}

	am.mu.Lock()
	am.stopListenerLocked()

	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		am.mu.Unlock()
		return nil, fmt.Errorf("cổng xác thực %s đang bận: %w", listenAddr, err)
	}
	if u.Port() == "0" {
		_, actualPort, _ := net.SplitHostPort(ln.Addr().String())
		u.Host = net.JoinHostPort(u.Hostname(), actualPort)
		redirectURI = u.String()
	}

	oauthCfg := am.graph.oauthConfigFor(req.Region, req.Tenant, clientID, clientSecret, redirectURI, scopes)
	var authOpts []oauth2.AuthCodeOption
	authOpts = append(authOpts, oauth2.SetAuthURLParam("prompt", "select_account"))
	if usePKCE {
		authOpts = append(authOpts,
			oauth2.SetAuthURLParam("code_challenge", challenge),
			oauth2.SetAuthURLParam("code_challenge_method", "S256"),
		)
	}
	authURL := oauthCfg.AuthCodeURL(state, authOpts...)

	now := time.Now()
	ch := &PKCEChallenge{
		FlowID:        flowID,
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
	return &cp
}

// Status returns a redacted snapshot of the active or most recent OAuth flow.
func (am *PKCEAuthManager) Status() *PKCEChallenge {
	am.mu.Lock()
	defer am.mu.Unlock()
	if am.active == nil {
		return nil
	}
	return am.redactLocked(am.active)
}

// Cancel aborts any pending OAuth challenge and stops its callback listener.
func (am *PKCEAuthManager) Cancel() {
	am.mu.Lock()
	if am.active != nil && am.active.Status == "pending" {
		am.active.Status = "cancelled"
	}
	am.stopListenerLocked()
	changeFn := am.onChangeFn
	am.mu.Unlock()
	if changeFn != nil {
		changeFn()
	}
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

func (am *PKCEAuthManager) handleCallback(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	q := r.URL.Query()
	gotState := q.Get("state")
	code := q.Get("code")
	errParam := q.Get("error")

	am.mu.Lock()
	ch := am.active
	if ch == nil || ch.Status != "pending" || time.Now().After(ch.ExpiresAt) {
		am.mu.Unlock()
		http.Error(w, "Phiên đăng nhập không còn hiệu lực. Vui lòng thử lại từ rclone-winmgr.", http.StatusGone)
		return
	}
	if gotState == "" || gotState != ch.State {
		am.mu.Unlock()
		http.Error(w, "OAuth state mismatch", http.StatusForbidden)
		return
	}
	if errParam != "" {
		desc := q.Get("error_description")
		ch.Status = "error"
		ch.Error = RedactSensitive(fmt.Sprintf("%s: %s", errParam, desc))
		am.stopListenerLocked()
		changeFn := am.onChangeFn
		am.mu.Unlock()
		if changeFn != nil {
			changeFn()
		}
		http.Error(w, "Đăng nhập thất bại: "+html.EscapeString(errParam), http.StatusBadRequest)
		return
	}
	if code == "" {
		am.mu.Unlock()
		http.Error(w, "Missing authorization code", http.StatusBadRequest)
		return
	}

	remote := ch.Remote
	verifier := ch.CodeVerifier
	redirectURI := ch.RedirectURI
	oauthCfg := ch.oauthCfg
	cb := am.callbackFn
	completeFn := am.onCompleteFn
	changeFn := am.onChangeFn
	graph := am.graph
	am.mu.Unlock()

	defer func() {
		am.mu.Lock()
		am.stopListenerLocked()
		am.mu.Unlock()
		if changeFn != nil {
			changeFn()
		}
	}()

	var cbErr error
	var snap AccountSnapshot

	if cb != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		cbErr = cb(ctx, remote, code, verifier, redirectURI)
		cancel()
	} else if oauthCfg != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		var exchOpts []oauth2.AuthCodeOption
		if verifier != "" {
			exchOpts = append(exchOpts, oauth2.VerifierOption(verifier))
		}
		tok, err := oauthCfg.Exchange(ctx, code, exchOpts...)
		if err != nil {
			cbErr = fmt.Errorf("không đổi được token OAuth: %s", RedactSensitive(err.Error()))
		} else if graph != nil {
			ts := oauth2.StaticTokenSource(tok)
			user, userErr := graph.GetMe(ctx, ts, ch.region)
			if userErr != nil {
				cbErr = fmt.Errorf("không lấy được thông tin tài khoản Microsoft: %v", userErr)
			} else {
				drives, _ := graph.GetMyDrives(ctx, ts, ch.region)
				avatar, avatarCT, _ := graph.GetAvatar(ctx, ts, ch.region)
				if completeFn != nil {
					snap, cbErr = completeFn(ctx, ch, tok, user, drives, avatar, avatarCT)
				}
			}
		}
		cancel()
	}

	am.mu.Lock()
	if am.active == ch {
		if cbErr != nil {
			ch.Status = "error"
			ch.Error = RedactSensitive(cbErr.Error())
		} else {
			ch.Status = "completed"
			ch.AccountID = snap.ID
			ch.AccountEmail = snap.Email
			ch.AccountName = snap.DisplayName
		}
	}
	am.mu.Unlock()

	if cbErr != nil {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("<!doctype html><html><body style='font-family:Segoe UI,sans-serif;padding:24px'><h3>Xác thực chưa thành công</h3><p>" + html.EscapeString(cbErr.Error()) + "</p><p>Bạn có thể đóng tab này và thử lại trong rclone-winmgr.</p></body></html>"))
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	display := snap.Email
	if display == "" {
		display = snap.DisplayName
	}
	_, _ = w.Write([]byte("<!doctype html><html><head><meta charset='utf-8'><title>Đăng nhập thành công</title></head><body style='font-family:Segoe UI,sans-serif;padding:32px;text-align:center'><h2>Đăng nhập Microsoft thành công!</h2><p>" + html.EscapeString(display) + "</p><p>Bạn có thể đóng tab này và quay lại cửa sổ <strong>rclone-winmgr</strong>.</p><script>setTimeout(function(){try{window.close();}catch(e){}},1200);</script></body></html>"))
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
