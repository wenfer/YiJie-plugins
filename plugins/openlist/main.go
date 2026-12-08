//go:build linux

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wenfer/YiJie-plugins/sdk/plugin"
)

var openlistManifest = plugin.Manifest{
	ID:              "openlist-bridge",
	Name:            "YiJie OpenList 桥接参考插件",
	Version:         "0.4.0",
	ContractVersion: "1.2",
	Entrypoint:      "openlist-plugin",
	Description:     "官方独立 OpenList 桥接参考插件：仅对接用户自建 OpenList 实例，在 5 层 OS 沙箱内通过 UDS 出站代理访问。",
	Capabilities:    []string{"L1.ListDir", "L1.GetPlayURL"},
	ConfigSchema: []plugin.ConfigField{
		{Key: "base_url", Label: "自建 OpenList 地址", Type: "string", Required: true, Default: "http://127.0.0.1:5244", Description: "例如 https://openlist.example.com 或局域网地址"},
		{Key: "username", Label: "OpenList 用户名", Type: "string", Required: false},
		{Key: "password", Label: "OpenList 密码", Type: "secret", Required: false},
		{Key: "token", Label: "OpenList 令牌（与账号密码二选一）", Type: "secret", Required: false},
		{Key: "root_path", Label: "挂载根路径", Type: "string", Required: false, Default: "/"},
		{Key: "mode", Label: "默认投递模式", Type: "string", Required: false, Default: "redirect", Description: "redirect（302）或 proxy（中转）"},
		{Key: "ttl_sec", Label: "直链缓存有效期(秒)", Type: "number", Required: false, Default: "300"},
	},
	Permissions: plugin.Permissions{
		NetworkDomains: []string{"127.0.0.1", "localhost", "*.example.com"},
	},
	Sandbox: &plugin.SandboxMeta{
		RequireOutboundProxy: true,
	},
}

type openlistAdapter struct {
	mu       sync.RWMutex
	cfg      map[string]string
	token    string
	httpCli  *http.Client
}

func newOpenListAdapter() *openlistAdapter {
	return &openlistAdapter{
		cfg:     make(map[string]string),
		httpCli: plugin.HTTPClient(15 * time.Second),
	}
}

func (a *openlistAdapter) Configure(_ context.Context, cfg map[string]string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.cfg = make(map[string]string, len(cfg))
	for k, v := range cfg {
		a.cfg[k] = v
	}
	a.token = strings.TrimSpace(cfg["token"])
	return nil
}

func (a *openlistAdapter) Health(_ context.Context) (bool, string) {
	a.mu.RLock()
	baseURL := strings.TrimSpace(a.cfg["base_url"])
	a.mu.RUnlock()
	if baseURL == "" {
		return false, "base_url 未配置"
	}
	return true, "openlist-bridge ready"
}

func (a *openlistAdapter) ensureToken(ctx context.Context, forceRefresh bool) (string, string, error) {
	a.mu.RLock()
	baseURL := strings.TrimRight(strings.TrimSpace(a.cfg["base_url"]), "/")
	tok := a.token
	staticTok := strings.TrimSpace(a.cfg["token"])
	user := strings.TrimSpace(a.cfg["username"])
	pass := a.cfg["password"]
	a.mu.RUnlock()

	if baseURL == "" {
		return "", "", errors.New("openlist base_url 未配置")
	}
	if err := plugin.CheckNetworkPermission(openlistManifest.Permissions, baseURL); err != nil {
		return "", "", err
	}
	if tok != "" && (!forceRefresh || staticTok != "") {
		return baseURL, tok, nil
	}
	if user == "" || pass == "" {
		return baseURL, tok, nil
	}

	payload, _ := json.Marshal(map[string]string{"username": user, "password": pass})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/api/auth/login", bytes.NewReader(payload))
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.httpCli.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("openlist auth request failed: %w", err)
	}
	defer resp.Body.Close()

	var parsed struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Data    struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&parsed); err != nil {
		return "", "", fmt.Errorf("openlist auth decode error: %w", err)
	}
	if parsed.Code != 200 || strings.TrimSpace(parsed.Data.Token) == "" {
		return "", "", fmt.Errorf("openlist auth rejected (code=%d): %s", parsed.Code, parsed.Message)
	}

	a.mu.Lock()
	a.token = parsed.Data.Token
	a.mu.Unlock()
	return baseURL, parsed.Data.Token, nil
}

