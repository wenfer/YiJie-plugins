package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"mime"
	"net/url"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/wenfer/YiJie-plugins/internal/cloudguard"
	"github.com/wenfer/YiJie-plugins/internal/dlutil"
	"github.com/wenfer/YiJie-plugins/sdk/pluginv2"
)

const (
	pluginIDGuangYa   = "guangya-storage"
	healthCheckTTL    = 5 * time.Minute
	degradedCheckTTL  = 30 * time.Second
	fidCacheTTL       = 30 * time.Minute
	dirPageCacheTTL   = 10 * time.Minute
	dirFreshCacheTTL  = 30 * time.Second
	guangyaMinIntvl   = 400 * time.Millisecond
	guangyaMaxJitter  = 200 * time.Millisecond
	rateLimitInitCool = 3 * time.Minute
	rateLimitMaxCool  = 30 * time.Minute
	maxWatchDepth     = 16
	maxWatchDirs      = 120
	maxTransferDepth  = 4
	maxTransferFiles  = 200
)

var errWatchTreeTooLarge = errors.New("watch tree exceeds max directory limit")

// pluginVersion is injected at link time via -ldflags "-X main.pluginVersion=YY.WW.N".
var pluginVersion = "dev"

func guangyaManifest() pluginv2.Manifest {
	return pluginv2.Manifest{
		ID:              pluginIDGuangYa,
		Name:            "光鸭云盘",
		Version:         pluginVersion,
		ContractVersion: pluginv2.ContractVersion,
		Entrypoint:      "guangya-plugin",
		Description:     "挂载光鸭云盘目录并播放，支持直链、中转与离线下载",
		Capabilities: []string{
			pluginv2.CapabilityStorage,
			pluginv2.CapabilityTransfer,
		},
		TransferSchemes: []string{"magnet", "ed2k", "http", "https", "ftp"},
		ConfigSchema: []pluginv2.ConfigField{
			{
				Key:         "refresh_token",
				Label:       "刷新令牌",
				Type:        "secret",
				Required:    false,
				Description: "从网页端或客户端获取的 Refresh Token",
			},
			{
				Key:         "access_token",
				Label:       "访问令牌",
				Type:        "secret",
				Required:    false,
				Description: "可选，未填时通过刷新令牌自动获取",
			},
			{
				Key:         "client_id",
				Label:       "Client ID",
				Type:        "string",
				Required:    false,
				Description: "留空使用默认网页端标识，如失效可填写抓包值",
			},
			{
				Key:         "root_path",
				Label:       "根目录",
				Type:        "remote_dir",
				Required:    false,
				Default:     "/",
				Description: "留空或 / 表示网盘根目录",
			},
			{
				Key:         "offline_dir",
				Label:       "离线保存目录",
				Type:        "remote_dir",
				Required:    false,
				Default:     "/",
				Description: "留空或 / 表示网盘根目录",
			},
			{
				Key:         "mode",
				Label:       "播放模式",
				Type:        "select",
				Required:    false,
				Default:     pluginv2.DeliveryModeRedirect,
				Options:     []string{pluginv2.DeliveryModeRedirect, pluginv2.DeliveryModeProxy},
				Description: "redirect：客户端直连；proxy：服务端中转",
			},
		},
		Permissions: pluginv2.Permissions{
			NetworkDomains: []string{
				"account.guangyapan.com",
				"api.guangyapan.com",
				"*.guangyapan.com",
			},
			ResourceLimits: &pluginv2.ResourceLimits{
				MaxMemoryMB:  256,
				MaxCPUMilli:  500,
				MaxOpenFiles: 256,
				MaxPids:      64,
			},
		},
		Sandbox: &pluginv2.SandboxMeta{
			RequireOutboundProxy: true,
		},
	}
}

type fidCacheEntry struct {
	fid       string
	expiresAt time.Time
}

type watchCursorState struct {
	rootPath  string
	pending   []pluginv2.StorageChange
	createdAt time.Time
}

type healthCacheState struct {
	message   string
	expiresAt time.Time
}

type transferRecord struct {
	WorkID           string
	TargetProviderID string
	Canceled         bool
}

type guangyaPlugin struct {
	mu             sync.RWMutex
	refreshToken   string
	accessToken    string
	clientID       string
	rootConfig     string
	offlineConfig  string
	mode           string
	backend        guangyaBackend
	backendFactory func(refreshToken, accessToken, clientID string) (guangyaBackend, error)
	nowFunc        func() time.Time
	guard          *cloudguard.Guard
	fidCache       map[string]fidCacheEntry
	dirFIDs        map[string]string
	listedDirs     map[string][]pluginv2.StorageEntry
	listedAt       map[string]time.Time
	watchCursors   map[string]watchCursorState
	cursorSeq      uint64
	transfers      map[string]*transferRecord
	healthCache    healthCacheState
}

func newGuangYaPlugin() *guangyaPlugin {
	p := &guangyaPlugin{
		rootConfig:    "/",
		offlineConfig: "/",
		mode:          pluginv2.DeliveryModeRedirect,
		nowFunc:       time.Now,
		fidCache:      make(map[string]fidCacheEntry),
		dirFIDs:       make(map[string]string),
		listedDirs:    make(map[string][]pluginv2.StorageEntry),
		listedAt:      make(map[string]time.Time),
		watchCursors:  make(map[string]watchCursorState),
		transfers:     make(map[string]*transferRecord),
	}
	p.guard = cloudguard.New(cloudguard.Config{
		MinInterval:   guangyaMinIntvl,
		MaxJitter:     guangyaMaxJitter,
		InitialCool:   rateLimitInitCool,
		MaxCool:       rateLimitMaxCool,
		BackoffFactor: 2.0,
		NowFunc:       p.now,
	})
	p.backendFactory = p.newDefaultBackend
	return p
}

