package main

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"mime"
	"net/url"
	"os"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/SheltonZhu/115driver/pkg/driver"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/wenfer/YiJie-plugins/sdk/pluginv2"
)

const (
	pluginIDPan115   = "pan115-storage"
	defaultUA        = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/128.0.0.0 Safari/537.36 115Browser/27.0.5.7"
	healthCheckTTL   = 5 * time.Minute
	degradedCheckTTL = 30 * time.Second
	cidCacheTTL      = 5 * time.Minute
	qrSessionTTL     = 10 * time.Minute
	rateLimitCoolSec = int64(60)
	maxWatchDepth    = 16
	maxTransferDepth = 4
	maxTransferFiles = 200
)

// pluginVersion is injected at link time via -ldflags "-X main.pluginVersion=YY.WW.N".
var pluginVersion = "dev"

func pan115Manifest() pluginv2.Manifest {
	return pluginv2.Manifest{
		ID:              pluginIDPan115,
		Name:            "115 网盘",
		Version:         pluginVersion,
		ContractVersion: pluginv2.ContractVersion,
		Entrypoint:      "pan115-plugin",
		Description:     "提供 115 网盘扫码登录、目录浏览、直链解析与离线下载",
		Capabilities: []string{
			pluginv2.CapabilityStorage,
			pluginv2.CapabilityTransfer,
			pluginv2.CapabilityQRAuth,
		},
		TransferSchemes: []string{"magnet", "ed2k", "http", "https", "ftp", "thunder"},
		ConfigSchema: []pluginv2.ConfigField{
			{
				Key:         "cookie",
				Label:       "登录 Cookie",
				Type:        "secret",
				Required:    false,
				AuthMethod:  "qrcode",
				Description: "唯一需要提供的 115 凭据：支持点击「扫码获取」自动登录，或直接粘贴浏览器复制的完整 Cookie",
			},
			{
				Key:         "root_path",
				Label:       "根目录",
				Type:        "remote_dir",
				Required:    false,
				Default:     "/",
				Description: "通过目录选择器按当前 Cookie 自动拉取；默认 / 表示网盘根目录",
			},
			{
				Key:         "offline_dir",
				Label:       "离线保存目录",
				Type:        "remote_dir",
				Required:    false,
				Default:     "/",
				Description: "通过目录选择器按当前 Cookie 自动拉取；默认 / 表示使用账号默认离线目录",
			},
			{
				Key:         "mode",
				Label:       "默认交付模式",
				Type:        "select",
				Required:    false,
				Default:     pluginv2.DeliveryModeProxy,
				Options:     []string{pluginv2.DeliveryModeProxy, pluginv2.DeliveryModeRedirect},
				Description: "proxy（服务端中转，兼容性最好）或 redirect（302 客户端直连 115 CDN，需客户端与服务端同网络出口）",
			},
		},
		Permissions: pluginv2.Permissions{
			NetworkDomains: []string{
				"115.com",
				"*.115.com",
				"115cdn.com",
				"*.115cdn.com",
				"*.115cdn.net",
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

// pan115Backend isolates 115driver operations so unit tests can mock all network calls.
type pan115Backend interface {
	CookieCheck() error
	DirName2CID(dir string) (string, error)
	List(cid string) ([]driver.File, error)
	GetFile(fileID string) (*driver.File, error)
	DownloadWithUA(pickCode, ua string) (*driver.DownloadInfo, error)
	AddOfflineTaskURIs(uris []string, saveDirID string) ([]string, error)
	ListOfflineTask(page int64) (driver.OfflineTaskResp, error)
	DeleteOfflineTasks(hashes []string, deleteFiles bool) error
	QRCodeStart() (*driver.QRCodeSession, error)
	QRCodeStatus(s *driver.QRCodeSession) (*driver.QRCodeStatus, error)
	QRCodeLoginWithApp(s *driver.QRCodeSession, app driver.LoginApp) (*driver.Credential, error)
}

type driverBackend struct {
	cli *driver.Pan115Client
}

func newDriverBackend(cookie, ua string) (pan115Backend, error) {
	httpCli := pluginv2.HTTPClientWithPermissions(pan115Manifest().Permissions, 30*time.Second)
	cli := driver.New()
	cli.SetHttpClient(httpCli)
	if strings.TrimSpace(ua) == "" {
		ua = defaultUA
	}
	cli.SetUserAgent(ua)

	cookie = normalizePan115Cookie(cookie)
	if cookie != "" {
		cr := &driver.Credential{}
		if err := cr.FromCookie(cookie); err != nil {
			return nil, fmt.Errorf("解析 115 Cookie 失败（需包含 UID/CID/SEID）: %w", err)
		}
		cli.ImportCredential(cr)
		if parts := strings.SplitN(strings.TrimSpace(cr.UID), "_", 2); len(parts) > 0 {
			if uid, err := strconv.ParseInt(parts[0], 10, 64); err == nil && uid > 0 {
				cli.UserID = uid
			}
		}
	}
	return &driverBackend{cli: cli}, nil
}

func (d *driverBackend) CookieCheck() error {
	return d.cli.CookieCheck()
}

func (d *driverBackend) DirName2CID(dir string) (string, error) {
	resp, err := d.cli.DirName2CID(dir)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(resp.CategoryID)), nil
}

func (d *driverBackend) List(cid string) ([]driver.File, error) {
	files, err := d.cli.ListWithLimit(cid, driver.MaxDirPageLimit)
	if err != nil {
		return nil, err
	}
	if files == nil {
		return nil, nil
	}
	return *files, nil
}

func (d *driverBackend) GetFile(fileID string) (*driver.File, error) {
	return d.cli.GetFile(fileID)
}

func (d *driverBackend) DownloadWithUA(pickCode, ua string) (*driver.DownloadInfo, error) {
	return d.cli.DownloadWithUA(pickCode, ua)
}

func (d *driverBackend) AddOfflineTaskURIs(uris []string, saveDirID string) ([]string, error) {
	return d.cli.AddOfflineTaskURIs(uris, saveDirID)
}

func (d *driverBackend) ListOfflineTask(page int64) (driver.OfflineTaskResp, error) {
	return d.cli.ListOfflineTask(page)
}

func (d *driverBackend) DeleteOfflineTasks(hashes []string, deleteFiles bool) error {
	return d.cli.DeleteOfflineTasks(hashes, deleteFiles)
}

func (d *driverBackend) QRCodeStart() (*driver.QRCodeSession, error) {
	return d.cli.QRCodeStart()
}

func (d *driverBackend) QRCodeStatus(s *driver.QRCodeSession) (*driver.QRCodeStatus, error) {
	return d.cli.QRCodeStatus(s)
}

func (d *driverBackend) QRCodeLoginWithApp(s *driver.QRCodeSession, app driver.LoginApp) (*driver.Credential, error) {
	return d.cli.QRCodeLoginWithApp(s, app)
}

type cidCacheEntry struct {
	cid       string
	expiresAt time.Time
}

type qrSessionEntry struct {
	session   *driver.QRCodeSession
	app       driver.LoginApp
	ua        string
	createdAt time.Time
}

type watchCursorState struct {
	rootPath  string
	pending   []pluginv2.StorageChange
	createdAt time.Time
}

type transferRecord struct {
	WorkID           string
	TargetProviderID string
	TargetDir        string
	Title            string
	SubmittedAt      time.Time
	Canceled         bool
}

type healthCacheState struct {
	message   string
	expiresAt time.Time
}

type pan115Plugin struct {
	mu                 sync.RWMutex
	cookie             string
	rootConfig         string
	offlineDirConfig   string
	userAgent          string
	mode               string
	qrApp              driver.LoginApp
	backend            pan115Backend
	backendFactory     func(cookie, ua string) (pan115Backend, error)
	nowFunc            func() time.Time
	cidCache           map[string]cidCacheEntry
	dirCIDs            map[string]string
	listedDirs         map[string][]pluginv2.StorageEntry
	watchCursors       map[string]watchCursorState
	cursorSeq          uint64
	qrSessions         map[string]qrSessionEntry
	transfers          map[string]*transferRecord
	healthCache        healthCacheState
	rateLimitResetUnix int64
}

func newPan115Plugin() *pan115Plugin {
	return &pan115Plugin{
		rootConfig:       "/",
		offlineDirConfig: "",
		userAgent:        defaultUA,
		mode:             pluginv2.DeliveryModeProxy,
		qrApp:            driver.LoginAppWeb,
		backendFactory:   newDriverBackend,
		nowFunc:          time.Now,
		cidCache:         make(map[string]cidCacheEntry),
		dirCIDs:          make(map[string]string),
		listedDirs:       make(map[string][]pluginv2.StorageEntry),
		watchCursors:     make(map[string]watchCursorState),
		qrSessions:       make(map[string]qrSessionEntry),
		transfers:        make(map[string]*transferRecord),
	}
}

func (p *pan115Plugin) now() time.Time {
	if p.nowFunc != nil {
		return p.nowFunc()
	}
	return time.Now()
}

func (p *pan115Plugin) Configure(_ context.Context, cfg map[string]string) error {
	cookie := normalizePan115Cookie(cfg["cookie"])

	rawRoot, hasRootPath := cfg["root_path"]
	if !hasRootPath {
		rawRoot = cfg["root_cid"]
	}
	rootConfig := normalizeDirConfig(rawRoot, "/")

	rawOffline, hasOfflineDir := cfg["offline_dir"]
	if !hasOfflineDir {
		rawOffline = cfg["offline_dir_cid"]
	}
	offlineDirConfig := normalizeDirConfig(rawOffline, "")

	ua := strings.TrimSpace(cfg["user_agent"])
	if ua == "" {
		ua = defaultUA
	}

	mode := strings.ToLower(strings.TrimSpace(cfg["mode"]))
	if mode != pluginv2.DeliveryModeRedirect {
		mode = pluginv2.DeliveryModeProxy
	}

	qrApp := normalizeQRLoginApp(cfg["qr_app"])

	var built pan115Backend
	if cookie != "" {
		var err error
		built, err = p.backendFactory(cookie, ua)
		if err != nil {
			return status.Errorf(codes.InvalidArgument, "%v", err)
		}
	}

	p.mu.Lock()
	cookieChanged := cookie != p.cookie
	p.cookie = cookie
	p.rootConfig = rootConfig
	p.offlineDirConfig = offlineDirConfig
	p.userAgent = ua
	p.mode = mode
	p.qrApp = qrApp
	p.backend = built
	p.cidCache = make(map[string]cidCacheEntry)
	p.dirCIDs = make(map[string]string)
	p.listedDirs = make(map[string][]pluginv2.StorageEntry)
	p.watchCursors = make(map[string]watchCursorState)
	p.healthCache = healthCacheState{}
	if cookieChanged {
		p.rateLimitResetUnix = 0
	}
	p.mu.Unlock()
	return nil
}

func (p *pan115Plugin) Health(_ context.Context) (*pluginv2.HealthResponse, error) {
	now := p.now()
	nowUnix := now.Unix()

	p.mu.RLock()
	cookie := p.cookie
	backend := p.backend
	resetUnix := p.rateLimitResetUnix
	cached := p.healthCache
	p.mu.RUnlock()

	// Unauthenticated plugins MUST stay healthy so YiJie keeps the process alive for QR login.
	if cookie == "" || backend == nil {
		return &pluginv2.HealthResponse{
			Healthy: true,
			Message: "awaiting_auth",
		}, nil
	}

	if resetUnix > nowUnix {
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

	err := backend.CookieCheck()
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
		nextReset := nowUnix + rateLimitCoolSec
		p.mu.Lock()
		p.rateLimitResetUnix = nextReset
		p.healthCache = healthCacheState{}
		p.mu.Unlock()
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

func (p *pan115Plugin) QRAuthStart(_ context.Context, req pluginv2.QRAuthStartRequest) (*pluginv2.QRAuthStartResponse, error) {
	p.mu.RLock()
	ua := p.userAgent
	defaultApp := p.qrApp
	p.mu.RUnlock()
	if ua == "" {
		ua = defaultUA
	}

	backend, err := p.backendFactory("", ua)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "初始化扫码客户端失败: %v", sanitizeErr(err))
	}

	sess, err := backend.QRCodeStart()
	if err != nil {
		return nil, p.classify115Err("获取 115 登录二维码失败", err)
	}
	if sess == nil || strings.TrimSpace(sess.UID) == "" {
		return nil, status.Error(codes.Internal, "获取 115 登录二维码失败: 会话为空")
	}

	pngBytes, err := sess.QRCode()
	if err != nil {
		return nil, status.Errorf(codes.Internal, "生成 115 二维码图像失败: %v", sanitizeErr(err))
	}
	dataURI := "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBytes)

	app := defaultApp
	if strings.TrimSpace(req.App) != "" {
		app = normalizeQRLoginApp(req.App)
	}

	now := p.now()
	p.mu.Lock()
	for k, v := range p.qrSessions {
		if now.Sub(v.createdAt) > qrSessionTTL {
			delete(p.qrSessions, k)
		}
	}
	p.qrSessions[sess.UID] = qrSessionEntry{
		session:   sess,
		app:       app,
		ua:        ua,
		createdAt: now,
	}
	p.mu.Unlock()

	qrData := dataURI
	if strings.TrimSpace(sess.QrcodeContent) != "" {
		qrData = sess.QrcodeContent
	}

	return &pluginv2.QRAuthStartResponse{
		SessionID:    sess.UID,
		QRCodeData:   qrData,
		QRCodeImage:  dataURI,
		ExpiresInSec: 300,
		Message:      "请使用 115 App 扫码登录",
	}, nil
}

func (p *pan115Plugin) QRAuthPoll(_ context.Context, req pluginv2.QRAuthPollRequest) (*pluginv2.QRAuthPollResponse, error) {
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

	backend, err := p.backendFactory("", entry.ua)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "初始化扫码客户端失败: %v", sanitizeErr(err))
	}

	qrStatus, err := backend.QRCodeStatus(entry.session)
	if err != nil {
		if errors.Is(err, driver.ErrQrcodeExpired) {
			p.mu.Lock()
			delete(p.qrSessions, sid)
			p.mu.Unlock()
			return &pluginv2.QRAuthPollResponse{
				State:   pluginv2.QRAuthStateExpired,
				Message: "二维码已过期，请重新获取",
			}, nil
		}
		return nil, p.classify115Err("查询扫码状态失败", err)
	}

	switch {
	case qrStatus.IsAllowed():
		cr, err := backend.QRCodeLoginWithApp(entry.session, entry.app)
		if err != nil {
			return nil, p.classify115Err("换取登录凭据失败", err)
		}
		cookieStr := formatCredentialCookie(cr)
		if cookieStr == "" {
			return nil, status.Error(codes.Internal, "登录响应未包含有效 Cookie")
		}
		authedBackend, err := p.backendFactory(cookieStr, entry.ua)
		if err != nil {
			return nil, status.Errorf(codes.Internal, "初始化已登录客户端失败: %v", sanitizeErr(err))
		}

		p.mu.Lock()
		cookieChanged := cookieStr != p.cookie
		p.cookie = cookieStr
		p.backend = authedBackend
		p.rateLimitResetUnix = 0
		p.healthCache = healthCacheState{
			message:   "ready",
			expiresAt: now.Add(healthCheckTTL),
		}
		if cookieChanged {
			p.cidCache = make(map[string]cidCacheEntry)
			p.dirCIDs = make(map[string]string)
			p.listedDirs = make(map[string][]pluginv2.StorageEntry)
			p.watchCursors = make(map[string]watchCursorState)
		}
		delete(p.qrSessions, sid)
		p.mu.Unlock()

		return &pluginv2.QRAuthPollResponse{
			State:   pluginv2.QRAuthStateConfirmed,
			Message: "登录成功",
			ConfigUpdates: map[string]string{
				"cookie": cookieStr,
			},
		}, nil

	case qrStatus.IsScanned():
		return &pluginv2.QRAuthPollResponse{
			State:   pluginv2.QRAuthStateScanned,
			Message: "已扫码，请在手机端确认登录",
		}, nil

	case qrStatus.IsCanceled():
		p.mu.Lock()
		delete(p.qrSessions, sid)
		p.mu.Unlock()
		return &pluginv2.QRAuthPollResponse{
			State:   pluginv2.QRAuthStateCanceled,
			Message: "已取消登录",
		}, nil

	case qrStatus.IsExpired():
		p.mu.Lock()
		delete(p.qrSessions, sid)
		p.mu.Unlock()
		return &pluginv2.QRAuthPollResponse{
			State:   pluginv2.QRAuthStateExpired,
			Message: "二维码已过期，请重新获取",
		}, nil

	default:
		return &pluginv2.QRAuthPollResponse{
			State:   pluginv2.QRAuthStateWaiting,
			Message: "等待扫码",
		}, nil
	}
}

// -----------------------------------------------------------------------------
// StoragePlugin ("storage")
// -----------------------------------------------------------------------------

func (p *pan115Plugin) ListDir(ctx context.Context, req pluginv2.ListDirRequest) (*pluginv2.ListDirResponse, error) {
	backend, rootConfig, _, _, err := p.authedSnapshot()
	if err != nil {
		return nil, err
	}

	rootCID, err := p.resolveRootCID(ctx, backend, rootConfig)
	if err != nil {
		return nil, err
	}

	dirPath := normalizeRemotePath(req.Path)
	relPath := relativeToRootPath(rootConfig, dirPath)
	cid := strings.TrimSpace(req.RemoteRef)
	if cid == "" || (strings.TrimSpace(req.Path) != "" && dirPath != "/") {
		cid, err = p.resolveDirCID(ctx, backend, rootCID, relPath)
		if err != nil {
			return nil, err
		}
	}

	files, err := backend.List(cid)
	if err != nil {
		return nil, p.classify115Err(fmt.Sprintf("列举目录 %q 失败", dirPath), err)
	}

	entries := make([]pluginv2.StorageEntry, 0, len(files))
	now := p.now()
	p.mu.Lock()
	p.dirCIDs[dirPath] = cid
	p.cidCache[cidCacheKey(rootCID, relPath)] = cidCacheEntry{cid: cid, expiresAt: now.Add(cidCacheTTL)}
	for _, f := range files {
		entry := fileToStorageEntry(dirPath, f)
		entries = append(entries, entry)
		if entry.IsDir && entry.RemoteRef != "" {
			childPath := path.Join(dirPath, entry.Name)
			childRelPath := path.Join(relPath, entry.Name)
			p.cidCache[cidCacheKey(rootCID, childRelPath)] = cidCacheEntry{cid: entry.RemoteRef, expiresAt: now.Add(cidCacheTTL)}
			p.dirCIDs[childPath] = entry.RemoteRef
		}
	}
	p.mu.Unlock()

	sortStorageEntries(entries)

	// Store full unpaginated directory snapshot for incremental WatchChanges diffing.
	snapshotCopy := append([]pluginv2.StorageEntry(nil), entries...)
	p.mu.Lock()
	p.listedDirs[dirPath] = snapshotCopy
	var changeCursor string
	if strings.TrimSpace(req.Cursor) == "" {
		changeCursor = p.issueWatchCursorLocked(dirPath, nil)
	}
	p.mu.Unlock()

	offset := 0
	if rawCursor := strings.TrimSpace(req.Cursor); rawCursor != "" {
		parsed, err := strconv.Atoi(rawCursor)
		if err != nil || parsed < 0 {
			return nil, status.Errorf(codes.InvalidArgument, "无效的分页 cursor: %q", req.Cursor)
		}
		offset = parsed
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

func (p *pan115Plugin) WatchChanges(ctx context.Context, req pluginv2.WatchChangesRequest) (*pluginv2.WatchChangesResponse, error) {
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
	baseline := p.collectBaselineLocked(rootPath)
	knownRootCID := p.dirCIDs[rootPath]
	p.mu.Unlock()

	rootCID, err := p.resolveRootCID(ctx, backend, rootConfig)
	if err != nil {
		return nil, err
	}
	if knownRootCID == "" {
		knownRootCID, err = p.resolveDirCID(ctx, backend, rootCID, relativeToRootPath(rootConfig, rootPath))
		if err != nil {
			return nil, err
		}
	}

	currentDirs, currentFiles, currentCIDs, err := p.crawlTree(ctx, backend, rootPath, knownRootCID, maxWatchDepth)
	if err != nil {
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
	p.replaceListedSubtreeLocked(rootPath, rootConfig, rootCID, currentDirs, currentCIDs, now)
	batch, nextCursor, hasMore := p.consumeWatchPendingLocked(rootPath, changes, int(req.Limit))
	p.mu.Unlock()

	return &pluginv2.WatchChangesResponse{
		Changes:    batch,
		NextCursor: nextCursor,
		HasMore:    hasMore,
	}, nil
}

func (p *pan115Plugin) ResolveStream(_ context.Context, req pluginv2.ResolveStreamRequest) (*pluginv2.ResolveStreamResponse, error) {
	backend, _, ua, defaultMode, err := p.authedSnapshot()
	if err != nil {
		return nil, err
	}

	rawRef := strings.TrimSpace(req.RemoteRef)
	if rawRef == "" {
		return nil, status.Error(codes.InvalidArgument, "remote_ref 不能为空")
	}

	pickCode, err := p.resolvePickCode(backend, rawRef)
	if err != nil {
		return nil, err
	}

	deliveryMode := defaultMode
	switch strings.ToLower(strings.TrimSpace(req.PreferredMode)) {
	case pluginv2.DeliveryModeProxy:
		deliveryMode = pluginv2.DeliveryModeProxy
	case pluginv2.DeliveryModeRedirect:
		deliveryMode = pluginv2.DeliveryModeRedirect
	}

	clientUA := strings.TrimSpace(req.UserAgent)
	requestUA := ua
	if deliveryMode == pluginv2.DeliveryModeRedirect {
		if clientUA != "" {
			requestUA = clientUA
		} else {
			// 115 CDN verifies User-Agent; without client UA fall back to proxy using server UA.
			deliveryMode = pluginv2.DeliveryModeProxy
		}
	}

	info, err := backend.DownloadWithUA(pickCode, requestUA)
	if err != nil {
		return nil, p.classify115Err("获取 115 播放直链失败", err)
	}
	if info == nil || strings.TrimSpace(info.Url.Url) == "" {
		return nil, status.Error(codes.Unavailable, "115 返回的播放直链为空")
	}

	var headers map[string]string
	if deliveryMode != pluginv2.DeliveryModeRedirect {
		headers = map[string]string{
			"User-Agent": requestUA,
		}
		if info.Header != nil {
			if c := strings.TrimSpace(info.Header.Get("Cookie")); c != "" {
				headers["Cookie"] = c
			}
		}
	}

	nowUnix := p.now().Unix()
	expiresAt := parseDownloadURLExpiry(info.Url.Url, nowUnix)
	if expiresAt <= nowUnix {
		expiresAt = nowUnix + 1800
	}

	return &pluginv2.ResolveStreamResponse{
		URL:           strings.TrimSpace(info.Url.Url),
		ExpiresAtUnix: expiresAt,
		Headers:       headers,
		DeliveryMode:  deliveryMode,
		StreamKind:    pluginv2.StreamKindOriginal,
		SizeBytes:     int64(info.FileSize),
		ContentType:   detectMimeType(info.FileName),
	}, nil
}

// -----------------------------------------------------------------------------
// TransferPlugin ("transfer")
// -----------------------------------------------------------------------------

func (p *pan115Plugin) SubmitTransfer(ctx context.Context, req pluginv2.SubmitTransferRequest) (*pluginv2.SubmitTransferResponse, error) {
	backend, rootConfig, _, _, err := p.authedSnapshot()
	if err != nil {
		return nil, err
	}

	link := strings.TrimSpace(req.ResourceToken)
	if link == "" {
		return nil, status.Error(codes.InvalidArgument, "resource_token 不能为空")
	}

	p.mu.RLock()
	offlineDirConfig := p.offlineDirConfig
	p.mu.RUnlock()

	rawTarget := strings.TrimSpace(req.TargetDir)
	if rawTarget == "" {
		rawTarget = offlineDirConfig
	}

	saveDirCID := ""
	if rawTarget != "" && rawTarget != "0" && rawTarget != "/" {
		if isDigits(rawTarget) {
			saveDirCID = rawTarget
		} else {
			rootCID, rErr := p.resolveRootCID(ctx, backend, rootConfig)
			if rErr != nil {
				return nil, rErr
			}
			resolved, rErr := p.resolveTargetPathCID(ctx, backend, rootConfig, rootCID, rawTarget)
			if rErr != nil {
				return nil, rErr
			}
			saveDirCID = resolved
		}
	}

	hashes, err := backend.AddOfflineTaskURIs([]string{link}, saveDirCID)
	transferID := ""
	if err != nil {
		if errors.Is(err, driver.ErrOfflineTaskExisted) {
			transferID = p.findExistingOfflineTaskID(backend, link)
		}
		if transferID == "" {
			return nil, p.classify115Err("提交 115 离线任务失败", err)
		}
	} else if len(hashes) > 0 {
		transferID = strings.TrimSpace(hashes[0])
	}
	if transferID == "" {
		return nil, status.Error(codes.Internal, "115 未返回离线任务 ID")
	}

	targetProvider := strings.TrimSpace(req.TargetProviderID)
	if targetProvider == "" {
		targetProvider = pluginIDPan115
	}

	p.mu.Lock()
	p.transfers[transferID] = &transferRecord{
		WorkID:           strings.TrimSpace(req.WorkID),
		TargetProviderID: targetProvider,
		TargetDir:        saveDirCID,
		Title:            strings.TrimSpace(req.Title),
		SubmittedAt:      p.now(),
	}
	p.mu.Unlock()

	return &pluginv2.SubmitTransferResponse{
		TransferID: transferID,
		State:      pluginv2.TransferStateQueued,
		Message:    "离线任务已提交",
	}, nil
}

func (p *pan115Plugin) GetTransferStatus(ctx context.Context, req pluginv2.GetTransferStatusRequest) (*pluginv2.GetTransferStatusResponse, error) {
	backend, _, _, _, err := p.authedSnapshot()
	if err != nil {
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
		targetProvider = pluginIDPan115
	}

	var matched *driver.OfflineTask
	const maxPages int64 = 10
	for page := int64(1); page <= maxPages; page++ {
		resp, lErr := backend.ListOfflineTask(page)
		if lErr != nil {
			return nil, p.classify115Err("查询 115 离线任务状态失败", lErr)
		}
		for _, task := range resp.Tasks {
			if task == nil {
				continue
			}
			if strings.EqualFold(strings.TrimSpace(task.InfoHash), transferID) {
				matched = task
				break
			}
		}
		if matched != nil || page >= resp.PageCount || len(resp.Tasks) == 0 {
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

	state := mapTransferState(matched.Status)
	if rec.Canceled && state != pluginv2.TransferStateCompleted {
		state = pluginv2.TransferStateCanceled
	}
	pct := matched.Percent
	if state == pluginv2.TransferStateCompleted && pct < 100 {
		pct = 100
	}

	out := &pluginv2.GetTransferStatusResponse{
		TransferID:       transferID,
		WorkID:           rec.WorkID,
		State:            state,
		ProgressPct:      pct,
		Message:          matched.GetStatus(),
		TargetProviderID: targetProvider,
	}

	if state == pluginv2.TransferStateCompleted {
		primaryRef, artifacts := resolveCompletedTransferArtifacts(ctx, backend, matched)
		out.RemoteRef = primaryRef
		out.Artifacts = artifacts
	} else if state == pluginv2.TransferStateFailed {
		out.ErrorCode = "transfer_failed"
	}

	return out, nil
}

func (p *pan115Plugin) CancelTransfer(_ context.Context, req pluginv2.CancelTransferRequest) (*pluginv2.CancelTransferResponse, error) {
	backend, _, _, _, err := p.authedSnapshot()
	if err != nil {
		return nil, err
	}

	transferID := strings.TrimSpace(req.TransferID)
	if transferID == "" {
		return nil, status.Error(codes.InvalidArgument, "transfer_id 不能为空")
	}

	if err := backend.DeleteOfflineTasks([]string{transferID}, false); err != nil {
		return nil, p.classify115Err("取消 115 离线任务失败", err)
	}

	p.mu.Lock()
	if rec, ok := p.transfers[transferID]; ok && rec != nil {
		rec.Canceled = true
	} else {
		p.transfers[transferID] = &transferRecord{
			TargetProviderID: pluginIDPan115,
			SubmittedAt:      p.now(),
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

// -----------------------------------------------------------------------------
// Internal Helpers
// -----------------------------------------------------------------------------

func (p *pan115Plugin) authedSnapshot() (pan115Backend, string, string, string, error) {
	p.mu.RLock()
	backend := p.backend
	cookie := p.cookie
	rootConfig := p.rootConfig
	ua := p.userAgent
	mode := p.mode
	p.mu.RUnlock()

	if cookie == "" || backend == nil {
		return nil, "", "", "", status.Error(codes.Unauthenticated, "尚未登录 115 网盘，请先扫码登录或配置 Cookie")
	}
	if rootConfig == "" {
		rootConfig = "/"
	}
	if ua == "" {
		ua = defaultUA
	}
	if mode != pluginv2.DeliveryModeRedirect {
		mode = pluginv2.DeliveryModeProxy
	}
	return backend, rootConfig, ua, mode, nil
}

func cidCacheKey(rootCID, normPath string) string {
	return rootCID + ":" + normPath
}

func normalizeDirConfig(raw, defaultVal string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return defaultVal
	}
	if isDigits(trimmed) {
		return trimmed
	}
	return normalizeRemotePath(trimmed)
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

func (p *pan115Plugin) resolveRootCID(ctx context.Context, backend pan115Backend, rootConfig string) (string, error) {
	if rootConfig == "" || rootConfig == "/" || rootConfig == "0" {
		return "0", nil
	}
	if isDigits(rootConfig) {
		return rootConfig, nil
	}
	return p.resolveDirCID(ctx, backend, "0", rootConfig)
}

func (p *pan115Plugin) resolveTargetPathCID(ctx context.Context, backend pan115Backend, rootConfig, rootCID, rawTarget string) (string, error) {
	trimmed := strings.TrimSpace(rawTarget)
	if trimmed == "" || trimmed == "0" || trimmed == "/" {
		return "", nil
	}
	if isDigits(trimmed) {
		return trimmed, nil
	}
	normTarget := normalizeRemotePath(trimmed)
	if normTarget == "/" {
		return "", nil
	}
	if rootCID == "" || rootCID == "0" {
		return p.resolveDirCID(ctx, backend, "0", normTarget)
	}
	if strings.HasPrefix(rootConfig, "/") && rootConfig != "/" {
		normRoot := normalizeRemotePath(rootConfig)
		if normTarget == normRoot {
			return rootCID, nil
		}
		if strings.HasPrefix(normTarget, normRoot+"/") {
			rel := normalizeRemotePath(strings.TrimPrefix(normTarget, normRoot))
			return p.resolveDirCID(ctx, backend, rootCID, rel)
		}
	}
	cid, err := p.resolveDirCID(ctx, backend, rootCID, normTarget)
	if err == nil || status.Code(err) != codes.NotFound {
		return cid, err
	}
	return p.resolveDirCID(ctx, backend, "0", normTarget)
}

func (p *pan115Plugin) resolveDirCID(ctx context.Context, backend pan115Backend, rootCID, dirPath string) (string, error) {
	normPath := normalizeRemotePath(dirPath)
	if rootCID == "" {
		rootCID = "0"
	}
	if normPath == "/" {
		return rootCID, nil
	}

	now := p.now()
	p.mu.RLock()
	if cached, ok := p.cidCache[cidCacheKey(rootCID, normPath)]; ok && now.Before(cached.expiresAt) && cached.cid != "" {
		p.mu.RUnlock()
		return cached.cid, nil
	}
	p.mu.RUnlock()

	// When mounting from 115 root ("0"), try direct path-to-CID lookup first.
	if rootCID == "0" {
		cid, err := backend.DirName2CID(normPath)
		if err == nil && cid != "" && cid != "0" {
			p.mu.Lock()
			p.cidCache[cidCacheKey(rootCID, normPath)] = cidCacheEntry{cid: cid, expiresAt: now.Add(cidCacheTTL)}
			p.mu.Unlock()
			return cid, nil
		}
		if err != nil && (isRateLimitErr(err) || isAuthErr(err)) {
			return "", p.classify115Err(fmt.Sprintf("解析目录 %q 失败", normPath), err)
		}
	}

	// Segment walk from rootCID (supports non-zero root_cid and mock backends without DirName2CID).
	curCID := rootCID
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
		cached, ok := p.cidCache[cidCacheKey(rootCID, nextPath)]
		p.mu.RUnlock()
		if ok && now.Before(cached.expiresAt) && cached.cid != "" {
			curCID = cached.cid
			curPath = nextPath
			continue
		}

		entries, err := backend.List(curCID)
		if err != nil {
			return "", p.classify115Err(fmt.Sprintf("定位目录 %q 失败", normPath), err)
		}
		matchedCID := ""
		p.mu.Lock()
		for _, f := range entries {
			if !f.IsDirectory {
				continue
			}
			childCID := strings.TrimSpace(f.FileID)
			if childCID == "" {
				continue
			}
			p.cidCache[cidCacheKey(rootCID, path.Join(curPath, f.Name))] = cidCacheEntry{
				cid:       childCID,
				expiresAt: now.Add(cidCacheTTL),
			}
			if f.Name == seg {
				matchedCID = childCID
			}
		}
		p.mu.Unlock()

		if matchedCID == "" {
			return "", status.Errorf(codes.NotFound, "未找到 115 目录: %s", normPath)
		}
		curCID = matchedCID
		curPath = nextPath
	}
	return curCID, nil
}

func (p *pan115Plugin) resolvePickCode(backend pan115Backend, rawRef string) (string, error) {
	cleaned := strings.TrimSpace(strings.TrimLeft(rawRef, "/"))
	if cleaned == "" {
		return "", status.Error(codes.InvalidArgument, "remote_ref 不能为空")
	}
	if idx := strings.IndexByte(cleaned, '/'); idx > 0 {
		cleaned = cleaned[:idx]
	}
	if isDigits(cleaned) {
		file, err := backend.GetFile(cleaned)
		if err != nil {
			return "", p.classify115Err(fmt.Sprintf("查询文件 %s 失败", cleaned), err)
		}
		if file != nil && strings.TrimSpace(file.PickCode) != "" {
			return strings.TrimSpace(file.PickCode), nil
		}
	}
	return cleaned, nil
}

func (p *pan115Plugin) crawlTree(
	ctx context.Context,
	backend pan115Backend,
	rootPath string,
	rootCID string,
	maxDepth int,
) (map[string][]pluginv2.StorageEntry, map[string]pluginv2.StorageEntry, map[string]string, error) {
	type queueItem struct {
		path  string
		cid   string
		depth int
	}

	dirs := make(map[string][]pluginv2.StorageEntry)
	files := make(map[string]pluginv2.StorageEntry)
	cids := make(map[string]string)
	visited := map[string]bool{rootPath: true}
	queue := []queueItem{{path: rootPath, cid: rootCID, depth: 0}}

	for len(queue) > 0 {
		if ctx.Err() != nil {
			return nil, nil, nil, status.FromContextError(ctx.Err()).Err()
		}
		cur := queue[0]
		queue = queue[1:]

		listed, err := backend.List(cur.cid)
		if err != nil {
			return nil, nil, nil, p.classify115Err(fmt.Sprintf("扫描目录 %q 失败", cur.path), err)
		}
		cids[cur.path] = cur.cid

		dirEntries := make([]pluginv2.StorageEntry, 0, len(listed))
		for _, f := range listed {
			entry := fileToStorageEntry(cur.path, f)
			dirEntries = append(dirEntries, entry)
			if entry.IsDir {
				if cur.depth < maxDepth && entry.RemoteRef != "" {
					childPath := path.Join(cur.path, entry.Name)
					if !visited[childPath] {
						visited[childPath] = true
						queue = append(queue, queueItem{
							path:  childPath,
							cid:   entry.RemoteRef,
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
	return dirs, files, cids, nil
}

func (p *pan115Plugin) collectBaselineLocked(rootPath string) map[string]pluginv2.StorageEntry {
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

func (p *pan115Plugin) replaceListedSubtreeLocked(
	rootPath string,
	rootConfig string,
	rootCID string,
	currentDirs map[string][]pluginv2.StorageEntry,
	currentCIDs map[string]string,
	now time.Time,
) {
	for dirPath := range p.listedDirs {
		if pathWithinRoot(dirPath, rootPath) {
			delete(p.listedDirs, dirPath)
		}
	}
	for dirPath := range p.dirCIDs {
		if pathWithinRoot(dirPath, rootPath) {
			delete(p.dirCIDs, dirPath)
		}
	}
	for dirPath, entries := range currentDirs {
		p.listedDirs[dirPath] = append([]pluginv2.StorageEntry(nil), entries...)
	}
	for dirPath, cid := range currentCIDs {
		p.dirCIDs[dirPath] = cid
		p.cidCache[cidCacheKey(rootCID, relativeToRootPath(rootConfig, dirPath))] = cidCacheEntry{cid: cid, expiresAt: now.Add(cidCacheTTL)}
	}
}

func (p *pan115Plugin) issueWatchCursorLocked(rootPath string, pending []pluginv2.StorageChange) string {
	now := p.now()
	if len(p.watchCursors) > 64 {
		for k, v := range p.watchCursors {
			if now.Sub(v.createdAt) > 2*time.Hour {
				delete(p.watchCursors, k)
			}
		}
	}
	p.cursorSeq++
	id := fmt.Sprintf("115c-%d-%d", now.Unix(), p.cursorSeq)
	p.watchCursors[id] = watchCursorState{
		rootPath:  rootPath,
		pending:   pending,
		createdAt: now,
	}
	return id
}

func (p *pan115Plugin) consumeWatchPendingLocked(rootPath string, changes []pluginv2.StorageChange, limit int) ([]pluginv2.StorageChange, string, bool) {
	if limit > 0 && len(changes) > limit {
		batch := append([]pluginv2.StorageChange(nil), changes[:limit]...)
		rem := append([]pluginv2.StorageChange(nil), changes[limit:]...)
		nextCursor := p.issueWatchCursorLocked(rootPath, rem)
		return batch, nextCursor, true
	}
	nextCursor := p.issueWatchCursorLocked(rootPath, nil)
	return changes, nextCursor, false
}

func (p *pan115Plugin) findExistingOfflineTaskID(backend pan115Backend, link string) string {
	if btih := extractMagnetBTIH(link); btih != "" {
		return btih
	}
	resp, err := backend.ListOfflineTask(1)
	if err != nil {
		return ""
	}
	trimmedLink := strings.TrimSpace(link)
	for _, t := range resp.Tasks {
		if t == nil {
			continue
		}
		if strings.TrimSpace(t.Url) == trimmedLink && strings.TrimSpace(t.InfoHash) != "" {
			return strings.TrimSpace(t.InfoHash)
		}
	}
	return ""
}

func resolveCompletedTransferArtifacts(ctx context.Context, backend pan115Backend, task *driver.OfflineTask) (string, []pluginv2.BoundArtifact) {
	if task == nil {
		return "", nil
	}
	candidateID := strings.TrimSpace(task.FileId)
	if candidateID == "" {
		candidateID = strings.TrimSpace(task.DelFileId)
	}
	if candidateID == "" {
		return "", nil
	}

	file, err := backend.GetFile(candidateID)
	if err == nil && file != nil && !file.IsDirectory && strings.TrimSpace(file.FileID) != "" {
		ref := pickCodeOrID(*file)
		if ref == "" {
			ref = candidateID
		}
		return ref, []pluginv2.BoundArtifact{{
			RemoteRef:   ref,
			Name:        file.Name,
			SizeBytes:   file.Size,
			TechProfile: &pluginv2.TechProfile{SizeBytes: file.Size},
		}}
	}

	dirCID := candidateID
	if err == nil && file != nil && file.IsDirectory && strings.TrimSpace(file.FileID) != "" {
		dirCID = strings.TrimSpace(file.FileID)
	}

	collected := collectTransferFiles(ctx, backend, dirCID, "/", maxTransferDepth, maxTransferFiles)
	if len(collected) == 0 {
		if err == nil && file != nil {
			if ref := pickCodeOrID(*file); ref != "" {
				return ref, []pluginv2.BoundArtifact{{
					RemoteRef:   ref,
					Name:        file.Name,
					SizeBytes:   file.Size,
					TechProfile: &pluginv2.TechProfile{SizeBytes: file.Size},
				}}
			}
		}
		return candidateID, nil
	}

	videos := make([]pluginv2.BoundArtifact, 0, len(collected))
	for _, a := range collected {
		if isVideoFile(a.Name) {
			videos = append(videos, a)
		}
	}
	selected := collected
	if len(videos) > 0 {
		selected = videos
	}

	primaryRef := selected[0].RemoteRef
	largestSize := selected[0].SizeBytes
	for _, a := range selected[1:] {
		if a.SizeBytes > largestSize {
			largestSize = a.SizeBytes
			primaryRef = a.RemoteRef
		}
	}
	return primaryRef, selected
}

func collectTransferFiles(
	ctx context.Context,
	backend pan115Backend,
	rootCID string,
	rootPath string,
	maxDepth int,
	maxFiles int,
) []pluginv2.BoundArtifact {
	type qItem struct {
		cid   string
		path  string
		depth int
	}
	queue := []qItem{{cid: rootCID, path: rootPath, depth: 0}}
	visited := map[string]bool{rootCID: true}
	var out []pluginv2.BoundArtifact

	for len(queue) > 0 && len(out) < maxFiles {
		if ctx.Err() != nil {
			break
		}
		cur := queue[0]
		queue = queue[1:]

		listed, err := backend.List(cur.cid)
		if err != nil {
			continue
		}
		for _, f := range listed {
			if f.IsDirectory {
				cid := strings.TrimSpace(f.FileID)
				if cur.depth < maxDepth && cid != "" && !visited[cid] {
					visited[cid] = true
					queue = append(queue, qItem{
						cid:   cid,
						path:  path.Join(cur.path, f.Name),
						depth: cur.depth + 1,
					})
				}
				continue
			}
			ref := pickCodeOrID(f)
			if ref == "" {
				continue
			}
			out = append(out, pluginv2.BoundArtifact{
				RemoteRef:   ref,
				Path:        cur.path,
				Name:        f.Name,
				SizeBytes:   f.Size,
				TechProfile: &pluginv2.TechProfile{SizeBytes: f.Size},
			})
			if len(out) >= maxFiles {
				break
			}
		}
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].Path != out[j].Path {
			return out[i].Path < out[j].Path
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out
}

func (p *pan115Plugin) classify115Err(prefix string, err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	if isRateLimitErr(err) {
		now := p.now()
		p.mu.Lock()
		p.rateLimitResetUnix = now.Unix() + rateLimitCoolSec
		p.healthCache = healthCacheState{}
		p.mu.Unlock()
		return status.Error(codes.ResourceExhausted, "115 风控限流，请稍后重试")
	}
	if isAuthErr(err) {
		now := p.now()
		p.mu.Lock()
		p.healthCache = healthCacheState{
			message:   "auth_expired",
			expiresAt: now.Add(healthCheckTTL),
		}
		p.mu.Unlock()
		return status.Error(codes.Unauthenticated, "115 登录状态已失效，请重新扫码登录")
	}
	if isNotFoundErr(err) {
		return status.Errorf(codes.NotFound, "%s: 目标不存在或已删除", prefix)
	}
	return status.Errorf(codes.Unavailable, "%s: %v", prefix, sanitizeErr(err))
}

func isRateLimitErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, needle := range []string{"429", "too many", "rate limit", "限流", "风控", "频繁", "异常操作", "滑动验证"} {
		if strings.Contains(msg, needle) {
			return true
		}
	}
	return false
}

func isAuthErr(err error) bool {
	if err == nil {
		return false
	}
	for _, target := range []error{
		driver.ErrNotLogin,
		driver.ErrBadCookie,
		driver.ErrCredentialInvalid,
		driver.ErrDoesLoggedOut,
		driver.ErrSessionExited,
	} {
		if errors.Is(err, target) {
			return true
		}
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "not login") || strings.Contains(msg, "bad cookie") || strings.Contains(msg, "kicked out")
}

func isNotFoundErr(err error) bool {
	if err == nil {
		return false
	}
	for _, target := range []error{
		driver.ErrNotExist,
		driver.ErrDownloadFileNotExistOrHasDeleted,
		driver.ErrPickCodeNotExist,
		driver.ErrPickCodeIsNotExistOrHasDeleted,
	} {
		if errors.Is(err, target) {
			return true
		}
	}
	return false
}

func sanitizeErr(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	// Strip URL query strings or cookie-like fragments to avoid leaking secrets in logs/errors.
	if idx := strings.Index(msg, "UID="); idx >= 0 {
		msg = msg[:idx] + "[redacted]"
	}
	if idx := strings.Index(msg, "SEID="); idx >= 0 {
		msg = msg[:idx] + "[redacted]"
	}
	if idx := strings.Index(msg, "https://"); idx >= 0 {
		if q := strings.Index(msg[idx:], "?"); q > 0 {
			msg = msg[:idx+q] + "?[redacted]"
		}
	}
	return msg
}

func fileToStorageEntry(dirPath string, f driver.File) pluginv2.StorageEntry {
	ref := pickCodeOrID(f)
	if f.IsDirectory {
		ref = strings.TrimSpace(f.FileID)
	}
	modUnix := f.UpdateTime.Unix()
	if modUnix <= 0 {
		modUnix = f.CreateTime.Unix()
	}
	if modUnix < 0 {
		modUnix = 0
	}
	entry := pluginv2.StorageEntry{
		RemoteRef:    ref,
		Path:         dirPath,
		Name:         f.Name,
		IsDir:        f.IsDirectory,
		SizeBytes:    f.Size,
		ModifiedUnix: modUnix,
	}
	if !f.IsDirectory {
		entry.SHA1 = strings.TrimSpace(f.Sha1)
		entry.MimeType = detectMimeType(f.Name)
	}
	return entry
}

func pickCodeOrID(f driver.File) string {
	if pc := strings.TrimSpace(f.PickCode); pc != "" {
		return pc
	}
	return strings.TrimSpace(f.FileID)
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

func isDigits(s string) bool {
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

func normalizeQRLoginApp(raw string) driver.LoginApp {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(driver.LoginAppAndroid):
		return driver.LoginAppAndroid
	case string(driver.LoginAppIOS):
		return driver.LoginAppIOS
	case string(driver.LoginAppTV):
		return driver.LoginAppTV
	case string(driver.LoginAppAlipayMini):
		return driver.LoginAppAlipayMini
	case string(driver.LoginAppWechatMini):
		return driver.LoginAppWechatMini
	case string(driver.LoginQAppAndroid):
		return driver.LoginQAppAndroid
	default:
		return driver.LoginAppWeb
	}
}

func normalizePan115Cookie(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = strings.NewReplacer("\r", "", "\n", " ").Replace(s)
	s = strings.TrimSpace(s)
	if len(s) >= 2 && ((s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'')) {
		s = strings.TrimSpace(s[1 : len(s)-1])
	}
	if len(s) >= 7 && strings.EqualFold(s[:7], "cookie:") {
		s = strings.TrimSpace(s[7:])
	}

	var uid, cid, seid, kid string
	for _, item := range strings.Split(s, ";") {
		part := strings.TrimSpace(item)
		if part == "" {
			continue
		}
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		key := strings.ToUpper(strings.TrimSpace(k))
		val := strings.TrimSpace(v)
		switch key {
		case "UID":
			uid = val
		case "CID":
			cid = val
		case "SEID":
			seid = val
		case "KID":
			kid = val
		}
	}
	if uid != "" && cid != "" && seid != "" {
		parts := []string{"UID=" + uid, "CID=" + cid, "SEID=" + seid}
		if kid != "" {
			parts = append(parts, "KID="+kid)
		}
		return strings.Join(parts, "; ")
	}
	return s
}

func formatCredentialCookie(cr *driver.Credential) string {
	if cr == nil {
		return ""
	}
	uid := strings.TrimSpace(cr.UID)
	cid := strings.TrimSpace(cr.CID)
	seid := strings.TrimSpace(cr.SEID)
	kid := strings.TrimSpace(cr.KID)
	if uid == "" || cid == "" || seid == "" {
		return ""
	}
	parts := []string{
		"UID=" + uid,
		"CID=" + cid,
		"SEID=" + seid,
	}
	if kid != "" {
		parts = append(parts, "KID="+kid)
	}
	return strings.Join(parts, "; ")
}

func mapTransferState(s int) string {
	switch s {
	case 0:
		return pluginv2.TransferStateQueued
	case 1:
		return pluginv2.TransferStateRunning
	case 2:
		return pluginv2.TransferStateCompleted
	case -1:
		return pluginv2.TransferStateFailed
	default:
		return pluginv2.TransferStateRunning
	}
}

func parseDownloadURLExpiry(rawURL string, nowUnix int64) int64 {
	u, err := url.Parse(rawURL)
	if err != nil {
		return 0
	}
	rawT := strings.TrimSpace(u.Query().Get("t"))
	if rawT == "" {
		return 0
	}
	ts, err := strconv.ParseInt(rawT, 10, 64)
	if err != nil || ts <= nowUnix {
		return 0
	}
	return ts
}

var btihHexRe = regexp.MustCompile(`(?i)xt=urn:btih:([a-f0-9]{40})`)

func extractMagnetBTIH(link string) string {
	m := btihHexRe.FindStringSubmatch(link)
	if len(m) != 2 {
		return ""
	}
	raw := strings.ToLower(m[1])
	if _, err := hex.DecodeString(raw); err != nil {
		return ""
	}
	return raw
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

func isVideoFile(name string) bool {
	ct := detectMimeType(name)
	if strings.HasPrefix(ct, "video/") {
		return true
	}
	ext := strings.ToLower(path.Ext(strings.TrimSpace(name)))
	return ext == ".rmvb" || ext == ".iso"
}

func main() {
	if err := pluginv2.Serve(pan115Manifest(), newPan115Plugin()); err != nil {
		log.Printf("pan115-plugin exit error: %v", err)
		os.Exit(1)
	}
}
