package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
)

func pairDashboardTestClient(t *testing.T, handler http.Handler, sec *SecurityManager) (cookies []*http.Cookie, sessTok, csrfTok string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5588/api/session/start", nil)
	req.Host = "127.0.0.1:5588"
	req.Header.Set("Origin", "http://127.0.0.1:5588")
	req.Header.Set("User-Agent", "TestClient")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	var start struct {
		PairingID string `json:"pairingId"`
		Code      string `json:"code"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &start))
	require.NoError(t, sec.ApprovePairing(start.PairingID))

	body, _ := json.Marshal(map[string]string{"pairingId": start.PairingID})
	req = httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5588/api/session/claim", bytes.NewReader(body))
	req.Host = "127.0.0.1:5588"
	req.Header.Set("Origin", "http://127.0.0.1:5588")
	req.Header.Set("User-Agent", "TestClient")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	var claim struct {
		SessionToken string `json:"sessionToken"`
		CSRFToken    string `json:"csrfToken"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &claim))
	return rec.Result().Cookies(), claim.SessionToken, claim.CSRFToken
}

func TestWebUISSEClientGatingConfigValidationAndD2(t *testing.T) {
	mgr, _, _ := newTestManagerFixture(t)
	sec := NewSecurityManager("127.0.0.1:5588", time.Hour, 30*time.Second)
	wui := NewWebUI(mgr, sec, nil, nil)
	wui.pollPeriod = 20 * time.Millisecond
	h := wui.Handler()

	// Root SPA loads cleanly without leaking secrets or accepting ?token=...
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:5588/", nil)
	req.Host = "127.0.0.1:5588"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "rclone-winmgr")

	cookies, sessTok, csrfTok := pairDashboardTestClient(t, h, sec)

	// D2: browser token importer route must NOT be registered on WebUI.
	req = httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5588/api/auth/browser-token/import", strings.NewReader(`{}`))
	req.Host = "127.0.0.1:5588"
	req.Header.Set("Origin", "http://127.0.0.1:5588")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	req.Header.Set(sessionHeaderName, sessTok)
	req.Header.Set(csrfHeaderName, csrfTok)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusNotFound, rec.Code)

	// SSE gating: activeSSEClients rises to 1 while connected and emits sequence-only payload.
	srv := httptest.NewServer(h)
	defer srv.Close()

	sseCtx, cancelSSE := context.WithCancel(context.Background())
	sseReq, err := http.NewRequestWithContext(sseCtx, http.MethodGet, srv.URL+"/api/events", nil)
	require.NoError(t, err)
	sseReq.Host = "127.0.0.1:5588"
	for _, c := range cookies {
		sseReq.AddCookie(c)
	}
	sseResp, err := srv.Client().Do(sseReq)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, sseResp.StatusCode)

	require.Eventually(t, func() bool {
		return wui.ActiveSSEClients() == 1
	}, time.Second, 5*time.Millisecond)

	buf := make([]byte, 256)
	n, _ := sseResp.Body.Read(buf)
	chunk := string(buf[:n])
	assert.Contains(t, chunk, "event: update")
	assert.Contains(t, chunk, `"seq":`)
	assert.NotContains(t, chunk, "onedrive")

	cancelSSE()
	_ = sseResp.Body.Close()
	require.Eventually(t, func() bool {
		return wui.ActiveSSEClients() == 0
	}, time.Second, 5*time.Millisecond)

	// Put config rejects hard_delete=true and handles optimistic save cleanly.
	cfgSnap, _, _ := mgr.Snapshot()
	cfgSnap.Mounts[0].HardDelete = true
	badBody, _ := json.Marshal(map[string]any{"expectedVersion": 1, "config": cfgSnap})
	req = httptest.NewRequest(http.MethodPut, "http://127.0.0.1:5588/api/config", bytes.NewReader(badBody))
	req.Host = "127.0.0.1:5588"
	req.Header.Set("Origin", "http://127.0.0.1:5588")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	req.Header.Set(sessionHeaderName, sessTok)
	req.Header.Set(csrfHeaderName, csrfTok)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusBadRequest, rec.Code)

	// Valid config update increments version cleanly.
	cfgSnap.Mounts[0].HardDelete = false
	cfgSnap.Mounts[0].CacheMaxSize = "15G"
	goodBody, _ := json.Marshal(map[string]any{"expectedVersion": 1, "config": cfgSnap})
	req = httptest.NewRequest(http.MethodPut, "http://127.0.0.1:5588/api/config", bytes.NewReader(goodBody))
	req.Host = "127.0.0.1:5588"
	req.Header.Set("Origin", "http://127.0.0.1:5588")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	req.Header.Set(sessionHeaderName, sessTok)
	req.Header.Set(csrfHeaderName, csrfTok)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	// G07: Stale expectedVersion (1 instead of 2) must return 409 Conflict without overwriting file.
	cfgSnap.Mounts[0].CacheMaxSize = "99G"
	staleBody, _ := json.Marshal(map[string]any{"expectedVersion": 1, "config": cfgSnap})
	req = httptest.NewRequest(http.MethodPut, "http://127.0.0.1:5588/api/config", bytes.NewReader(staleBody))
	req.Host = "127.0.0.1:5588"
	req.Header.Set("Origin", "http://127.0.0.1:5588")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	req.Header.Set(sessionHeaderName, sessTok)
	req.Header.Set(csrfHeaderName, csrfTok)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusConflict, rec.Code)

	// G04: Duplicate X-Idempotency-Key on mount toggle is rejected cleanly.
	toggleReq := func() int {
		r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5588/api/mounts/x/toggle", strings.NewReader(`{"enabled":false,"force":true}`))
		r.Host = "127.0.0.1:5588"
		r.Header.Set("Origin", "http://127.0.0.1:5588")
		for _, c := range cookies {
			r.AddCookie(c)
		}
		r.Header.Set(sessionHeaderName, sessTok)
		r.Header.Set(csrfHeaderName, csrfTok)
		r.Header.Set("X-Idempotency-Key", "dup-key-1")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	assert.Equal(t, http.StatusOK, toggleReq())
	assert.Equal(t, http.StatusConflict, toggleReq())

	saved, err := LoadConfig(mgr.configPath)
	require.NoError(t, err)
	assert.Equal(t, 2, saved.Version)
	assert.Equal(t, "15G", saved.Mounts[0].CacheMaxSize)
	_, statErr := os.Stat(mgr.configPath)
	assert.NoError(t, statErr)
}