func (p *guangyaPlugin) newDefaultBackend(refreshToken, accessToken, clientID string) (guangyaBackend, error) {
	return newHTTPGuangYaBackendWithGuard(refreshToken, accessToken, clientID, p.guard)
}

func (p *guangyaPlugin) now() time.Time {
	if p.nowFunc != nil {
		return p.nowFunc()
	}
	return time.Now()
}

func (p *guangyaPlugin) Configure(_ context.Context, cfg map[string]string) error {
	refreshToken := strings.TrimSpace(cfg["refresh_token"])
	accessToken := strings.TrimSpace(cfg["access_token"])
	clientID := strings.TrimSpace(cfg["client_id"])
	rootConfig := normalizeDirConfig(cfg["root_path"], "/")
	offlineConfig := normalizeDirConfig(cfg["offline_dir"], "/")

	mode := strings.ToLower(strings.TrimSpace(cfg["mode"]))
	if mode != pluginv2.DeliveryModeProxy {
		mode = pluginv2.DeliveryModeRedirect
	}

	var built guangyaBackend
	if refreshToken != "" || accessToken != "" {
		var err error
		built, err = p.backendFactory(refreshToken, accessToken, clientID)
		if err != nil {
			return status.Errorf(codes.InvalidArgument, "%v", err)
		}
	}

	p.mu.Lock()
	authChanged := refreshToken != p.refreshToken || accessToken != p.accessToken || clientID != p.clientID
	p.refreshToken = refreshToken
	p.accessToken = accessToken
	p.clientID = clientID
	p.rootConfig = rootConfig
	p.offlineConfig = offlineConfig
	p.mode = mode
	p.backend = built
	p.fidCache = make(map[string]fidCacheEntry)
	p.dirFIDs = make(map[string]string)
	p.listedDirs = make(map[string][]pluginv2.StorageEntry)
	p.listedAt = make(map[string]time.Time)
	p.watchCursors = make(map[string]watchCursorState)
	p.healthCache = healthCacheState{}
	p.mu.Unlock()
	if authChanged {
		p.guard.Reset()
	}
	return nil
}

func (p *guangyaPlugin) Health(ctx context.Context) (*pluginv2.HealthResponse, error) {
	now := p.now()
	nowUnix := now.Unix()

	p.mu.RLock()
	hasCred := p.refreshToken != "" || p.accessToken != ""
	backend := p.backend
	cached := p.healthCache
	p.mu.RUnlock()

	if !hasCred || backend == nil {
		return &pluginv2.HealthResponse{Healthy: true, Message: "awaiting_auth"}, nil
	}
	if resetUnix := p.guard.ResetUnix(); resetUnix > nowUnix {
		return &pluginv2.HealthResponse{
			Healthy:            true,
			Message:            "rate_limited",
			RateLimitResetUnix: resetUnix,
		}, nil
	}
	if cached.message != "" && now.Before(cached.expiresAt) {
		return &pluginv2.HealthResponse{Healthy: true, Message: cached.message}, nil
	}

	err := backend.CheckAuth(ctx)
	if err == nil {
		p.mu.Lock()
		p.healthCache = healthCacheState{message: "ready", expiresAt: now.Add(healthCheckTTL)}
		p.mu.Unlock()
		return &pluginv2.HealthResponse{Healthy: true, Message: "ready"}, nil
	}

	if isRateLimitErr(err) {
		nextReset := p.recordRateLimit(err)
		return &pluginv2.HealthResponse{
			Healthy:            true,
			Message:            "rate_limited",
			RateLimitResetUnix: nextReset,
		}, nil
	}
	if isAuthErr(err) {
		p.mu.Lock()
		p.healthCache = healthCacheState{message: "auth_expired", expiresAt: now.Add(healthCheckTTL)}
		p.mu.Unlock()
		return &pluginv2.HealthResponse{Healthy: true, Message: "auth_expired"}, nil
	}

	p.mu.Lock()
	p.healthCache = healthCacheState{message: "degraded", expiresAt: now.Add(degradedCheckTTL)}
	p.mu.Unlock()
	return &pluginv2.HealthResponse{Healthy: true, Message: "degraded"}, nil
}

// -----------------------------------------------------------------------------
// StoragePlugin ("storage")
// -----------------------------------------------------------------------------

