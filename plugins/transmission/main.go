package main

import (
	"bytes"
	"context"
	"encoding/base64"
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
	pluginIDTR       = "transmission-transfer"
	healthCacheOK    = 2 * time.Minute
	healthCacheError = 15 * time.Second
	maxRPCBodyBytes  = 4 * 1024 * 1024
)

// pluginVersion is injected at link time via -ldflags "-X main.pluginVersion=YY.WW.N".
var pluginVersion = "dev"

func transmissionManifest() pluginv2.Manifest {
	return pluginv2.Manifest{
		ID:              pluginIDTR,
		Name:            "Transmission 下载器",
		Version:         pluginVersion,
		ContractVersion: pluginv2.ContractVersion,
		Entrypoint:      "transmission-plugin",
		Description:     "连接 Transmission RPC，将磁力链接、种子与下载链接接入待入库并回传本地产物路径",
		Capabilities: []string{
			pluginv2.CapabilityTransfer,
		},
		TransferSchemes: []string{"magnet", "torrent+base64", "http", "https"},
		ConfigSchema: []pluginv2.ConfigField{
			{
				Key:         "base_url",
				Label:       "RPC 地址",
				Type:        "string",
				Required:    false,
				Description: "Transmission RPC 地址，例如 http://192.168.1.10:9091",
			},
			{
				Key:         "username",
				Label:       "用户名",
				Type:        "string",
				Required:    false,
				Description: "RPC 登录用户名（未开启鉴权时可留空）",
			},
			{
				Key:         "password",
				Label:       "密码",
				Type:        "secret",
				Required:    false,
				Description: "RPC 登录密码",
			},
			{
				Key:         "download_dir",
				Label:       "下载保存路径",
				Type:        "string",
				Required:    false,
				Description: "可选覆盖默认下载目录（下载器视角路径）",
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

type trConfig struct {
	rpcURL              string
	username            string
	password            string
	downloadDir         string
	pathMappings        []dlutil.PathMapping
	deleteFilesOnCancel bool
}

type trRPCRequest struct {
	Method    string `json:"method"`
	Arguments any    `json:"arguments,omitempty"`
}

type trRPCResponse struct {
	Result    string          `json:"result"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
}

type trSessionGetArgs struct {
	Version string `json:"version"`
}

type trTorrentRef struct {
	ID         int64  `json:"id"`
	HashString string `json:"hashString"`
	Name       string `json:"name"`
}

type trTorrentAddArgs struct {
	TorrentAdded     *trTorrentRef `json:"torrent-added,omitempty"`
	TorrentDuplicate *trTorrentRef `json:"torrent-duplicate,omitempty"`
}

type trTorrentFile struct {
	Name   string `json:"name"`
	Length int64  `json:"length"`
}

type trFileStat struct {
	Wanted bool `json:"wanted"`
}

type trTorrent struct {
	ID          int64           `json:"id"`
	HashString  string          `json:"hashString"`
	Name        string          `json:"name"`
	Status      int             `json:"status"`
	PercentDone float64         `json:"percentDone"`
	IsFinished  bool            `json:"isFinished"`
	DownloadDir string          `json:"downloadDir"`
	Error       int             `json:"error"`
	ErrorString string          `json:"errorString"`
	Files       []trTorrentFile `json:"files"`
	FileStats   []trFileStat    `json:"fileStats"`
}

type trTorrentGetArgs struct {
	Torrents []trTorrent `json:"torrents"`
}

type transmissionPlugin struct {
	mu           sync.Mutex
	perms        pluginv2.Permissions
	cfg          trConfig
	client       *http.Client
	sessionID    string
	healthUntil  time.Time
	healthCached *pluginv2.HealthResponse
}

func newTransmissionPlugin() *transmissionPlugin {
	perms := transmissionManifest().Permissions
	return &transmissionPlugin{
		perms:  perms,
		client: pluginv2.HTTPClientWithPermissions(perms, 20*time.Second),
	}
}

func (p *transmissionPlugin) Configure(_ context.Context, raw map[string]string) error {
	rpcURL, err := dlutil.NormalizeBaseURL(raw["base_url"], "/transmission/rpc")
	if err != nil {
		return err
	}
	deleteOnCancel := false
	if v := strings.TrimSpace(raw["delete_files_on_cancel"]); v != "" {
		if parsed, bErr := strconv.ParseBool(v); bErr == nil {
			deleteOnCancel = parsed
		}
	}

	next := trConfig{
		rpcURL:              rpcURL,
		username:            strings.TrimSpace(raw["username"]),
		password:            raw["password"],
		downloadDir:         strings.TrimSpace(raw["download_dir"]),
		pathMappings:        dlutil.ParsePathMappings(raw["path_mappings"]),
		deleteFilesOnCancel: deleteOnCancel,
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	p.cfg = next
	p.sessionID = ""
	p.healthCached = nil
	p.healthUntil = time.Time{}
	p.client = pluginv2.HTTPClientWithPermissions(p.perms, 20*time.Second)
	return nil
}

func (p *transmissionPlugin) Health(ctx context.Context) (*pluginv2.HealthResponse, error) {
	p.mu.Lock()
	cfg := p.cfg
	if cfg.rpcURL == "" {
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

	var args trSessionGetArgs
	err := p.callRPC(ctx, "session-get", map[string]any{"fields": []string{"version"}}, &args)
	var resp pluginv2.HealthResponse
	ttl := healthCacheOK
	if err != nil {
		resp = pluginv2.HealthResponse{Healthy: false, Message: err.Error()}
		ttl = healthCacheError
	} else {
		ver := strings.TrimSpace(args.Version)
		if ver == "" {
			ver = "unknown"
		}
		resp = pluginv2.HealthResponse{
			Healthy: true,
			Message: "connected Transmission " + ver,
		}
	}

	p.mu.Lock()
	p.healthCached = &resp
	p.healthUntil = time.Now().Add(ttl)
	p.mu.Unlock()
	return &resp, nil
}

func (p *transmissionPlugin) SubmitTransfer(ctx context.Context, req pluginv2.SubmitTransferRequest) (*pluginv2.SubmitTransferResponse, error) {
	p.mu.Lock()
	cfg := p.cfg
	p.mu.Unlock()

	if cfg.rpcURL == "" {
		return nil, status.Error(codes.FailedPrecondition, "Transmission 未配置 base_url")
	}
	token := strings.TrimSpace(req.ResourceToken)
	if token == "" {
		return nil, status.Error(codes.InvalidArgument, "resource_token is required")
	}

	addArgs := map[string]any{}
	switch {
	case strings.HasPrefix(strings.ToLower(token), "magnet:"),
		strings.HasPrefix(strings.ToLower(token), "http://"),
		strings.HasPrefix(strings.ToLower(token), "https://"):
		addArgs["filename"] = token
	case strings.HasPrefix(token, "torrent+base64:"):
		b64 := strings.TrimSpace(strings.TrimPrefix(token, "torrent+base64:"))
		raw, err := base64.StdEncoding.DecodeString(b64)
		if err != nil || len(raw) == 0 {
			return nil, status.Error(codes.InvalidArgument, "invalid torrent+base64 payload")
		}
		addArgs["metainfo"] = b64
	default:
		return nil, status.Error(codes.InvalidArgument, "不支持的 resource_token 格式，仅支持 magnet:、torrent+base64: 或 http(s)://")
	}

	downloadDir := cfg.downloadDir
	if td := strings.TrimSpace(req.TargetDir); strings.HasPrefix(td, "/") {
		downloadDir = td
	}
	if downloadDir != "" {
		addArgs["download-dir"] = downloadDir
	}
	labels := []string{"yijie"}
	if wt := sanitizeTagPart(req.WorkID); wt != "" {
		labels = append(labels, "yijie-work-"+wt)
	}
	addArgs["labels"] = labels

	var respArgs trTorrentAddArgs
	if err := p.callRPC(ctx, "torrent-add", addArgs, &respArgs); err != nil {
		return nil, status.Errorf(codes.FailedPrecondition, "Transmission 添加任务失败: %v", err)
	}

	var ref *trTorrentRef
	if respArgs.TorrentAdded != nil {
		ref = respArgs.TorrentAdded
	} else if respArgs.TorrentDuplicate != nil {
		ref = respArgs.TorrentDuplicate
	}
	if ref == nil || strings.TrimSpace(ref.HashString) == "" {
		return nil, status.Error(codes.Internal, "Transmission returned empty torrent hashString")
	}

	return &pluginv2.SubmitTransferResponse{
		TransferID: strings.ToLower(strings.TrimSpace(ref.HashString)),
		State:      pluginv2.TransferStateQueued,
		Message:    "submitted to Transmission",
	}, nil
}

func (p *transmissionPlugin) GetTransferStatus(ctx context.Context, req pluginv2.GetTransferStatusRequest) (*pluginv2.GetTransferStatusResponse, error) {
	p.mu.Lock()
	cfg := p.cfg
	p.mu.Unlock()

	if cfg.rpcURL == "" {
		return nil, status.Error(codes.FailedPrecondition, "Transmission 未配置 base_url")
	}
	id := strings.TrimSpace(req.TransferID)
	if id == "" {
		return nil, status.Error(codes.InvalidArgument, "transfer_id is required")
	}

	var getArgs trTorrentGetArgs
	err := p.callRPC(ctx, "torrent-get", map[string]any{
		"ids": []string{id},
		"fields": []string{
			"id", "hashString", "name", "status", "percentDone",
			"isFinished", "downloadDir", "error", "errorString",
			"files", "fileStats",
		},
	}, &getArgs)
	if err != nil {
		return nil, status.Errorf(codes.Unavailable, "query Transmission torrent: %v", err)
	}
	if len(getArgs.Torrents) == 0 {
		return nil, status.Errorf(codes.NotFound, "torrent not found for transfer_id %q", id)
	}

	t := getArgs.Torrents[0]
	hash := strings.ToLower(strings.TrimSpace(t.HashString))
	if hash == "" {
		hash = id
	}
	st, msg := mapTransmissionState(t)
	pct := t.PercentDone * 100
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
		TargetProviderID: pluginIDTR,
	}

	if st == pluginv2.TransferStateCompleted {
		var mediaFiles []dlutil.MediaFile
		hasStats := len(t.FileStats) == len(t.Files)
		for i, f := range t.Files {
			if hasStats && len(t.Files) > 1 && !t.FileStats[i].Wanted {
				continue
			}
			relName := strings.TrimLeft(strings.ReplaceAll(f.Name, "\\", "/"), "/")
			mediaFiles = append(mediaFiles, dlutil.MediaFile{
				Name: relName,
				Size: f.Length,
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
				TargetProviderID: pluginIDTR,
			}, nil
		}

		artifacts := make([]pluginv2.BoundArtifact, 0, len(videoFiles))
		for _, vf := range videoFiles {
			joinedRemote := dlutil.JoinRemoteSavePath(t.DownloadDir, vf.Name)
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

func (p *transmissionPlugin) CancelTransfer(ctx context.Context, req pluginv2.CancelTransferRequest) (*pluginv2.CancelTransferResponse, error) {
	p.mu.Lock()
	cfg := p.cfg
	p.mu.Unlock()

	if cfg.rpcURL == "" {
		return nil, status.Error(codes.FailedPrecondition, "Transmission 未配置 base_url")
	}
	id := strings.TrimSpace(req.TransferID)
	if id == "" {
		return nil, status.Error(codes.InvalidArgument, "transfer_id is required")
	}

	err := p.callRPC(ctx, "torrent-remove", map[string]any{
		"ids":               []string{id},
		"delete-local-data": cfg.deleteFilesOnCancel,
	}, nil)
	if err != nil {
		return nil, status.Errorf(codes.FailedPrecondition, "Transmission 取消任务失败: %v", err)
	}
	return &pluginv2.CancelTransferResponse{
		TransferID: id,
		Canceled:   true,
		State:      pluginv2.TransferStateCanceled,
		Message:    "torrent removed from Transmission",
	}, nil
}

func (p *transmissionPlugin) callRPC(ctx context.Context, method string, args any, out any) error {
	payload, err := json.Marshal(trRPCRequest{
		Method:    method,
		Arguments: args,
	})
	if err != nil {
		return err
	}

	for attempt := 0; attempt < 2; attempt++ {
		p.mu.Lock()
		cfg := p.cfg
		client := p.client
		sid := p.sessionID
		p.mu.Unlock()

		if cfg.rpcURL == "" {
			return errors.New("Transmission base_url 未配置")
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.rpcURL, bytes.NewReader(payload))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		if sid != "" {
			req.Header.Set("X-Transmission-Session-Id", sid)
		}
		if cfg.username != "" || cfg.password != "" {
			req.SetBasicAuth(cfg.username, cfg.password)
		}

		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		body, rErr := io.ReadAll(io.LimitReader(resp.Body, maxRPCBodyBytes))
		_ = resp.Body.Close()
		if rErr != nil {
			return rErr
		}

		if resp.StatusCode == http.StatusConflict && attempt == 0 {
			newSID := strings.TrimSpace(resp.Header.Get("X-Transmission-Session-Id"))
			if newSID == "" {
				return errors.New("Transmission returned 409 without X-Transmission-Session-Id")
			}
			p.mu.Lock()
			p.sessionID = newSID
			p.mu.Unlock()
			continue
		}
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("Transmission RPC HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
		}

		var decoded trRPCResponse
		if err := json.Unmarshal(body, &decoded); err != nil {
			return fmt.Errorf("parse Transmission RPC response: %w", err)
		}
		if decoded.Result != "success" {
			return fmt.Errorf("Transmission RPC %s: %s", method, decoded.Result)
		}
		if out != nil && len(decoded.Arguments) > 0 {
			if err := json.Unmarshal(decoded.Arguments, out); err != nil {
				return fmt.Errorf("decode %s arguments: %w", method, err)
			}
		}
		return nil
	}
	return errors.New("Transmission RPC session handshake failed")
}

func mapTransmissionState(t trTorrent) (string, string) {
	if t.Error > 0 {
		msg := strings.TrimSpace(t.ErrorString)
		if msg == "" {
			msg = fmt.Sprintf("Transmission error %d", t.Error)
		}
		return pluginv2.TransferStateFailed, msg
	}
	if t.IsFinished || t.PercentDone >= 0.9999 || t.Status == 5 || t.Status == 6 {
		return pluginv2.TransferStateCompleted, "completed"
	}
	switch t.Status {
	case 1, 2, 3: // queued check / checking / queued download
		return pluginv2.TransferStateQueued, "queued"
	default: // 0 stopped/paused, 4 downloading
		return pluginv2.TransferStateRunning, fmt.Sprintf("status=%d", t.Status)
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

func main() {
	if err := pluginv2.ServeArgs(transmissionManifest(), newTransmissionPlugin(), os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		os.Exit(1)
	}
}
