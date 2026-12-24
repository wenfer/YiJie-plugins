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
	pluginIDQuark         = "quark-storage"
	healthCheckTTL        = 5 * time.Minute
	degradedCheckTTL      = 30 * time.Second
	fidCacheTTL           = 30 * time.Minute
	dirPageCacheTTL       = 10 * time.Minute
	dirFreshCacheTTL      = 30 * time.Second
	qrSessionTTL          = 10 * time.Minute
	quarkMinReqInterval   = 600 * time.Millisecond
	quarkMaxReqJitter     = 300 * time.Millisecond
	rateLimitInitCool     = 3 * time.Minute
	rateLimitMaxCool      = 30 * time.Minute
	maxWatchDepth         = 16
	maxWatchDirs          = 120
)

var errWatchTreeTooLarge = errors.New("watch tree exceeds max directory limit")

// pluginVersion is injected at link time via -ldflags "-X main.pluginVersion=YY.WW.N".
var pluginVersion = "dev"

func quarkManifest() pluginv2.Manifest {
	return pluginv2.Manifest{
		ID:              pluginIDQuark,
		Name:            "夸克网盘",
		Version:         pluginVersion,
		ContractVersion: pluginv2.ContractVersion,
		Entrypoint:      "quark-plugin",
		Description:     "挂载夸克网盘目录并播放，支持 TV 直连、扫码登录与云端转码",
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
				Description: "支持扫码登录获取 TV 直连令牌，或粘贴已有令牌",
			},
			{
				Key:         "device_id",
				Label:       "设备 ID",
				Type:        "string",
				Required:    false,
				Description: "扫码登录后自动填充；手动填写令牌时可一并填入对应设备 ID",
			},
			{
				Key:         "cookie",
				Label:       "登录 Cookie",
				Type:        "secret",
				Required:    false,
				Description: "备用方式，粘贴浏览器完整 Cookie（仅支持服务端中转与云端转码）",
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
				Default:     pluginv2.PlaybackModeLabelRedirect,
				Options:     []string{pluginv2.PlaybackModeLabelRedirect, pluginv2.PlaybackModeLabelProxy, pluginv2.PlaybackModeLabelTranscoded},
				Description: "支持客户端直连、服务端中转或云端转码；仅配置 Cookie 时自动回退服务端中转",
			},
		},
		Permissions: pluginv2.Permissions{
			NetworkDomains: []string{
				"quark.cn",
				"*.quark.cn",
				"*.uc.cn",
				"api.extscreen.com",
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

type qrSessionEntry struct {
	session   *quarkQRSession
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

type quarkPlugin struct {
	mu               sync.RWMutex
	tvRefreshToken   string
	tvDeviceID       string
	cookie           string
	rootConfig       string
	mode             string
	backend          quarkBackend
	qrBackend        quarkBackend
	tvQRBackend      quarkBackend
	backendFactory   func(cookie string) (quarkBackend, error)
	tvBackendFactory func(refreshToken, deviceID, accessToken string, accessExpiresAt time.Time) (quarkBackend, error)
	nowFunc          func() time.Time
	guard            *cloudguard.Guard
	fidCache         map[string]fidCacheEntry
	dirFIDs          map[string]string
	listedDirs       map[string][]pluginv2.StorageEntry
	listedAt         map[string]time.Time
	watchCursors     map[string]watchCursorState
	cursorSeq        uint64
	qrSessions       map[string]qrSessionEntry
	healthCache      healthCacheState
}

func newQuarkPlugin() *quarkPlugin {
	p := &quarkPlugin{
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
		MinInterval:   quarkMinReqInterval,
		MaxJitter:     quarkMaxReqJitter,
		InitialCool:   rateLimitInitCool,
		MaxCool:       rateLimitMaxCool,
		BackoffFactor: 2.0,
		NowFunc:       p.now,
	})
	p.backendFactory = p.newDefaultBackend
	p.tvBackendFactory = p.newDefaultTVBackend
	return p
}

func (p *quarkPlugin) newDefaultBackend(cookie string) (quarkBackend, error) {
	if normalizeQuarkCookie(cookie) != "" {
		return newHTTPQuarkBackendWithGuard(cookie, p.guard)
	}
	return newHTTPQuarkBackendWithGuard("", cloudguard.New(cloudguard.Config{
		InitialCool:   rateLimitInitCool,
		MaxCool:       rateLimitMaxCool,
		BackoffFactor: 2.0,
		NowFunc:       p.now,
	}))
}

func (p *quarkPlugin) newDefaultTVBackend(refreshToken, deviceID, accessToken string, accessExpiresAt time.Time) (quarkBackend, error) {
	if strings.TrimSpace(refreshToken) != "" {
		return newHTTPQuarkTVBackendWithGuard(refreshToken, deviceID, accessToken, accessExpiresAt, p.guard)
	}
	return newHTTPQuarkTVBackendWithGuard("", deviceID, "", time.Time{}, cloudguard.New(cloudguard.Config{
		InitialCool:   rateLimitInitCool,
		MaxCool:       rateLimitMaxCool,
		BackoffFactor: 2.0,
		NowFunc:       p.now,
	}))
}

func (p *quarkPlugin) now() time.Time {
	if p.nowFunc != nil {
		return p.nowFunc()
	}
	return time.Now()
}

func (p *quarkPlugin) Configure(_ context.Context, cfg map[string]string) error {
	refreshToken := strings.TrimSpace(cfg["refresh_token"])
	deviceID := strings.TrimSpace(cfg["device_id"])
	cookie := normalizeQuarkCookie(cfg["cookie"])
	rootConfig := normalizeDirConfig(cfg["root_path"], "/")
	mode := pluginv2.NormalizePlaybackMode(cfg["mode"], true, pluginv2.DeliveryModeRedirect)

	var built quarkBackend
	if refreshToken != "" {
		var err error
		built, err = p.tvBackendFactory(refreshToken, deviceID, "", time.Time{})
		if err != nil {
			return status.Errorf(codes.InvalidArgument, "%v", err)
		}
	} else if cookie != "" {
		var err error
		built, err = p.backendFactory(cookie)
		if err != nil {
			return status.Errorf(codes.InvalidArgument, "%v", err)
		}
	}

	p.mu.Lock()
	authChanged := refreshToken != p.tvRefreshToken || deviceID != p.tvDeviceID || cookie != p.cookie
	p.tvRefreshToken = refreshToken
	p.tvDeviceID = deviceID
	p.cookie = cookie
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

func (p *quarkPlugin) Health(ctx context.Context) (*pluginv2.HealthResponse, error) {
	now := p.now()
	nowUnix := now.Unix()

	p.mu.RLock()
	backend := p.backend
	cached := p.healthCache
	p.mu.RUnlock()

	if backend == nil {
		return &pluginv2.HealthResponse{
			Healthy: true,
			Message: "awaiting_auth",
		}, nil
	}

	if resetUnix := p.guard.ResetUnix(); resetUnix > nowUnix {
		return &pluginv2.HealthResponse{
			Healthy:            true,
			Message:            "rate_limited",
			RateLimitResetUnix: resetUnix,
		}, nil
	}

	if cached.message != "" && now.Before(cached.expiresAt) {
		return &pluginv2.HealthResponse{
			Healthy: true,
			Message: cached.message,
		}, nil
	}

	err := backend.CheckAuth(ctx)
	if err == nil {
		p.mu.Lock()
		p.healthCache = healthCacheState{
			message:   "ready",
			expiresAt: now.Add(healthCheckTTL),
		}
		p.mu.Unlock()
		return &pluginv2.HealthResponse{
			Healthy: true,
			Message: "ready",
		}, nil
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
		p.healthCache = healthCacheState{
			message:   "auth_expired",
			expiresAt: now.Add(healthCheckTTL),
		}
		p.mu.Unlock()
		return &pluginv2.HealthResponse{
			Healthy: true,
			Message: "auth_expired",
		}, nil
	}

	p.mu.Lock()
	p.healthCache = healthCacheState{
		message:   "degraded",
		expiresAt: now.Add(degradedCheckTTL),
	}
	p.mu.Unlock()
	return &pluginv2.HealthResponse{
		Healthy: true,
		Message: "degraded",
	}, nil
}

// -----------------------------------------------------------------------------
// QRAuthPlugin ("auth.qrcode")
// -----------------------------------------------------------------------------

func (p *quarkPlugin) getOrCreateQRBackend() (quarkBackend, error) {
	p.mu.RLock()
	qb := p.qrBackend
	p.mu.RUnlock()
	if qb != nil {
		return qb, nil
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.qrBackend != nil {
		return p.qrBackend, nil
	}
	built, err := p.backendFactory("")
	if err != nil {
		return nil, err
	}
	p.qrBackend = built
	return built, nil
}

func (p *quarkPlugin) getOrCreateTVQRBackend() (quarkBackend, error) {
	p.mu.RLock()
	qb := p.tvQRBackend
	p.mu.RUnlock()
	if qb != nil {
		return qb, nil
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.tvQRBackend != nil {
		return p.tvQRBackend, nil
	}
	built, err := p.tvBackendFactory("", "", "", time.Time{})
	if err != nil {
		return nil, err
	}
	p.tvQRBackend = built
	return built, nil
}

func (p *quarkPlugin) QRAuthStart(ctx context.Context, req pluginv2.QRAuthStartRequest) (*pluginv2.QRAuthStartResponse, error) {
	app := strings.ToLower(strings.TrimSpace(req.App))
	useCookieQR := app == "web" || app == "pc" || app == "cookie"

	var (
		backend quarkBackend
		err     error
	)
	if useCookieQR {
		backend, err = p.getOrCreateQRBackend()
	} else {
		backend, err = p.getOrCreateTVQRBackend()
	}
	if err != nil {
		return nil, status.Errorf(codes.Internal, "初始化夸克扫码客户端失败: %v", sanitizeErr(err))
	}

	sess, err := backend.QRStart(ctx)
	if err != nil {
		return nil, p.classifyQuarkErr("获取夸克登录二维码失败", err)
	}
	if sess == nil || strings.TrimSpace(sess.Token) == "" {
		return nil, status.Error(codes.Internal, "获取夸克登录二维码失败: 会话为空")
	}
	if !useCookieQR {
		sess.IsTV = true
	}

	now := p.now()
	p.mu.Lock()
	for k, v := range p.qrSessions {
		if now.Sub(v.createdAt) > qrSessionTTL {
			delete(p.qrSessions, k)
		}
	}
	p.qrSessions[sess.Token] = qrSessionEntry{
		session:   sess,
		createdAt: now,
	}
	p.mu.Unlock()

	expiresIn := int64(120)
	msg := "请使用夸克 App 扫码登录"
	if useCookieQR {
		expiresIn = 300
	}

	return &pluginv2.QRAuthStartResponse{
		SessionID:    sess.Token,
		QRCodeData:   sess.QRContent,
		QRCodeImage:  sess.QRImage,
		ExpiresInSec: expiresIn,
		Message:      msg,
	}, nil
}

func (p *quarkPlugin) QRAuthPoll(ctx context.Context, req pluginv2.QRAuthPollRequest) (*pluginv2.QRAuthPollResponse, error) {
	sid := strings.TrimSpace(req.SessionID)
	now := p.now()

	p.mu.RLock()
	entry, ok := p.qrSessions[sid]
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

	var (
		backend quarkBackend
		err     error
	)
	if entry.session.IsTV {
		backend, err = p.getOrCreateTVQRBackend()
	} else {
		backend, err = p.getOrCreateQRBackend()
	}
	if err != nil {
		return nil, status.Errorf(codes.Internal, "初始化夸克扫码客户端失败: %v", sanitizeErr(err))
	}

	pollRes, err := backend.QRPoll(ctx, entry.session)
	if err != nil {
		return nil, p.classifyQuarkErr("查询夸克扫码状态失败", err)
	}
	if pollRes == nil {
		return &pluginv2.QRAuthPollResponse{
			State:   pluginv2.QRAuthStateWaiting,
			Message: "等待扫码",
		}, nil
	}

	switch pollRes.State {
	case pluginv2.QRAuthStateConfirmed:
		if entry.session.IsTV {
			rt := strings.TrimSpace(pollRes.RefreshToken)
			if rt == "" {
				return nil, status.Error(codes.Internal, "夸克 TV 登录响应未包含有效 Refresh Token")
			}
			devID := strings.TrimSpace(pollRes.DeviceID)
			if devID == "" {
				devID = strings.TrimSpace(entry.session.DeviceID)
			}
			var accessExp time.Time
			if pollRes.ExpiresIn > 0 {
				remain := pollRes.ExpiresIn - 300
				if remain < 60 {
					remain = 60
				}
				accessExp = now.Add(time.Duration(remain) * time.Second)
			}
			authedBackend, err := p.tvBackendFactory(rt, devID, pollRes.AccessToken, accessExp)
			if err != nil {
				return nil, status.Errorf(codes.Internal, "初始化夸克 TV 客户端失败: %v", sanitizeErr(err))
			}

			p.mu.Lock()
			authChanged := rt != p.tvRefreshToken || devID != p.tvDeviceID
			p.tvRefreshToken = rt
			p.tvDeviceID = devID
			p.backend = authedBackend
			p.healthCache = healthCacheState{
				message:   "ready",
				expiresAt: now.Add(healthCheckTTL),
			}
			if authChanged {
				p.fidCache = make(map[string]fidCacheEntry)
				p.dirFIDs = make(map[string]string)
				p.listedDirs = make(map[string][]pluginv2.StorageEntry)
				p.listedAt = make(map[string]time.Time)
				p.watchCursors = make(map[string]watchCursorState)
			}
			delete(p.qrSessions, sid)
			p.mu.Unlock()
			p.guard.Reset()

			updates := map[string]string{
				"refresh_token": rt,
			}
			if devID != "" {
				updates["device_id"] = devID
			}
			return &pluginv2.QRAuthPollResponse{
				State:         pluginv2.QRAuthStateConfirmed,
				Message:       "登录成功",
				ConfigUpdates: updates,
			}, nil
		}

		cookieStr := normalizeQuarkCookie(pollRes.Cookie)
		if cookieStr == "" {
			return nil, status.Error(codes.Internal, "登录响应未包含有效 Cookie")
		}
		authedBackend, err := p.backendFactory(cookieStr)
		if err != nil {
			return nil, status.Errorf(codes.Internal, "初始化已登录客户端失败: %v", sanitizeErr(err))
		}

		p.mu.Lock()
		cookieChanged := cookieStr != p.cookie
		p.cookie = cookieStr
		p.backend = authedBackend
		p.healthCache = healthCacheState{
			message:   "ready",
			expiresAt: now.Add(healthCheckTTL),
		}
		if cookieChanged {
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
				"cookie": cookieStr,
			},
		}, nil

	case pluginv2.QRAuthStateScanned:
		return &pluginv2.QRAuthPollResponse{
			State:   pluginv2.QRAuthStateScanned,
			Message: "已扫码，请在手机端确认登录",
		}, nil

	case pluginv2.QRAuthStateCanceled:
		p.mu.Lock()
		delete(p.qrSessions, sid)
		p.mu.Unlock()
		return &pluginv2.QRAuthPollResponse{
			State:   pluginv2.QRAuthStateCanceled,
			Message: "已取消登录",
		}, nil

	case pluginv2.QRAuthStateExpired:
		p.mu.Lock()
		delete(p.qrSessions, sid)
		p.mu.Unlock()
		return &pluginv2.QRAuthPollResponse{
			State:   pluginv2.QRAuthStateExpired,
			Message: "二维码已过期，请重新获取",
		}, nil

	default:
		msg := strings.TrimSpace(pollRes.Message)
		if msg == "" {
			msg = "等待扫码"
		}
		return &pluginv2.QRAuthPollResponse{
			State:   pluginv2.QRAuthStateWaiting,
			Message: msg,
		}, nil
	}
}

// -----------------------------------------------------------------------------
// StoragePlugin ("storage")
// -----------------------------------------------------------------------------

func (p *quarkPlugin) ListDir(ctx context.Context, req pluginv2.ListDirRequest) (*pluginv2.ListDirResponse, error) {
	backend, rootConfig, _, err := p.authedSnapshot()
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
			rootFID, rErr = p.resolveRootFID(ctx, backend, rootConfig)
			if rErr != nil {
				return nil, rErr
			}
			fid, rErr = p.resolveDirFID(ctx, backend, rootFID, relPath)
			if rErr != nil {
				return nil, rErr
			}
		} else {
			rootFID = p.cachedRootFID(rootConfig)
		}

		files, lErr := backend.List(ctx, fid)
		if lErr != nil {
			return nil, p.classifyQuarkErr(fmt.Sprintf("列举目录 %q 失败", dirPath), lErr)
		}

		entries = make([]pluginv2.StorageEntry, 0, len(files))
		for _, f := range files {
			entries = append(entries, quarkFileToStorageEntry(dirPath, f))
		}
		sortStorageEntries(entries)

		snapshotCopy := append([]pluginv2.StorageEntry(nil), entries...)
		p.mu.Lock()
		p.dirFIDs[dirPath] = fid
		if rootFID != "" {
			p.fidCache[fidCacheKey(rootFID, relPath)] = fidCacheEntry{fid: fid, expiresAt: now.Add(fidCacheTTL)}
		}
		for _, entry := range entries {
			if entry.IsDir && entry.RemoteRef != "" {
				if rootFID != "" {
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

func (p *quarkPlugin) WatchChanges(ctx context.Context, req pluginv2.WatchChangesRequest) (*pluginv2.WatchChangesResponse, error) {
	backend, rootConfig, _, err := p.authedSnapshot()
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

	rootFID, err := p.resolveRootFID(ctx, backend, rootConfig)
	if err != nil {
		return nil, err
	}
	if knownRootFID == "" {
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

func (p *quarkPlugin) ResolveStream(ctx context.Context, req pluginv2.ResolveStreamRequest) (*pluginv2.ResolveStreamResponse, error) {
	backend, _, defaultMode, err := p.authedSnapshot()
	if err != nil {
		return nil, err
	}
	if err := p.checkCooldown(); err != nil {
		return nil, err
	}

	fid := strings.TrimSpace(strings.TrimLeft(req.RemoteRef, "/"))
	if fid == "" {
		return nil, status.Error(codes.InvalidArgument, "remote_ref 不能为空")
	}

	playMode := defaultMode
	if strings.TrimSpace(req.PreferredMode) != "" {
		playMode = pluginv2.NormalizePlaybackMode(req.PreferredMode, true, defaultMode)
	}

	nowUnix := p.now().Unix()
	if playMode == pluginv2.StreamKindTranscoded {
		return p.resolveTranscodedStream(ctx, backend, fid, nowUnix)
	}

	dl, err := backend.GetDownloadURL(ctx, fid)
	if err != nil {
		if errors.Is(err, errQuarkSizeLimit) {
			return p.resolveTranscodedStream(ctx, backend, fid, nowUnix)
		}
		return nil, p.classifyQuarkErr("获取夸克播放直链失败", err)
	}
	if dl == nil || strings.TrimSpace(dl.URL) == "" {
		return nil, status.Error(codes.Unavailable, "夸克返回的播放直链为空")
	}

	expiresAt := parseQuarkURLExpiry(dl.URL, nowUnix)
	if expiresAt <= nowUnix {
		expiresAt = nowUnix + 600
	}

	ct := detectMimeType(dl.FileName)
	if ct == "" {
		ct = strings.TrimSpace(dl.FormatType)
	}

	var (
		deliveryMode string
		headers      map[string]string
	)
	if dl.Direct {
		if playMode == pluginv2.DeliveryModeProxy {
			deliveryMode = pluginv2.DeliveryModeProxy
			if ua := strings.TrimSpace(dl.UserAgent); ua != "" {
				headers = map[string]string{"User-Agent": ua}
			}
		} else {
			deliveryMode = pluginv2.DeliveryModeRedirect
		}
	} else {
		deliveryMode = pluginv2.DeliveryModeProxy
		headers = buildStreamHeaders(dl.Cookie, dl.Referer, dl.UserAgent)
	}

	return &pluginv2.ResolveStreamResponse{
		URL:           strings.TrimSpace(dl.URL),
		ExpiresAtUnix: expiresAt,
		Headers:       headers,
		DeliveryMode:  deliveryMode,
		StreamKind:    pluginv2.StreamKindOriginal,
		SizeBytes:     dl.Size,
		ContentType:   ct,
	}, nil
}

func (p *quarkPlugin) resolveTranscodedStream(ctx context.Context, backend quarkBackend, fid string, nowUnix int64) (*pluginv2.ResolveStreamResponse, error) {
	play, err := backend.GetPlayStream(ctx, fid)
	if err != nil {
		return nil, p.classifyQuarkErr("获取夸克云端转码流失败", err)
	}
	if play == nil || strings.TrimSpace(play.URL) == "" {
		return nil, status.Error(codes.Unavailable, "夸克返回的转码流地址为空")
	}

	var headers map[string]string
	if strings.TrimSpace(play.Cookie) != "" || strings.TrimSpace(play.Referer) != "" {
		headers = buildStreamHeaders(play.Cookie, play.Referer, play.UserAgent)
	} else if ua := strings.TrimSpace(play.UserAgent); ua != "" {
		headers = map[string]string{"User-Agent": ua}
	}
	expiresAt := parseQuarkURLExpiry(play.URL, nowUnix)
	if expiresAt <= nowUnix {
		expiresAt = nowUnix + 600
	}

	ct := "application/vnd.apple.mpegurl"
	if strings.EqualFold(play.Format, "mp4") || strings.EqualFold(play.Format, "fmp4") {
		ct = "video/mp4"
	}

	return &pluginv2.ResolveStreamResponse{
		URL:           strings.TrimSpace(play.URL),
		ExpiresAtUnix: expiresAt,
		Headers:       headers,
		DeliveryMode:  pluginv2.DeliveryModeProxy,
		StreamKind:    pluginv2.StreamKindTranscoded,
		SizeBytes:     play.Size,
		ContentType:   ct,
	}, nil
}

// -----------------------------------------------------------------------------
// Internal Helpers
// -----------------------------------------------------------------------------

func (p *quarkPlugin) authedSnapshot() (quarkBackend, string, string, error) {
	p.mu.RLock()
	backend := p.backend
	rootConfig := p.rootConfig
	mode := p.mode
	p.mu.RUnlock()

	if backend == nil {
		return nil, "", "", status.Error(codes.Unauthenticated, "尚未登录夸克网盘，请先扫码登录或配置 Cookie")
	}
	if rootConfig == "" {
		rootConfig = "/"
	}
	mode = pluginv2.NormalizePlaybackMode(mode, true, pluginv2.DeliveryModeRedirect)
	return backend, rootConfig, mode, nil
}

func buildStreamHeaders(cookie, referer, ua string) map[string]string {
	if strings.TrimSpace(ua) == "" {
		ua = defaultQuarkUA
	}
	if strings.TrimSpace(referer) == "" {
		referer = defaultQuarkReferer
	}
	headers := map[string]string{
		"User-Agent": ua,
		"Referer":    referer,
	}
	if c := strings.TrimSpace(cookie); c != "" {
		headers["Cookie"] = c
	}
	return headers
}

func fidCacheKey(rootFID, normPath string) string {
	return rootFID + ":" + normPath
}

func normalizeDirConfig(raw, defaultVal string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return defaultVal
	}
	if isQuarkFID(trimmed) {
		return trimmed
	}
	return normalizeRemotePath(trimmed)
}

func isQuarkFID(s string) bool {
	if s == "" || strings.Contains(s, "/") {
		return false
	}
	if s == "0" {
		return true
	}
	if len(s) >= 16 && isHexString(s) {
		return true
	}
	return false
}

func isHexString(s string) bool {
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

func (p *quarkPlugin) cachedRootFID(rootConfig string) string {
	if rootConfig == "" || rootConfig == "/" || rootConfig == "0" {
		return "0"
	}
	if isQuarkFID(rootConfig) {
		return rootConfig
	}
	now := p.now()
	p.mu.RLock()
	cached, ok := p.fidCache[fidCacheKey("0", normalizeRemotePath(rootConfig))]
	p.mu.RUnlock()
	if ok && now.Before(cached.expiresAt) && cached.fid != "" {
		return cached.fid
	}
	return ""
}

func (p *quarkPlugin) resolveRootFID(ctx context.Context, backend quarkBackend, rootConfig string) (string, error) {
	if rootConfig == "" || rootConfig == "/" || rootConfig == "0" {
		return "0", nil
	}
	if isQuarkFID(rootConfig) {
		return rootConfig, nil
	}
	return p.resolveDirFID(ctx, backend, "0", rootConfig)
}

func (p *quarkPlugin) resolveDirFID(ctx context.Context, backend quarkBackend, rootFID, dirPath string) (string, error) {
	normPath := normalizeRemotePath(dirPath)
	if rootFID == "" {
		rootFID = "0"
	}
	if normPath == "/" {
		return rootFID, nil
	}

	now := p.now()
	p.mu.RLock()
	if cached, ok := p.fidCache[fidCacheKey(rootFID, normPath)]; ok && now.Before(cached.expiresAt) && cached.fid != "" {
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
		if ok && now.Before(cached.expiresAt) && cached.fid != "" {
			curFID = cached.fid
			curPath = nextPath
			continue
		}

		if err := p.checkCooldown(); err != nil {
			return "", err
		}
		entries, err := backend.List(ctx, curFID)
		if err != nil {
			return "", p.classifyQuarkErr(fmt.Sprintf("定位目录 %q 失败", normPath), err)
		}
		matchedFID := ""
		p.mu.Lock()
		for _, f := range entries {
			if !f.IsDir {
				continue
			}
			childFID := strings.TrimSpace(f.FID)
			if childFID == "" {
				continue
			}
			p.fidCache[fidCacheKey(rootFID, path.Join(curPath, f.Name))] = fidCacheEntry{
				fid:       childFID,
				expiresAt: now.Add(fidCacheTTL),
			}
			if f.Name == seg {
				matchedFID = childFID
			}
		}
		p.mu.Unlock()

		if matchedFID == "" {
			return "", status.Errorf(codes.NotFound, "未找到夸克目录: %s", normPath)
		}
		curFID = matchedFID
		curPath = nextPath
	}
	return curFID, nil
}

func (p *quarkPlugin) crawlTree(
	ctx context.Context,
	backend quarkBackend,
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
			return nil, nil, nil, p.classifyQuarkErr(fmt.Sprintf("扫描目录 %q 失败", cur.path), err)
		}
		fids[cur.path] = cur.fid

		dirEntries := make([]pluginv2.StorageEntry, 0, len(listed))
		for _, f := range listed {
			entry := quarkFileToStorageEntry(cur.path, f)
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

func (p *quarkPlugin) countBaselineDirsLocked(rootPath string) int {
	count := 0
	for dirPath := range p.listedDirs {
		if pathWithinRoot(dirPath, rootPath) {
			count++
		}
	}
	return count
}

func (p *quarkPlugin) collectBaselineLocked(rootPath string) map[string]pluginv2.StorageEntry {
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

func (p *quarkPlugin) replaceListedSubtreeLocked(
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

func (p *quarkPlugin) issueWatchCursorLocked(rootPath string, pending []pluginv2.StorageChange) string {
	now := p.now()
	if len(p.watchCursors) > 64 {
		for k, v := range p.watchCursors {
			if now.Sub(v.createdAt) > 2*time.Hour {
				delete(p.watchCursors, k)
			}
		}
	}
	p.cursorSeq++
	id := fmt.Sprintf("qkc-%d-%d", now.Unix(), p.cursorSeq)
	p.watchCursors[id] = watchCursorState{
		rootPath:  rootPath,
		pending:   pending,
		createdAt: now,
	}
	return id
}

func (p *quarkPlugin) consumeWatchPendingLocked(rootPath string, changes []pluginv2.StorageChange, limit int) ([]pluginv2.StorageChange, string, bool) {
	if limit > 0 && len(changes) > limit {
		batch := append([]pluginv2.StorageChange(nil), changes[:limit]...)
		rem := append([]pluginv2.StorageChange(nil), changes[limit:]...)
		nextCursor := p.issueWatchCursorLocked(rootPath, rem)
		return batch, nextCursor, true
	}
	nextCursor := p.issueWatchCursorLocked(rootPath, nil)
	return changes, nextCursor, false
}

func (p *quarkPlugin) checkCooldown() error {
	if err := p.guard.CheckCooldown(); err != nil {
		var rlErr *cloudguard.RateLimitError
		var resetUnix int64
		if errors.As(err, &rlErr) {
			resetUnix = rlErr.ResetUnix
		}
		return status.Error(codes.ResourceExhausted, cloudguard.FormatCooldownMessage("夸克网盘", resetUnix, p.now()))
	}
	return nil
}

func (p *quarkPlugin) recordRateLimit(err error) int64 {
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

func (p *quarkPlugin) classifyQuarkErr(prefix string, err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	if isRateLimitErr(err) {
		resetUnix := p.recordRateLimit(err)
		return status.Error(codes.ResourceExhausted, cloudguard.FormatCooldownMessage("夸克网盘", resetUnix, p.now()))
	}
	if isAuthErr(err) {
		now := p.now()
		p.mu.Lock()
		p.healthCache = healthCacheState{
			message:   "auth_expired",
			expiresAt: now.Add(healthCheckTTL),
		}
		p.mu.Unlock()
		return status.Error(codes.Unauthenticated, "夸克登录状态已失效，请重新扫码登录")
	}
	if isNotFoundErr(err) {
		return status.Errorf(codes.NotFound, "%s: 目标不存在或已删除", prefix)
	}
	if errors.Is(err, errQuarkTranscoding) {
		return status.Errorf(codes.Unavailable, "%s: 云端转码尚未完成，请稍后重试", prefix)
	}
	if errors.Is(err, errQuarkNotVideo) {
		return status.Errorf(codes.InvalidArgument, "%s: 目标不是可播放的视频文件", prefix)
	}
	return status.Errorf(codes.Unavailable, "%s: %v", prefix, sanitizeErr(err))
}

func isRateLimitErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, errQuarkRateLimit) {
		return true
	}
	return cloudguard.IsRateLimitError(err)
}

func isAuthErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, errQuarkAuth) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "not login") || strings.Contains(msg, "unauthorized")
}

func isNotFoundErr(err error) bool {
	return err != nil && errors.Is(err, errQuarkNotFound)
}

func sanitizeErr(err error) string {
	return cloudguard.SanitizeError(err, "__puus", "__pus", "__kps", "service_ticket", "refresh_token", "access_token", "query_token", "x-pan-token", "token", "code", "st")
}

func quarkFileToStorageEntry(dirPath string, f quarkFile) pluginv2.StorageEntry {
	tsMs := f.UpdatedAtMs
	if tsMs <= 0 {
		tsMs = f.CreatedAtMs
	}
	modUnix := tsMs / 1000
	if modUnix < 0 {
		modUnix = 0
	}
	entry := pluginv2.StorageEntry{
		RemoteRef:    strings.TrimSpace(f.FID),
		Path:         dirPath,
		Name:         f.Name,
		IsDir:        f.IsDir,
		SizeBytes:    f.Size,
		ModifiedUnix: modUnix,
	}
	if !f.IsDir {
		entry.SHA1 = strings.TrimSpace(f.SHA1)
		entry.MimeType = detectMimeType(f.Name)
		if entry.MimeType == "" {
			entry.MimeType = strings.TrimSpace(f.FormatType)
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

func parseQuarkURLExpiry(rawURL string, nowUnix int64) int64 {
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
	if authKey := strings.TrimSpace(q.Get("auth_key")); authKey != "" {
		if head, _, ok := strings.Cut(authKey, "-"); ok {
			if ts, pErr := strconv.ParseInt(strings.TrimSpace(head), 10, 64); pErr == nil && ts > nowUnix {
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
	if err := pluginv2.Serve(quarkManifest(), newQuarkPlugin()); err != nil {
		log.Printf("quark-plugin exit error: %v", err)
		os.Exit(1)
	}
}
