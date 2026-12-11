package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/wenfer/YiJie-plugins/internal/dlutil"
	"github.com/wenfer/YiJie-plugins/sdk/pluginv2"
)

const (
	pluginIDOpenList   = "openlist-bridge"
	healthCacheOK      = 2 * time.Minute
	healthCacheError   = 15 * time.Second
	maxHTTPBodyBytes   = 8 * 1024 * 1024
	defaultOpenListTTL = 300
)

// pluginVersion is injected at link time via -ldflags "-X main.pluginVersion=YY.WW.N".
var pluginVersion = "dev"

func openlistManifest() pluginv2.Manifest {
	return pluginv2.Manifest{
		ID:              pluginIDOpenList,
		Name:            "OpenList 网盘桥接",
		Version:         pluginVersion,
		ContractVersion: pluginv2.ContractVersion,
		Entrypoint:      "openlist-plugin",
		Description:     "连接用户自建的 OpenList 实例，提供目录浏览、增量变更枚举与直链/中转播放解析",
		Capabilities: []string{
			pluginv2.CapabilityStorage,
		},
		ConfigSchema: []pluginv2.ConfigField{
			{
				Key:         "base_url",
				Label:       "OpenList 地址",
				Type:        "string",
				Required:    false,
				Description: "自建 OpenList 地址，例如 http://192.168.1.10:5244 或 https://openlist.example.com",
			},
			{
				Key:         "username",
				Label:       "用户名",
				Type:        "string",
				Required:    false,
				Description: "OpenList 登录用户名（与静态令牌二选一）",
			},
			{
				Key:         "password",
				Label:       "密码",
				Type:        "secret",
				Required:    false,
				Description: "OpenList 登录密码",
			},
			{
				Key:         "token",
				Label:       "静态令牌",
				Type:        "secret",
				Required:    false,
				Description: "OpenList 访问令牌（填写后将优先使用该令牌）",
			},
			{
				Key:         "root_path",
				Label:       "挂载根路径",
				Type:        "string",
				Required:    false,
				Default:     "/",
				Description: "浏览与同步的起始路径，默认 /",
			},
			{
				Key:         "mode",
				Label:       "默认交付模式",
				Type:        "select",
				Required:    false,
				Default:     pluginv2.DeliveryModeRedirect,
				Options:     []string{pluginv2.DeliveryModeRedirect, pluginv2.DeliveryModeProxy},
				Description: "redirect（302 重定向直链）或 proxy（由服务端中转拉流）",
			},
			{
				Key:         "ttl_sec",
				Label:       "直链缓存时长(秒)",
				Type:        "number",
				Required:    false,
				Default:     "300",
				Description: "解析返回直链的有效期，默认 300 秒",
			},
		},
		Permissions: pluginv2.Permissions{
			NetworkDomains: []string{"*"},
			ResourceLimits: &pluginv2.ResourceLimits{
				MaxMemoryMB:  128,
				MaxCPUMilli:  500,
				MaxOpenFiles: 256,
				MaxPids:      32,
			},
		},
		Sandbox: &pluginv2.SandboxMeta{
			RequireOutboundProxy: true,
		},
	}
}

type openListConfig struct {
	baseURL     string
	username    string
	password    string
	staticToken string
	rootPath    string
	mode        string
	ttlSec      int
}

type openListPlugin struct {
	mu           sync.Mutex
	perms        pluginv2.Permissions
	cfg          openListConfig
	client       *http.Client
	sessionToken string
	healthUntil  time.Time
	healthCached *pluginv2.HealthResponse
}

func newOpenListPlugin() *openListPlugin {
	perms := openlistManifest().Permissions
	return &openListPlugin{
		perms: perms,
		cfg: openListConfig{
			rootPath: "/",
			mode:     pluginv2.DeliveryModeRedirect,
			ttlSec:   defaultOpenListTTL,
		},
		client: pluginv2.HTTPClientWithPermissions(perms, 15*time.Second),
	}
}

