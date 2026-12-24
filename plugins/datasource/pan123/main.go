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
	pluginIDPan123    = "pan123-storage"
	healthCheckTTL    = 5 * time.Minute
	degradedCheckTTL  = 30 * time.Second
	fidCacheTTL       = 30 * time.Minute
	dirPageCacheTTL   = 10 * time.Minute
	dirFreshCacheTTL  = 30 * time.Second
	pan123MinInterval = 400 * time.Millisecond
	pan123MaxJitter   = 200 * time.Millisecond
	rateLimitInitCool = 3 * time.Minute
	rateLimitMaxCool  = 30 * time.Minute
	maxWatchDepth     = 16
	maxWatchDirs      = 120
)

var errWatchTreeTooLarge = errors.New("watch tree exceeds max directory limit")

// pluginVersion is injected at link time via -ldflags "-X main.pluginVersion=YY.WW.N".
var pluginVersion = "dev"

func pan123Manifest() pluginv2.Manifest {
	return pluginv2.Manifest{
		ID:              pluginIDPan123,
		Name:            "123 云盘",
		Version:         pluginVersion,
		ContractVersion: pluginv2.ContractVersion,
		Entrypoint:      "pan123-plugin",
		Description:     "挂载 123 云盘目录并播放，支持直链与服务端中转",
		Capabilities: []string{
			pluginv2.CapabilityStorage,
		},
		ConfigSchema: []pluginv2.ConfigField{
			{
				Key:         "client_id",
				Label:       "Client ID",
				Type:        "string",
				Required:    false,
				Description: "123 云盘开放平台应用的 Client ID",
			},
			{
				Key:         "client_secret",
				Label:       "Client Secret",
				Type:        "secret",
				Required:    false,
				Description: "123 云盘开放平台应用的 Client Secret",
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
				Options:     []string{pluginv2.DeliveryModeRedirect, pluginv2.DeliveryModeProxy},
				Description: "redirect：客户端直连；proxy：服务端中转",
			},
		},
		Permissions: pluginv2.Permissions{
			NetworkDomains: []string{
				"open-api.123pan.com",
				"*.123pan.com",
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
	fid       int64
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

type pan123Plugin struct {
	mu             sync.RWMutex
	clientID       string
	clientSecret   string
	rootConfig     string
	mode           string
	backend        pan123Backend
	backendFactory func(clientID, clientSecret string) (pan123Backend, error)
	nowFunc        func() time.Time
	guard          *cloudguard.Guard
	fidCache       map[string]fidCacheEntry
	dirFIDs        map[string]int64
	listedDirs     map[string][]pluginv2.StorageEntry
	listedAt       map[string]time.Time
	watchCursors   map[string]watchCursorState
	cursorSeq      uint64
	healthCache    healthCacheState
}

func newPan123Plugin() *pan123Plugin {
	p := &pan123Plugin{
		rootConfig:   "/",
		mode:         pluginv2.DeliveryModeRedirect,
		nowFunc:      time.Now,
		fidCache:     make(map[string]fidCacheEntry),
		dirFIDs:      make(map[string]int64),
		listedDirs:   make(map[string][]pluginv2.StorageEntry),
		listedAt:     make(map[string]time.Time),
		watchCursors: make(map[string]watchCursorState),
	}
	p.guard = cloudguard.New(cloudguard.Config{
		MinInterval:   pan123MinInterval,
		MaxJitter:     pan123MaxJitter,
		InitialCool:   rateLimitInitCool,
		MaxCool:       rateLimitMaxCool,
		BackoffFactor: 2.0,
		NowFunc:       p.now,
	})
	p.backendFactory = p.newDefaultBackend
	return p
}

func (p *pan123Plugin) newDefaultBackend(clientID, clientSecret string) (pan123Backend, error) {
	return newHTTPPan123BackendWithGuard(clientID, clientSecret, p.guard)
}

func (p *pan123Plugin) now() time.Time {
	if p.nowFunc != nil {
		return p.nowFunc()
	}
	return time.Now()
}

func (p *pan123Plugin) Configure(_ context.Context, cfg map[string]string) error {
	clientID := strings.TrimSpace(cfg["client_id"])
	clientSecret := strings.TrimSpace(cfg["client_secret"])
	rootConfig := normalizeDirConfig(cfg["root_path"], "/")

	mode := strings.ToLower(strings.TrimSpace(cfg["mode"]))
	if mode != pluginv2.DeliveryModeProxy {
		mode = pluginv2.DeliveryModeRedirect
	}

	var built pan123Backend
	if clientID != "" && clientSecret != "" {
		var err error
		built, err = p.backendFactory(clientID, clientSecret)
		if err != nil {
			return status.Errorf(codes.InvalidArgument, "%v", err)
		}
	}

	p.mu.Lock()
	credsChanged := clientID != p.clientID || clientSecret != p.clientSecret
	p.clientID = clientID
	p.clientSecret = clientSecret
	p.rootConfig = rootConfig
	p.mode = mode
	p.backend = built
	p.fidCache = make(map[string]fidCacheEntry)
	p.dirFIDs = make(map[string]int64)
	p.listedDirs = make(map[string][]pluginv2.StorageEntry)
	p.listedAt = make(map[string]time.Time)
	p.watchCursors = make(map[string]watchCursorState)
	p.healthCache = healthCacheState{}
	p.mu.Unlock()
	if credsChanged {
		p.guard.Reset()
	}
	return nil
}

func (p *pan123Plugin) Health(ctx context.Context) (*pluginv2.HealthResponse, error) {
	now := p.now()
	nowUnix := now.Unix()

	p.mu.RLock()
	clientID := p.clientID
	clientSecret := p.clientSecret
	backend := p.backend
	cached := p.healthCache
	p.mu.RUnlock()

	if clientID == "" || clientSecret == "" || backend == nil {
		return &pluginv2.HealthResponse{
			Healthy: true,
			Message: "awaiting_config",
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

func (p *pan123Plugin) ListDir(ctx context.Context, req pluginv2.ListDirRequest) (*pluginv2.ListDirResponse, error) {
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
		var fid int64
		var rootFID int64
		var hasRootFID bool
		var rErr error
		resolvedByRef := false
		if rawRef := strings.TrimSpace(req.RemoteRef); rawRef != "" {
			if parsed, pErr := strconv.ParseInt(rawRef, 10, 64); pErr == nil && parsed >= 0 {
				fid = parsed
				resolvedByRef = true
			}
		}
		if !resolvedByRef {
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
			entries = append(entries, pan123FileToStorageEntry(dirPath, f))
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
				if id, pErr := strconv.ParseInt(entry.RemoteRef, 10, 64); pErr == nil {
					if hasRootFID {
						p.fidCache[fidCacheKey(rootFID, path.Join(relPath, entry.Name))] = fidCacheEntry{fid: id, expiresAt: now.Add(fidCacheTTL)}
					}
					p.dirFIDs[path.Join(dirPath, entry.Name)] = id
				}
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

func (p *pan123Plugin) WatchChanges(ctx context.Context, req pluginv2.WatchChangesRequest) (*pluginv2.WatchChangesResponse, error) {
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

func (p *pan123Plugin) ResolveStream(ctx context.Context, req pluginv2.ResolveStreamRequest) (*pluginv2.ResolveStreamResponse, error) {
	backend, _, defaultMode, err := p.authedSnapshot()
	if err != nil {
		return nil, err
	}
	if err := p.checkCooldown(); err != nil {
		return nil, err
	}

	ref := strings.TrimSpace(strings.TrimLeft(req.RemoteRef, "/"))
	fileID, err := strconv.ParseInt(ref, 10, 64)
	if err != nil || fileID <= 0 {
		return nil, status.Errorf(codes.InvalidArgument, "无效的 123 云盘文件引用 %q", req.RemoteRef)
	}

	dlURL, err := backend.GetDownloadURL(ctx, fileID)
	if err != nil {
		return nil, p.classifyErr("获取 123 云盘直链失败", err)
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
// Internal Helpers
// -----------------------------------------------------------------------------

func (p *pan123Plugin) authedSnapshot() (pan123Backend, string, string, error) {
	p.mu.RLock()
	backend := p.backend
	clientID := p.clientID
	clientSecret := p.clientSecret
	rootConfig := p.rootConfig
	mode := p.mode
	p.mu.RUnlock()

	if clientID == "" || clientSecret == "" || backend == nil {
		return nil, "", "", status.Error(codes.FailedPrecondition, "尚未配置 123 云盘 Client ID 与 Client Secret")
	}
	if rootConfig == "" {
		rootConfig = "/"
	}
	if mode != pluginv2.DeliveryModeProxy {
		mode = pluginv2.DeliveryModeRedirect
	}
	return backend, rootConfig, mode, nil
}

func fidCacheKey(rootFID int64, normPath string) string {
	return strconv.FormatInt(rootFID, 10) + ":" + normPath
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

func (p *pan123Plugin) cachedRootFID(rootConfig string) (int64, bool) {
	if rootConfig == "" || rootConfig == "/" || rootConfig == "0" {
		return 0, true
	}
	if isNumericID(rootConfig) {
		id, err := strconv.ParseInt(rootConfig, 10, 64)
		if err == nil && id >= 0 {
			return id, true
		}
	}
	now := p.now()
	p.mu.RLock()
	cached, ok := p.fidCache[fidCacheKey(0, normalizeRemotePath(rootConfig))]
	p.mu.RUnlock()
	if ok && now.Before(cached.expiresAt) {
		return cached.fid, true
	}
	return 0, false
}

func (p *pan123Plugin) resolveRootFID(ctx context.Context, backend pan123Backend, rootConfig string) (int64, error) {
	if rootConfig == "" || rootConfig == "/" || rootConfig == "0" {
		return 0, nil
	}
	if isNumericID(rootConfig) {
		id, err := strconv.ParseInt(rootConfig, 10, 64)
		if err == nil && id >= 0 {
			return id, nil
		}
	}
	return p.resolveDirFID(ctx, backend, 0, rootConfig)
}

func (p *pan123Plugin) resolveDirFID(ctx context.Context, backend pan123Backend, rootFID int64, dirPath string) (int64, error) {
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
			return 0, status.FromContextError(ctx.Err()).Err()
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
			return 0, err
		}
		entries, err := backend.List(ctx, curFID)
		if err != nil {
			return 0, p.classifyErr(fmt.Sprintf("定位目录 %q 失败", normPath), err)
		}
		var matchedFID int64
		matched := false
		p.mu.Lock()
		for _, f := range entries {
			if !f.IsDir {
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
			return 0, status.Errorf(codes.NotFound, "未找到 123 云盘目录: %s", normPath)
		}
		curFID = matchedFID
		curPath = nextPath
	}
	return curFID, nil
}

func (p *pan123Plugin) crawlTree(
	ctx context.Context,
	backend pan123Backend,
	rootPath string,
	rootFID int64,
	maxDepth int,
) (map[string][]pluginv2.StorageEntry, map[string]pluginv2.StorageEntry, map[string]int64, error) {
	type queueItem struct {
		path  string
		fid   int64
		depth int
	}

	dirs := make(map[string][]pluginv2.StorageEntry)
	files := make(map[string]pluginv2.StorageEntry)
	fids := make(map[string]int64)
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
			entry := pan123FileToStorageEntry(cur.path, f)
			dirEntries = append(dirEntries, entry)
			if entry.IsDir {
				if cur.depth < maxDepth {
					childPath := path.Join(cur.path, entry.Name)
					if !visited[childPath] {
						visited[childPath] = true
						if len(visited) > maxWatchDirs {
							return nil, nil, nil, errWatchTreeTooLarge
						}
						queue = append(queue, queueItem{
							path:  childPath,
							fid:   f.FileID,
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

func (p *pan123Plugin) countBaselineDirsLocked(rootPath string) int {
	count := 0
	for dirPath := range p.listedDirs {
		if pathWithinRoot(dirPath, rootPath) {
			count++
		}
	}
	return count
}

func (p *pan123Plugin) collectBaselineLocked(rootPath string) map[string]pluginv2.StorageEntry {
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

func (p *pan123Plugin) replaceListedSubtreeLocked(
	rootPath string,
	rootConfig string,
	rootFID int64,
	currentDirs map[string][]pluginv2.StorageEntry,
	currentFIDs map[string]int64,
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

func (p *pan123Plugin) issueWatchCursorLocked(rootPath string, pending []pluginv2.StorageChange) string {
	now := p.now()
	if len(p.watchCursors) > 64 {
		for k, v := range p.watchCursors {
			if now.Sub(v.createdAt) > 2*time.Hour {
				delete(p.watchCursors, k)
			}
		}
	}
	p.cursorSeq++
	id := fmt.Sprintf("p123c-%d-%d", now.Unix(), p.cursorSeq)
	p.watchCursors[id] = watchCursorState{
		rootPath:  rootPath,
		pending:   pending,
		createdAt: now,
	}
	return id
}

func (p *pan123Plugin) consumeWatchPendingLocked(rootPath string, changes []pluginv2.StorageChange, limit int) ([]pluginv2.StorageChange, string, bool) {
	if limit > 0 && len(changes) > limit {
		batch := append([]pluginv2.StorageChange(nil), changes[:limit]...)
		rem := append([]pluginv2.StorageChange(nil), changes[limit:]...)
		nextCursor := p.issueWatchCursorLocked(rootPath, rem)
		return batch, nextCursor, true
	}
	nextCursor := p.issueWatchCursorLocked(rootPath, nil)
	return changes, nextCursor, false
}

func (p *pan123Plugin) checkCooldown() error {
	if err := p.guard.CheckCooldown(); err != nil {
		var rlErr *cloudguard.RateLimitError
		var resetUnix int64
		if errors.As(err, &rlErr) {
			resetUnix = rlErr.ResetUnix
		}
		return status.Error(codes.ResourceExhausted, cloudguard.FormatCooldownMessage("123 云盘", resetUnix, p.now()))
	}
	return nil
}

func (p *pan123Plugin) recordRateLimit(err error) int64 {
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

func (p *pan123Plugin) classifyErr(prefix string, err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	if isRateLimitErr(err) {
		resetUnix := p.recordRateLimit(err)
		return status.Error(codes.ResourceExhausted, cloudguard.FormatCooldownMessage("123 云盘", resetUnix, p.now()))
	}
	if isAuthErr(err) {
		now := p.now()
		p.mu.Lock()
		p.healthCache = healthCacheState{
			message:   "auth_expired",
			expiresAt: now.Add(healthCheckTTL),
		}
		p.mu.Unlock()
		return status.Error(codes.Unauthenticated, "123 云盘凭据无效或已失效，请检查 Client ID / Client Secret")
	}
	if errors.Is(err, errPan123NotFound) {
		return status.Errorf(codes.NotFound, "%s: 目标不存在或已删除", prefix)
	}
	return status.Errorf(codes.Unavailable, "%s: %v", prefix, sanitizeErr(err))
}

func isRateLimitErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, errPan123RateLimit) {
		return true
	}
	return cloudguard.IsRateLimitError(err)
}

func isAuthErr(err error) bool {
	return err != nil && errors.Is(err, errPan123Auth)
}

func sanitizeErr(err error) string {
	return cloudguard.SanitizeError(err, "clientSecret", "accessToken", "token", "auth_key")
}

func pan123FileToStorageEntry(dirPath string, f pan123File) pluginv2.StorageEntry {
	entry := pluginv2.StorageEntry{
		RemoteRef:    strconv.FormatInt(f.FileID, 10),
		Path:         dirPath,
		Name:         f.Name,
		IsDir:        f.IsDir,
		SizeBytes:    f.Size,
		ModifiedUnix: f.UpdateAt,
	}
	if !f.IsDir {
		entry.MimeType = detectMimeType(f.Name)
		if len(f.ETag) == 40 {
			entry.SHA1 = f.ETag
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
	if err := pluginv2.Serve(pan123Manifest(), newPan123Plugin()); err != nil {
		log.Printf("pan123-plugin exit error: %v", err)
		os.Exit(1)
	}
}
