package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
)

func TestGraphClientDiscoverAndURLResolve(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer test-access-tok", r.Header.Get("Authorization"))
		switch {
		case r.URL.Path == "/me":
			_, _ = w.Write([]byte(`{"id":"user-123","displayName":"Manh Nguyen","userPrincipalName":"manh@contoso.com"}`))
		case r.URL.Path == "/me/drives":
			_, _ = w.Write([]byte(`{"value":[{"id":"drv-personal","name":"OneDrive","driveType":"business","webUrl":"https://contoso-my.sharepoint.com/personal/manh/Documents","quota":{"used":512,"total":1024,"remaining":512,"state":"normal"}},{"id":"drv-cache","name":"PersonalCacheLibrary","driveType":"documentLibrary","webUrl":"https://contoso-my.sharepoint.com/personal/manh/PersonalCacheLibrary"},{"id":"drv-guid","name":"C022FB8E-9907-45F9-BF47-A403283F090E","driveType":"personal"},{"id":"drv-meta","name":"ODCMetadataArchive","driveType":"personal"}]}`))
		case r.URL.Path == "/me/drive":
			_, _ = w.Write([]byte(`{"id":"drv-personal","name":"OneDrive","driveType":"business","quota":{"used":512,"total":1024,"remaining":512,"state":"normal"}}`))
		case r.URL.Path == "/me/followedSites":
			_, _ = w.Write([]byte(`{"value":[{"id":"site-1","name":"TeamA","displayName":"Team A Portal","webUrl":"https://contoso.sharepoint.com/sites/TeamA"}]}`))
		case r.URL.Path == "/sites" && r.URL.Query().Get("search") == "*":
			_, _ = w.Write([]byte(`{"value":[{"id":"site-1","name":"TeamA","displayName":"Team A Portal","webUrl":"https://contoso.sharepoint.com/sites/TeamA"},{"id":"site-2","name":"HR","displayName":"HR Docs","webUrl":"https://contoso.sharepoint.com/sites/HR"}]}`))
		case r.URL.Path == "/sites/contoso.sharepoint.com:/sites/PrivateProj":
			_, _ = w.Write([]byte(`{"id":"site-priv","name":"PrivateProj","displayName":"Private Project","webUrl":"https://contoso.sharepoint.com/sites/PrivateProj"}`))
		case r.URL.Path == "/sites/site-priv/drives":
			_, _ = w.Write([]byte(`{"value":[{"id":"drv-sp-1","name":"Documents","driveType":"documentLibrary","webUrl":"https://contoso.sharepoint.com/sites/PrivateProj/Shared%20Documents"},{"id":"drv-hold","name":"Preservation Hold Library","driveType":"documentLibrary","webUrl":"https://contoso.sharepoint.com/sites/PrivateProj/PreservationHoldLibrary"}]}`))
		case r.URL.Path == "/drives/drv-sp-1":
			_, _ = w.Write([]byte(`{"id":"drv-sp-1","name":"Documents","driveType":"documentLibrary","quota":{"used":256,"total":1024}}`))
		case r.URL.Path == "/drives/drv-sp-1/root/children":
			_, _ = w.Write([]byte(`{"value":[{"id":"fld-1","name":"2026 Plans","folder":{"childCount":4}},{"id":"file-1","name":"readme.txt"}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	gc := NewGraphClient()
	gc.graphBaseURL = srv.URL
	ts := oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "test-access-tok", Expiry: time.Now().Add(time.Hour)})

	ctx := context.Background()
	user, err := gc.GetMe(ctx, ts, "")
	require.NoError(t, err)
	assert.Equal(t, "Manh Nguyen", user.DisplayName)
	assert.Equal(t, "manh@contoso.com", user.primaryEmail())

	drives, err := gc.GetMyDrives(ctx, ts, "")
	require.NoError(t, err)
	require.Len(t, drives, 1)
	require.NotNil(t, drives[0].Quota)
	assert.Equal(t, 50, drives[0].Quota.Percent)

	sites, err := gc.DiscoverSharePointSites(ctx, ts, "", "")
	require.NoError(t, err)
	require.Len(t, sites, 2)
	assert.True(t, sites[0].Followed)
	assert.Equal(t, "site-1", sites[0].ID)

	privSite, privDrives, err := gc.ResolveSharePointSiteByURL(ctx, ts, "", "https://contoso.sharepoint.com/sites/PrivateProj/Shared%20Documents")
	require.NoError(t, err)
	assert.Equal(t, "site-priv", privSite.ID)
	require.Len(t, privDrives, 1)
	assert.Equal(t, "documentLibrary", privDrives[0].DriveType)

	q, err := gc.GetDriveQuota(ctx, ts, "", "drv-sp-1")
	require.NoError(t, err)
	require.NotNil(t, q)
	assert.Equal(t, int64(256), q.Used)
	assert.Equal(t, 25, q.Percent)

	folders, err := gc.ListDriveFolders(ctx, ts, "", "drv-sp-1", "")
	require.NoError(t, err)
	require.Len(t, folders, 1)
	assert.Equal(t, "2026 Plans", folders[0].Name)
	assert.Equal(t, 4, folders[0].ChildCount)
}

func TestAccountRegistryMergesRemotesAndRedactsSecrets(t *testing.T) {
	dir := t.TempDir()
	confPath := filepath.Join(dir, "rclone.conf")
	store := NewRcloneConfStore(confPath, "")
	tokJSON := `{"access_token":"super-secret-access","refresh_token":"super-secret-refresh","expiry":"2099-01-01T00:00:00Z"}`
	require.NoError(t, store.UpsertOneDriveRemote(RcloneOneDriveRemote{
		Name:      "onedrive",
		DriveID:   "d1",
		DriveType: "business",
		TokenJSON: tokJSON,
	}))
	require.NoError(t, store.UpsertOneDriveRemote(RcloneOneDriveRemote{
		Name:      "emc-va",
		DriveID:   "d2",
		DriveType: "documentLibrary",
		TokenJSON: tokJSON,
	}))

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/me":
			_, _ = w.Write([]byte(`{"id":"uid-1","displayName":"Manh","mail":"manh@school.edu"}`))
		case "/me/drives":
			_, _ = w.Write([]byte(`{"value":[{"id":"d1","name":"OneDrive","driveType":"business","quota":{"used":25,"total":100}}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	gc := NewGraphClient()
	gc.graphBaseURL = srv.URL
	ar := NewAccountRegistry(gc, store)

	mounts := []MountRuntime{
		{Config: MountConfig{ID: "x", Label: "OneDrive", Remote: "onedrive:", DriveLetter: "X:"}, State: StateHealthy},
		{Config: MountConfig{ID: "y", Label: "SharePoint", Remote: "emc-va:", DriveLetter: "Y:"}, State: StateHealthy},
	}
	ar.InitLocal(mounts)
	ar.SyncAccounts(context.Background(), mounts)

	list := ar.List(mounts)
	require.Len(t, list, 1, "two remotes from the same Microsoft user should merge cleanly into 1 account")
	assert.Equal(t, "Manh", list[0].DisplayName)
	assert.Equal(t, "manh@school.edu", list[0].Email)
	assert.ElementsMatch(t, []string{"onedrive", "emc-va"}, list[0].Remotes)
	assert.ElementsMatch(t, []string{"x", "y"}, list[0].MountIDs)

	raw, err := json.Marshal(list)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "super-secret-access")
	assert.NotContains(t, string(raw), "super-secret-refresh")
}