func TestWebUISSEMultiClientAndBusyQuitGuard(t *testing.T) {
	mgr, _, servers := newTestManagerFixture(t)
	sec := NewSecurityManager("127.0.0.1:5588", time.Hour, 30*time.Second)
	var quitCalled bool
	wui := NewWebUI(mgr, sec, nil, func() { quitCalled = true })
	wui.pollPeriod = 20 * time.Millisecond
	h := wui.Handler()
	cookies, sessTok, csrfTok := pairDashboardTestClient(t, h, sec)

	// G02: Two concurrent SSE clients share one poller and decrement back to 0 cleanly.
	srv := httptest.NewServer(h)
	defer srv.Close()

	openSSE := func() (context.CancelFunc, *http.Response) {
		cctx, cancel := context.WithCancel(context.Background())
		r, err := http.NewRequestWithContext(cctx, http.MethodGet, srv.URL+"/api/events", nil)
		require.NoError(t, err)
		r.Host = "127.0.0.1:5588"
		for _, c := range cookies {
			r.AddCookie(c)
		}
		resp, err := srv.Client().Do(r)
		require.NoError(t, err)
		return cancel, resp
	}
	c1, r1 := openSSE()
	c2, r2 := openSSE()
	require.Eventually(t, func() bool { return wui.ActiveSSEClients() == 2 }, time.Second, 5*time.Millisecond)
	c1()
	_ = r1.Body.Close()
	require.Eventually(t, func() bool { return wui.ActiveSSEClients() == 1 }, time.Second, 5*time.Millisecond)
	c2()
	_ = r2.Body.Close()
	require.Eventually(t, func() bool { return wui.ActiveSSEClients() == 0 }, time.Second, 5*time.Millisecond)

	// G10: Busy mount blocks /api/app/quit (force=false) and never triggers onQuit.
	require.NoError(t, mgr.StartMount(context.Background(), "x"))
	servers["x"].Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"fs":"x","inUse":2,"diskCache":{"bytesUsed":100,"files":1,"uploadsInProgress":1,"uploadsQueued":0,"uploadsPaused":0}}`))
	})
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5588/api/app/quit", strings.NewReader(`{"force":false}`))
	req.Host = "127.0.0.1:5588"
	req.Header.Set("Origin", "http://127.0.0.1:5588")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	req.Header.Set(sessionHeaderName, sessTok)
	req.Header.Set(csrfHeaderName, csrfTok)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusConflict, rec.Code)
	assert.False(t, quitCalled)
}

func TestPKCEAuthManagerStateValidation(t *testing.T) {
	am := NewPKCEAuthManager("rclone", "")
	ch, err := am.Start("onedrive:", "client123", "", "http://127.0.0.1:0/", []string{"Files.Read", "offline_access"})
	require.NoError(t, err)
	defer am.Cancel()

	assert.Contains(t, ch.AuthorizeURL, "code_challenge_method=S256")
	assert.Contains(t, ch.AuthorizeURL, ch.CodeChallenge)

	// G06: Mismatched state callback must be rejected with 403 Forbidden.
	rec := httptest.NewRecorder()
	am.handleCallback(rec, httptest.NewRequest(http.MethodGet, "/?code=abc&state=wrong_state", nil))
	assert.Equal(t, http.StatusForbidden, rec.Code)

	// Status must redact state and code verifier.
	status := am.Status()
	require.NotNil(t, status)
	assert.Empty(t, status.State)
	assert.Empty(t, status.CodeVerifier)
}

func TestWebUIOneDriveOAuthDiscoverAndMountAPIs(t *testing.T) {
	mgr, _, servers := newTestManagerFixture(t)
	sec := NewSecurityManager("127.0.0.1:5588", time.Hour, 30*time.Second)
	wui := NewWebUI(mgr, sec, nil, nil)
	h := wui.Handler()
	cookies, sessTok, csrfTok := pairDashboardTestClient(t, h, sec)

	mockMS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"api-acc","refresh_token":"api-ref","token_type":"Bearer","expires_in":3600}`))
		case "/me":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"u-web","displayName":"Web User","mail":"webuser@contoso.com"}`))
		case "/me/drives":
			_, _ = w.Write([]byte(`{"value":[{"id":"od-web","name":"OneDrive","driveType":"business","quota":{"used":400,"total":1000,"remaining":600}}]}`))
		case "/me/drive":
			_, _ = w.Write([]byte(`{"id":"od-web","name":"OneDrive","driveType":"business"}`))
		case "/me/followedSites":
			_, _ = w.Write([]byte(`{"value":[{"id":"contoso.sharepoint.com,11111111,22222222","name":"Ops","displayName":"Operations","webUrl":"https://contoso.sharepoint.com/sites/Ops"}]}`))
		case "/sites":
			_, _ = w.Write([]byte(`{"value":[{"id":"contoso.sharepoint.com,11111111,22222222","name":"Ops","displayName":"Operations","webUrl":"https://contoso.sharepoint.com/sites/Ops"}]}`))
		case "/sites/contoso.sharepoint.com,11111111,22222222/drives":
			_, _ = w.Write([]byte(`{"value":[{"id":"lib-ops","name":"Shared Documents","driveType":"documentLibrary","webUrl":"https://contoso.sharepoint.com/sites/Ops/Shared%20Documents"}]}`))
		case "/drives/lib-ops/root/children":
			_, _ = w.Write([]byte(`{"value":[{"id":"f-2026","name":"2026","folder":{"childCount":2}}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockMS.Close()
	mgr.graph.authBaseURL = mockMS.URL
	mgr.graph.graphBaseURL = mockMS.URL
	mgr.auth.openURLFn = func(string) error { return nil }

	zProc := newFakeProc(3003)
	oldStarter := mgr.processStarter
	mgr.processStarter = func(c context.Context, bin string, args []string) (MountProcess, error) {
		for _, a := range args {
			if a == "Z:" {
				return zProc, nil
			}
		}
		return oldStarter(c, bin, args)
	}
	zSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/vfs/stats":
			_, _ = w.Write([]byte(`{"fs":"z","inUse":0,"diskCache":{"bytesUsed":0,"files":0,"uploadsInProgress":0,"uploadsQueued":0,"uploadsPaused":0}}`))
		case "/core/quit":
			_ = zProc.Kill()
			_, _ = w.Write([]byte(`{}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer zSrv.Close()
	oldFactory := mgr.rcFactory
	mgr.rcFactory = func(mc MountConfig, mgrCfg ManagerConfig) *RCClient {
		if _, ok := servers[mc.ID]; ok {
			return oldFactory(mc, mgrCfg)
		}
		return &RCClient{baseURL: zSrv.URL, httpCli: zSrv.Client()}
	}

	authedReq := func(method, target, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "http://127.0.0.1:5588"+target, strings.NewReader(body))
		req.Host = "127.0.0.1:5588"
		req.Header.Set("Origin", "http://127.0.0.1:5588")
		for _, c := range cookies {
			req.AddCookie(c)
		}
		req.Header.Set(sessionHeaderName, sessTok)
		if method != http.MethodGet {
			req.Header.Set(csrfHeaderName, csrfTok)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// Unauthenticated request to /api/accounts must fail with 401.
	unauthReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:5588/api/accounts", nil)
	unauthReq.Host = "127.0.0.1:5588"
	unauthRec := httptest.NewRecorder()
	h.ServeHTTP(unauthRec, unauthReq)
	assert.Equal(t, http.StatusUnauthorized, unauthRec.Code)

	// Start interactive browser OAuth flow cleanly.
	rec := authedReq(http.MethodPost, "/api/oauth/login/start", `{"mode":"default","redirectUri":"http://127.0.0.1:0/"}`)
	require.Equal(t, http.StatusOK, rec.Code)
	var ch PKCEChallenge
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &ch))
	assert.True(t, ch.BrowserOpened)

	u, err := url.Parse(ch.AuthorizeURL)
	require.NoError(t, err)
	cbResp, err := http.Get(ch.RedirectURI + "?code=c123&state=" + url.QueryEscape(u.Query().Get("state")))
	require.NoError(t, err)
	_ = cbResp.Body.Close()
	assert.Equal(t, http.StatusOK, cbResp.StatusCode)

	// List accounts -> Web User appears without exposing tokens.
	rec = authedReq(http.MethodGet, "/api/accounts", "")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.NotContains(t, rec.Body.String(), "api-acc")
	assert.NotContains(t, rec.Body.String(), "api-ref")
	var accOut struct {
		Accounts []AccountSnapshot `json:"accounts"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &accOut))
	var accID string
	for _, a := range accOut.Accounts {
		if a.Email == "webuser@contoso.com" {
			accID = a.ID
		}
	}
	require.NotEmpty(t, accID)

	// Discover drives & sites, site libraries, folders, and free drive letters.
	rec = authedReq(http.MethodGet, "/api/accounts/"+accID+"/discover", "")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "Operations")

	rec = authedReq(http.MethodGet, "/api/accounts/"+accID+"/sites/"+url.PathEscape("contoso.sharepoint.com,11111111,22222222")+"/drives", "")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "lib-ops")

	rec = authedReq(http.MethodGet, "/api/accounts/"+accID+"/drives/lib-ops/folders", "")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "f-2026")

	rec = authedReq(http.MethodGet, "/api/drives/available", "")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "Z:")

	// Attach Z: via /api/mounts/attach and remove via /api/mounts/{id}/remove.
	attachBody, _ := json.Marshal(AttachMountRequest{
		AccountID:   accID,
		Label:       "Ops Library",
		DriveLetter: "Z:",
		DriveID:     "lib-ops",
		DriveType:   "documentLibrary",
		WebURL:      "https://contoso.sharepoint.com/sites/Ops/Shared%20Documents",
	})
	rec = authedReq(http.MethodPost, "/api/mounts/attach", string(attachBody))
	require.Equal(t, http.StatusOK, rec.Code)

	var attachOut struct {
		Mount MountRuntime `json:"mount"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &attachOut))
	require.NotEmpty(t, attachOut.Mount.Config.ID)

	// Reassign Z: -> H: permanently via HTTP API (fake starter handles non-X/Y drives too).
	mgr.freeDrivesFn = func(reserved []string) ([]string, error) {
		used := map[string]bool{"C:": true}
		for _, r := range reserved {
			used[strings.ToUpper(r)] = true
		}
		var out []string
		for ch := byte('Z'); ch >= 'D'; ch-- {
			dl := string([]byte{ch, ':'})
			if !used[dl] {
				out = append(out, dl)
			}
		}
		return out, nil
	}
	oldStarter2 := mgr.processStarter
	mgr.processStarter = func(c context.Context, bin string, args []string) (MountProcess, error) {
		for _, a := range args {
			if a == "H:" {
				hProc := newFakeProc(3004)
				zSrv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/vfs/stats":
						_, _ = w.Write([]byte(`{"fs":"h","inUse":0,"diskCache":{"bytesUsed":0,"files":0,"uploadsInProgress":0,"uploadsQueued":0,"uploadsPaused":0}}`))
					case "/core/quit":
						_ = hProc.Kill()
						_, _ = w.Write([]byte(`{}`))
					default:
						_, _ = w.Write([]byte(`{}`))
					}
				})
				return hProc, nil
			}
		}
		return oldStarter2(c, bin, args)
	}
	rec = authedReq(http.MethodPost, "/api/mounts/"+attachOut.Mount.Config.ID+"/change-letter", `{"driveLetter":"H:"}`)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"drive_letter":"H:"`)

	// Rename, visibility toggle, and reorder endpoints work persistently.
	rec = authedReq(http.MethodPost, "/api/mounts/"+attachOut.Mount.Config.ID+"/rename", `{"label":"Tài liệu Dự án"}`)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"label":"Tài liệu Dự án"`)

	rec = authedReq(http.MethodPost, "/api/mounts/"+attachOut.Mount.Config.ID+"/visibility", `{"hidden":true}`)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"hidden":true`)

	rec = authedReq(http.MethodPost, "/api/mounts/"+attachOut.Mount.Config.ID+"/move", `{"direction":"up","skipHidden":false}`)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"mounts"`)

	rec = authedReq(http.MethodPost, "/api/mounts/"+attachOut.Mount.Config.ID+"/remove", `{}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	// Disconnect account cleanly.
	rec = authedReq(http.MethodPost, "/api/accounts/"+accID+"/disconnect", `{}`)
	require.Equal(t, http.StatusOK, rec.Code)
}