func (p *guangyaPlugin) ListDir(ctx context.Context, req pluginv2.ListDirRequest) (*pluginv2.ListDirResponse, error) {
	backend, rootConfig, _, _, err := p.authedSnapshot()
	if err != nil {
		return nil, err
	}

	offset := 0
	if rawCursor := strings.TrimSpace(req.Cursor); rawCursor != "" {
		parsed, pErr := strconv.Atoi(rawCursor)
		if pErr != nil || parsed < 0 {
			return nil, status.Errorf(codes.InvalidArgument, "无效的分页 cursor: %q", req.Cursor)
		}
		offset = parsed
	}

	dirPath := normalizeRemotePath(req.Path)
	now := p.now()

	var entries []pluginv2.StorageEntry
	var changeCursor string

	ttl := dirFreshCacheTTL
	if offset > 0 {
		ttl = dirPageCacheTTL
	}
	p.mu.Lock()
	if cachedAt, ok := p.listedAt[dirPath]; ok && now.Sub(cachedAt) < ttl {
		if cachedEntries, hasDir := p.listedDirs[dirPath]; hasDir {
			entries = cachedEntries
			if offset == 0 {
				changeCursor = p.issueWatchCursorLocked(dirPath, nil)
			}
		}
	}
	p.mu.Unlock()

	if entries == nil {
		if err := p.checkCooldown(); err != nil {
			return nil, err
		}

		relPath := relativeToRootPath(rootConfig, dirPath)
		fid := strings.TrimSpace(req.RemoteRef)
		var rootFID string
		var hasRootFID bool
		var rErr error
		if fid == "" {
			rootFID, rErr = p.resolveRootFID(ctx, backend, rootConfig)
			if rErr != nil {
				return nil, rErr
			}
			hasRootFID = true
			fid, rErr = p.resolveDirFID(ctx, backend, rootFID, relPath)
			if rErr != nil {
				return nil, rErr
			}
		} else {
			rootFID, hasRootFID = p.cachedRootFID(rootConfig)
		}

		files, lErr := backend.List(ctx, fid)
		if lErr != nil {
			return nil, p.classifyErr(fmt.Sprintf("列举目录 %q 失败", dirPath), lErr)
		}

		entries = make([]pluginv2.StorageEntry, 0, len(files))
		for _, f := range files {
			entries = append(entries, guangyaFileToStorageEntry(dirPath, f))
		}
		sortStorageEntries(entries)

		snapshotCopy := append([]pluginv2.StorageEntry(nil), entries...)
		p.mu.Lock()
		p.dirFIDs[dirPath] = fid
		if hasRootFID {
			p.fidCache[fidCacheKey(rootFID, relPath)] = fidCacheEntry{fid: fid, expiresAt: now.Add(fidCacheTTL)}
		}
		for _, entry := range entries {
			if entry.IsDir && entry.RemoteRef != "" {
				if hasRootFID {
					p.fidCache[fidCacheKey(rootFID, path.Join(relPath, entry.Name))] = fidCacheEntry{fid: entry.RemoteRef, expiresAt: now.Add(fidCacheTTL)}
				}
				p.dirFIDs[path.Join(dirPath, entry.Name)] = entry.RemoteRef
			}
		}
		p.listedDirs[dirPath] = snapshotCopy
		p.listedAt[dirPath] = now
		p.healthCache = healthCacheState{message: "ready", expiresAt: now.Add(healthCheckTTL)}
		if offset == 0 {
			changeCursor = p.issueWatchCursorLocked(dirPath, nil)
		}
		p.mu.Unlock()
	}

	pageSize := int(req.PageSize)
	if pageSize <= 0 {
		pageSize = 200
	}
	if pageSize > 1000 {
		pageSize = 1000
	}

	if offset >= len(entries) {
		return &pluginv2.ListDirResponse{
			Entries:      []pluginv2.StorageEntry{},
			HasMore:      false,
			ChangeCursor: changeCursor,
		}, nil
	}

	end := offset + pageSize
	hasMore := end < len(entries)
	if !hasMore {
		end = len(entries)
	}
	nextCursor := ""
	if hasMore {
		nextCursor = strconv.Itoa(end)
	}

	return &pluginv2.ListDirResponse{
		Entries:      entries[offset:end],
		NextCursor:   nextCursor,
		HasMore:      hasMore,
		ChangeCursor: changeCursor,
	}, nil
}

func (p *guangyaPlugin) WatchChanges(ctx context.Context, req pluginv2.WatchChangesRequest) (*pluginv2.WatchChangesResponse, error) {
	backend, rootConfig, _, _, err := p.authedSnapshot()
	if err != nil {
		return nil, err
	}

	rootPath := normalizeRemotePath(req.RootPath)
	cursor := strings.TrimSpace(req.Cursor)
	if cursor == "" {
		return &pluginv2.WatchChangesResponse{ResetRequired: true}, nil
	}

	p.mu.Lock()
	curState, ok := p.watchCursors[cursor]
	if !ok || curState.rootPath != rootPath {
		p.mu.Unlock()
		return &pluginv2.WatchChangesResponse{ResetRequired: true}, nil
	}
	if len(curState.pending) > 0 {
		batch, nextCursor, hasMore := p.consumeWatchPendingLocked(rootPath, curState.pending, int(req.Limit))
		p.mu.Unlock()
		return &pluginv2.WatchChangesResponse{
			Changes:    batch,
			NextCursor: nextCursor,
			HasMore:    hasMore,
		}, nil
	}
	if p.countBaselineDirsLocked(rootPath) > maxWatchDirs {
		p.mu.Unlock()
		return &pluginv2.WatchChangesResponse{ResetRequired: true}, nil
	}
	baseline := p.collectBaselineLocked(rootPath)
	knownRootFID, hasKnownFID := p.dirFIDs[rootPath]
	p.mu.Unlock()

	if err := p.checkCooldown(); err != nil {
		return nil, err
	}

	rootFID, err := p.resolveRootFID(ctx, backend, rootConfig)
	if err != nil {
		return nil, err
	}
	if !hasKnownFID {
		knownRootFID, err = p.resolveDirFID(ctx, backend, rootFID, relativeToRootPath(rootConfig, rootPath))
		if err != nil {
			return nil, err
		}
	}

	currentDirs, currentFiles, currentFIDs, err := p.crawlTree(ctx, backend, rootPath, knownRootFID, maxWatchDepth)
	if err != nil {
		if errors.Is(err, errWatchTreeTooLarge) {
			return &pluginv2.WatchChangesResponse{ResetRequired: true}, nil
		}
		return nil, err
	}

	now := p.now()
	nowUnix := now.Unix()
	changes := make([]pluginv2.StorageChange, 0)

	for ref, cur := range currentFiles {
		prev, existed := baseline[ref]
		if !existed || storageEntryChanged(prev, cur) {
			entryCopy := cur
			evUnix := cur.ModifiedUnix
			if evUnix <= 0 {
				evUnix = nowUnix
			}
			changes = append(changes, pluginv2.StorageChange{
				Op:        pluginv2.ChangeOpUpsert,
				Entry:     &entryCopy,
				RemoteRef: ref,
				EventUnix: evUnix,
			})
		}
	}
	for ref := range baseline {
		if _, exists := currentFiles[ref]; !exists {
			changes = append(changes, pluginv2.StorageChange{
				Op:        pluginv2.ChangeOpDelete,
				RemoteRef: ref,
				EventUnix: nowUnix,
			})
		}
	}

	sort.Slice(changes, func(i, j int) bool {
		if changes[i].Op != changes[j].Op {
			return changes[i].Op < changes[j].Op
		}
		return changes[i].RemoteRef < changes[j].RemoteRef
	})

	p.mu.Lock()
	p.replaceListedSubtreeLocked(rootPath, rootConfig, rootFID, currentDirs, currentFIDs, now)
	batch, nextCursor, hasMore := p.consumeWatchPendingLocked(rootPath, changes, int(req.Limit))
	p.mu.Unlock()

	return &pluginv2.WatchChangesResponse{
		Changes:    batch,
		NextCursor: nextCursor,
		HasMore:    hasMore,
	}, nil
}

