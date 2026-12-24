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
	"github.com/wenfer/YiJie-plugins/sdk/pluginv2"
)

const (
	pluginIDAlipan      = "alipan-storage"
	healthCheckTTL      = 5 * time.Minute
	degradedCheckTTL    = 30 * time.Second
	fidCacheTTL         = 30 * time.Minute
	dirPageCacheTTL     = 10 * time.Minute
	dirFreshCacheTTL    = 30 * time.Second
	qrSessionTTL        = 10 * time.Minute
	alipanMinInterval   = 400 * time.Millisecond
	alipanMaxJitter     = 200 * time.Millisecond
	rateLimitInitCool   = 3 * time.Minute
	rateLimitMaxCool    = 30 * time.Minute
	maxWatchDepth       = 16
	maxWatchDirs        = 120
)

var errWatchTreeTooLarge = errors.New("watch tree exceeds max directory limit")

// pluginVersion is injected at link time via -ldflags "-X main.pluginVersion=YY.WW.N".
var pluginVersion = "dev"

func alipanManifest() pluginv2.Manifest {
	return pluginv2.Manifest{
		ID:              pluginIDAlipan,
		Name:            "阿里云盘",
		Version:         pluginVersion,
		ContractVersion: pluginv2.ContractVersion,
		Entrypoint:      "alipan-plugin",
		Description:     "挂载阿里云盘目录并播放，支持扫码登录、原画直链与云端转码",
		Capabilities: []string{
			pluginv2.CapabilityStorage,
			pluginv2.CapabilityQRAuth,
		},
		ConfigSchema: []pluginv2.ConfigField{
			{
				Key:         "refresh_token",
				Label:       "刷新令牌",
				Type:        "secret",
				Required:    false,
				AuthMethod:  "qrcode",
				Description: "配置开放平台应用后可扫码获取，或直接粘贴 Refresh Token",
			},
			{
				Key:         "client_id",
				Label:       "Client ID",
				Type:        "string",
				Required:    false,
				Description: "使用自有开放平台应用时填写",
			},
			{
				Key:         "client_secret",
				Label:       "Client Secret",
				Type:        "secret",
				Required:    false,
				Description: "使用自有开放平台应用时填写",
			},
			{
				Key:         "oauth_token_url",
				Label:       "OAuth 令牌服务地址",
				Type:        "string",
				Required:    false,
				Description: "未填 Client ID 时用于刷新令牌的接口地址",
			},
			{
				Key:         "drive_type",
				Label:       "网盘空间",
				Type:        "select",
				Required:    false,
				Default:     "resource",
				Options:     []string{"resource", "backup"},
				Description: "resource：资源库；backup：备份盘",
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
				Key:         "mode",
				Label:       "播放模式",
				Type:        "select",
				Required:    false,
				Default:     pluginv2.DeliveryModeRedirect,
				Options:     []string{pluginv2.DeliveryModeRedirect, pluginv2.DeliveryModeProxy, pluginv2.StreamKindTranscoded},
				Description: "redirect：客户端直连；proxy：服务端中转；transcoded：云端转码流",
			},
		},
		Permissions: pluginv2.Permissions{
			NetworkDomains: []string{"*"},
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

type qrSessionEntry struct {
	session   *alipanQRSession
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

type alipanPlugin struct {
	mu             sync.RWMutex
	refreshToken   string
	clientID       string
	clientSecret   string
	oauthTokenURL  string
	driveType      string
	driveID        string
	rootConfig     string
	mode           string
	backend        alipanBackend
	qrBackend      alipanBackend
	backendFactory func(clientID, clientSecret, oauthTokenURL, refreshToken string) (alipanBackend, error)
	nowFunc        func() time.Time
	guard          *cloudguard.Guard
	fidCache       map[string]fidCacheEntry
	dirFIDs        map[string]string
	listedDirs     map[string][]pluginv2.StorageEntry
	listedAt       map[string]time.Time
	watchCursors   map[string]watchCursorState
	cursorSeq      uint64
	qrSessions     map[string]qrSessionEntry
	healthCache    healthCacheState
}

func newAlipanPlugin() *alipanPlugin {
	p := &alipanPlugin{
		driveType:    "resource",
		rootConfig:   "/",
		mode:         pluginv2.DeliveryModeRedirect,
		nowFunc:      time.Now,
		fidCache:     make(map[string]fidCacheEntry),
		dirFIDs:      make(map[string]string),
		listedDirs:   make(map[string][]pluginv2.StorageEntry),
		listedAt:     make(map[string]time.Time),
		watchCursors: make(map[string]watchCursorState),
		qrSessions:   make(map[string]qrSessionEntry),
	}
	p.guard = cloudguard.New(cloudguard.Config{
		MinInterval:   alipanMinInterval,
		MaxJitter:     alipanMaxJitter,
		InitialCool:   rateLimitInitCool,
		MaxCool:       rateLimitMaxCool,
		BackoffFactor: 2.0,
		NowFunc:       p.now,
	})
	p.backendFactory = p.newDefaultBackend
	return p
}

func (p *alipanPlugin) newDefaultBackend(clientID, clientSecret, oauthTokenURL, refreshToken string) (alipanBackend, error) {
	if strings.TrimSpace(refreshToken) != "" {
		return newHTTPAlipanBackendWithGuard(clientID, clientSecret, oauthTokenURL, refreshToken, p.guard)
	}
	return newHTTPAlipanBackendWithGuard(clientID, clientSecret, oauthTokenURL, "", cloudguard.New(cloudguard.Config{
		InitialCool:   rateLimitInitCool,
		MaxCool:       rateLimitMaxCool,
		BackoffFactor: 2.0,
		NowFunc:       p.now,
	}))
}

func (p *alipanPlugin) now() time.Time {
	if p.nowFunc != nil {
		return p.nowFunc()
	}
	return time.Now()
}

func (p *alipanPlugin) Configure(_ context.Context, cfg map[string]string) error {
	refreshToken := strings.TrimSpace(cfg["refresh_token"])
	clientID := strings.TrimSpace(cfg["client_id"])
	clientSecret := strings.TrimSpace(cfg["client_secret"])
	oauthTokenURL := strings.TrimSpace(cfg["oauth_token_url"])

	driveType := strings.ToLower(strings.TrimSpace(cfg["drive_type"]))
	if driveType != "backup" {
		driveType = "resource"
	}
	rootConfig := normalizeDirConfig(cfg["root_path"], "/")

	mode := strings.ToLower(strings.TrimSpace(cfg["mode"]))
	switch mode {
	case pluginv2.DeliveryModeProxy, pluginv2.StreamKindTranscoded:
	default:
		mode = pluginv2.DeliveryModeRedirect
	}

	var built alipanBackend
	hasRefreshMethod := (clientID != "" && clientSecret != "") || oauthTokenURL != ""
	if refreshToken != "" && hasRefreshMethod {
		var err error
		built, err = p.backendFactory(clientID, clientSecret, oauthTokenURL, refreshToken)
		if err != nil {
			return status.Errorf(codes.InvalidArgument, "%v", err)
		}
	}

	p.mu.Lock()
	authChanged := refreshToken != p.refreshToken || clientID != p.clientID || clientSecret != p.clientSecret || oauthTokenURL != p.oauthTokenURL || driveType != p.driveType
	p.refreshToken = refreshToken
	p.clientID = clientID
	p.clientSecret = clientSecret
	p.oauthTokenURL = oauthTokenURL
	p.driveType = driveType
	if authChanged {
		p.driveID = ""
		p.qrBackend = nil
	}
	p.rootConfig = rootConfig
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

func (p *alipanPlugin) Health(ctx context.Context) (*pluginv2.HealthResponse, error) {
	now := p.now()
	nowUnix := now.Unix()

	p.mu.RLock()
	refreshToken := p.refreshToken
	clientID := p.clientID
	clientSecret := p.clientSecret
	oauthTokenURL := p.oauthTokenURL
	driveType := p.driveType
	backend := p.backend
	cached := p.healthCache
	p.mu.RUnlock()

	if (clientID == "" || clientSecret == "") && oauthTokenURL == "" {
		return &pluginv2.HealthResponse{Healthy: true, Message: "awaiting_config"}, nil
	}
	if refreshToken == "" || backend == nil {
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

	info, err := backend.CheckAuth(ctx)
	if err == nil {
		driveID := selectDriveID(info, driveType)
		p.mu.Lock()
		if driveID != "" {
			p.driveID = driveID
		}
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

func (p *alipanPlugin) getOrCreateQRBackend() (alipanBackend, error) {
	p.mu.RLock()
	qb := p.qrBackend
	clientID := p.clientID
	clientSecret := p.clientSecret
	oauthURL := p.oauthTokenURL
	p.mu.RUnlock()

	if qb != nil {
		return qb, nil
	}
	if clientID == "" || clientSecret == "" {
		return nil, status.Error(codes.FailedPrecondition, "扫码登录需先填写 Client ID 与 Client Secret")
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.qrBackend != nil {
		return p.qrBackend, nil
	}
	built, err := p.backendFactory(p.clientID, p.clientSecret, oauthURL, "")
	if err != nil {
		return nil, err
	}
	p.qrBackend = built
	return built, nil
}

func (p *alipanPlugin) QRAuthStart(ctx context.Context, _ pluginv2.QRAuthStartRequest) (*pluginv2.QRAuthStartResponse, error) {
	backend, err := p.getOrCreateQRBackend()
	if err != nil {
		return nil, err
	}
	sess, err := backend.QRStart(ctx)
	if err != nil {
		return nil, p.classifyErr("获取阿里云盘登录二维码失败", err)
	}
	if sess == nil || strings.TrimSpace(sess.SID) == "" {
		return nil, status.Error(codes.Internal, "获取阿里云盘登录二维码失败: 会话为空")
	}

	now := p.now()
	p.mu.Lock()
	for k, v := range p.qrSessions {
		if now.Sub(v.createdAt) > qrSessionTTL {
			delete(p.qrSessions, k)
		}
	}
	p.qrSessions[sess.SID] = qrSessionEntry{session: sess, createdAt: now}
	p.mu.Unlock()

	return &pluginv2.QRAuthStartResponse{
		SessionID:    sess.SID,
		QRCodeData:   sess.QRCodeURL,
		QRCodeImage:  sess.QRImage,
		ExpiresInSec: 300,
		Message:      "请使用阿里云盘 App 扫码登录",
	}, nil
}

func (p *alipanPlugin) QRAuthPoll(ctx context.Context, req pluginv2.QRAuthPollRequest) (*pluginv2.QRAuthPollResponse, error) {
	sid := strings.TrimSpace(req.SessionID)
	now := p.now()

	p.mu.RLock()
	entry, ok := p.qrSessions[sid]
	clientID := p.clientID
	clientSecret := p.clientSecret
	oauthURL := p.oauthTokenURL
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
		return nil, err
	}
	pollRes, err := backend.QRPoll(ctx, entry.session)
	if err != nil {
		return nil, p.classifyErr("查询阿里云盘扫码状态失败", err)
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
		authedBackend, err := p.backendFactory(clientID, clientSecret, oauthURL, rt)
		if err != nil {
			return nil, status.Errorf(codes.Internal, "初始化阿里云盘客户端失败: %v", sanitizeErr(err))
		}

		p.mu.Lock()
		changed := rt != p.refreshToken
		p.refreshToken = rt
		p.backend = authedBackend
		p.driveID = ""
		p.healthCache = healthCacheState{message: "ready", expiresAt: now.Add(healthCheckTTL)}
		if changed {
			p.fidCache = make(map[string]fidCacheEntry)
			p.dirFIDs = make(map[string]string)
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

func (p *alipanPlugin) ListDir(ctx context.Context, req pluginv2.ListDirRequest) (*pluginv2.ListDirResponse, error) {
	backend, driveID, rootConfig, _, err := p.authedSnapshot(ctx)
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
		var rErr error
		if fid == "" {
			rootFID, rErr = p.resolveRootFID(ctx, backend, driveID, rootConfig)
			if rErr != nil {
				return nil, rErr
			}
			fid, rErr = p.resolveDirFID(ctx, backend, driveID, rootFID, relPath)
			if rErr != nil {
				return nil, rErr
			}
		} else {
			rootFID = p.cachedRootFID(driveID, rootConfig)
		}

		files, lErr := backend.List(ctx, driveID, fid)
		if lErr != nil {
			return nil, p.classifyErr(fmt.Sprintf("列举目录 %q 失败", dirPath), lErr)
		}

		entries = make([]pluginv2.StorageEntry, 0, len(files))
		for _, f := range files {
			entries = append(entries, alipanFileToStorageEntry(dirPath, f))
		}
		sortStorageEntries(entries)

		snapshotCopy := append([]pluginv2.StorageEntry(nil), entries...)
		p.mu.Lock()
		p.dirFIDs[dirPath] = fid
		if rootFID != "" {
			p.fidCache[fidCacheKey(driveID, rootFID, relPath)] = fidCacheEntry{fid: fid, expiresAt: now.Add(fidCacheTTL)}
		}
		for _, entry := range entries {
			if entry.IsDir && entry.RemoteRef != "" {
				if rootFID != "" {
					p.fidCache[fidCacheKey(driveID, rootFID, path.Join(relPath, entry.Name))] = fidCacheEntry{fid: entry.RemoteRef, expiresAt: now.Add(fidCacheTTL)}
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

func (p *alipanPlugin) WatchChanges(ctx context.Context, req pluginv2.WatchChangesRequest) (*pluginv2.WatchChangesResponse, error) {
	backend, driveID, rootConfig, _, err := p.authedSnapshot(ctx)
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
	knownRootFID := p.dirFIDs[rootPath]
	p.mu.Unlock()

	if err := p.checkCooldown(); err != nil {
		return nil, err
	}

	rootFID, err := p.resolveRootFID(ctx, backend, driveID, rootConfig)
	if err != nil {
		return nil, err
	}
	if knownRootFID == "" {
		knownRootFID, err = p.resolveDirFID(ctx, backend, driveID, rootFID, relativeToRootPath(rootConfig, rootPath))
		if err != nil {
			return nil, err
		}
	}

	currentDirs, currentFiles, currentFIDs, err := p.crawlTree(ctx, backend, driveID, rootPath, knownRootFID, maxWatchDepth)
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
	p.replaceListedSubtreeLocked(rootPath, driveID, rootConfig, rootFID, currentDirs, currentFIDs, now)
	batch, nextCursor, hasMore := p.consumeWatchPendingLocked(rootPath, changes, int(req.Limit))
	p.mu.Unlock()

	return &pluginv2.WatchChangesResponse{
		Changes:    batch,
		NextCursor: nextCursor,
		HasMore:    hasMore,
	}, nil
}

func (p *alipanPlugin) ResolveStream(ctx context.Context, req pluginv2.ResolveStreamRequest) (*pluginv2.ResolveStreamResponse, error) {
	backend, driveID, _, defaultMode, err := p.authedSnapshot(ctx)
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

	mode := defaultMode
	switch strings.ToLower(strings.TrimSpace(req.PreferredMode)) {
	case pluginv2.DeliveryModeProxy:
		mode = pluginv2.DeliveryModeProxy
	case pluginv2.DeliveryModeRedirect:
		mode = pluginv2.DeliveryModeRedirect
	case pluginv2.StreamKindTranscoded:
		mode = pluginv2.StreamKindTranscoded
	}

	nowUnix := p.now().Unix()
	if mode == pluginv2.StreamKindTranscoded {
		play, pErr := backend.GetVideoPreviewPlayInfo(ctx, driveID, fileID)
		if pErr != nil {
			return nil, p.classifyErr("获取阿里云盘转码流失败", pErr)
		}
		exp := play.Expiration
		if exp <= nowUnix {
			exp = nowUnix + 14400
		}
		return &pluginv2.ResolveStreamResponse{
			URL:           play.URL,
			ExpiresAtUnix: exp,
			DeliveryMode:  pluginv2.DeliveryModeProxy,
			StreamKind:    pluginv2.StreamKindTranscoded,
			ContentType:   "application/vnd.apple.mpegurl",
		}, nil
	}

	dl, err := backend.GetDownloadURL(ctx, driveID, fileID)
	if err != nil {
		return nil, p.classifyErr("获取阿里云盘直链失败", err)
	}
	expiresAt := parseURLExpiry(dl.URL, nowUnix)
	if dl.Expiration != "" {
		if t, tErr := time.Parse(time.RFC3339, dl.Expiration); tErr == nil && t.Unix() > nowUnix {
			expiresAt = t.Unix()
		}
	}
	if expiresAt <= nowUnix {
		expiresAt = nowUnix + 14400
	}

	return &pluginv2.ResolveStreamResponse{
		URL:           dl.URL,
		ExpiresAtUnix: expiresAt,
		DeliveryMode:  mode,
		StreamKind:    pluginv2.StreamKindOriginal,
		SizeBytes:     dl.Size,
	}, nil
}

// -----------------------------------------------------------------------------
// Internal Helpers
// -----------------------------------------------------------------------------

func (p *alipanPlugin) authedSnapshot(ctx context.Context) (alipanBackend, string, string, string, error) {
	p.mu.RLock()
	backend := p.backend
	refreshToken := p.refreshToken
	driveType := p.driveType
	driveID := p.driveID
	rootConfig := p.rootConfig
	mode := p.mode
	p.mu.RUnlock()

	if refreshToken == "" || backend == nil {
		return nil, "", "", "", status.Error(codes.Unauthenticated, "尚未登录阿里云盘，请先扫码登录或配置刷新令牌")
	}
	if driveID == "" {
		info, err := backend.CheckAuth(ctx)
		if err != nil {
			return nil, "", "", "", p.classifyErr("获取阿里云盘空间信息失败", err)
		}
		driveID = selectDriveID(info, driveType)
		if driveID == "" {
			return nil, "", "", "", status.Error(codes.FailedPrecondition, "未能解析阿里云盘 drive_id")
		}
		p.mu.Lock()
		p.driveID = driveID
		p.mu.Unlock()
	}
	if rootConfig == "" {
		rootConfig = "/"
	}
	return backend, driveID, rootConfig, mode, nil
}

func selectDriveID(info *alipanDriveInfo, driveType string) string {
	if info == nil {
		return ""
	}
	if driveType == "backup" && info.BackupDriveID != "" {
		return info.BackupDriveID
	}
	if info.ResourceDriveID != "" {
		return info.ResourceDriveID
	}
	if info.DefaultDriveID != "" {
		return info.DefaultDriveID
	}
	return info.BackupDriveID
}

func fidCacheKey(driveID, rootFID, normPath string) string {
	return driveID + ":" + rootFID + ":" + normPath
}

func normalizeDirConfig(raw, defaultVal string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return defaultVal
	}
	if trimmed == "root" || isHexFileID(trimmed) {
		return trimmed
	}
	return normalizeRemotePath(trimmed)
}

func isHexFileID(s string) bool {
	if len(s) < 20 || strings.Contains(s, "/") {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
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

func (p *alipanPlugin) cachedRootFID(driveID, rootConfig string) string {
	if rootConfig == "" || rootConfig == "/" || rootConfig == "root" {
		return "root"
	}
	if isHexFileID(rootConfig) {
		return rootConfig
	}
	now := p.now()
	p.mu.RLock()
	cached, ok := p.fidCache[fidCacheKey(driveID, "root", normalizeRemotePath(rootConfig))]
	p.mu.RUnlock()
	if ok && now.Before(cached.expiresAt) && cached.fid != "" {
		return cached.fid
	}
	return ""
}

func (p *alipanPlugin) resolveRootFID(ctx context.Context, backend alipanBackend, driveID, rootConfig string) (string, error) {
	if rootConfig == "" || rootConfig == "/" || rootConfig == "root" {
		return "root", nil
	}
	if isHexFileID(rootConfig) {
		return rootConfig, nil
	}
	return p.resolveDirFID(ctx, backend, driveID, "root", rootConfig)
}

func (p *alipanPlugin) resolveDirFID(ctx context.Context, backend alipanBackend, driveID, rootFID, dirPath string) (string, error) {
	normPath := normalizeRemotePath(dirPath)
	if rootFID == "" {
		rootFID = "root"
	}
	if normPath == "/" {
		return rootFID, nil
	}

	now := p.now()
	p.mu.RLock()
	if cached, ok := p.fidCache[fidCacheKey(driveID, rootFID, normPath)]; ok && now.Before(cached.expiresAt) && cached.fid != "" {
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
		cached, ok := p.fidCache[fidCacheKey(driveID, rootFID, nextPath)]
		p.mu.RUnlock()
		if ok && now.Before(cached.expiresAt) && cached.fid != "" {
			curFID = cached.fid
			curPath = nextPath
			continue
		}

		if err := p.checkCooldown(); err != nil {
			return "", err
		}
		entries, err := backend.List(ctx, driveID, curFID)
		if err != nil {
			return "", p.classifyErr(fmt.Sprintf("定位目录 %q 失败", normPath), err)
		}
		matchedFID := ""
		p.mu.Lock()
		for _, f := range entries {
			if !f.IsDir || f.FileID == "" {
				continue
			}
			p.fidCache[fidCacheKey(driveID, rootFID, path.Join(curPath, f.Name))] = fidCacheEntry{
				fid:       f.FileID,
				expiresAt: now.Add(fidCacheTTL),
			}
			if f.Name == seg {
				matchedFID = f.FileID
			}
		}
		p.mu.Unlock()

		if matchedFID == "" {
			return "", status.Errorf(codes.NotFound, "未找到阿里云盘目录: %s", normPath)
		}
		curFID = matchedFID
		curPath = nextPath
	}
	return curFID, nil
}

func (p *alipanPlugin) crawlTree(
	ctx context.Context,
	backend alipanBackend,
	driveID string,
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

		listed, err := backend.List(ctx, driveID, cur.fid)
		if err != nil {
			return nil, nil, nil, p.classifyErr(fmt.Sprintf("扫描目录 %q 失败", cur.path), err)
		}
		fids[cur.path] = cur.fid

		dirEntries := make([]pluginv2.StorageEntry, 0, len(listed))
		for _, f := range listed {
			entry := alipanFileToStorageEntry(cur.path, f)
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

func (p *alipanPlugin) countBaselineDirsLocked(rootPath string) int {
	count := 0
	for dirPath := range p.listedDirs {
		if pathWithinRoot(dirPath, rootPath) {
			count++
		}
	}
	return count
}

func (p *alipanPlugin) collectBaselineLocked(rootPath string) map[string]pluginv2.StorageEntry {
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

func (p *alipanPlugin) replaceListedSubtreeLocked(
	rootPath string,
	driveID string,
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
		p.fidCache[fidCacheKey(driveID, rootFID, relativeToRootPath(rootConfig, dirPath))] = fidCacheEntry{fid: fid, expiresAt: now.Add(fidCacheTTL)}
	}
}

func (p *alipanPlugin) issueWatchCursorLocked(rootPath string, pending []pluginv2.StorageChange) string {
	now := p.now()
	if len(p.watchCursors) > 64 {
		for k, v := range p.watchCursors {
			if now.Sub(v.createdAt) > 2*time.Hour {
				delete(p.watchCursors, k)
			}
		}
	}
	p.cursorSeq++
	id := fmt.Sprintf("alic-%d-%d", now.Unix(), p.cursorSeq)
	p.watchCursors[id] = watchCursorState{
		rootPath:  rootPath,
		pending:   pending,
		createdAt: now,
	}
	return id
}

func (p *alipanPlugin) consumeWatchPendingLocked(rootPath string, changes []pluginv2.StorageChange, limit int) ([]pluginv2.StorageChange, string, bool) {
	if limit > 0 && len(changes) > limit {
		batch := append([]pluginv2.StorageChange(nil), changes[:limit]...)
		rem := append([]pluginv2.StorageChange(nil), changes[limit:]...)
		nextCursor := p.issueWatchCursorLocked(rootPath, rem)
		return batch, nextCursor, true
	}
	nextCursor := p.issueWatchCursorLocked(rootPath, nil)
	return changes, nextCursor, false
}

func (p *alipanPlugin) checkCooldown() error {
	if err := p.guard.CheckCooldown(); err != nil {
		var rlErr *cloudguard.RateLimitError
		var resetUnix int64
		if errors.As(err, &rlErr) {
			resetUnix = rlErr.ResetUnix
		}
		return status.Error(codes.ResourceExhausted, cloudguard.FormatCooldownMessage("阿里云盘", resetUnix, p.now()))
	}
	return nil
}

func (p *alipanPlugin) recordRateLimit(err error) int64 {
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

func (p *alipanPlugin) classifyErr(prefix string, err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	if isRateLimitErr(err) {
		resetUnix := p.recordRateLimit(err)
		return status.Error(codes.ResourceExhausted, cloudguard.FormatCooldownMessage("阿里云盘", resetUnix, p.now()))
	}
	if isAuthErr(err) {
		now := p.now()
		p.mu.Lock()
		p.healthCache = healthCacheState{message: "auth_expired", expiresAt: now.Add(healthCheckTTL)}
		p.mu.Unlock()
		return status.Error(codes.Unauthenticated, "阿里云盘登录状态已失效，请重新登录")
	}
	if errors.Is(err, errAlipanNotFound) {
		return status.Errorf(codes.NotFound, "%s: 目标不存在或已删除", prefix)
	}
	if errors.Is(err, errAlipanNotVideo) {
		return status.Errorf(codes.FailedPrecondition, "%s: 暂无可用的云端转码流", prefix)
	}
	return status.Errorf(codes.Unavailable, "%s: %v", prefix, sanitizeErr(err))
}

func isRateLimitErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, errAlipanRateLimit) {
		return true
	}
	return cloudguard.IsRateLimitError(err)
}

func isAuthErr(err error) bool {
	return err != nil && errors.Is(err, errAlipanAuth)
}

func sanitizeErr(err error) string {
	return cloudguard.SanitizeError(err, "client_secret", "refresh_token", "access_token", "authCode")
}

func alipanFileToStorageEntry(dirPath string, f alipanFile) pluginv2.StorageEntry {
	entry := pluginv2.StorageEntry{
		RemoteRef:    f.FileID,
		Path:         dirPath,
		Name:         f.Name,
		IsDir:        f.IsDir,
		SizeBytes:    f.Size,
		ModifiedUnix: f.UpdatedAt,
	}
	if !f.IsDir {
		if len(f.SHA1) == 40 {
			entry.SHA1 = strings.ToLower(f.SHA1)
		}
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
		a.ModifiedUnix != b.ModifiedUnix ||
		a.SHA1 != b.SHA1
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
	for _, key := range []string{"x-oss-expires", "Expires", "expires", "t"} {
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
	if err := pluginv2.Serve(alipanManifest(), newAlipanPlugin()); err != nil {
		log.Printf("alipan-plugin exit error: %v", err)
		os.Exit(1)
	}
}