func (p *openListPlugin) Configure(_ context.Context, raw map[string]string) error {
	baseURL, err := dlutil.NormalizeBaseURL(raw["base_url"], "")
	if err != nil {
		return err
	}

	rootPath := strings.TrimSpace(raw["root_path"])
	if rootPath == "" {
		rootPath = "/"
	} else {
		rootPath = path.Clean("/" + rootPath)
	}

	mode := strings.ToLower(strings.TrimSpace(raw["mode"]))
	if mode != pluginv2.DeliveryModeProxy {
		mode = pluginv2.DeliveryModeRedirect
	}

	ttlSec := defaultOpenListTTL
	if rawTTL := strings.TrimSpace(raw["ttl_sec"]); rawTTL != "" {
		if parsed, tErr := strconv.Atoi(rawTTL); tErr == nil && parsed > 0 {
			ttlSec = parsed
		}
	}

	next := openListConfig{
		baseURL:     baseURL,
		username:    strings.TrimSpace(raw["username"]),
		password:    raw["password"],
		staticToken: strings.TrimSpace(raw["token"]),
		rootPath:    rootPath,
		mode:        mode,
		ttlSec:      ttlSec,
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	p.cfg = next
	p.sessionToken = next.staticToken
	p.healthCached = nil
	p.healthUntil = time.Time{}
	p.client = pluginv2.HTTPClientWithPermissions(p.perms, 15*time.Second)
	return nil
}

func (p *openListPlugin) Health(ctx context.Context) (*pluginv2.HealthResponse, error) {
	p.mu.Lock()
	cfg := p.cfg
	if cfg.baseURL == "" {
		p.mu.Unlock()
		return &pluginv2.HealthResponse{
			Healthy: true,
			Message: "awaiting_config",
		}, nil
	}
	if p.healthCached != nil && time.Now().Before(p.healthUntil) {
		cached := *p.healthCached
		p.mu.Unlock()
		return &cached, nil
	}
	p.mu.Unlock()

	var data struct {
		Total int64 `json:"total"`
	}
	err := p.postOpenList(ctx, "/api/fs/list", map[string]any{
		"path":     cfg.rootPath,
		"page":     1,
		"per_page": 1,
		"refresh":  false,
	}, &data)

	var resp pluginv2.HealthResponse
	ttl := healthCacheOK
	if err != nil {
		resp = pluginv2.HealthResponse{Healthy: false, Message: err.Error()}
		ttl = healthCacheError
	} else {
		resp = pluginv2.HealthResponse{
			Healthy: true,
			Message: "connected openlist",
		}
	}

	p.mu.Lock()
	p.healthCached = &resp
	p.healthUntil = time.Now().Add(ttl)
	p.mu.Unlock()
	return &resp, nil
}

func (p *openListPlugin) ListDir(ctx context.Context, req pluginv2.ListDirRequest) (*pluginv2.ListDirResponse, error) {
	page := 1
	if req.Cursor != "" {
		if parsed, err := strconv.Atoi(req.Cursor); err == nil && parsed > 0 {
			page = parsed
		}
	}
	perPage := int(req.PageSize)
	if perPage <= 0 {
		perPage = 100
	}

	reqPath := strings.TrimSpace(req.Path)
	if reqPath == "" {
		reqPath = req.RemoteRef
	}
	targetPath := p.resolveRemotePath(reqPath)

	var data struct {
		Content []struct {
			Name     string `json:"name"`
			Size     int64  `json:"size"`
			IsDir    bool   `json:"is_dir"`
			Modified string `json:"modified"`
		} `json:"content"`
		Total int64 `json:"total"`
	}
	if err := p.postOpenList(ctx, "/api/fs/list", map[string]any{
		"path":     targetPath,
		"page":     page,
		"per_page": perPage,
		"refresh":  false,
	}, &data); err != nil {
		return nil, classifyRPCError(err)
	}

	entries := make([]pluginv2.StorageEntry, 0, len(data.Content))
	for _, item := range data.Content {
		full := path.Join(targetPath, item.Name)
		var modUnix int64
		if tm, err := time.Parse(time.RFC3339, item.Modified); err == nil {
			modUnix = tm.Unix()
		}
		entries = append(entries, pluginv2.StorageEntry{
			RemoteRef:    strings.TrimPrefix(full, "/"),
			Path:         full,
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
	return &pluginv2.ListDirResponse{
		Entries:    entries,
		NextCursor: nextCursor,
		HasMore:    hasMore,
	}, nil
}

func (p *openListPlugin) WatchChanges(ctx context.Context, req pluginv2.WatchChangesRequest) (*pluginv2.WatchChangesResponse, error) {
	pageSize := req.Limit
	if pageSize <= 0 {
		pageSize = 100
	}
	listResp, err := p.ListDir(ctx, pluginv2.ListDirRequest{
		Path:     req.RootPath,
		Cursor:   req.Cursor,
		PageSize: pageSize,
	})
	if err != nil {
		return nil, err
	}

	changes := make([]pluginv2.StorageChange, 0, len(listResp.Entries))
	nowUnix := time.Now().Unix()
	for i := range listResp.Entries {
		e := listResp.Entries[i]
		evUnix := e.ModifiedUnix
		if evUnix <= 0 {
			evUnix = nowUnix
		}
		changes = append(changes, pluginv2.StorageChange{
			Op:        pluginv2.ChangeOpUpsert,
			Entry:     &e,
			RemoteRef: e.RemoteRef,
			EventUnix: evUnix,
		})
	}
	return &pluginv2.WatchChangesResponse{
		Changes:    changes,
		NextCursor: listResp.NextCursor,
		HasMore:    listResp.HasMore,
	}, nil
}

func (p *openListPlugin) ResolveStream(ctx context.Context, req pluginv2.ResolveStreamRequest) (*pluginv2.ResolveStreamResponse, error) {
	ref := strings.TrimSpace(req.RemoteRef)
	if ref == "" {
		return nil, status.Error(codes.InvalidArgument, "remote_ref is required")
	}

	p.mu.Lock()
	cfg := p.cfg
	p.mu.Unlock()
	if cfg.baseURL == "" {
		return nil, status.Error(codes.FailedPrecondition, "OpenList 未配置 base_url")
	}

	targetPath := p.resolveRemotePath(ref)
	var data struct {
		RawURL string `json:"raw_url"`
		Sign   string `json:"sign"`
		Name   string `json:"name"`
		Size   int64  `json:"size"`
	}
	if err := p.postOpenList(ctx, "/api/fs/get", map[string]any{
		"path": targetPath,
	}, &data); err != nil {
		return nil, classifyRPCError(err)
	}

	rawURL := strings.TrimSpace(data.RawURL)
	if rawURL == "" {
		rawURL = cfg.baseURL + "/d/" + strings.TrimLeft(targetPath, "/")
		if data.Sign != "" {
			rawURL += "?sign=" + data.Sign
		}
	}

	mode := cfg.mode
	pref := strings.ToLower(strings.TrimSpace(req.PreferredMode))
	if pref == pluginv2.DeliveryModeProxy || pref == pluginv2.DeliveryModeRedirect {
		mode = pref
	}

	return &pluginv2.ResolveStreamResponse{
		URL:           rawURL,
		ExpiresAtUnix: time.Now().UTC().Add(time.Duration(cfg.ttlSec) * time.Second).Unix(),
		DeliveryMode:  mode,
		StreamKind:    pluginv2.StreamKindOriginal,
		SizeBytes:     data.Size,
	}, nil
}

func (p *openListPlugin) resolveRemotePath(raw string) string {
	p.mu.Lock()
	root := p.cfg.rootPath
	p.mu.Unlock()
	if root == "" {
		root = "/"
	}
	cleanSub := path.Clean("/" + strings.TrimSpace(raw))
	if root == "/" {
		return cleanSub
	}
	if cleanSub == root || strings.HasPrefix(cleanSub, root+"/") {
		return cleanSub
	}
	return path.Clean("/" + strings.Trim(root, "/") + cleanSub)
}

func (p *openListPlugin) ensureToken(ctx context.Context, forceRefresh bool) (string, string, error) {
	p.mu.Lock()
	cfg := p.cfg
	tok := p.sessionToken
	client := p.client
	p.mu.Unlock()

	if cfg.baseURL == "" {
		return "", "", errors.New("OpenList base_url 未配置")
	}
	if tok != "" && (!forceRefresh || cfg.staticToken != "") {
		return cfg.baseURL, tok, nil
	}
	if cfg.username == "" || cfg.password == "" {
		return cfg.baseURL, tok, nil
	}

	payload, _ := json.Marshal(map[string]string{
		"username": cfg.username,
		"password": cfg.password,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.baseURL+"/api/auth/login", bytes.NewReader(payload))
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(req)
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

	p.mu.Lock()
	p.sessionToken = parsed.Data.Token
	p.mu.Unlock()
	return cfg.baseURL, parsed.Data.Token, nil
}

func (p *openListPlugin) postOpenList(ctx context.Context, endpoint string, body any, out any) error {
	baseURL, tok, err := p.ensureToken(ctx, false)
	if err != nil {
		return err
	}
	rawBody, err := json.Marshal(body)
	if err != nil {
		return err
	}

	for attempt := 0; attempt < 2; attempt++ {
		p.mu.Lock()
		client := p.client
		p.mu.Unlock()

		req, rErr := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+endpoint, bytes.NewReader(rawBody))
		if rErr != nil {
			return rErr
		}
		req.Header.Set("Content-Type", "application/json")
		if tok != "" {
			req.Header.Set("Authorization", tok)
		}

		resp, dErr := client.Do(req)
		if dErr != nil {
			return fmt.Errorf("openlist %s request failed: %w", endpoint, dErr)
		}
		data, _ := io.ReadAll(io.LimitReader(resp.Body, maxHTTPBodyBytes))
		_ = resp.Body.Close()

		var envelope struct {
			Code    int             `json:"code"`
			Message string          `json:"message"`
			Data    json.RawMessage `json:"data"`
		}
		if uErr := json.Unmarshal(data, &envelope); uErr != nil {
			return fmt.Errorf("openlist %s invalid response (HTTP %d)", endpoint, resp.StatusCode)
		}
		if (envelope.Code == 401 || resp.StatusCode == 401) && attempt == 0 {
			_, tok, err = p.ensureToken(ctx, true)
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

func classifyRPCError(err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	if strings.Contains(msg, "未配置") {
		return status.Error(codes.FailedPrecondition, msg)
	}
	if strings.Contains(msg, "auth") {
		return status.Error(codes.Unauthenticated, msg)
	}
	return status.Error(codes.Unavailable, msg)
}

func main() {
	if err := pluginv2.ServeArgs(openlistManifest(), newOpenListPlugin(), os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		os.Exit(1)
	}
}