func (p *guangyaPlugin) ResolveStream(ctx context.Context, req pluginv2.ResolveStreamRequest) (*pluginv2.ResolveStreamResponse, error) {
	backend, _, _, defaultMode, err := p.authedSnapshot()
	if err != nil {
		return nil, err
	}
	if err := p.checkCooldown(); err != nil {
		return nil, err
	}

	fileID := strings.TrimSpace(strings.TrimLeft(req.RemoteRef, "/"))
	if fileID == "" {
		return nil, status.Error(codes.InvalidArgument, "remote_ref 不能为空")
	}

	dlURL, err := backend.GetDownloadURL(ctx, fileID)
	if err != nil {
		return nil, p.classifyErr("获取光鸭云盘直链失败", err)
	}

	mode := defaultMode
	switch strings.ToLower(strings.TrimSpace(req.PreferredMode)) {
	case pluginv2.DeliveryModeProxy:
		mode = pluginv2.DeliveryModeProxy
	case pluginv2.DeliveryModeRedirect:
		mode = pluginv2.DeliveryModeRedirect
	}

	nowUnix := p.now().Unix()
	expiresAt := parseURLExpiry(dlURL, nowUnix)
	if expiresAt <= nowUnix {
		expiresAt = nowUnix + 1800
	}

	return &pluginv2.ResolveStreamResponse{
		URL:           dlURL,
		ExpiresAtUnix: expiresAt,
		DeliveryMode:  mode,
		StreamKind:    pluginv2.StreamKindOriginal,
	}, nil
}

// -----------------------------------------------------------------------------
// TransferPlugin ("transfer")
// -----------------------------------------------------------------------------

func (p *guangyaPlugin) SubmitTransfer(ctx context.Context, req pluginv2.SubmitTransferRequest) (*pluginv2.SubmitTransferResponse, error) {
	backend, _, offlineConfig, _, err := p.authedSnapshot()
	if err != nil {
		return nil, err
	}
	if err := p.checkCooldown(); err != nil {
		return nil, err
	}

	token := strings.TrimSpace(req.ResourceToken)
	if token == "" {
		return nil, status.Error(codes.InvalidArgument, "resource_token 不能为空")
	}

	targetDir := strings.TrimSpace(req.TargetDir)
	if targetDir == "" {
		targetDir = offlineConfig
	}
	parentID, err := p.resolveRootFID(ctx, backend, targetDir)
	if err != nil {
		return nil, err
	}

	task, err := backend.CreateOfflineTask(ctx, token, parentID)
	if err != nil {
		return nil, p.classifyErr("提交光鸭离线任务失败", err)
	}

	targetProvider := strings.TrimSpace(req.TargetProviderID)
	if targetProvider == "" {
		targetProvider = pluginIDGuangYa
	}
	p.mu.Lock()
	p.transfers[task.TaskID] = &transferRecord{
		WorkID:           strings.TrimSpace(req.WorkID),
		TargetProviderID: targetProvider,
	}
	p.mu.Unlock()

	return &pluginv2.SubmitTransferResponse{
		TransferID: task.TaskID,
		State:      pluginv2.TransferStateQueued,
		Message:    "离线任务已提交",
	}, nil
}

