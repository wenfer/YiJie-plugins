package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/url"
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
	pluginIDQB       = "qbittorrent-transfer"
	healthCacheOK    = 2 * time.Minute
	healthCacheError = 15 * time.Second
	maxHTTPBodyBytes = 4 * 1024 * 1024
)

// pluginVersion is injected at link time via -ldflags "-X main.pluginVersion=YY.WW.N".
var pluginVersion = "dev"

func qbittorrentManifest() pluginv2.Manifest {
	return pluginv2.Manifest{
		ID:              pluginIDQB,
		Name:            "qBittorrent 下载器",
		Version:         pluginVersion,
		ContractVersion: pluginv2.ContractVersion,
		Entrypoint:      "qbittorrent-plugin",
		Description:     "连接 qBittorrent WebUI v2，将磁力链接、种子与下载链接接入待入库并回传本地产物路径",
		Capabilities: []string{
			pluginv2.CapabilityTransfer,
		},
		TransferSchemes: []string{"magnet", "torrent+base64", "http", "https"},
		ConfigSchema: []pluginv2.ConfigField{
			{
				Key:         "base_url",
				Label:       "WebUI 地址",
				Type:        "string",
				Required:    false,
				Description: "qBittorrent WebUI 地址，例如 http://192.168.1.10:8080",
			},
			{
				Key:         "username",
				Label:       "用户名",
				Type:        "string",
				Required:    false,
				Description: "WebUI 登录用户名（开启本地免密时可留空）",
			},
			{
				Key:         "password",
				Label:       "密码",
				Type:        "secret",
				Required:    false,
				Description: "WebUI 登录密码",
			},
			{
				Key:         "category",
				Label:       "默认分类",
				Type:        "string",
				Required:    false,
				Default:     "yijie",
				Description: "提交任务时附加的 qBittorrent 分类名称",
			},
			{
				Key:         "save_path",
				Label:       "下载保存路径",
				Type:        "string",
				Required:    false,
				Description: "可选覆盖下载器默认保存目录（下载器视角路径）",
			},
			{
				Key:         "path_mappings",
				Label:       "路径映射",
				Type:        "string",
				Required:    false,
				Description: "容器路径与宿主机路径不一致时填写，每行一条：下载器前缀=宿主机前缀",
			},
			{
				Key:         "delete_files_on_cancel",
				Label:       "取消任务时删除文件",
				Type:        "bool",
				Required:    false,
				Default:     "false",
				Description: "默认关闭以保护 PT 保种文件；开启后取消待入库任务将同时删除磁盘文件",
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

type qbConfig struct {
	baseURL             string
	username            string
	password            string
	category            string
	savePath            string
	pathMappings        []dlutil.PathMapping
	deleteFilesOnCancel bool
}

type qbTorrentInfo struct {
	Hash     string  `json:"hash"`
	Name     string  `json:"name"`
	Progress float64 `json:"progress"`
	State    string  `json:"state"`
	SavePath string  `json:"save_path"`
	Size     int64   `json:"size"`
}

type qbTorrentFile struct {
	Index    int     `json:"index"`
	Name     string  `json:"name"`
	Size     int64   `json:"size"`
	Progress float64 `json:"progress"`
	Priority int     `json:"priority"`
}

type qbittorrentPlugin struct {
	mu           sync.Mutex
	perms        pluginv2.Permissions
	cfg          qbConfig
	client       *http.Client
	loggedIn     bool
	healthUntil  time.Time
	healthCached *pluginv2.HealthResponse
}

func newQBittorrentPlugin() *qbittorrentPlugin {
	perms := qbittorrentManifest().Permissions
	p := &qbittorrentPlugin{
		perms: perms,
		cfg:   qbConfig{category: "yijie"},
	}
	p.client = buildProxiedHTTPClient(perms)
	return p
}

func buildProxiedHTTPClient(perms pluginv2.Permissions) *http.Client {
	cli := pluginv2.HTTPClientWithPermissions(perms, 20*time.Second)
	jar, _ := cookiejar.New(nil)
	cli.Jar = jar
	return cli
}

func (p *qbittorrentPlugin) Configure(_ context.Context, raw map[string]string) error {
	baseURL, err := dlutil.NormalizeBaseURL(raw["base_url"], "")
	if err != nil {
		return err
	}

	category := strings.TrimSpace(raw["category"])
	if category == "" {
		category = "yijie"
	}

	deleteOnCancel := false
	if v := strings.TrimSpace(raw["delete_files_on_cancel"]); v != "" {
		parsedBool, err := strconv.ParseBool(v)
		if err == nil {
			deleteOnCancel = parsedBool
		}
	}

	next := qbConfig{
		baseURL:             baseURL,
		username:            strings.TrimSpace(raw["username"]),
		password:            raw["password"],
		category:            category,
		savePath:            strings.TrimSpace(raw["save_path"]),
		pathMappings:        dlutil.ParsePathMappings(raw["path_mappings"]),
		deleteFilesOnCancel: deleteOnCancel,
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	p.cfg = next
	p.loggedIn = false
	p.healthCached = nil
	p.healthUntil = time.Time{}
	p.client = buildProxiedHTTPClient(p.perms)
	return nil
}

func (p *qbittorrentPlugin) Health(ctx context.Context) (*pluginv2.HealthResponse, error) {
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

	code, body, err := p.doAuthRequest(ctx, http.MethodGet, "/api/v2/app/version", "", nil, true)
	var resp pluginv2.HealthResponse
	ttl := healthCacheOK
	if err != nil {
		resp = pluginv2.HealthResponse{Healthy: false, Message: err.Error()}
		ttl = healthCacheError
	} else if code != http.StatusOK {
		resp = pluginv2.HealthResponse{
			Healthy: false,
			Message: fmt.Sprintf("qBittorrent returned HTTP %d", code),
		}
		ttl = healthCacheError
	} else {
		ver := strings.TrimSpace(string(body))
		if ver == "" {
			ver = "unknown"
		}
		resp = pluginv2.HealthResponse{
			Healthy: true,
			Message: "connected qBittorrent " + ver,
		}
	}

	p.mu.Lock()
	p.healthCached = &resp
	p.healthUntil = time.Now().Add(ttl)
	p.mu.Unlock()

	return &resp, nil
}

func (p *qbittorrentPlugin) SubmitTransfer(ctx context.Context, req pluginv2.SubmitTransferRequest) (*pluginv2.SubmitTransferResponse, error) {
	p.mu.Lock()
	cfg := p.cfg
	p.mu.Unlock()

	if cfg.baseURL == "" {
		return nil, status.Error(codes.FailedPrecondition, "qBittorrent 未配置 base_url")
	}
	token := strings.TrimSpace(req.ResourceToken)
	if token == "" {
		return nil, status.Error(codes.InvalidArgument, "resource_token is required")
	}

	var torrentBytes []byte
	var addURL string
	var knownHash string

	switch {
	case strings.HasPrefix(strings.ToLower(token), "magnet:"):
		addURL = token
		if h, ok := dlutil.ExtractMagnetBTIH(token); ok {
			knownHash = h
		}
	case strings.HasPrefix(token, "torrent+base64:"):
		b64 := strings.TrimSpace(strings.TrimPrefix(token, "torrent+base64:"))
		raw, err := base64.StdEncoding.DecodeString(b64)
		if err != nil || len(raw) == 0 {
			return nil, status.Error(codes.InvalidArgument, "invalid torrent+base64 payload")
		}
		torrentBytes = raw
		if h, err := dlutil.ComputeTorrentInfoHash(raw); err == nil {
			knownHash = h
		}
	case strings.HasPrefix(strings.ToLower(token), "http://"), strings.HasPrefix(strings.ToLower(token), "https://"):
		u, err := url.Parse(token)
		if err != nil || u.Host == "" {
			return nil, status.Error(codes.InvalidArgument, "invalid download URL token")
		}
		addURL = token
	default:
		return nil, status.Error(codes.InvalidArgument, "不支持的 resource_token 格式，仅支持 magnet:、torrent+base64: 或 http(s)://")
	}

	category := cfg.category
	if req.Options != nil {
		if optCat := strings.TrimSpace(req.Options["category"]); optCat != "" {
			category = optCat
		}
	}
	savePath := cfg.savePath
	if td := strings.TrimSpace(req.TargetDir); strings.HasPrefix(td, "/") {
		savePath = td
	}

	txTag := "yj-" + randomHex(6)
	tags := []string{"yijie", txTag}
	if wt := sanitizeTagPart(req.WorkID); wt != "" {
		tags = append(tags, "yijie-work-"+wt)
	}

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if len(torrentBytes) > 0 {
		fw, err := mw.CreateFormFile("torrents", txTag+".torrent")
		if err != nil {
			return nil, status.Errorf(codes.Internal, "build torrent form: %v", err)
		}
		if _, err := fw.Write(torrentBytes); err != nil {
			return nil, status.Errorf(codes.Internal, "write torrent bytes: %v", err)
		}
	} else {
		_ = mw.WriteField("urls", addURL)
	}
	if category != "" {
		_ = mw.WriteField("category", category)
	}
	_ = mw.WriteField("tags", strings.Join(tags, ","))
	if savePath != "" {
		_ = mw.WriteField("savepath", savePath)
	}
	if err := mw.Close(); err != nil {
		return nil, status.Errorf(codes.Internal, "close multipart form: %v", err)
	}

	code, body, err := p.doAuthRequest(ctx, http.MethodPost, "/api/v2/torrents/add", mw.FormDataContentType(), buf.Bytes(), true)
	if err != nil {
		return nil, status.Errorf(codes.Unavailable, "submit torrent failed: %v", err)
	}
	bodyStr := strings.TrimSpace(string(body))
	if code != http.StatusOK || strings.EqualFold(bodyStr, "Fails.") {
		return nil, status.Errorf(codes.FailedPrecondition, "qBittorrent 拒绝任务 (HTTP %d): %s", code, bodyStr)
	}

	transferID := knownHash
	if transferID == "" {
		for attempt := 0; attempt < 3; attempt++ {
			torrents, lErr := p.queryTorrents(ctx, "tag="+url.QueryEscape(txTag))
			if lErr == nil && len(torrents) > 0 && torrents[0].Hash != "" {
				transferID = strings.ToLower(strings.TrimSpace(torrents[0].Hash))
				break
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(150 * time.Millisecond):
			}
		}
	}
	if transferID == "" {
		transferID = "tag:" + txTag
	}

	return &pluginv2.SubmitTransferResponse{
		TransferID: transferID,
		State:      pluginv2.TransferStateQueued,
		Message:    "submitted to qBittorrent",
	}, nil
}

func (p *qbittorrentPlugin) GetTransferStatus(ctx context.Context, req pluginv2.GetTransferStatusRequest) (*pluginv2.GetTransferStatusResponse, error) {
	p.mu.Lock()
	cfg := p.cfg
	p.mu.Unlock()

	if cfg.baseURL == "" {
		return nil, status.Error(codes.FailedPrecondition, "qBittorrent 未配置 base_url")
	}
	id := strings.TrimSpace(req.TransferID)
	if id == "" {
		return nil, status.Error(codes.InvalidArgument, "transfer_id is required")
	}

	torrents, err := p.findTorrentsByTransferID(ctx, id)
	if err != nil {
		return nil, status.Errorf(codes.Unavailable, "query torrent status: %v", err)
	}
	if len(torrents) == 0 {
		return nil, status.Errorf(codes.NotFound, "torrent not found for transfer_id %q", id)
	}

	t := torrents[0]
	hash := strings.ToLower(strings.TrimSpace(t.Hash))
	st, msg := mapQBState(t.State, t.Progress)
	pct := t.Progress * 100
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	if st == pluginv2.TransferStateCompleted {
		pct = 100
	}

	out := &pluginv2.GetTransferStatusResponse{
		TransferID:       id,
		State:            st,
		ProgressPct:      pct,
		Message:          msg,
		TargetProviderID: pluginIDQB,
	}

	if st == pluginv2.TransferStateCompleted {
		files, fErr := p.listTorrentFiles(ctx, hash)
		if fErr != nil {
			return nil, status.Errorf(codes.Unavailable, "list torrent files: %v", fErr)
		}
		var mediaFiles []dlutil.MediaFile
		for _, f := range files {
			if f.Priority == 0 && len(files) > 1 {
				continue
			}
			relName := strings.TrimLeft(strings.ReplaceAll(f.Name, "\\", "/"), "/")
			mediaFiles = append(mediaFiles, dlutil.MediaFile{
				Name: relName,
				Size: f.Size,
			})
		}
		videoFiles := dlutil.FilterVideoFiles(mediaFiles)
		if len(videoFiles) == 0 {
			return &pluginv2.GetTransferStatusResponse{
				TransferID:       id,
				State:            pluginv2.TransferStateFailed,
				ProgressPct:      pct,
				ErrorCode:        "NO_VIDEO_ARTIFACTS",
				Message:          "任务已完成但未发现可入库视频文件",
				TargetProviderID: pluginIDQB,
			}, nil
		}

		artifacts := make([]pluginv2.BoundArtifact, 0, len(videoFiles))
		for _, vf := range videoFiles {
			joinedRemote := dlutil.JoinRemoteSavePath(t.SavePath, vf.Name)
			localPath := dlutil.ApplyPathMappings(joinedRemote, cfg.pathMappings)
			artifacts = append(artifacts, pluginv2.BoundArtifact{
				RemoteRef:   hash + "/" + vf.Name,
				Path:        vf.Name,
				Name:        path.Base(vf.Name),
				SizeBytes:   vf.Size,
				StorageKind: pluginv2.StorageKindLocal,
				LocalPath:   localPath,
				TechProfile: &pluginv2.TechProfile{
					Container: strings.TrimPrefix(strings.ToLower(path.Ext(vf.Name)), "."),
					SizeBytes: vf.Size,
				},
			})
		}
		out.StorageKind = pluginv2.StorageKindLocal
		out.Artifacts = artifacts
		out.RemoteRef = artifacts[0].RemoteRef
		out.LocalPath = artifacts[0].LocalPath
	}

	return out, nil
}

func (p *qbittorrentPlugin) CancelTransfer(ctx context.Context, req pluginv2.CancelTransferRequest) (*pluginv2.CancelTransferResponse, error) {
	p.mu.Lock()
	cfg := p.cfg
	p.mu.Unlock()

	if cfg.baseURL == "" {
		return nil, status.Error(codes.FailedPrecondition, "qBittorrent 未配置 base_url")
	}
	id := strings.TrimSpace(req.TransferID)
	if id == "" {
		return nil, status.Error(codes.InvalidArgument, "transfer_id is required")
	}

	hash := id
	if strings.HasPrefix(id, "tag:") {
		torrents, err := p.findTorrentsByTransferID(ctx, id)
		if err != nil {
			return nil, status.Errorf(codes.Unavailable, "resolve transfer tag: %v", err)
		}
		if len(torrents) == 0 {
			return &pluginv2.CancelTransferResponse{
				TransferID: id,
				Canceled:   true,
				State:      pluginv2.TransferStateCanceled,
				Message:    "torrent already absent",
			}, nil
		}
		hash = torrents[0].Hash
	}

	form := url.Values{}
	form.Set("hashes", hash)
	if cfg.deleteFilesOnCancel {
		form.Set("deleteFiles", "true")
	} else {
		form.Set("deleteFiles", "false")
	}
	code, body, err := p.doAuthRequest(ctx, http.MethodPost, "/api/v2/torrents/delete", "application/x-www-form-urlencoded", []byte(form.Encode()), true)
	if err != nil {
		return nil, status.Errorf(codes.Unavailable, "delete torrent failed: %v", err)
	}
	if code != http.StatusOK {
		return nil, status.Errorf(codes.FailedPrecondition, "qBittorrent 取消任务失败 (HTTP %d): %s", code, strings.TrimSpace(string(body)))
	}

	return &pluginv2.CancelTransferResponse{
		TransferID: id,
		Canceled:   true,
		State:      pluginv2.TransferStateCanceled,
		Message:    "torrent removed from qBittorrent",
	}, nil
}

func (p *qbittorrentPlugin) findTorrentsByTransferID(ctx context.Context, transferID string) ([]qbTorrentInfo, error) {
	if strings.HasPrefix(transferID, "tag:") {
		tag := strings.TrimPrefix(transferID, "tag:")
		return p.queryTorrents(ctx, "tag="+url.QueryEscape(tag))
	}
	return p.queryTorrents(ctx, "hashes="+url.QueryEscape(transferID))
}

func (p *qbittorrentPlugin) queryTorrents(ctx context.Context, query string) ([]qbTorrentInfo, error) {
	code, body, err := p.doAuthRequest(ctx, http.MethodGet, "/api/v2/torrents/info?"+query, "", nil, true)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("torrents/info HTTP %d: %s", code, strings.TrimSpace(string(body)))
	}
	var list []qbTorrentInfo
	if err := json.Unmarshal(body, &list); err != nil {
		return nil, fmt.Errorf("parse torrents/info: %w", err)
	}
	return list, nil
}

func (p *qbittorrentPlugin) listTorrentFiles(ctx context.Context, hash string) ([]qbTorrentFile, error) {
	code, body, err := p.doAuthRequest(ctx, http.MethodGet, "/api/v2/torrents/files?hash="+url.QueryEscape(hash), "", nil, true)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("torrents/files HTTP %d: %s", code, strings.TrimSpace(string(body)))
	}
	var list []qbTorrentFile
	if err := json.Unmarshal(body, &list); err != nil {
		return nil, fmt.Errorf("parse torrents/files: %w", err)
	}
	return list, nil
}

func (p *qbittorrentPlugin) login(ctx context.Context) error {
	p.mu.Lock()
	cfg := p.cfg
	client := p.client
	p.mu.Unlock()

	if cfg.baseURL == "" {
		return errors.New("qBittorrent base_url 未配置")
	}
	if cfg.username == "" && cfg.password == "" {
		// Permit localhost auth-bypass configurations without explicit login.
		return nil
	}

	form := url.Values{}
	form.Set("username", cfg.username)
	form.Set("password", cfg.password)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.baseURL+"/api/v2/auth/login", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	setCSRFHeaders(req, cfg.baseURL)

	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusOK || !strings.EqualFold(strings.TrimSpace(string(body)), "ok.") {
		return fmt.Errorf("qBittorrent 鉴权失败 (HTTP %d)", resp.StatusCode)
	}

	p.mu.Lock()
	p.loggedIn = true
	p.mu.Unlock()
	return nil
}

func (p *qbittorrentPlugin) doAuthRequest(ctx context.Context, method, endpointPath, contentType string, bodyBytes []byte, retryOn403 bool) (int, []byte, error) {
	p.mu.Lock()
	cfg := p.cfg
	client := p.client
	needLogin := !p.loggedIn && (cfg.username != "" || cfg.password != "")
	p.mu.Unlock()

	if cfg.baseURL == "" {
		return 0, nil, errors.New("qBittorrent base_url 未配置")
	}
	if needLogin {
		if err := p.login(ctx); err != nil {
			return 0, nil, err
		}
	}

	execOnce := func() (int, []byte, error) {
		var bodyReader io.Reader
		if len(bodyBytes) > 0 {
			bodyReader = bytes.NewReader(bodyBytes)
		}
		req, err := http.NewRequestWithContext(ctx, method, cfg.baseURL+endpointPath, bodyReader)
		if err != nil {
			return 0, nil, err
		}
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		setCSRFHeaders(req, cfg.baseURL)

		resp, err := client.Do(req)
		if err != nil {
			return 0, nil, err
		}
		defer resp.Body.Close()
		raw, rErr := io.ReadAll(io.LimitReader(resp.Body, maxHTTPBodyBytes))
		if rErr != nil {
			return resp.StatusCode, nil, rErr
		}
		return resp.StatusCode, raw, nil
	}

	code, raw, err := execOnce()
	if err != nil {
		return code, raw, err
	}
	if code == http.StatusForbidden && retryOn403 {
		p.mu.Lock()
		p.loggedIn = false
		p.mu.Unlock()
		if lErr := p.login(ctx); lErr != nil {
			return code, raw, lErr
		}
		return execOnce()
	}
	return code, raw, nil
}

func setCSRFHeaders(req *http.Request, baseURL string) {
	u, err := url.Parse(baseURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return
	}
	origin := u.Scheme + "://" + u.Host
	req.Header.Set("Referer", origin+"/")
	req.Header.Set("Origin", origin)
}

func mapQBState(raw string, progress float64) (string, string) {
	st := strings.TrimSpace(raw)
	switch st {
	case "error", "missingFiles":
		return pluginv2.TransferStateFailed, "qBittorrent state: " + st
	case "uploading", "stalledUP", "pausedUP", "stoppedUP", "queuedUP", "forcedUP", "checkingUP":
		return pluginv2.TransferStateCompleted, "completed"
	case "queuedDL", "metaDL", "allocating":
		return pluginv2.TransferStateQueued, st
	case "unknown":
		if progress >= 0.9999 {
			return pluginv2.TransferStateCompleted, "completed"
		}
		return pluginv2.TransferStateRunning, st
	default:
		if progress >= 0.9999 && st != "checkingResumeData" && st != "checkingDL" {
			return pluginv2.TransferStateCompleted, "completed"
		}
		return pluginv2.TransferStateRunning, st
	}
}

func sanitizeTagPart(raw string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(raw) {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	s := b.String()
	if len(s) > 32 {
		s = s[:32]
	}
	return s
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

func main() {
	if err := pluginv2.ServeArgs(qbittorrentManifest(), newQBittorrentPlugin(), os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		os.Exit(1)
	}
}
