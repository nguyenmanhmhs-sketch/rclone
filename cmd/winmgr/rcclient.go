package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// RCClient calls the authenticated HTTP RC endpoint of one rclone mount process.
type RCClient struct {
	baseURL  string
	user     string
	pass     string
	httpCli  *http.Client
}

// NewRCClient constructs a loopback RC client with optional Basic Auth credentials.
func NewRCClient(addr, user, pass string) *RCClient {
	return &RCClient{
		baseURL: "http://" + addr,
		user:    user,
		pass:    pass,
		httpCli: &http.Client{Timeout: 10 * time.Second},
	}
}

// VFSStatsResponse represents the relevant fields returned by vfs/stats.
type VFSStatsResponse struct {
	FS            string `json:"fs"`
	InUse         int    `json:"inUse"`
	Busy          bool   `json:"busy,omitempty"`
	MetadataCache *struct {
		Dirs  int `json:"dirs"`
		Files int `json:"files"`
	} `json:"metadataCache,omitempty"`
	DiskCache *struct {
		BytesUsed         int64  `json:"bytesUsed"`
		ErroredFiles      int    `json:"erroredFiles"`
		Files             int    `json:"files"`
		OutOfSpace        bool   `json:"outOfSpace"`
		UploadsInProgress int    `json:"uploadsInProgress"`
		UploadsQueued     int    `json:"uploadsQueued"`
		UploadsPaused     int    `json:"uploadsPaused"`
		Path              string `json:"path"`
	} `json:"diskCache"`
}

// QueueItem represents one entry returned by vfs/queue.
type QueueItem struct {
	Name      string  `json:"name"`
	ID        uint64  `json:"id"`
	Size      int64   `json:"size"`
	Expiry    float64 `json:"expiry"`
	Tries     int     `json:"tries"`
	Delay     float64 `json:"delay"`
	Uploading bool    `json:"uploading"`
	Paused    bool    `json:"paused,omitempty"`
	ErrorKind string  `json:"errorKind,omitempty"`
	LastError string  `json:"lastError,omitempty"`
}

// CoreStatsResponse represents core/stats output.
type CoreStatsResponse struct {
	Speed        float64 `json:"speed"`
	Bytes        int64   `json:"bytes"`
	TotalBytes   int64   `json:"totalBytes"`
	Errors       int     `json:"errors"`
	Transferring []any   `json:"transferring"`
}

// AboutResponse represents storage quota metrics returned by operations/about.
type AboutResponse struct {
	Total   *int64 `json:"total,omitempty"`
	Used    *int64 `json:"used,omitempty"`
	Trashed *int64 `json:"trashed,omitempty"`
	Other   *int64 `json:"other,omitempty"`
	Free    *int64 `json:"free,omitempty"`
}

// RemoteDirItem represents one directory or file entry returned by operations/list or rclone lsjson.
type RemoteDirItem struct {
	Name    string `json:"Name"`
	Path    string `json:"Path"`
	IsDir   bool   `json:"IsDir"`
	Size    int64  `json:"Size,omitempty"`
	ModTime string `json:"ModTime,omitempty"`
}

// TransferredItem represents one completed or failed file transfer from core/transferred.
type TransferredItem struct {
	Name      string `json:"name"`
	Size      int64  `json:"size"`
	Bytes     int64  `json:"bytes"`
	Checked   bool   `json:"checked,omitempty"`
	What      string `json:"what,omitempty"`
	Timestamp int64  `json:"timestamp"`
	Error     string `json:"error,omitempty"`
}

func (c *RCClient) call(ctx context.Context, path string, in any, out any) error {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	} else {
		body = bytes.NewReader([]byte("{}"))
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/"+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.user != "" || c.pass != "" {
		req.SetBasicAuth(c.user, c.pass)
	}

	resp, err := c.httpCli.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("rc %s HTTP %d: %s", path, resp.StatusCode, bytes.TrimSpace(respBytes))
	}
	if out != nil && len(bytes.TrimSpace(respBytes)) > 0 {
		if err := json.Unmarshal(respBytes, out); err != nil {
			return fmt.Errorf("decode rc %s: %w", path, err)
		}
	}
	return nil
}

// VFSStats queries vfs/stats.
func (c *RCClient) VFSStats(ctx context.Context) (*VFSStatsResponse, error) {
	var out VFSStatsResponse
	if err := c.call(ctx, "vfs/stats", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// VFSQueue queries vfs/queue.
func (c *RCClient) VFSQueue(ctx context.Context) ([]QueueItem, error) {
	var out struct {
		Queue []QueueItem `json:"queue"`
	}
	if err := c.call(ctx, "vfs/queue", nil, &out); err != nil {
		return nil, err
	}
	return out.Queue, nil
}

// VFSQueueSetExpiry calls vfs/queue-set-expiry using numeric float64 seconds.
func (c *RCClient) VFSQueueSetExpiry(ctx context.Context, id uint64, expirySeconds float64, relative bool) error {
	return c.call(ctx, "vfs/queue-set-expiry", map[string]any{
		"id":       id,
		"expiry":   expirySeconds,
		"relative": relative,
	}, nil)
}

// VFSRefresh calls vfs/refresh on the target directory.
func (c *RCClient) VFSRefresh(ctx context.Context, dir string, recursive bool) error {
	params := map[string]any{
		"recursive": recursive,
	}
	if dir != "" {
		params["dir"] = dir
	}
	return c.call(ctx, "vfs/refresh", params, nil)
}

// CoreStats queries core/stats.
func (c *RCClient) CoreStats(ctx context.Context) (*CoreStatsResponse, error) {
	var out CoreStatsResponse
	if err := c.call(ctx, "core/stats", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CoreTransferred queries the recent completed and failed file transfers from core/transferred.
func (c *RCClient) CoreTransferred(ctx context.Context) ([]TransferredItem, error) {
	var out struct {
		Transferred []TransferredItem `json:"transferred"`
	}
	if err := c.call(ctx, "core/transferred", nil, &out); err != nil {
		return nil, err
	}
	return out.Transferred, nil
}

// CoreQuit asks the rclone process to exit cleanly.
func (c *RCClient) CoreQuit(ctx context.Context) error {
	return c.call(ctx, "core/quit", nil, nil)
}

// OperationsAbout queries operations/about for the remote filesystem to inspect quota usage.
func (c *RCClient) OperationsAbout(ctx context.Context, fsRemote string) (*AboutResponse, error) {
	params := map[string]any{}
	if strings.TrimSpace(fsRemote) != "" {
		params["fs"] = strings.TrimSpace(fsRemote)
	}
	var out AboutResponse
	if err := c.call(ctx, "operations/about", params, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// OperationsList queries operations/list for immediate directories or items at remotePath.
func (c *RCClient) OperationsList(ctx context.Context, fsRemote, remotePath string, dirsOnly bool) ([]RemoteDirItem, error) {
	params := map[string]any{
		"fs":     strings.TrimSpace(fsRemote),
		"remote": strings.Trim(strings.TrimSpace(remotePath), "/"),
	}
	if dirsOnly {
		params["opt"] = map[string]any{"dirsOnly": true}
	}
	var out struct {
		List []RemoteDirItem `json:"list"`
	}
	if err := c.call(ctx, "operations/list", params, &out); err != nil {
		return nil, err
	}
	return out.List, nil
}