func (p *guangyaPlugin) GetTransferStatus(ctx context.Context, req pluginv2.GetTransferStatusRequest) (*pluginv2.GetTransferStatusResponse, error) {
	backend, _, _, _, err := p.authedSnapshot()
	if err != nil {
		return nil, err
	}
	if err := p.checkCooldown(); err != nil {
		return nil, err
	}

	transferID := strings.TrimSpace(req.TransferID)
	if transferID == "" {
		return nil, status.Error(codes.InvalidArgument, "transfer_id 不能为空")
	}

	p.mu.RLock()
	var rec transferRecord
	if stored, ok := p.transfers[transferID]; ok && stored != nil {
		rec = *stored
	}
	p.mu.RUnlock()

	targetProvider := rec.TargetProviderID
	if targetProvider == "" {
		targetProvider = pluginIDGuangYa
	}

	tasks, err := backend.ListOfflineTasks(ctx, []string{transferID})
	if err != nil {
		return nil, p.classifyErr("查询光鸭离线任务状态失败", err)
	}

	var matched *guangyaOfflineTask
	for i := range tasks {
		if tasks[i].TaskID == transferID {
			matched = &tasks[i]
			break
		}
	}
	if matched == nil {
		if rec.Canceled {
			return &pluginv2.GetTransferStatusResponse{
				TransferID:       transferID,
				WorkID:           rec.WorkID,
				State:            pluginv2.TransferStateCanceled,
				TargetProviderID: targetProvider,
				Message:          "离线任务已取消",
			}, nil
		}
		return nil, status.Errorf(codes.NotFound, "未找到离线任务: %s", transferID)
	}

	state := mapGuangYaOfflineStatus(matched.Status)
	if rec.Canceled && state != pluginv2.TransferStateCompleted {
		state = pluginv2.TransferStateCanceled
	}
	pct := float64(matched.Progress)
	if pct < 0 {
		pct = 0
	}
	if pct > 100 || state == pluginv2.TransferStateCompleted {
		pct = 100
	}

	out := &pluginv2.GetTransferStatusResponse{
		TransferID:       transferID,
		WorkID:           rec.WorkID,
		State:            state,
		ProgressPct:      pct,
		TargetProviderID: targetProvider,
	}

	if state == pluginv2.TransferStateCompleted {
		if matched.FileID == "" {
			return &pluginv2.GetTransferStatusResponse{
				TransferID:       transferID,
				WorkID:           rec.WorkID,
				State:            pluginv2.TransferStateFailed,
				ProgressPct:      100,
				ErrorCode:        "NO_VIDEO_ARTIFACTS",
				Message:          "任务已完成但未发现可入库视频文件",
				TargetProviderID: targetProvider,
			}, nil
		}
		artifacts, aErr := p.collectCompletedArtifacts(ctx, backend, matched)
		if aErr != nil {
			return nil, p.classifyErr("读取光鸭离线产物失败", aErr)
		}
		if len(artifacts) == 0 {
			return &pluginv2.GetTransferStatusResponse{
				TransferID:       transferID,
				WorkID:           rec.WorkID,
				State:            pluginv2.TransferStateFailed,
				ProgressPct:      100,
				ErrorCode:        "NO_VIDEO_ARTIFACTS",
				Message:          "任务已完成但未发现可入库视频文件",
				TargetProviderID: targetProvider,
			}, nil
		}
		out.StorageKind = pluginv2.StorageKindVirtual
		out.RemoteRef = artifacts[0].RemoteRef
		out.Artifacts = artifacts
	} else if state == pluginv2.TransferStateFailed {
		out.ErrorCode = "transfer_failed"
	}

	return out, nil
}

func (p *guangyaPlugin) CancelTransfer(ctx context.Context, req pluginv2.CancelTransferRequest) (*pluginv2.CancelTransferResponse, error) {
	backend, _, _, _, err := p.authedSnapshot()
	if err != nil {
		return nil, err
	}
	if err := p.checkCooldown(); err != nil {
		return nil, err
	}

	transferID := strings.TrimSpace(req.TransferID)
	if transferID == "" {
		return nil, status.Error(codes.InvalidArgument, "transfer_id 不能为空")
	}

	if err := backend.DeleteOfflineTasks(ctx, []string{transferID}); err != nil {
		return nil, p.classifyErr("取消光鸭离线任务失败", err)
	}

	p.mu.Lock()
	if rec, ok := p.transfers[transferID]; ok && rec != nil {
		rec.Canceled = true
	} else {
		p.transfers[transferID] = &transferRecord{
			TargetProviderID: pluginIDGuangYa,
			Canceled:         true,
		}
	}
	p.mu.Unlock()

	return &pluginv2.CancelTransferResponse{
		TransferID: transferID,
		Canceled:   true,
		State:      pluginv2.TransferStateCanceled,
		Message:    "离线任务已取消",
	}, nil
}

func mapGuangYaOfflineStatus(st int) string {
	switch st {
	case 0, 1:
		return pluginv2.TransferStateRunning
	case 2:
		return pluginv2.TransferStateCompleted
	case 4:
		return pluginv2.TransferStateCanceled
	default:
		return pluginv2.TransferStateFailed
	}
}

func (p *guangyaPlugin) collectCompletedArtifacts(ctx context.Context, backend guangyaBackend, task *guangyaOfflineTask) ([]pluginv2.BoundArtifact, error) {
	if !task.IsDir {
		if !dlutil.IsPlayableVideoExt(task.FileName) {
			return nil, nil
		}
		return []pluginv2.BoundArtifact{buildVirtualArtifact(task.FileID, task.FileName, path.Base(task.FileName), task.TotalSize)}, nil
	}

	type qItem struct {
		id     string
		prefix string
		depth  int
	}
	queue := []qItem{{id: task.FileID, prefix: "", depth: 0}}
	visited := map[string]bool{task.FileID: true}
	var mediaFiles []dlutil.MediaFile
	refByPath := make(map[string]string)

	for len(queue) > 0 && len(mediaFiles) < maxTransferFiles {
		cur := queue[0]
		queue = queue[1:]
		children, err := backend.List(ctx, cur.id)
		if err != nil {
			return nil, err
		}
		for _, ch := range children {
			rel := ch.Name
			if cur.prefix != "" {
				rel = cur.prefix + "/" + ch.Name
			}
			if ch.IsDir {
				if cur.depth < maxTransferDepth && ch.FileID != "" && !visited[ch.FileID] {
					visited[ch.FileID] = true
					queue = append(queue, qItem{id: ch.FileID, prefix: rel, depth: cur.depth + 1})
				}
				continue
			}
			mediaFiles = append(mediaFiles, dlutil.MediaFile{
				Name: rel,
				Size: ch.Size,
			})
			refByPath[rel] = ch.FileID
			if len(mediaFiles) >= maxTransferFiles {
				break
			}
		}
	}

	videos := dlutil.FilterVideoFiles(mediaFiles)
	artifacts := make([]pluginv2.BoundArtifact, 0, len(videos))
	for _, vf := range videos {
		artifacts = append(artifacts, buildVirtualArtifact(refByPath[vf.Name], vf.Name, path.Base(vf.Name), vf.Size))
	}
	return artifacts, nil
}