func (a *openlistAdapter) postOpenList(ctx context.Context, endpoint string, body any, out any) error {
	baseURL, tok, err := a.ensureToken(ctx, false)
	if err != nil {
		return err
	}
	for attempt := 0; attempt < 2; attempt++ {
		rawBody, _ := json.Marshal(body)
		req, rErr := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+endpoint, bytes.NewReader(rawBody))
		if rErr != nil {
			return rErr
		}
		req.Header.Set("Content-Type", "application/json")
		if tok != "" {
			req.Header.Set("Authorization", tok)
		}
		resp, dErr := a.httpCli.Do(req)
		if dErr != nil {
			return fmt.Errorf("openlist %s request failed: %w", endpoint, dErr)
		}
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		_ = resp.Body.Close()

		var envelope struct {
			Code    int             `json:"code"`
			Message string          `json:"message"`
			Data    json.RawMessage `json:"data"`
		}
		if uErr := json.Unmarshal(data, &envelope); uErr != nil {
			return fmt.Errorf("openlist %s invalid response (status %d)", endpoint, resp.StatusCode)
		}
		if (envelope.Code == 401 || resp.StatusCode == 401) && attempt == 0 {
			_, tok, err = a.ensureToken(ctx, true)
			if err != nil {
				return err
			}
			continue
		}
		if envelope.Code != 200 {
			return fmt.Errorf("openlist %s error (%d): %s", endpoint, envelope.Code, envelope.Message)
		}
		if out != nil && len(envelope.Data) > 0 {
			if uErr := json.Unmarshal(envelope.Data, out); uErr != nil {
				return fmt.Errorf("openlist %s data decode failed: %w", endpoint, uErr)
			}
		}
		return nil
	}
	return errors.New("openlist request exhausted retries")
}

func (a *openlistAdapter) resolveRemotePath(p string) string {
	a.mu.RLock()
	root := strings.TrimSpace(a.cfg["root_path"])
	a.mu.RUnlock()
	if root == "" {
		root = "/"
	}
	cleanSub := path.Clean("/" + strings.TrimSpace(p))
	if root == "/" {
		return cleanSub
	}
	if strings.HasPrefix(cleanSub, path.Clean("/"+root)) {
		return cleanSub
	}
	return path.Clean("/" + strings.Trim(root, "/") + cleanSub)
}

func (a *openlistAdapter) ListDir(ctx context.Context, req plugin.ListDirRequest) (*plugin.ListDirResponse, error) {
	page := 1
	if req.Cursor != "" {
		if p, err := strconv.Atoi(req.Cursor); err == nil && p > 0 {
			page = p
		}
	}
	perPage := int(req.PageSize)
	if perPage <= 0 {
		perPage = 100
	}

	targetPath := a.resolveRemotePath(req.Path)
	var data struct {
		Content []struct {
			Name     string `json:"name"`
			Size     int64  `json:"size"`
			IsDir    bool   `json:"is_dir"`
			Modified string `json:"modified"`
		} `json:"content"`
		Total int64 `json:"total"`
	}
	if err := a.postOpenList(ctx, "/api/fs/list", map[string]any{
		"path":     targetPath,
		"page":     page,
		"per_page": perPage,
		"refresh":  false,
	}, &data); err != nil {
		return nil, err
	}

	entries := make([]plugin.DirEntry, 0, len(data.Content))
	for _, item := range data.Content {
		full := path.Join(targetPath, item.Name)
		var modUnix int64
		if tm, err := time.Parse(time.RFC3339, item.Modified); err == nil {
			modUnix = tm.Unix()
		}
		entries = append(entries, plugin.DirEntry{
			FileID:       strings.TrimPrefix(full, "/"),
			Name:         item.Name,
			IsDir:        item.IsDir,
			SizeBytes:    item.Size,
			ModifiedUnix: modUnix,
		})
	}
	hasMore := int64(page*perPage) < data.Total
	nextCursor := ""
	if hasMore {
		nextCursor = strconv.Itoa(page + 1)
	}
	return &plugin.ListDirResponse{
		Entries:    entries,
		NextCursor: nextCursor,
		HasMore:    hasMore,
	}, nil
}

func (a *openlistAdapter) GetPlayURL(ctx context.Context, req plugin.GetPlayURLRequest) (*plugin.GetPlayURLResponse, error) {
	targetPath := a.resolveRemotePath(req.FileID)
	var data struct {
		RawURL string `json:"raw_url"`
		Sign   string `json:"sign"`
		Name   string `json:"name"`
	}
	if err := a.postOpenList(ctx, "/api/fs/get", map[string]any{
		"path": targetPath,
	}, &data); err != nil {
		return nil, err
	}

	rawURL := strings.TrimSpace(data.RawURL)
	if rawURL == "" {
		a.mu.RLock()
		baseURL := strings.TrimRight(strings.TrimSpace(a.cfg["base_url"]), "/")
		a.mu.RUnlock()
		rawURL = baseURL + "/d/" + strings.TrimLeft(targetPath, "/")
		if data.Sign != "" {
			rawURL += "?sign=" + data.Sign
		}
	}

	a.mu.RLock()
	mode := a.cfg["mode"]
	ttlStr := a.cfg["ttl_sec"]
	a.mu.RUnlock()
	if mode != "proxy" {
		mode = "redirect"
	}
	ttl := 300
	if v, err := strconv.Atoi(ttlStr); err == nil && v > 0 {
		ttl = v
	}

	return &plugin.GetPlayURLResponse{
		URL:           rawURL,
		ExpiresAtUnix: time.Now().UTC().Add(time.Duration(ttl) * time.Second).Unix(),
		Mode:          mode,
		Kind:          "original",
	}, nil
}

func main() {
	if err := plugin.Serve(openlistManifest, newOpenListAdapter()); err != nil {
		log.Fatalf("openlist-plugin exited: %v", err)
	}
}
