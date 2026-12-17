package main

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/wenfer/YiJie-plugins/internal/dlutil"
	"github.com/wenfer/YiJie-plugins/sdk/pluginv2"
)

const (
	pluginIDCD2      = "cd2-transfer"
	healthCacheOK    = 2 * time.Minute
	healthCacheError = 15 * time.Second
	maxArtifactDepth = 4
	maxArtifactFiles = 200
)

// pluginVersion is injected at link time via -ldflags "-X main.pluginVersion=YY.WW.N".
var pluginVersion = "dev"

func cd2Manifest() pluginv2.Manifest {
	return pluginv2.Manifest{
		ID:              pluginIDCD2,
		Name:            "CloudDrive2",
		Version:         pluginVersion,
		ContractVersion: pluginv2.ContractVersion,
		Entrypoint:      "cd2-plugin",
		Description:     "连接 CloudDrive2 提交云下载任务，完成后自动入库",
		Capabilities: []string{
			pluginv2.CapabilityTransfer,
		},
		TransferSchemes: []string{"magnet", "ed2k", "http", "https", "ftp", "thunder"},
		ConfigSchema: []pluginv2.ConfigField{
			{
				Key:         "base_url",
				Label:       "服务地址",
				Type:        "string",
				Required:    false,
				Description: "例如 http://192.168.1.10:19798",
			},
			{
				Key:         "api_token",
				Label:       "API 令牌",
				Type:        "secret",
				Required:    false,
				Description: "填写后优先于用户名和密码使用",
			},
			{
				Key:         "username",
				Label:       "用户名",
				Type:        "string",
				Required:    false,
				Description: "与 API 令牌二选一",
			},
			{
				Key:      "password",
				Label:    "密码",
				Type:     "secret",
				Required: false,
			},
			{
				Key:         "save_path",
				Label:       "云下载目录",
				Type:        "string",
				Required:    false,
				Description: "CloudDrive2 内的保存路径，例如 /115/downloads",
			},
			{
				Key:         "path_mappings",
				Label:       "路径映射",
				Type:        "string",
				Required:    false,
				Description: "将 CloudDrive2 路径映射为宿主机挂载路径，每行一条：CD2路径=宿主机路径",
			},
			{
				Key:         "delete_files_on_cancel",
				Label:       "取消任务时删除文件",
				Type:        "bool",
				Required:    false,
				Default:     "false",
				Description: "开启后取消任务会同时删除云端文件",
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

type cd2Config struct {
	baseURL             string
	apiToken            string
	username            string
	password            string
	savePath            string
	rawPathMappings     string
	pathMappings        []dlutil.PathMapping
	rootLocalPrefix     string
	deleteFilesOnCancel bool
}

type cd2TransferRecord struct {
	WorkID           string
	TargetProviderID string
	SavePath         string
	ResourceURL      string
	InfoHash         string
	Canceled         bool
}

type cd2Plugin struct {
	mu             sync.Mutex
	cfg            cd2Config
	backend        cd2Backend
	backendFactory func(baseURL, apiToken, username, password string) (cd2Backend, error)
	transfers      map[string]*cd2TransferRecord
	healthUntil    time.Time
	healthCached   *pluginv2.HealthResponse
}

func newCD2Plugin() *cd2Plugin {
	return &cd2Plugin{
		backendFactory: newHTTPCD2Backend,
		transfers:      make(map[string]*cd2TransferRecord),
	}
}

func (p *cd2Plugin) Configure(_ context.Context, raw map[string]string) error {
	baseURL, err := dlutil.NormalizeBaseURL(raw["base_url"], "")
	if err != nil {
		return err
	}
	deleteOnCancel := strings.EqualFold(strings.TrimSpace(raw["delete_files_on_cancel"]), "true") ||
		strings.TrimSpace(raw["delete_files_on_cancel"]) == "1"

	rawMappings := raw["path_mappings"]
	next := cd2Config{
		baseURL:             baseURL,
		apiToken:            strings.TrimSpace(raw["api_token"]),
		username:            strings.TrimSpace(raw["username"]),
		password:            raw["password"],
		savePath:            normalizeCD2Path(raw["save_path"]),
		rawPathMappings:     rawMappings,
		pathMappings:        dlutil.ParsePathMappings(rawMappings),
		rootLocalPrefix:     parseRootLocalPrefix(rawMappings),
		deleteFilesOnCancel: deleteOnCancel,
	}

	var built cd2Backend
	if next.baseURL != "" {
		built, err = p.backendFactory(next.baseURL, next.apiToken, next.username, next.password)
		if err != nil {
			return status.Errorf(codes.InvalidArgument, "%v", err)
		}
	}

	p.mu.Lock()
	p.cfg = next
	p.backend = built
	p.healthCached = nil
	p.healthUntil = time.Time{}
	p.mu.Unlock()
	return nil
}

func (p *cd2Plugin) Health(ctx context.Context) (*pluginv2.HealthResponse, error) {
	p.mu.Lock()
	cfg := p.cfg
	backend := p.backend
	if cfg.baseURL == "" || backend == nil {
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

	info, err := backend.GetSystemInfo(ctx)
	var resp pluginv2.HealthResponse
	var ttl time.Duration
	switch {
	case err != nil:
		resp = pluginv2.HealthResponse{Healthy: false, Message: err.Error()}
		ttl = healthCacheError
	case info != nil && info.HasError:
		msg := strings.TrimSpace(info.SystemMessage)
		if msg == "" {
			msg = "CloudDrive2 system error"
		}
		resp = pluginv2.HealthResponse{Healthy: false, Message: msg}
		ttl = healthCacheError
	default:
		resp = pluginv2.HealthResponse{Healthy: true, Message: "connected CloudDrive2"}
		ttl = healthCacheOK
	}

	p.mu.Lock()
	p.healthCached = &resp
	p.healthUntil = time.Now().Add(ttl)
	p.mu.Unlock()
	return &resp, nil
}

func (p *cd2Plugin) SubmitTransfer(ctx context.Context, req pluginv2.SubmitTransferRequest) (*pluginv2.SubmitTransferResponse, error) {
	cfg, backend, err := p.snapshot()
	if err != nil {
		return nil, err
	}

	token := strings.TrimSpace(req.ResourceToken)
	if token == "" {
		return nil, status.Error(codes.InvalidArgument, "resource_token is required")
	}

	savePath := normalizeCD2Path(req.TargetDir)
	if strings.TrimSpace(req.TargetDir) == "" {
		savePath = cfg.savePath
	}
	if savePath == "" {
		return nil, status.Error(codes.FailedPrecondition, "请先在配置中填写 CloudDrive2 云下载目录（save_path）")
	}

	opRes, err := backend.AddOfflineFiles(ctx, token, savePath)
	if err != nil {
		return nil, classifyCD2RPCError("提交 CloudDrive2 云下载任务失败", err)
	}
	if opRes != nil && !opRes.Success {
		return nil, status.Errorf(codes.FailedPrecondition, "CloudDrive2 提交任务失败: %s", opRes.ErrorMessage)
	}

	infoHash := ""
	if strings.HasPrefix(strings.ToLower(token), "magnet:") {
		if h, ok := dlutil.ExtractMagnetBTIH(token); ok {
			infoHash = strings.ToLower(strings.TrimSpace(h))
		}
	}

	if infoHash == "" {
		if list, lErr := backend.ListOfflineFilesByPath(ctx, savePath, true); lErr == nil {
			if m := matchOfflineFile(list, "", token); m != nil && strings.TrimSpace(m.InfoHash) != "" {
				infoHash = strings.ToLower(strings.TrimSpace(m.InfoHash))
			}
		}
	}

	transferID := infoHash
	if transferID == "" {
		sum := sha1.Sum([]byte(savePath + "\n" + token))
		transferID = "url:" + hex.EncodeToString(sum[:])
	}

	targetProvider := strings.TrimSpace(req.TargetProviderID)
	if targetProvider == "" {
		targetProvider = pluginIDCD2
	}

	p.mu.Lock()
	p.transfers[transferID] = &cd2TransferRecord{
		WorkID:           strings.TrimSpace(req.WorkID),
		TargetProviderID: targetProvider,
		SavePath:         savePath,
		ResourceURL:      token,
		InfoHash:         infoHash,
	}
	p.mu.Unlock()

	return &pluginv2.SubmitTransferResponse{
		TransferID: transferID,
		State:      pluginv2.TransferStateQueued,
		Message:    "已提交至 CloudDrive2",
	}, nil
}

func (p *cd2Plugin) GetTransferStatus(ctx context.Context, req pluginv2.GetTransferStatusRequest) (*pluginv2.GetTransferStatusResponse, error) {
	cfg, backend, err := p.snapshot()
	if err != nil {
		return nil, err
	}

	id := strings.TrimSpace(req.TransferID)
	if id == "" {
		return nil, status.Error(codes.InvalidArgument, "transfer_id is required")
	}

	p.mu.Lock()
	var rec cd2TransferRecord
	if stored, ok := p.transfers[id]; ok && stored != nil {
		rec = *stored
	}
	p.mu.Unlock()

	savePath := rec.SavePath
	if savePath == "" {
		savePath = cfg.savePath
	}
	if savePath == "" {
		return nil, status.Error(codes.FailedPrecondition, "请先在配置中填写 CloudDrive2 云下载目录（save_path）")
	}

	targetProvider := rec.TargetProviderID
	if targetProvider == "" {
		targetProvider = pluginIDCD2
	}

	list, err := backend.ListOfflineFilesByPath(ctx, savePath, true)
	if err != nil {
		return nil, classifyCD2RPCError("查询 CloudDrive2 云下载任务失败", err)
	}

	hashKey := rec.InfoHash
	if hashKey == "" && !strings.HasPrefix(id, "url:") {
		hashKey = id
	}
	matched := matchOfflineFile(list, hashKey, rec.ResourceURL)
	if matched == nil {
		if rec.Canceled {
			return &pluginv2.GetTransferStatusResponse{
				TransferID:       id,
				WorkID:           rec.WorkID,
				State:            pluginv2.TransferStateCanceled,
				TargetProviderID: targetProvider,
				Message:          "已从 CloudDrive2 移除任务",
			}, nil
		}
		return nil, status.Errorf(codes.NotFound, "未找到 CloudDrive2 云下载任务 %q", id)
	}

	if matched.InfoHash != "" && rec.InfoHash == "" {
		p.mu.Lock()
		if stored, ok := p.transfers[id]; ok && stored != nil {
			stored.InfoHash = strings.ToLower(strings.TrimSpace(matched.InfoHash))
		}
		p.mu.Unlock()
	}

	st, msg := mapCD2OfflineStatus(matched.Status)
	if rec.Canceled && st != pluginv2.TransferStateCompleted {
		st = pluginv2.TransferStateCanceled
	}
	pct := matched.PercentDone
	if pct < 0 {
		pct = 0
	}
	if pct > 100 || st == pluginv2.TransferStateCompleted {
		pct = 100
	}

	out := &pluginv2.GetTransferStatusResponse{
		TransferID:       id,
		WorkID:           rec.WorkID,
		State:            st,
		ProgressPct:      pct,
		Message:          msg,
		TargetProviderID: targetProvider,
	}

	if st == pluginv2.TransferStateCompleted {
		artifacts, aErr := p.collectLocalArtifacts(ctx, backend, cfg, savePath, matched.Name)
		if aErr != nil {
			return nil, classifyCD2RPCError("扫描 CloudDrive2 完成文件失败", aErr)
		}
		if len(artifacts) == 0 {
			return &pluginv2.GetTransferStatusResponse{
				TransferID:       id,
				WorkID:           rec.WorkID,
				State:            pluginv2.TransferStateFailed,
				ProgressPct:      100,
				ErrorCode:        "NO_VIDEO_ARTIFACTS",
				Message:          "任务已完成但未发现可入库视频文件",
				TargetProviderID: targetProvider,
			}, nil
		}
		out.StorageKind = pluginv2.StorageKindLocal
		out.Artifacts = artifacts
		out.RemoteRef = artifacts[0].RemoteRef
		out.LocalPath = artifacts[0].LocalPath
	} else if st == pluginv2.TransferStateFailed {
		out.ErrorCode = "transfer_failed"
	}

	return out, nil
}

func (p *cd2Plugin) CancelTransfer(ctx context.Context, req pluginv2.CancelTransferRequest) (*pluginv2.CancelTransferResponse, error) {
	cfg, backend, err := p.snapshot()
	if err != nil {
		return nil, err
	}

	id := strings.TrimSpace(req.TransferID)
	if id == "" {
		return nil, status.Error(codes.InvalidArgument, "transfer_id is required")
	}

	p.mu.Lock()
	var rec cd2TransferRecord
	if stored, ok := p.transfers[id]; ok && stored != nil {
		rec = *stored
	}
	p.mu.Unlock()

	savePath := rec.SavePath
	if savePath == "" {
		savePath = cfg.savePath
	}
	if savePath == "" {
		return nil, status.Error(codes.FailedPrecondition, "请先在配置中填写 CloudDrive2 云下载目录（save_path）")
	}

	cloudName := ""
	cloudAccountID := ""
	if dirFile, fErr := backend.FindFileByPath(ctx, "", savePath); fErr == nil && dirFile != nil && dirFile.CloudAPI != nil {
		cloudName = dirFile.CloudAPI.Name
		cloudAccountID = dirFile.CloudAPI.UserName
	}

	infoHash := rec.InfoHash
	if infoHash == "" && !strings.HasPrefix(id, "url:") {
		infoHash = id
	}
	if infoHash == "" && rec.ResourceURL != "" {
		if list, lErr := backend.ListOfflineFilesByPath(ctx, savePath, true); lErr == nil {
			if m := matchOfflineFile(list, "", rec.ResourceURL); m != nil {
				infoHash = strings.TrimSpace(m.InfoHash)
			}
		}
	}
	if infoHash == "" {
		return nil, status.Errorf(codes.NotFound, "无法解析待取消任务的 infoHash: %q", id)
	}

	opRes, err := backend.RemoveOfflineFiles(ctx, cloudName, cloudAccountID, cfg.deleteFilesOnCancel, []string{infoHash}, savePath)
	if err != nil {
		return nil, classifyCD2RPCError("取消 CloudDrive2 云下载任务失败", err)
	}
	if opRes != nil && !opRes.Success {
		return nil, status.Errorf(codes.FailedPrecondition, "CloudDrive2 取消任务失败: %s", opRes.ErrorMessage)
	}

	p.mu.Lock()
	if stored, ok := p.transfers[id]; ok && stored != nil {
		stored.Canceled = true
	} else {
		p.transfers[id] = &cd2TransferRecord{
			TargetProviderID: pluginIDCD2,
			SavePath:         savePath,
			InfoHash:         infoHash,
			Canceled:         true,
		}
	}
	p.mu.Unlock()

	return &pluginv2.CancelTransferResponse{
		TransferID: id,
		Canceled:   true,
		State:      pluginv2.TransferStateCanceled,
		Message:    "已从 CloudDrive2 移除任务",
	}, nil
}

func (p *cd2Plugin) snapshot() (cd2Config, cd2Backend, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cfg.baseURL == "" || p.backend == nil {
		return cd2Config{}, nil, status.Error(codes.FailedPrecondition, "CloudDrive2 未配置 base_url")
	}
	return p.cfg, p.backend, nil
}

func (p *cd2Plugin) collectLocalArtifacts(ctx context.Context, backend cd2Backend, cfg cd2Config, savePath, itemName string) ([]pluginv2.BoundArtifact, error) {
	targetPath := dlutil.JoinRemoteSavePath(savePath, itemName)
	target, err := backend.FindFileByPath(ctx, savePath, targetPath)
	if err != nil && !errors.Is(err, errCD2NotFound) {
		return nil, err
	}
	if target != nil && !target.isDir() {
		if !dlutil.IsPlayableVideoExt(target.Name) {
			return nil, nil
		}
		remoteFull := target.FullPathName
		if remoteFull == "" {
			remoteFull = targetPath
		}
		localPath := mapCD2Path(remoteFull, cfg)
		return []pluginv2.BoundArtifact{{
			RemoteRef:   remoteFull,
			Path:        target.Name,
			Name:        target.Name,
			SizeBytes:   target.Size,
			StorageKind: pluginv2.StorageKindLocal,
			LocalPath:   localPath,
			TechProfile: &pluginv2.TechProfile{
				Container: strings.TrimPrefix(strings.ToLower(path.Ext(target.Name)), "."),
				SizeBytes: target.Size,
			},
		}}, nil
	}

	rootScan := targetPath
	if target != nil && target.FullPathName != "" {
		rootScan = target.FullPathName
	}

	type qItem struct {
		dirPath string
		prefix  string
		depth   int
	}
	queue := []qItem{{dirPath: rootScan, prefix: "", depth: 0}}
	visited := map[string]bool{rootScan: true}
	var mediaFiles []dlutil.MediaFile

	for len(queue) > 0 && len(mediaFiles) < maxArtifactFiles {
		cur := queue[0]
		queue = queue[1:]
		children, sErr := backend.GetSubFiles(ctx, cur.dirPath, true)
		if sErr != nil {
			return nil, sErr
		}
		for _, ch := range children {
			rel := ch.Name
			if cur.prefix != "" {
				rel = cur.prefix + "/" + ch.Name
			}
			full := ch.FullPathName
			if full == "" {
				full = dlutil.JoinRemoteSavePath(cur.dirPath, ch.Name)
			}
			if ch.isDir() {
				if cur.depth < maxArtifactDepth && !visited[full] {
					visited[full] = true
					queue = append(queue, qItem{dirPath: full, prefix: rel, depth: cur.depth + 1})
				}
				continue
			}
			mediaFiles = append(mediaFiles, dlutil.MediaFile{
				Name:       rel,
				RemotePath: full,
				Size:       ch.Size,
			})
			if len(mediaFiles) >= maxArtifactFiles {
				break
			}
		}
	}

	videos := dlutil.FilterVideoFiles(mediaFiles)
	artifacts := make([]pluginv2.BoundArtifact, 0, len(videos))
	for _, vf := range videos {
		remoteFull := vf.RemotePath
		if remoteFull == "" {
			remoteFull = dlutil.JoinRemoteSavePath(rootScan, vf.Name)
		}
		localPath := mapCD2Path(remoteFull, cfg)
		artifacts = append(artifacts, pluginv2.BoundArtifact{
			RemoteRef:   remoteFull,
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
	return artifacts, nil
}

func parseRootLocalPrefix(raw string) string {
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		idx := strings.Index(line, "=")
		if idx <= 0 {
			continue
		}
		remote := strings.ReplaceAll(strings.TrimSpace(line[:idx]), "\\", "/")
		local := strings.TrimRight(filepath.Clean(strings.TrimSpace(line[idx+1:])), "/")
		if remote == "/" && local != "" {
			return local
		}
	}
	return ""
}

func mapCD2Path(remotePath string, cfg cd2Config) string {
	norm := strings.ReplaceAll(strings.TrimSpace(remotePath), "\\", "/")
	for _, m := range cfg.pathMappings {
		if norm == m.RemotePrefix || strings.HasPrefix(norm, m.RemotePrefix+"/") {
			return dlutil.ApplyPathMappings(norm, cfg.pathMappings)
		}
	}
	if cfg.rootLocalPrefix != "" && strings.HasPrefix(norm, "/") {
		return filepath.Clean(cfg.rootLocalPrefix + filepath.FromSlash(norm))
	}
	return dlutil.ApplyPathMappings(norm, cfg.pathMappings)
}

func matchOfflineFile(list []cd2OfflineFile, infoHash, rawURL string) *cd2OfflineFile {
	wantHash := strings.ToLower(strings.TrimSpace(infoHash))
	wantURL := strings.TrimSpace(rawURL)
	for i := range list {
		if wantHash != "" && strings.EqualFold(strings.TrimSpace(list[i].InfoHash), wantHash) {
			return &list[i]
		}
	}
	if wantURL != "" {
		for i := range list {
			if strings.TrimSpace(list[i].URL) == wantURL {
				return &list[i]
			}
		}
	}
	return nil
}

func mapCD2OfflineStatus(s int32) (string, string) {
	switch s {
	case 0:
		return pluginv2.TransferStateQueued, "queued"
	case 1:
		return pluginv2.TransferStateRunning, "downloading"
	case 2:
		return pluginv2.TransferStateCompleted, "completed"
	default:
		return pluginv2.TransferStateFailed, "error"
	}
}

func normalizeCD2Path(raw string) string {
	trimmed := strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	if trimmed == "" {
		return ""
	}
	return path.Clean("/" + trimmed)
}

func classifyCD2RPCError(prefix string, err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	if errors.Is(err, errCD2Auth) {
		return status.Errorf(codes.Unauthenticated, "%s: CloudDrive2 认证失败，请检查令牌或账号密码", prefix)
	}
	if errors.Is(err, errCD2NotFound) {
		return status.Errorf(codes.NotFound, "%s: 目标路径或任务不存在", prefix)
	}
	return status.Errorf(codes.Unavailable, "%s: %v", prefix, err)
}

func main() {
	if err := pluginv2.ServeArgs(cd2Manifest(), newCD2Plugin(), os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		os.Exit(1)
	}
}