func buildVirtualArtifact(remoteRef, relPath, name string, size int64) pluginv2.BoundArtifact {
	return pluginv2.BoundArtifact{
		RemoteRef:   remoteRef,
		Path:        relPath,
		Name:        name,
		SizeBytes:   size,
		StorageKind: pluginv2.StorageKindVirtual,
		TechProfile: &pluginv2.TechProfile{
			Container: strings.TrimPrefix(strings.ToLower(path.Ext(name)), "."),
			SizeBytes: size,
		},
	}
}

// -----------------------------------------------------------------------------
// Internal Helpers
// -----------------------------------------------------------------------------

func (p *guangyaPlugin) authedSnapshot() (guangyaBackend, string, string, string, error) {
	p.mu.RLock()
	backend := p.backend
	hasCred := p.refreshToken != "" || p.accessToken != ""
	rootConfig := p.rootConfig
	offlineConfig := p.offlineConfig
	mode := p.mode
	p.mu.RUnlock()

	if !hasCred || backend == nil {
		return nil, "", "", "", status.Error(codes.Unauthenticated, "尚未登录光鸭云盘，请先配置刷新令牌或访问令牌")
	}
	if rootConfig == "" {
		rootConfig = "/"
	}
	if offlineConfig == "" {
		offlineConfig = "/"
	}
	if mode != pluginv2.DeliveryModeProxy {
		mode = pluginv2.DeliveryModeRedirect
	}
	return backend, rootConfig, offlineConfig, mode, nil
}

func fidCacheKey(rootFID, normPath string) string {
	return rootFID + ":" + normPath
}

func normalizeDirConfig(raw, defaultVal string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return defaultVal
	}
	if isNumericID(trimmed) {
		return trimmed
	}
	return normalizeRemotePath(trimmed)
}

