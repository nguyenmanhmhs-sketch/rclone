package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
)

func TestInteractiveOAuthAutoOpenAndAccountCallback(t *testing.T) {
	mockSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"tok-acc-1","refresh_token":"tok-ref-1","token_type":"Bearer","expires_in":3600}`))
		case "/me":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"ms-uid-99","displayName":"Nguyen Van A","mail":"nva@company.com"}`))
		case "/me/drives":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"value":[{"id":"drv-1","name":"OneDrive","driveType":"business","webUrl":"https://company-my.sharepoint.com","quota":{"used":200,"total":1000}}]}`))
		case "/me/drive":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"drv-1","name":"OneDrive","driveType":"business"}`))
		case "/me/photo/$value":
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockSrv.Close()

	store := NewRcloneConfStore(t.TempDir()+"/rclone.conf", "")
	gc := NewGraphClient()
	gc.authBaseURL = mockSrv.URL
	gc.graphBaseURL = mockSrv.URL
	accounts := NewAccountRegistry(gc, store)

	am := NewPKCEAuthManager("rclone", store.ResolvePath())
	am.graph = gc

	var openedURL string
	am.openURLFn = func(u string) error {
		openedURL = u
		return nil
	}
	var changeCount atomic.Int32
	am.onChangeFn = func() { changeCount.Add(1) }
	am.onCompleteFn = func(_ context.Context, ch *PKCEChallenge, tok *oauth2.Token, user GraphUser, drives []CloudDriveItem, avatar []byte, avatarCT string) (AccountSnapshot, error) {
		snap := accounts.RegisterAuthenticatedAccount(context.Background(), tok, user, drives, avatar, avatarCT, ch.clientID, ch.clientSecret, ch.region, ch.tenant, ch.usePKCE, ch.minimal, "", nil)
		return snap, nil
	}

	ch, err := am.StartInteractiveLogin(OAuthLoginRequest{
		Mode:        "default",
		RedirectURI: "http://127.0.0.1:0/",
	})
	require.NoError(t, err)
	assert.True(t, ch.BrowserOpened)
	assert.Contains(t, openedURL, "prompt=select_account")
	assert.Contains(t, ch.AuthorizeURL, mockSrv.URL+"/authorize")

	parsedAuth, err := url.Parse(ch.AuthorizeURL)
	require.NoError(t, err)
	state := parsedAuth.Query().Get("state")
	require.NotEmpty(t, state)

	resp, err := http.Get(ch.RedirectURI + "?code=authcode-123&state=" + url.QueryEscape(state))
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)

	st := am.Status()
	require.NotNil(t, st)
	assert.Equal(t, "completed", st.Status)
	assert.Equal(t, "nva@company.com", st.AccountEmail)
	assert.GreaterOrEqual(t, changeCount.Load(), int32(2))

	accList := accounts.List(nil)
	require.Len(t, accList, 1)
	assert.Equal(t, "Nguyen Van A", accList[0].DisplayName)
	assert.Equal(t, "nva@company.com", accList[0].Email)
}

func TestInteractiveOAuthOneDrivePersonalMSAFallback(t *testing.T) {
	mockSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"msa-tok","refresh_token":"msa-ref","token_type":"Bearer","expires_in":3600}`))
		case "/me":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"code":"UnknownError","message":""}}`))
		case "/me/drive":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"drv-msa-1","name":"OneDrive","driveType":"personal","webUrl":"https://onedrive.live.com/?cid=abc","owner":{"user":{"id":"msa-cid-1","displayName":"Manh Personal","email":"manh.live@outlook.com"}},"quota":{"used":500,"total":5000}}`))
		case "/me/drives":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"value":[{"id":"drv-msa-1","name":"OneDrive","driveType":"personal","webUrl":"https://onedrive.live.com/?cid=abc","quota":{"used":500,"total":5000}}]}`))
		case "/me/photo/$value":
			w.WriteHeader(http.StatusUnauthorized)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockSrv.Close()

	store := NewRcloneConfStore(t.TempDir()+"/rclone.conf", "")
	gc := NewGraphClient()
	gc.authBaseURL = mockSrv.URL
	gc.graphBaseURL = mockSrv.URL
	accounts := NewAccountRegistry(gc, store)

	am := NewPKCEAuthManager("rclone", store.ResolvePath())
	am.graph = gc
	am.openURLFn = func(string) error { return nil }
	am.onCompleteFn = func(_ context.Context, ch *PKCEChallenge, tok *oauth2.Token, user GraphUser, drives []CloudDriveItem, avatar []byte, avatarCT string) (AccountSnapshot, error) {
		return accounts.RegisterAuthenticatedAccount(context.Background(), tok, user, drives, avatar, avatarCT, ch.clientID, ch.clientSecret, ch.region, ch.tenant, ch.usePKCE, ch.minimal, "", nil), nil
	}

	ch, err := am.StartInteractiveLogin(OAuthLoginRequest{Mode: "default", RedirectURI: "http://127.0.0.1:0/"})
	require.NoError(t, err)
	parsedAuth, err := url.Parse(ch.AuthorizeURL)
	require.NoError(t, err)
	resp, err := http.Get(ch.RedirectURI + "?code=M.C530_BAY.2.U.MsaArtifacts.xyz&state=" + url.QueryEscape(parsedAuth.Query().Get("state")))
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)

	st := am.Status()
	require.NotNil(t, st)
	assert.Equal(t, "completed", st.Status)
	assert.Equal(t, "manh.live@outlook.com", st.AccountEmail)
	assert.Equal(t, "Manh Personal", st.AccountName)
}

func TestGoogleDriveOAuthCancelDeniedAndBrowserOpenFail(t *testing.T) {
	mgr, _, _ := newTestManagerFixture(t)
	am := mgr.auth

	var openedURL string
	am.openURLFn = func(u string) error {
		openedURL = u
		return errors.New("browser unavailable")
	}
	am.googleEndpoint = &oauth2.Endpoint{
		AuthURL:  "http://127.0.0.1:1/auth",
		TokenURL: "http://127.0.0.1:1/token",
	}

	// Browser open failure leaves flow pending with BrowserOpened == false so user can cancel or reopen.
	ch, err := am.StartInteractiveLoginForSession(OAuthLoginRequest{
		Provider:     "gdrive",
		ClientID:     "cid",
		ClientSecret: "csec",
	}, "sess-1")
	require.NoError(t, err)
	assert.False(t, ch.BrowserOpened)
	assert.Equal(t, "pending", ch.Status)
	assert.Empty(t, ch.AuthorizeURL)

	// Cancel succeeds for owning session.
	require.NoError(t, am.CancelForSession("sess-1"))
	st := am.StatusForSession("sess-1")
	require.NotNil(t, st)
	assert.Equal(t, "cancelled", st.Status)

	// Access denied callback transitions flow cleanly to error state.
	am.openURLFn = func(u string) error {
		openedURL = u
		return nil
	}
	ch2, err := am.StartInteractiveLoginForSession(OAuthLoginRequest{
		Provider:     "gdrive",
		ClientID:     "cid",
		ClientSecret: "csec",
	}, "sess-2")
	require.NoError(t, err)
	parsed, err := url.Parse(openedURL)
	require.NoError(t, err)
	resp, err := http.Get(ch2.RedirectURI + "?error=access_denied&state=" + url.QueryEscape(parsed.Query().Get("state")))
	require.NoError(t, err)
	_ = resp.Body.Close()

	st2 := am.StatusForSession("sess-2")
	require.NotNil(t, st2)
	assert.Equal(t, "error", st2.Status)
}