func TestWebUIMegaConnectAndFeedbackEndpoints(t *testing.T) {
	mgr, _, _ := newTestManagerFixture(t)
	sec := NewSecurityManager("127.0.0.1:5588", time.Hour, 30*time.Second)
	wui := NewWebUI(mgr, sec, nil, nil)
	h := wui.Handler()

	cookies, sessTok, csrfTok := pairDashboardTestClient(t, h, sec)
	authedPost := func(path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5588"+path, strings.NewReader(body))
		req.Host = "127.0.0.1:5588"
		req.Header.Set("Origin", "http://127.0.0.1:5588")
		for _, c := range cookies {
			req.AddCookie(c)
		}
		req.Header.Set(sessionHeaderName, sessTok)
		req.Header.Set(csrfHeaderName, csrfTok)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// Unauthenticated feedback compose must fail.
	unauthReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5588/api/feedback/compose", strings.NewReader(`{}`))
	unauthReq.Host = "127.0.0.1:5588"
	unauthReq.Header.Set("Origin", "http://127.0.0.1:5588")
	unauthRec := httptest.NewRecorder()
	h.ServeHTTP(unauthRec, unauthReq)
	assert.Equal(t, http.StatusUnauthorized, unauthRec.Code)

	// Valid feedback compose returns formatted recipient + Gmail + mailto + GitHub URLs.
	rec := authedPost("/api/feedback/compose", `{"topic":"feature_request","severity":"low","title":"Thêm chế độ tối","description":"Rất hữu ích","includeSystemInfo":true}`)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "nguyenmanh.mhs@gmail.com")
	assert.Contains(t, rec.Body.String(), "https://mail.google.com/mail/")

	// Reject disallowed URL in /api/feedback/open.
	rec = authedPost("/api/feedback/open", `{"url":"https://evil.example.com/"}`)
	assert.Equal(t, http.StatusBadRequest, rec.Code)

	// MEGA connect endpoint validates and mounts cleanly via mocked probe.
	var megaProc MountProcess
	rcSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/core/quit" && megaProc != nil {
			_ = megaProc.Kill()
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer rcSrv.Close()
	mgr.rcFactory = func(mc MountConfig, mgrCfg ManagerConfig) *RCClient {
		return NewRCClient(strings.TrimPrefix(rcSrv.URL, "http://"), "", "")
	}
	mgr.freeDrivesFn = func(reserved []string) ([]string, error) { return []string{"M:"}, nil }
	mgr.processStarter = func(ctx context.Context, bin string, args []string) (MountProcess, error) {
		megaProc = newFakeProc(4502)
		return megaProc, nil
	}
	total := int64(20 << 30)
	used := int64(2 << 30)
	mgr.megaProbeFn = func(ctx context.Context, remote string) (*AboutResponse, error) {
		return &AboutResponse{Total: &total, Used: &used}, nil
	}
	rec = authedPost("/api/mega/connect", `{"email":"mega@example.com","password":"pw","label":"MEGA Test","driveLetter":"M:"}`)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"provider":"mega"`)
	assert.Contains(t, rec.Body.String(), `"drive_letter":"M:"`)

	var connectOut struct {
		Mount MountRuntime `json:"mount"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &connectOut))
	rec = authedPost("/api/mega/reconnect", fmt.Sprintf(`{"mountId":%q,"email":"mega2@example.com","password":"newpw"}`, connectOut.Mount.Config.ID))
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"account_email":"mega2@example.com"`)

	// Reject path traversal in /api/mega/folders and attach subpath cleanly.
	badFoldersReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:5588/api/mega/folders?remote="+url.QueryEscape(connectOut.Mount.Config.Remote)+"&path=../secret", nil)
	badFoldersReq.Host = "127.0.0.1:5588"
	for _, c := range cookies {
		badFoldersReq.AddCookie(c)
	}
	badFoldersReq.Header.Set(sessionHeaderName, sessTok)
	badFoldersRec := httptest.NewRecorder()
	h.ServeHTTP(badFoldersRec, badFoldersReq)
	assert.Equal(t, http.StatusBadRequest, badFoldersRec.Code)

	mgr.freeDrivesFn = func(reserved []string) ([]string, error) { return []string{"W:"}, nil }
	rec = authedPost("/api/mega/attach-sub", fmt.Sprintf(`{"remote":%q,"subpath":"Obsidian","driveLetter":"W:"}`, connectOut.Mount.Config.Remote))
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"drive_letter":"W:"`)
	assert.Contains(t, rec.Body.String(), `:Obsidian"`)
}

