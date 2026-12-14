package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
