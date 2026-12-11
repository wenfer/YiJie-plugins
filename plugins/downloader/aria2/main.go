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
	"sync/atomic"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/wenfer/YiJie-plugins/internal/dlutil"
	"github.com/wenfer/YiJie-plugins/sdk/pluginv2"
)

const (
	pluginIDAria2    = "aria2-transfer"
	healthCacheOK    = 2 * time.Minute
	healthCacheError = 15 * time.Second
	maxRPCBodyBytes  = 4 * 1024 * 1024
)

// pluginVersion is injected at link time via -ldflags "-X main.pluginVersion=YY.WW.N".
var pluginVersion = "dev"

func aria2Manifest() pluginv2.Manifest {
	return pluginv2.Manifest{
		ID:              pluginIDAria2,
		Name:            "Aria2 下载器",
		Version:         pluginVersion,
		ContractVersion: pluginv2.ContractVersion,
		Entrypoint:      "aria2-plugin",
		Description:     "连接 Aria2 JSON-RPC，将磁力链接、种子与下载链接接入待入库并回传本地产物路径",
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
				Description: "Aria2 JSON-RPC 地址，例如 http://192.168.1.10:6800",
			},
			{
				Key:         "rpc_secret",
				Label:       "RPC 密钥",
				Type:        "secret",
				Required:    false,
				Description: "Aria2 启动参数 --rpc-secret 配置的密钥（未配置时可留空）",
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

type aria2Config struct {
	rpcURL       string
	rpcSecret    string
	downloadDir  string
	pathMappings []dlutil.PathMapping
}

type aria2RPCRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      string `json:"id"`
	Method  string `json:"method"`
	Params  []any  `json:"params"`
}

type aria2RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type aria2RPCResponse struct {
	Result json.RawMessage `json:"result"`
	Error  *aria2RPCError  `json:"error,omitempty"`
}

type aria2VersionResult struct {
	Version string `json:"version"`
}

type aria2File struct {
	Path     string `json:"path"`
	Length   string `json:"length"`
	Selected string `json:"selected"`
}

type aria2Status struct {
	GID             string      `json:"gid"`
	Status          string      `json:"status"`
	TotalLength     string      `json:"totalLength"`
	CompletedLength string      `json:"completedLength"`
	Dir             string      `json:"dir"`
	Files           []aria2File `json:"files"`
	FollowedBy      []string    `json:"followedBy"`
	ErrorCode       string      `json:"errorCode"`
	ErrorMessage    string      `json:"errorMessage"`
}

type aria2Plugin struct {
	mu           sync.Mutex
	perms        pluginv2.Permissions
	cfg          aria2Config
	client       *http.Client
	reqSeq       atomic.Uint64
	healthUntil  time.Time
	healthCached *pluginv2.HealthResponse
}

func newAria2Plugin() *aria2Plugin {
	perms := aria2Manifest().Permissions
	return &aria2Plugin{
		perms:  perms,
		client: pluginv2.HTTPClientWithPermissions(perms, 20*time.Second),
	}
}

func (p *aria2Plugin) Configure(_ context.Context, raw map[string]string) error {
	rpcURL, err := dlutil.NormalizeBaseURL(raw["base_url"], "/jsonrpc")
	if err != nil {
		return err
	}

	next := aria2Config{
		rpcURL:       rpcURL,
		rpcSecret:    strings.TrimSpace(raw["rpc_secret"]),
		downloadDir:  strings.TrimSpace(raw["download_dir"]),
		pathMappings: dlutil.ParsePathMappings(raw["path_mappings"]),
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	p.cfg = next
	p.healthCached = nil
	p.healthUntil = time.Time{}
	p.client = pluginv2.HTTPClientWithPermissions(p.perms, 20*time.Second)
	return nil
}

func (p *aria2Plugin) Health(ctx context.Context) (*pluginv2.HealthResponse, error) {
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

	var verRes aria2VersionResult
	err := p.callRPC(ctx, "aria2.getVersion", nil, &verRes)
	var resp pluginv2.HealthResponse
	ttl := healthCacheOK
	if err != nil {
		resp = pluginv2.HealthResponse{Healthy: false, Message: err.Error()}
		ttl = healthCacheError
	} else {
		ver := strings.TrimSpace(verRes.Version)
		if ver == "" {
			ver = "unknown"
		}
		resp = pluginv2.HealthResponse{
			Healthy: true,
			Message: "connected aria2 " + ver,
		}
	}

	p.mu.Lock()
	p.healthCached = &resp
	p.healthUntil = time.Now().Add(ttl)
	p.mu.Unlock()
	return &resp, nil
}

func (p *aria2Plugin) SubmitTransfer(ctx context.Context, req pluginv2.SubmitTransferRequest) (*pluginv2.SubmitTransferResponse, error) {
	p.mu.Lock()
	cfg := p.cfg
	p.mu.Unlock()

	if cfg.rpcURL == "" {
		return nil, status.Error(codes.FailedPrecondition, "Aria2 未配置 base_url")
	}
	token := strings.TrimSpace(req.ResourceToken)
	if token == "" {
		return nil, status.Error(codes.InvalidArgument, "resource_token is required")
	}

	opts := map[string]string{}
	downloadDir := cfg.downloadDir
	if td := strings.TrimSpace(req.TargetDir); strings.HasPrefix(td, "/") {
		downloadDir = td
	}
	if downloadDir != "" {
		opts["dir"] = downloadDir
	}

	var gid string
	switch {
	case strings.HasPrefix(strings.ToLower(token), "magnet:"),
		strings.HasPrefix(strings.ToLower(token), "http://"),
		strings.HasPrefix(strings.ToLower(token), "https://"):
		if err := p.callRPC(ctx, "aria2.addUri", []any{[]string{token}, opts}, &gid); err != nil {
			return nil, status.Errorf(codes.FailedPrecondition, "Aria2 添加任务失败: %v", err)
		}
	case strings.HasPrefix(token, "torrent+base64:"):
		b64 := strings.TrimSpace(strings.TrimPrefix(token, "torrent+base64:"))
		raw, err := base64.StdEncoding.DecodeString(b64)
		if err != nil || len(raw) == 0 {
			return nil, status.Error(codes.InvalidArgument, "invalid torrent+base64 payload")
		}
		if err := p.callRPC(ctx, "aria2.addTorrent", []any{b64, []string{}, opts}, &gid); err != nil {
			return nil, status.Errorf(codes.FailedPrecondition, "Aria2 添加种子失败: %v", err)
		}
	default:
		return nil, status.Error(codes.InvalidArgument, "不支持的 resource_token 格式，仅支持 magnet:、torrent+base64: 或 http(s)://")
	}

	gid = strings.TrimSpace(gid)
	if gid == "" {
		return nil, status.Error(codes.Internal, "Aria2 returned empty GID")
	}
	return &pluginv2.SubmitTransferResponse{
		TransferID: gid,
		State:      pluginv2.TransferStateQueued,
		Message:    "submitted to Aria2",
	}, nil
}

func (p *aria2Plugin) GetTransferStatus(ctx context.Context, req pluginv2.GetTransferStatusRequest) (*pluginv2.GetTransferStatusResponse, error) {
	p.mu.Lock()
	cfg := p.cfg
	p.mu.Unlock()

	if cfg.rpcURL == "" {
		return nil, status.Error(codes.FailedPrecondition, "Aria2 未配置 base_url")
	}
	id := strings.TrimSpace(req.TransferID)
	if id == "" {
		return nil, status.Error(codes.InvalidArgument, "transfer_id is required")
	}

	stRes, err := p.tellStatusFollowing(ctx, id)
	if err != nil {
		return nil, status.Errorf(codes.Unavailable, "query Aria2 status: %v", err)
	}

	st, msg := mapAria2State(stRes)
	pct := computeAria2Progress(stRes)
	if st == pluginv2.TransferStateCompleted {
		pct = 100
	}

	out := &pluginv2.GetTransferStatusResponse{
		TransferID:       id,
		State:            st,
		ProgressPct:      pct,
		Message:          msg,
		TargetProviderID: pluginIDAria2,
	}

	if st == pluginv2.TransferStateCompleted {
		var mediaFiles []dlutil.MediaFile
		for _, f := range stRes.Files {
			if len(stRes.Files) > 1 && strings.EqualFold(strings.TrimSpace(f.Selected), "false") {
				continue
			}
			remotePath := strings.ReplaceAll(strings.TrimSpace(f.Path), "\\", "/")
			if remotePath == "" || strings.HasPrefix(remotePath, "[METADATA]") {
				continue
			}
			relName := deriveRelativeArtifactName(stRes.Dir, remotePath)
			sizeBytes, _ := strconv.ParseInt(strings.TrimSpace(f.Length), 10, 64)
			mediaFiles = append(mediaFiles, dlutil.MediaFile{
				Name:       relName,
				RemotePath: remotePath,
				Size:       sizeBytes,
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
				TargetProviderID: pluginIDAria2,
			}, nil
		}

		effectiveGID := strings.TrimSpace(stRes.GID)
		if effectiveGID == "" {
			effectiveGID = id
		}
		artifacts := make([]pluginv2.BoundArtifact, 0, len(videoFiles))
		for _, vf := range videoFiles {
			localPath := dlutil.ApplyPathMappings(vf.RemotePath, cfg.pathMappings)
			artifacts = append(artifacts, pluginv2.BoundArtifact{
				RemoteRef:   effectiveGID + "/" + vf.Name,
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

func (p *aria2Plugin) CancelTransfer(ctx context.Context, req pluginv2.CancelTransferRequest) (*pluginv2.CancelTransferResponse, error) {
	p.mu.Lock()
	cfg := p.cfg
	p.mu.Unlock()

	if cfg.rpcURL == "" {
		return nil, status.Error(codes.FailedPrecondition, "Aria2 未配置 base_url")
	}
	id := strings.TrimSpace(req.TransferID)
	if id == "" {
		return nil, status.Error(codes.InvalidArgument, "transfer_id is required")
	}

	targetGID := id
	if stRes, err := p.tellStatusFollowing(ctx, id); err == nil && strings.TrimSpace(stRes.GID) != "" {
		targetGID = strings.TrimSpace(stRes.GID)
	}

	var removedGID string
	if err := p.callRPC(ctx, "aria2.forceRemove", []any{targetGID}, &removedGID); err != nil {
		if rErr := p.callRPC(ctx, "aria2.removeDownloadResult", []any{targetGID}, nil); rErr != nil {
			return nil, status.Errorf(codes.FailedPrecondition, "Aria2 取消任务失败: %v", err)
		}
	}

	return &pluginv2.CancelTransferResponse{
		TransferID: id,
		Canceled:   true,
		State:      pluginv2.TransferStateCanceled,
		Message:    "task removed from Aria2",
	}, nil
}

func (p *aria2Plugin) tellStatusFollowing(ctx context.Context, gid string) (*aria2Status, error) {
	keys := []string{"gid", "status", "totalLength", "completedLength", "dir", "files", "followedBy", "errorCode", "errorMessage"}
	curGID := gid
	for hop := 0; hop < 3; hop++ {
		var res aria2Status
		if err := p.callRPC(ctx, "aria2.tellStatus", []any{curGID, keys}, &res); err != nil {
			return nil, err
		}
		if res.Status == "complete" && len(res.FollowedBy) > 0 && strings.TrimSpace(res.FollowedBy[0]) != "" {
			nextGID := strings.TrimSpace(res.FollowedBy[0])
			if nextGID != curGID {
				curGID = nextGID
				continue
			}
		}
		return &res, nil
	}
	var finalRes aria2Status
	if err := p.callRPC(ctx, "aria2.tellStatus", []any{curGID, keys}, &finalRes); err != nil {
		return nil, err
	}
	return &finalRes, nil
}

func (p *aria2Plugin) callRPC(ctx context.Context, method string, params []any, out any) error {
	p.mu.Lock()
	cfg := p.cfg
	client := p.client
	p.mu.Unlock()

	if cfg.rpcURL == "" {
		return errors.New("Aria2 base_url 未配置")
	}

	fullParams := make([]any, 0, len(params)+1)
	if cfg.rpcSecret != "" {
		fullParams = append(fullParams, "token:"+cfg.rpcSecret)
	}
	fullParams = append(fullParams, params...)

	payload, err := json.Marshal(aria2RPCRequest{
		JSONRPC: "2.0",
		ID:      fmt.Sprintf("yj-%d", p.reqSeq.Add(1)),
		Method:  method,
		Params:  fullParams,
	})
	if err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.rpcURL, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	body, rErr := io.ReadAll(io.LimitReader(resp.Body, maxRPCBodyBytes))
	_ = resp.Body.Close()
	if rErr != nil {
		return rErr
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("Aria2 RPC HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var decoded aria2RPCResponse
	if err := json.Unmarshal(body, &decoded); err != nil {
		return fmt.Errorf("parse Aria2 RPC response: %w", err)
	}
	if decoded.Error != nil {
		return fmt.Errorf("Aria2 RPC %s error %d: %s", method, decoded.Error.Code, decoded.Error.Message)
	}
	if out != nil && len(decoded.Result) > 0 {
		if err := json.Unmarshal(decoded.Result, out); err != nil {
			return fmt.Errorf("decode %s result: %w", method, err)
		}
	}
	return nil
}

func mapAria2State(st *aria2Status) (string, string) {
	switch strings.ToLower(strings.TrimSpace(st.Status)) {
	case "error":
		msg := strings.TrimSpace(st.ErrorMessage)
		if msg == "" {
			msg = "aria2 error " + strings.TrimSpace(st.ErrorCode)
		}
		return pluginv2.TransferStateFailed, msg
	case "removed":
		return pluginv2.TransferStateCanceled, "removed"
	case "waiting":
		return pluginv2.TransferStateQueued, "waiting"
	case "complete":
		return pluginv2.TransferStateCompleted, "completed"
	default:
		return pluginv2.TransferStateRunning, strings.TrimSpace(st.Status)
	}
}

func computeAria2Progress(st *aria2Status) float64 {
	total, err1 := strconv.ParseInt(strings.TrimSpace(st.TotalLength), 10, 64)
	completed, err2 := strconv.ParseInt(strings.TrimSpace(st.CompletedLength), 10, 64)
	if err1 != nil || err2 != nil || total <= 0 {
		return 0
	}
	pct := float64(completed) * 100 / float64(total)
	if pct < 0 {
		return 0
	}
	if pct > 100 {
		return 100
	}
	return pct
}

func deriveRelativeArtifactName(dir, remotePath string) string {
	cleanDir := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(dir), "\\", "/"), "/")
	normFile := strings.ReplaceAll(strings.TrimSpace(remotePath), "\\", "/")
	if cleanDir != "" && strings.HasPrefix(normFile, cleanDir+"/") {
		return strings.TrimLeft(strings.TrimPrefix(normFile, cleanDir), "/")
	}
	return path.Base(normFile)
}

func main() {
	if err := pluginv2.ServeArgs(aria2Manifest(), newAria2Plugin(), os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		os.Exit(1)
	}
}
