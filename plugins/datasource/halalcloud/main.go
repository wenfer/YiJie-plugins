package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"mime"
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
	pluginIDHalal     = "halalcloud-storage"
	healthCheckTTL    = 5 * time.Minute
	degradedCheckTTL  = 30 * time.Second
	dirCacheTTL       = 30 * time.Minute
	dirPageCacheTTL   = 10 * time.Minute
	dirFreshCacheTTL  = 30 * time.Second
	qrSessionTTL      = 10 * time.Minute
	halalMinInterval  = 400 * time.Millisecond
	halalMaxJitter    = 200 * time.Millisecond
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

func halalcloudManifest() pluginv2.Manifest {
	return pluginv2.Manifest{
		ID:              pluginIDHalal,
		Name:            "清真云",
		Version:         pluginVersion,
		ContractVersion: pluginv2.ContractVersion,
		Entrypoint:      "halalcloud-plugin",
		Description:     "挂载清真云目录并播放，支持扫码登录、直链中转与离线下载",
		Capabilities: []string{
			pluginv2.CapabilityStorage,
			pluginv2.CapabilityTransfer,
			pluginv2.CapabilityQRAuth,
		},
		TransferSchemes: []string{"magnet", "ed2k", "http", "https", "ftp"},
		ConfigSchema: []pluginv2.ConfigField{
			{
				Key:         "refresh_token",
				Label:       "刷新令牌",
				Type:        "secret",
				Required:    false,
				AuthMethod:  "qrcode",
				Description: "支持扫码登录，或粘贴 Refresh Token",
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
			{
				Key:         "app_id",
				Label:       "App ID",
				Type:        "string",
				Required:    false,
				Description: "留空使用默认值",
			},
			{
				Key:         "app_secret",
				Label:       "App Secret",
				Type:        "secret",
				Required:    false,
				Description: "留空使用默认值",
			},
		},
		Permissions: pluginv2.Permissions{
			NetworkDomains: []string{
				"grpcuserapi.2dland.cn",
				"*.2dland.cn",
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

type qrSessionEntry struct {
	session   *halalQRSession
	createdAt time.Time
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
	SavePath         string
	Canceled         bool
}

type halalPlugin struct {
	mu             sync.RWMutex
	refreshToken   string
	appID          string
	appSecret      string
	rootConfig     string
	offlineConfig  string
	mode           string
	backend        halalBackend
	qrBackend      halalBackend
	backendFactory func(refreshToken, appID, appSecret string) (halalBackend, error)
	nowFunc        func() time.Time
	guard          *cloudguard.Guard
	listedDirs     map[string][]pluginv2.StorageEntry
	listedAt       map[string]time.Time
	watchCursors   map[string]watchCursorState
	cursorSeq      uint64
	qrSessions     map[string]qrSessionEntry
	transfers      map[string]*transferRecord
	healthCache    healthCacheState
}

func newHalalPlugin() *halalPlugin {
	p := &halalPlugin{
		rootConfig:    "/",
		offlineConfig: "/",
		mode:          pluginv2.DeliveryModeRedirect,
		nowFunc:       time.Now,
		listedDirs:    make(map[string][]pluginv2.StorageEntry),
		listedAt:      make(map[string]time.Time),
		watchCursors:  make(map[string]watchCursorState),
		qrSessions:    make(map[string]qrSessionEntry),
		transfers:     make(map[string]*transferRecord),
	}
	p.guard = cloudguard.New(cloudguard.Config{
		MinInterval:   halalMinInterval,
		MaxJitter:     halalMaxJitter,
		InitialCool:   rateLimitInitCool,
		MaxCool:       rateLimitMaxCool,
		BackoffFactor: 2.0,
		NowFunc:       p.now,
	})
	p.backendFactory = p.newDefaultBackend
	return p
}

func (p *halalPlugin) newDefaultBackend(refreshToken, appID, appSecret string) (halalBackend, error) {
	if strings.TrimSpace(refreshToken) != "" {
		return newHTTPHalalBackendWithGuard(refreshToken, appID, appSecret, p.guard)
	}
	return newHTTPHalalBackendWithGuard("", appID, appSecret, cloudguard.New(cloudguard.Config{
		InitialCool:   rateLimitInitCool,
		MaxCool:       rateLimitMaxCool,
		BackoffFactor: 2.0,
		NowFunc:       p.now,
	}))
}

func (p *halalPlugin) now() time.Time {
	if p.nowFunc != nil {
		return p.nowFunc()
	}
	return time.Now()
}

func (p *halalPlugin) Configure(_ context.Context, cfg map[string]string) error {
	refreshToken := strings.TrimSpace(cfg["refresh_token"])
	appID := strings.TrimSpace(cfg["app_id"])
	appSecret := strings.TrimSpace(cfg["app_secret"])
	rootConfig := normalizeRemotePath(cfg["root_path"])
	offlineConfig := normalizeRemotePath(cfg["offline_dir"])

	mode := strings.ToLower(strings.TrimSpace(cfg["mode"]))
	if mode != pluginv2.DeliveryModeProxy {
		mode = pluginv2.DeliveryModeRedirect
	}

	var built halalBackend
	if refreshToken != "" {
		var err error
		built, err = p.backendFactory(refreshToken, appID, appSecret)
		if err != nil {
			return status.Errorf(codes.InvalidArgument, "%v", err)
		}
	}

	p.mu.Lock()
	authChanged := refreshToken != p.refreshToken || appID != p.appID || appSecret != p.appSecret
	p.refreshToken = refreshToken
	p.appID = appID
	p.appSecret = appSecret
	p.rootConfig = rootConfig
	p.offlineConfig = offlineConfig
	p.mode = mode
	p.backend = built
	if authChanged {
		p.qrBackend = nil
	}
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

func (p *halalPlugin) Health(ctx context.Context) (*pluginv2.HealthResponse, error) {
	now := p.now()
	nowUnix := now.Unix()

	p.mu.RLock()
	rt := p.refreshToken
	backend := p.backend
	cached := p.healthCache
	p.mu.RUnlock()

	if rt == "" || backend == nil {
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
// QRAuthPlugin ("auth.qrcode")
// -----------------------------------------------------------------------------

func (p *halalPlugin) getOrCreateQRBackend() (halalBackend, error) {
	p.mu.RLock()
	qb := p.qrBackend
	appID := p.appID
	appSecret := p.appSecret
	p.mu.RUnlock()
	if qb != nil {
		return qb, nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.qrBackend != nil {
		return p.qrBackend, nil
	}
	built, err := p.backendFactory("", appID, appSecret)
	if err != nil {
		return nil, err
	}
	p.qrBackend = built
	return built, nil
}

func (p *halalPlugin) QRAuthStart(ctx context.Context, _ pluginv2.QRAuthStartRequest) (*pluginv2.QRAuthStartResponse, error) {
	backend, err := p.getOrCreateQRBackend()
	if err != nil {
		return nil, status.Errorf(codes.Internal, "初始化清真云扫码客户端失败: %v", sanitizeErr(err))
	}
	sess, err := backend.QRStart(ctx)
	if err != nil {
		return nil, p.classifyErr("获取清真云登录二维码失败", err)
	}
	if sess == nil || strings.TrimSpace(sess.State) == "" {
		return nil, status.Error(codes.Internal, "获取清真云登录二维码失败: 会话为空")
	}

	now := p.now()
	p.mu.Lock()
	for k, v := range p.qrSessions {
		if now.Sub(v.createdAt) > qrSessionTTL {
			delete(p.qrSessions, k)
		}
	}
	p.qrSessions[sess.State] = qrSessionEntry{session: sess, createdAt: now}
	p.mu.Unlock()

	return &pluginv2.QRAuthStartResponse{
		SessionID:    sess.State,
		QRCodeData:   sess.URL,
		QRCodeImage:  sess.QRImage,
		ExpiresInSec: 300,
		Message:      "请扫码完成清真云授权登录",
	}, nil
}

func (p *halalPlugin) QRAuthPoll(ctx context.Context, req pluginv2.QRAuthPollRequest) (*pluginv2.QRAuthPollResponse, error) {
	sid := strings.TrimSpace(req.SessionID)
	now := p.now()

	p.mu.RLock()
	entry, ok := p.qrSessions[sid]
	appID := p.appID
	appSecret := p.appSecret
	p.mu.RUnlock()

	if !ok || entry.session == nil || now.Sub(entry.createdAt) > qrSessionTTL {
		if ok {
			p.mu.Lock()
			delete(p.qrSessions, sid)
			p.mu.Unlock()
		}
		return &pluginv2.QRAuthPollResponse{
			State:   pluginv2.QRAuthStateExpired,
			Message: "二维码已过期，请重新获取",
		}, nil
	}

	backend, err := p.getOrCreateQRBackend()
	if err != nil {
		return nil, status.Errorf(codes.Internal, "初始化清真云扫码客户端失败: %v", sanitizeErr(err))
	}
	pollRes, err := backend.QRPoll(ctx, entry.session)
	if err != nil {
		return nil, p.classifyErr("查询清真云扫码状态失败", err)
	}
	if pollRes == nil {
		return &pluginv2.QRAuthPollResponse{State: pluginv2.QRAuthStateWaiting, Message: "等待扫码"}, nil
	}

	switch pollRes.State {
	case pluginv2.QRAuthStateConfirmed:
		rt := strings.TrimSpace(pollRes.RefreshToken)
		if rt == "" {
			return nil, status.Error(codes.Internal, "登录响应未包含 Refresh Token")
		}
		authedBackend, err := p.backendFactory(rt, appID, appSecret)
		if err != nil {
			return nil, status.Errorf(codes.Internal, "初始化清真云客户端失败: %v", sanitizeErr(err))
		}

		p.mu.Lock()
		changed := rt != p.refreshToken
		p.refreshToken = rt
		p.backend = authedBackend
		p.healthCache = healthCacheState{message: "ready", expiresAt: now.Add(healthCheckTTL)}
		if changed {
			p.listedDirs = make(map[string][]pluginv2.StorageEntry)
			p.listedAt = make(map[string]time.Time)
			p.watchCursors = make(map[string]watchCursorState)
		}
		delete(p.qrSessions, sid)
		p.mu.Unlock()
		p.guard.Reset()

		return &pluginv2.QRAuthPollResponse{
			State:   pluginv2.QRAuthStateConfirmed,
			Message: "登录成功",
			ConfigUpdates: map[string]string{
				"refresh_token": rt,
			},
		}, nil

	case pluginv2.QRAuthStateScanned:
		return &pluginv2.QRAuthPollResponse{State: pluginv2.QRAuthStateScanned, Message: "已扫码，请在手机端确认登录"}, nil
	case pluginv2.QRAuthStateCanceled:
		p.mu.Lock()
		delete(p.qrSessions, sid)
		p.mu.Unlock()
		return &pluginv2.QRAuthPollResponse{State: pluginv2.QRAuthStateCanceled, Message: "已取消登录"}, nil
	case pluginv2.QRAuthStateExpired:
		p.mu.Lock()
		delete(p.qrSessions, sid)
		p.mu.Unlock()
		return &pluginv2.QRAuthPollResponse{State: pluginv2.QRAuthStateExpired, Message: "二维码已过期，请重新获取"}, nil
	default:
		return &pluginv2.QRAuthPollResponse{State: pluginv2.QRAuthStateWaiting, Message: "等待扫码"}, nil
	}
}

// -----------------------------------------------------------------------------
// StoragePlugin ("storage")
// -----------------------------------------------------------------------------

func (p *halalPlugin) ListDir(ctx context.Context, req pluginv2.ListDirRequest) (*pluginv2.ListDirResponse, error) {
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
	actualPath := joinRootPath(rootConfig, dirPath)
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
		files, lErr := backend.List(ctx, actualPath)
		if lErr != nil {
			return nil, p.classifyErr(fmt.Sprintf("列举目录 %q 失败", dirPath), lErr)
		}

		entries = make([]pluginv2.StorageEntry, 0, len(files))
		for _, f := range files {
			entries = append(entries, halalFileToStorageEntry(dirPath, f))
		}
		sortStorageEntries(entries)

		snapshotCopy := append([]pluginv2.StorageEntry(nil), entries...)
		p.mu.Lock()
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

func (p *halalPlugin) WatchChanges(ctx context.Context, req pluginv2.WatchChangesRequest) (*pluginv2.WatchChangesResponse, error) {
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
	p.mu.Unlock()

	if err := p.checkCooldown(); err != nil {
		return nil, err
	}

	currentDirs, currentFiles, err := p.crawlTree(ctx, backend, rootConfig, rootPath, maxWatchDepth)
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
	p.replaceListedSubtreeLocked(rootPath, currentDirs, now)
	batch, nextCursor, hasMore := p.consumeWatchPendingLocked(rootPath, changes, int(req.Limit))
	p.mu.Unlock()

	return &pluginv2.WatchChangesResponse{
		Changes:    batch,
		NextCursor: nextCursor,
		HasMore:    hasMore,
	}, nil
}

func (p *halalPlugin) ResolveStream(ctx context.Context, req pluginv2.ResolveStreamRequest) (*pluginv2.ResolveStreamResponse, error) {
	backend, _, _, defaultMode, err := p.authedSnapshot()
	if err != nil {
		return nil, err
	}
	if err := p.checkCooldown(); err != nil {
		return nil, err
	}

	ref := strings.TrimSpace(req.RemoteRef)
	if ref == "" {
		return nil, status.Error(codes.InvalidArgument, "remote_ref 不能为空")
	}

	identity := ""
	filePath := ""
	if strings.HasPrefix(ref, "/") {
		filePath = ref
	} else {
		identity = ref
	}

	info, err := backend.GetDirectDownloadAddress(ctx, identity, filePath, strings.TrimSpace(req.RemoteIP), strings.TrimSpace(req.UserAgent))
	if err != nil {
		return nil, p.classifyErr("获取清真云直链失败", err)
	}

	mode := defaultMode
	switch strings.ToLower(strings.TrimSpace(req.PreferredMode)) {
	case pluginv2.DeliveryModeProxy:
		mode = pluginv2.DeliveryModeProxy
	case pluginv2.DeliveryModeRedirect:
		mode = pluginv2.DeliveryModeRedirect
	}

	nowUnix := p.now().Unix()
	expiresAt := info.ExpireAt
	if expiresAt > 1e12 {
		expiresAt /= 1000
	}
	if expiresAt <= nowUnix {
		expiresAt = nowUnix + 1800
	}

	return &pluginv2.ResolveStreamResponse{
		URL:           info.URL,
		ExpiresAtUnix: expiresAt,
		DeliveryMode:  mode,
		StreamKind:    pluginv2.StreamKindOriginal,
		SizeBytes:     info.Size,
		ContentType:   detectMimeType(info.Name),
	}, nil
}

// -----------------------------------------------------------------------------
// TransferPlugin ("transfer")
// -----------------------------------------------------------------------------

func (p *halalPlugin) SubmitTransfer(ctx context.Context, req pluginv2.SubmitTransferRequest) (*pluginv2.SubmitTransferResponse, error) {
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

	savePath := normalizeRemotePath(req.TargetDir)
	if strings.TrimSpace(req.TargetDir) == "" {
		savePath = offlineConfig
	}

	task, err := backend.AddOfflineTask(ctx, token, savePath)
	if err != nil {
		return nil, p.classifyErr("提交清真云离线任务失败", err)
	}

	targetProvider := strings.TrimSpace(req.TargetProviderID)
	if targetProvider == "" {
		targetProvider = pluginIDHalal
	}
	p.mu.Lock()
	p.transfers[task.Identity] = &transferRecord{
		WorkID:           strings.TrimSpace(req.WorkID),
		TargetProviderID: targetProvider,
		SavePath:         savePath,
	}
	p.mu.Unlock()

	return &pluginv2.SubmitTransferResponse{
		TransferID: task.Identity,
		State:      pluginv2.TransferStateQueued,
		Message:    "离线任务已提交",
	}, nil
}

func (p *halalPlugin) GetTransferStatus(ctx context.Context, req pluginv2.GetTransferStatusRequest) (*pluginv2.GetTransferStatusResponse, error) {
	backend, _, offlineConfig, _, err := p.authedSnapshot()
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
		targetProvider = pluginIDHalal
	}

	tasks, err := backend.ListOfflineTasks(ctx)
	if err != nil {
		return nil, p.classifyErr("查询清真云离线任务状态失败", err)
	}

	var matched *halalOfflineTask
	for i := range tasks {
		if tasks[i].Identity == transferID {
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

	state := mapHalalOfflineState(*matched)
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
		Message:          matched.Message,
		TargetProviderID: targetProvider,
	}

	if state == pluginv2.TransferStateCompleted {
		savePath := matched.SavePath
		if savePath == "" {
			savePath = rec.SavePath
		}
		if savePath == "" {
			savePath = offlineConfig
		}
		artifacts, aErr := p.collectCompletedArtifacts(ctx, backend, savePath, matched)
		if aErr != nil {
			return nil, p.classifyErr("读取清真云离线产物失败", aErr)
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

func (p *halalPlugin) CancelTransfer(ctx context.Context, req pluginv2.CancelTransferRequest) (*pluginv2.CancelTransferResponse, error) {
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

	if err := backend.DeleteOfflineTasks(ctx, []string{transferID}, false); err != nil {
		return nil, p.classifyErr("取消清真云离线任务失败", err)
	}

	p.mu.Lock()
	if rec, ok := p.transfers[transferID]; ok && rec != nil {
		rec.Canceled = true
	} else {
		p.transfers[transferID] = &transferRecord{
			TargetProviderID: pluginIDHalal,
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

func mapHalalOfflineState(t halalOfflineTask) string {
	if t.Status < 0 || t.Code < 0 || (t.Code != 0 && t.Status != 1000 && t.Progress < 100) {
		return pluginv2.TransferStateFailed
	}
	if t.Status == 1000 || t.Status == 100 || (t.Progress >= 100 && t.SaveIdentity != "") {
		return pluginv2.TransferStateCompleted
	}
	if t.Status == 0 && t.Progress == 0 {
		return pluginv2.TransferStateQueued
	}
	return pluginv2.TransferStateRunning
}

func (p *halalPlugin) collectCompletedArtifacts(ctx context.Context, backend halalBackend, savePath string, task *halalOfflineTask) ([]pluginv2.BoundArtifact, error) {
	if task.SaveIdentity != "" && !strings.HasPrefix(task.SaveIdentity, "/") && task.Name != "" && dlutil.IsPlayableVideoExt(task.Name) {
		// Check if savePath already contains a directory named task.Name; if not, treat SaveIdentity as single file.
		if children, err := backend.List(ctx, savePath); err == nil {
			for _, ch := range children {
				if ch.Identity == task.SaveIdentity && !ch.IsDir && dlutil.IsPlayableVideoExt(ch.Name) {
					return []pluginv2.BoundArtifact{buildVirtualArtifact(ch.Identity, ch.Name, ch.Name, ch.Size)}, nil
				}
			}
		}
	}

	targetDir := savePath
	if task.Name != "" {
		candidate := path.Join(normalizeRemotePath(savePath), task.Name)
		if children, err := backend.List(ctx, savePath); err == nil {
			for _, ch := range children {
				if ch.IsDir && (ch.Name == task.Name || (task.SaveIdentity != "" && ch.Identity == task.SaveIdentity)) {
					targetDir = ch.Path
					if targetDir == "" {
						targetDir = candidate
					}
					break
				}
			}
		}
	}

	type qItem struct {
		dirPath string
		prefix  string
		depth   int
	}
	queue := []qItem{{dirPath: targetDir, prefix: "", depth: 0}}
	visited := map[string]bool{targetDir: true}
	var mediaFiles []dlutil.MediaFile
	refByPath := make(map[string]string)

	for len(queue) > 0 && len(mediaFiles) < maxTransferFiles {
		cur := queue[0]
		queue = queue[1:]
		children, err := backend.List(ctx, cur.dirPath)
		if err != nil {
			return nil, err
		}
		for _, ch := range children {
			rel := ch.Name
			if cur.prefix != "" {
				rel = cur.prefix + "/" + ch.Name
			}
			if ch.IsDir {
				childDir := ch.Path
				if childDir == "" {
					childDir = path.Join(cur.dirPath, ch.Name)
				}
				if cur.depth < maxTransferDepth && !visited[childDir] {
					visited[childDir] = true
					queue = append(queue, qItem{dirPath: childDir, prefix: rel, depth: cur.depth + 1})
				}
				continue
			}
			if cur.dirPath == savePath && task.Name != "" && ch.Name != task.Name && ch.Identity != task.SaveIdentity {
				continue
			}
			ref := ch.Identity
			if ref == "" {
				ref = ch.Path
			}
			mediaFiles = append(mediaFiles, dlutil.MediaFile{
				Name: rel,
				Size: ch.Size,
			})
			refByPath[rel] = ref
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

func (p *halalPlugin) authedSnapshot() (halalBackend, string, string, string, error) {
	p.mu.RLock()
	backend := p.backend
	rt := p.refreshToken
	rootConfig := p.rootConfig
	offlineConfig := p.offlineConfig
	mode := p.mode
	p.mu.RUnlock()

	if rt == "" || backend == nil {
		return nil, "", "", "", status.Error(codes.Unauthenticated, "尚未登录清真云，请先扫码登录或配置刷新令牌")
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

func joinRootPath(rootConfig, subPath string) string {
	normRoot := normalizeRemotePath(rootConfig)
	normSub := normalizeRemotePath(subPath)
	if normRoot == "/" {
		return normSub
	}
	if normSub == "/" {
		return normRoot
	}
	return path.Join(normRoot, strings.TrimPrefix(normSub, "/"))
}

func (p *halalPlugin) crawlTree(
	ctx context.Context,
	backend halalBackend,
	rootConfig string,
	rootPath string,
	maxDepth int,
) (map[string][]pluginv2.StorageEntry, map[string]pluginv2.StorageEntry, error) {
	type queueItem struct {
		path  string
		depth int
	}

	dirs := make(map[string][]pluginv2.StorageEntry)
	files := make(map[string]pluginv2.StorageEntry)
	visited := map[string]bool{rootPath: true}
	queue := []queueItem{{path: rootPath, depth: 0}}

	for len(queue) > 0 {
		if ctx.Err() != nil {
			return nil, nil, status.FromContextError(ctx.Err()).Err()
		}
		if err := p.checkCooldown(); err != nil {
			return nil, nil, err
		}
		cur := queue[0]
		queue = queue[1:]

		listed, err := backend.List(ctx, joinRootPath(rootConfig, cur.path))
		if err != nil {
			return nil, nil, p.classifyErr(fmt.Sprintf("扫描目录 %q 失败", cur.path), err)
		}

		dirEntries := make([]pluginv2.StorageEntry, 0, len(listed))
		for _, f := range listed {
			entry := halalFileToStorageEntry(cur.path, f)
			dirEntries = append(dirEntries, entry)
			if entry.IsDir {
				if cur.depth < maxDepth {
					childPath := path.Join(cur.path, entry.Name)
					if !visited[childPath] {
						visited[childPath] = true
						if len(visited) > maxWatchDirs {
							return nil, nil, errWatchTreeTooLarge
						}
						queue = append(queue, queueItem{path: childPath, depth: cur.depth + 1})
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
	return dirs, files, nil
}

func (p *halalPlugin) countBaselineDirsLocked(rootPath string) int {
	count := 0
	for dirPath := range p.listedDirs {
		if pathWithinRoot(dirPath, rootPath) {
			count++
		}
	}
	return count
}

func (p *halalPlugin) collectBaselineLocked(rootPath string) map[string]pluginv2.StorageEntry {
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

func (p *halalPlugin) replaceListedSubtreeLocked(rootPath string, currentDirs map[string][]pluginv2.StorageEntry, now time.Time) {
	for dirPath := range p.listedDirs {
		if pathWithinRoot(dirPath, rootPath) {
			delete(p.listedDirs, dirPath)
			delete(p.listedAt, dirPath)
		}
	}
	for dirPath, entries := range currentDirs {
		p.listedDirs[dirPath] = append([]pluginv2.StorageEntry(nil), entries...)
		p.listedAt[dirPath] = now
	}
}

func (p *halalPlugin) issueWatchCursorLocked(rootPath string, pending []pluginv2.StorageChange) string {
	now := p.now()
	if len(p.watchCursors) > 64 {
		for k, v := range p.watchCursors {
			if now.Sub(v.createdAt) > 2*time.Hour {
				delete(p.watchCursors, k)
			}
		}
	}
	p.cursorSeq++
	id := fmt.Sprintf("hlc-%d-%d", now.Unix(), p.cursorSeq)
	p.watchCursors[id] = watchCursorState{
		rootPath:  rootPath,
		pending:   pending,
		createdAt: now,
	}
	return id
}

func (p *halalPlugin) consumeWatchPendingLocked(rootPath string, changes []pluginv2.StorageChange, limit int) ([]pluginv2.StorageChange, string, bool) {
	if limit > 0 && len(changes) > limit {
		batch := append([]pluginv2.StorageChange(nil), changes[:limit]...)
		rem := append([]pluginv2.StorageChange(nil), changes[limit:]...)
		nextCursor := p.issueWatchCursorLocked(rootPath, rem)
		return batch, nextCursor, true
	}
	nextCursor := p.issueWatchCursorLocked(rootPath, nil)
	return changes, nextCursor, false
}

func (p *halalPlugin) checkCooldown() error {
	if err := p.guard.CheckCooldown(); err != nil {
		var rlErr *cloudguard.RateLimitError
		var resetUnix int64
		if errors.As(err, &rlErr) {
			resetUnix = rlErr.ResetUnix
		}
		return status.Error(codes.ResourceExhausted, cloudguard.FormatCooldownMessage("清真云", resetUnix, p.now()))
	}
	return nil
}

func (p *halalPlugin) recordRateLimit(err error) int64 {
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

func (p *halalPlugin) classifyErr(prefix string, err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	if isRateLimitErr(err) {
		resetUnix := p.recordRateLimit(err)
		return status.Error(codes.ResourceExhausted, cloudguard.FormatCooldownMessage("清真云", resetUnix, p.now()))
	}
	if isAuthErr(err) {
		now := p.now()
		p.mu.Lock()
		p.healthCache = healthCacheState{message: "auth_expired", expiresAt: now.Add(healthCheckTTL)}
		p.mu.Unlock()
		return status.Error(codes.Unauthenticated, "清真云登录状态已失效，请重新扫码登录")
	}
	if errors.Is(err, errHalalNotFound) {
		return status.Errorf(codes.NotFound, "%s: 目标不存在或已删除", prefix)
	}
	return status.Errorf(codes.Unavailable, "%s: %v", prefix, sanitizeErr(err))
}

func isRateLimitErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, errHalalRateLimit) {
		return true
	}
	return cloudguard.IsRateLimitError(err)
}

func isAuthErr(err error) bool {
	return err != nil && errors.Is(err, errHalalAuth)
}

func sanitizeErr(err error) string {
	return cloudguard.SanitizeError(err, "app_secret", "refresh_token", "access_token", "token", "sign")
}

func halalFileToStorageEntry(dirPath string, f halalFile) pluginv2.StorageEntry {
	ref := strings.TrimSpace(f.Identity)
	if ref == "" {
		ref = strings.TrimSpace(f.Path)
	}
	modUnix := f.UpdateTs
	if modUnix > 1e12 {
		modUnix /= 1000
	}
	entry := pluginv2.StorageEntry{
		RemoteRef:    ref,
		Path:         dirPath,
		Name:         f.Name,
		IsDir:        f.IsDir,
		SizeBytes:    f.Size,
		ModifiedUnix: modUnix,
	}
	if !f.IsDir {
		entry.MimeType = detectMimeType(f.Name)
		if entry.MimeType == "" {
			entry.MimeType = f.MimeType
		}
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
	if err := pluginv2.Serve(halalcloudManifest(), newHalalPlugin()); err != nil {
		log.Printf("halalcloud-plugin exit error: %v", err)
		os.Exit(1)
	}
}