func isNumericID(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func relativeToRootPath(rootConfig, dirPath string) string {
	normDir := normalizeRemotePath(dirPath)
	if !strings.HasPrefix(rootConfig, "/") || rootConfig == "/" {
		return normDir
	}
	normRoot := normalizeRemotePath(rootConfig)
	if normDir == normRoot {
		return "/"
	}
	if strings.HasPrefix(normDir, normRoot+"/") {
		return normalizeRemotePath(strings.TrimPrefix(normDir, normRoot))
	}
	return normDir
}

func (p *guangyaPlugin) cachedRootFID(rootConfig string) (string, bool) {
	if rootConfig == "" || rootConfig == "/" {
		return "", true
	}
	if isNumericID(rootConfig) {
		return rootConfig, true
	}
	now := p.now()
	p.mu.RLock()
	cached, ok := p.fidCache[fidCacheKey("", normalizeRemotePath(rootConfig))]
	p.mu.RUnlock()
	if ok && now.Before(cached.expiresAt) {
		return cached.fid, true
	}
	return "", false
}

func (p *guangyaPlugin) resolveRootFID(ctx context.Context, backend guangyaBackend, rootConfig string) (string, error) {
	if rootConfig == "" || rootConfig == "/" {
		return "", nil
	}
	if isNumericID(rootConfig) {
		return rootConfig, nil
	}
	return p.resolveDirFID(ctx, backend, "", rootConfig)
}

func (p *guangyaPlugin) resolveDirFID(ctx context.Context, backend guangyaBackend, rootFID, dirPath string) (string, error) {
	normPath := normalizeRemotePath(dirPath)
	if normPath == "/" {
		return rootFID, nil
	}

	now := p.now()
	p.mu.RLock()
	if cached, ok := p.fidCache[fidCacheKey(rootFID, normPath)]; ok && now.Before(cached.expiresAt) {
		p.mu.RUnlock()
		return cached.fid, nil
	}
	p.mu.RUnlock()

	curFID := rootFID
	curPath := "/"
	segments := strings.Split(strings.TrimPrefix(normPath, "/"), "/")
	for _, seg := range segments {
		if ctx.Err() != nil {
			return "", status.FromContextError(ctx.Err()).Err()
		}
		if seg == "" {
			continue
		}
		nextPath := path.Join(curPath, seg)
		p.mu.RLock()
		cached, ok := p.fidCache[fidCacheKey(rootFID, nextPath)]
		p.mu.RUnlock()
		if ok && now.Before(cached.expiresAt) {
			curFID = cached.fid
			curPath = nextPath
			continue
		}

		if err := p.checkCooldown(); err != nil {
			return "", err
		}
		entries, err := backend.List(ctx, curFID)
		if err != nil {
			return "", p.classifyErr(fmt.Sprintf("定位目录 %q 失败", normPath), err)
		}
		matchedFID := ""
		matched := false
		p.mu.Lock()
		for _, f := range entries {
			if !f.IsDir || f.FileID == "" {
				continue
			}
			p.fidCache[fidCacheKey(rootFID, path.Join(curPath, f.Name))] = fidCacheEntry{
				fid:       f.FileID,
				expiresAt: now.Add(fidCacheTTL),
			}
			if f.Name == seg {
				matchedFID = f.FileID
				matched = true
			}
		}
		p.mu.Unlock()

		if !matched {
			return "", status.Errorf(codes.NotFound, "未找到光鸭云盘目录: %s", normPath)
		}
		curFID = matchedFID
		curPath = nextPath
	}
	return curFID, nil
}

func (p *guangyaPlugin) crawlTree(
	ctx context.Context,
	backend guangyaBackend,
	rootPath string,
	rootFID string,
	maxDepth int,
) (map[string][]pluginv2.StorageEntry, map[string]pluginv2.StorageEntry, map[string]string, error) {
	type queueItem struct {
		path  string
		fid   string
		depth int
	}

	dirs := make(map[string][]pluginv2.StorageEntry)
	files := make(map[string]pluginv2.StorageEntry)
	fids := make(map[string]string)
	visited := map[string]bool{rootPath: true}
	queue := []queueItem{{path: rootPath, fid: rootFID, depth: 0}}

	for len(queue) > 0 {
		if ctx.Err() != nil {
			return nil, nil, nil, status.FromContextError(ctx.Err()).Err()
		}
		if err := p.checkCooldown(); err != nil {
			return nil, nil, nil, err
		}
		cur := queue[0]
		queue = queue[1:]

		listed, err := backend.List(ctx, cur.fid)
		if err != nil {
			return nil, nil, nil, p.classifyErr(fmt.Sprintf("扫描目录 %q 失败", cur.path), err)
		}
		fids[cur.path] = cur.fid

		dirEntries := make([]pluginv2.StorageEntry, 0, len(listed))
		for _, f := range listed {
			entry := guangyaFileToStorageEntry(cur.path, f)
			dirEntries = append(dirEntries, entry)
			if entry.IsDir {
				if cur.depth < maxDepth && entry.RemoteRef != "" {
					childPath := path.Join(cur.path, entry.Name)
					if !visited[childPath] {
						visited[childPath] = true
						if len(visited) > maxWatchDirs {
							return nil, nil, nil, errWatchTreeTooLarge
						}
						queue = append(queue, queueItem{
							path:  childPath,
							fid:   entry.RemoteRef,
							depth: cur.depth + 1,
						})
					}
				}
				continue
			}
			if entry.RemoteRef != "" {
				files[entry.RemoteRef] = entry
			}
		}
		sortStorageEntries(dirEntries)
		dirs[cur.path] = dirEntries
	}
	return dirs, files, fids, nil
}

func (p *guangyaPlugin) countBaselineDirsLocked(rootPath string) int {
	count := 0
	for dirPath := range p.listedDirs {
		if pathWithinRoot(dirPath, rootPath) {
			count++
		}
	}
	return count
}

func (p *guangyaPlugin) collectBaselineLocked(rootPath string) map[string]pluginv2.StorageEntry {
	baseline := make(map[string]pluginv2.StorageEntry)
	for dirPath, entries := range p.listedDirs {
		if !pathWithinRoot(dirPath, rootPath) {
			continue
		}
		for _, entry := range entries {
			if entry.IsDir || entry.RemoteRef == "" {
				continue
			}
			baseline[entry.RemoteRef] = entry
		}
	}
	return baseline
}

func (p *guangyaPlugin) replaceListedSubtreeLocked(
	rootPath string,
	rootConfig string,
	rootFID string,
	currentDirs map[string][]pluginv2.StorageEntry,
	currentFIDs map[string]string,
	now time.Time,
) {
	for dirPath := range p.listedDirs {
		if pathWithinRoot(dirPath, rootPath) {
			delete(p.listedDirs, dirPath)
			delete(p.listedAt, dirPath)
		}
	}
	for dirPath := range p.dirFIDs {
		if pathWithinRoot(dirPath, rootPath) {
			delete(p.dirFIDs, dirPath)
		}
	}
	for dirPath, entries := range currentDirs {
		p.listedDirs[dirPath] = append([]pluginv2.StorageEntry(nil), entries...)
		p.listedAt[dirPath] = now
	}
	for dirPath, fid := range currentFIDs {
		p.dirFIDs[dirPath] = fid
		p.fidCache[fidCacheKey(rootFID, relativeToRootPath(rootConfig, dirPath))] = fidCacheEntry{fid: fid, expiresAt: now.Add(fidCacheTTL)}
	}
}

func (p *guangyaPlugin) issueWatchCursorLocked(rootPath string, pending []pluginv2.StorageChange) string {
	now := p.now()
	if len(p.watchCursors) > 64 {
		for k, v := range p.watchCursors {
			if now.Sub(v.createdAt) > 2*time.Hour {
				delete(p.watchCursors, k)
			}
		}
	}
	p.cursorSeq++
	id := fmt.Sprintf("gyc-%d-%d", now.Unix(), p.cursorSeq)
	p.watchCursors[id] = watchCursorState{
		rootPath:  rootPath,
		pending:   pending,
		createdAt: now,
	}
	return id
}

func (p *guangyaPlugin) consumeWatchPendingLocked(rootPath string, changes []pluginv2.StorageChange, limit int) ([]pluginv2.StorageChange, string, bool) {
	if limit > 0 && len(changes) > limit {
		batch := append([]pluginv2.StorageChange(nil), changes[:limit]...)
		rem := append([]pluginv2.StorageChange(nil), changes[limit:]...)
		nextCursor := p.issueWatchCursorLocked(rootPath, rem)
		return batch, nextCursor, true
	}
	nextCursor := p.issueWatchCursorLocked(rootPath, nil)
	return changes, nextCursor, false
}

func (p *guangyaPlugin) checkCooldown() error {
	if err := p.guard.CheckCooldown(); err != nil {
		var rlErr *cloudguard.RateLimitError
		var resetUnix int64
		if errors.As(err, &rlErr) {
			resetUnix = rlErr.ResetUnix
		}
		return status.Error(codes.ResourceExhausted, cloudguard.FormatCooldownMessage("光鸭云盘", resetUnix, p.now()))
	}
	return nil
}

func (p *guangyaPlugin) recordRateLimit(err error) int64 {
	now := p.now()
	var rlErr *cloudguard.RateLimitError
	if errors.As(err, &rlErr) && rlErr.ResetUnix > now.Unix() {
		p.mu.Lock()
		p.healthCache = healthCacheState{}
		p.mu.Unlock()
		return rlErr.ResetUnix
	}
	resetUnix := p.guard.TripRateLimit(0)
	p.mu.Lock()
	p.healthCache = healthCacheState{}
	p.mu.Unlock()
	return resetUnix
}

func (p *guangyaPlugin) classifyErr(prefix string, err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	if isRateLimitErr(err) {
		resetUnix := p.recordRateLimit(err)
		return status.Error(codes.ResourceExhausted, cloudguard.FormatCooldownMessage("光鸭云盘", resetUnix, p.now()))
	}
	if isAuthErr(err) {
		now := p.now()
		p.mu.Lock()
		p.healthCache = healthCacheState{message: "auth_expired", expiresAt: now.Add(healthCheckTTL)}
		p.mu.Unlock()
		return status.Error(codes.Unauthenticated, "光鸭云盘登录状态已失效，请重新配置令牌")
	}
	if errors.Is(err, errGuangYaNotFound) {
		return status.Errorf(codes.NotFound, "%s: 目标不存在或已删除", prefix)
	}
	return status.Errorf(codes.Unavailable, "%s: %v", prefix, sanitizeErr(err))
}

func isRateLimitErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, errGuangYaRateLimit) {
		return true
	}
	return cloudguard.IsRateLimitError(err)
}