func TestWebUIGoogleDriveOAuthDiscoverAndMountAPIs(t *testing.T) {
	mgr, _, servers := newTestManagerFixture(t)
	mgr.supportedFlags = map[string]bool{
		"--vfs-recycle-bin":       true,
		"--vfs-conflict-strategy": true,
		"--drive-use-trash":       true,
	}
	sec := NewSecurityManager("127.0.0.1:5588", time.Hour, 30*time.Second)
	wui := NewWebUI(mgr, sec, nil, nil)
	h := wui.Handler()
	cookies, sessTok, csrfTok := pairDashboardTestClient(t, h, sec)

	mockGD := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/token":
			_, _ = w.Write([]byte(`{"access_token":"gd-acc-secret","refresh_token":"gd-ref-secret","token_type":"Bearer","expires_in":3600}`))
		case "/about":
			_, _ = w.Write([]byte(`{"user":{"permissionId":"perm-webui-1","displayName":"GD Web User","emailAddress":"gduser@example.com"},"storageQuota":{"usage":"2048","limit":"1048576"}}`))
		case "/drives":
			_, _ = w.Write([]byte(`{"drives":[{"id":"sd-team-1","name":"Team Drive"}]}`))
		case "/files":
			_, _ = w.Write([]byte(`{"files":[{"id":"f-docs","name":"Docs","mimeType":"application/vnd.google-apps.folder"}]}`))
		case "/files/f-docs":
			_, _ = w.Write([]byte(`{"id":"f-docs","name":"Docs","mimeType":"application/vnd.google-apps.folder","trashed":false}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockGD.Close()

	mgr.gdriveClient.apiBaseURL = mockGD.URL
	mgr.auth.googleEndpoint = &oauth2.Endpoint{
		AuthURL:  mockGD.URL + "/auth",
		TokenURL: mockGD.URL + "/token",
	}
	var openedURL string
	mgr.auth.openURLFn = func(u string) error {
		openedURL = u
		return nil
	}

	var gdProcs []*fakeMountProc
	var gdPID int = 6000
	oldStarter := mgr.processStarter
	mgr.processStarter = func(c context.Context, bin string, args []string) (MountProcess, error) {
		joined := strings.Join(args, " ")
		if strings.Contains(joined, "gd_") || strings.Contains(joined, "Google") || strings.Contains(joined, "Docs") {
			gdPID++
			p := newFakeProc(gdPID)
			gdProcs = append(gdProcs, p)
			return p, nil
		}
		return oldStarter(c, bin, args)
	}
	gdRC := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/vfs/stats":
			_, _ = w.Write([]byte(`{"fs":"gd","inUse":0,"diskCache":{"bytesUsed":0,"files":0,"uploadsInProgress":0,"uploadsQueued":0,"uploadsPaused":0}}`))
		case "/core/quit":
			for _, p := range gdProcs {
				_ = p.Kill()
			}
			_, _ = w.Write([]byte(`{}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer gdRC.Close()
	oldFactory := mgr.rcFactory
	mgr.rcFactory = func(mc MountConfig, mgrCfg ManagerConfig) *RCClient {
		if _, ok := servers[mc.ID]; ok {
			return oldFactory(mc, mgrCfg)
		}
		return &RCClient{baseURL: gdRC.URL, httpCli: gdRC.Client()}
	}

	reqWith := func(method, target, body, idemp string, withSession, withCSRF bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "http://127.0.0.1:5588"+target, strings.NewReader(body))
		req.Host = "127.0.0.1:5588"
		req.Header.Set("Origin", "http://127.0.0.1:5588")
		if withSession {
			for _, c := range cookies {
				req.AddCookie(c)
			}
			req.Header.Set(sessionHeaderName, sessTok)
		}
		if withCSRF && method != http.MethodGet {
			req.Header.Set(csrfHeaderName, csrfTok)
		}
		if idemp != "" {
			req.Header.Set("X-Idempotency-Key", idemp)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// Write requests missing session, CSRF, or idempotency key must be rejected.
	assert.Equal(t, http.StatusUnauthorized, reqWith(http.MethodPost, "/api/oauth/login/start", `{"provider":"gdrive"}`, "k0", false, false).Code)
	assert.Equal(t, http.StatusForbidden, reqWith(http.MethodPost, "/api/oauth/login/start", `{"provider":"gdrive"}`, "k1", true, false).Code)
	assert.Equal(t, http.StatusBadRequest, reqWith(http.MethodPost, "/api/oauth/login/start", `{"provider":"gdrive"}`, "", true, true).Code)

	// Start Google OAuth login with provider=gdrive.
	startBody := `{"provider":"gdrive","clientId":"cid-test","clientSecret":"csec-test","redirectUri":"http://127.0.0.1:0/"}`
	rec := reqWith(http.MethodPost, "/api/oauth/login/start", startBody, "gd-start-1", true, true)
	require.Equal(t, http.StatusOK, rec.Code)
	var ch PKCEChallenge
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &ch))
	assert.Equal(t, "gdrive", ch.Provider)
	assert.Empty(t, ch.AuthorizeURL, "API must not expose state-bearing authorizeUrl for Google OAuth")
	require.NotEmpty(t, openedURL)

	u, err := url.Parse(openedURL)
	require.NoError(t, err)
	cbResp, err := http.Get(ch.RedirectURI + "?code=gdcode&state=" + url.QueryEscape(u.Query().Get("state")))
	require.NoError(t, err)
	_ = cbResp.Body.Close()
	assert.Equal(t, http.StatusOK, cbResp.StatusCode)

	// State endpoint shows Google account without leaking tokens or client secret.
	rec = reqWith(http.MethodGet, "/api/state", "", "", true, false)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.NotContains(t, rec.Body.String(), "gd-acc-secret")
	assert.NotContains(t, rec.Body.String(), "gd-ref-secret")
	assert.NotContains(t, rec.Body.String(), "csec-test")
	assert.Contains(t, rec.Body.String(), "gduser@example.com")

	accID := hashGoogleAccountID("perm-webui-1")

	// Discover My Drive + Shared Drives.
	rec = reqWith(http.MethodGet, "/api/gdrive/discover?accountId="+url.QueryEscape(accID), "", "", true, false)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "Team Drive")

	// Browse folders.
	rec = reqWith(http.MethodGet, "/api/gdrive/folders?accountId="+url.QueryEscape(accID), "", "", true, false)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "f-docs")

	// Attach subfolder without idempotency key fails.
	attachBody, _ := json.Marshal(AttachGoogleDriveRequest{
		AccountID:    accID,
		Label:        "Docs Sub",
		RootFolderID: "f-docs",
	})
	assert.Equal(t, http.StatusBadRequest, reqWith(http.MethodPost, "/api/gdrive/attach", string(attachBody), "", true, true).Code)

	rec = reqWith(http.MethodPost, "/api/gdrive/attach", string(attachBody), "gd-attach-1", true, true)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), `"provider":"gdrive"`)

	// Disconnect without idempotency key fails, then succeeds cleanly when idle.
	discBody := fmt.Sprintf(`{"accountId":%q,"force":false}`, accID)
	assert.Equal(t, http.StatusBadRequest, reqWith(http.MethodPost, "/api/gdrive/disconnect", discBody, "", true, true).Code)
	rec = reqWith(http.MethodPost, "/api/gdrive/disconnect", discBody, "gd-disc-1", true, true)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
}