func isAuthErr(err error) bool {
	return err != nil && errors.Is(err, errGuangYaAuth)
}

func sanitizeErr(err error) string {
	return cloudguard.SanitizeError(err, "refresh_token", "access_token", "token", "sign")
}

func guangyaFileToStorageEntry(dirPath string, f guangyaFile) pluginv2.StorageEntry {
	entry := pluginv2.StorageEntry{
		RemoteRef:    f.FileID,
		Path:         dirPath,
		Name:         f.Name,
		IsDir:        f.IsDir,
		SizeBytes:    f.Size,
		ModifiedUnix: f.Modified,
	}
	if !f.IsDir {
		entry.MimeType = detectMimeType(f.Name)
	}
	return entry
}

func sortStorageEntries(entries []pluginv2.StorageEntry) {
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		li, lj := strings.ToLower(entries[i].Name), strings.ToLower(entries[j].Name)
		if li != lj {
			return li < lj
		}
		if entries[i].Name != entries[j].Name {
			return entries[i].Name < entries[j].Name
		}
		return entries[i].RemoteRef < entries[j].RemoteRef
	})
}

func storageEntryChanged(a, b pluginv2.StorageEntry) bool {
	return a.Name != b.Name ||
		a.Path != b.Path ||
		a.SizeBytes != b.SizeBytes ||
		a.ModifiedUnix != b.ModifiedUnix
}

func pathWithinRoot(targetPath, rootPath string) bool {
	if rootPath == "/" {
		return true
	}
	return targetPath == rootPath || strings.HasPrefix(targetPath, rootPath+"/")
}

func normalizeRemotePath(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "/" {
		return "/"
	}
	cleaned := path.Clean("/" + trimmed)
	if cleaned == "." {
		return "/"
	}
	return cleaned
}

func parseURLExpiry(rawURL string, nowUnix int64) int64 {
	u, err := url.Parse(rawURL)
	if err != nil {
		return 0
	}
	q := u.Query()
	for _, key := range []string{"Expires", "expires", "t"} {
		if rawTS := strings.TrimSpace(q.Get(key)); rawTS != "" {
			if ts, pErr := strconv.ParseInt(rawTS, 10, 64); pErr == nil && ts > nowUnix {
				return ts
			}
		}
	}
	return 0
}

var videoMIMEOverrides = map[string]string{
	".mkv":  "video/x-matroska",
	".mp4":  "video/mp4",
	".m4v":  "video/x-m4v",
	".mov":  "video/quicktime",
	".avi":  "video/x-msvideo",
	".wmv":  "video/x-ms-wmv",
	".ts":   "video/mp2t",
	".m2ts": "video/mp2t",
	".flv":  "video/x-flv",
	".webm": "video/webm",
	".m3u8": "application/vnd.apple.mpegurl",
	".rmvb": "application/vnd.rn-realmedia-vbr",
	".iso":  "application/x-iso9660-image",
	".strm": "text/plain",
}

func detectMimeType(name string) string {
	ext := strings.ToLower(path.Ext(strings.TrimSpace(name)))
	if ext == "" {
		return ""
	}
	if ct, ok := videoMIMEOverrides[ext]; ok {
		return ct
	}
	return mime.TypeByExtension(ext)
}

func main() {
	if err := pluginv2.Serve(guangyaManifest(), newGuangYaPlugin()); err != nil {
		log.Printf("guangya-plugin exit error: %v", err)
		os.Exit(1)
	}
}
