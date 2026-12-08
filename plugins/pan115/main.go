//go:build linux

package main

import (
	"context"
	"encoding/base64"
	"fmt"
	"log"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/SheltonZhu/115driver/pkg/driver"

	"github.com/wenfer/YiJie-plugins/sdk/plugin"
)

var pan115Manifest = plugin.Manifest{
	ID:              "pan115-storage",
	Name:            "115网盘插件",
	Version:         "0.2.0",
	ContractVersion: "1.2",
	Entrypoint:      "pan115-plugin",
	Description:     "基于 115driver 的 115 网盘示例插件：支持扫码自动登录、L1 目录浏览/STRM生成与直链播放，以及 L2 网盘搜索、离线下载与任务状态查询。",
	Capabilities: []string{
		"L1.ListDir",
		"L1.GetPlayURL",
		"L2.Search",
		"L2.AddOffline",
		"L2.TaskStatus",
		"Auth.QRCode",
	},
	ConfigSchema: []plugin.ConfigField{
		{
			Key:         "cookie",
			Label:       "115 登录 Cookie",
			Type:        "secret",
			Required:    true,
			AuthMethod:  "qrcode",
			Description: "支持点击右侧「扫码自动获取」，或手动填写包含 UID/CID/SEID/KID 的 Cookie",
		},
		{
			Key:         "root_path",
			Label:       "默认根目录",
			Type:        "remote_dir",
			Required:    false,
			Default:     "/",
			Description: "默认云端根目录路径（/ 表示网盘根目录）",
		},
		{
			Key:         "offline_dir",
			Label:       "离线默认目录",
			Type:        "remote_dir",
			Required:    false,
			Default:     "/",
			Description: "离线下载默认保存目录（未单独指定目录时使用）",
		},
		{
			Key:         "user_agent",
			Label:       "User-Agent",
			Type:        "string",
			Required:    false,
			Default:     driver.UA115Browser,
			Description: "请求 API 与直链播放使用的 User-Agent",
		},
		{
			Key:         "mode",
			Label:       "播放模式",
			Type:        "select",
			Required:    false,
			Default:     "proxy",
			Options:     []string{"proxy", "redirect"},
			Description: "proxy：服务端代理并透传 User-Agent（推荐）；redirect：302 重定向",
		},
		{
			Key:         "ttl_sec",
			Label:       "直链缓存秒数",
			Type:        "number",
			Required:    false,
			Default:     "300",
			Description: "直链缓存参考有效秒数（最小 30）",
		},
	},
	Permissions: plugin.Permissions{
		NetworkDomains: []string{
			"*.115.com",
			"115.com",
			"*.115cdn.com",
			"115cdn.com",
			"*.115cdn.net",
		},
	},
	Sandbox: &plugin.SandboxMeta{
		RequireOutboundProxy: true,
	},
}

type pan115Client interface {
	CookieCheck() error
	DirName2CID(dir string) (*driver.APIGetDirIDResp, error)
	ListPage(dirID string, offset, limit int64, opts ...driver.ListOption) (*[]driver.File, error)
	GetFile(fileID string) (*driver.File, error)
	DownloadWithUA(pickCode, ua string) (*driver.DownloadInfo, error)
	Search(opts *driver.SearchOption) (*driver.SearchResult, error)
	AddOfflineTaskURIs(uris []string, saveDirID string, opts ...driver.OfflineOption) ([]string, error)
	ListOfflineTask(page int64) (driver.OfflineTaskResp, error)
	QRCodeStart() (*driver.QRCodeSession, error)
	QRCodeStatus(s *driver.QRCodeSession) (*driver.QRCodeStatus, error)
	QRCodeLoginWithApp(s *driver.QRCodeSession, app driver.LoginApp) (*driver.Credential, error)
}

type qrSessionEntry struct {
	session   *driver.QRCodeSession
	app       driver.LoginApp
	ua        string
	createdAt time.Time
}

type pan115Adapter struct {
	mu            sync.RWMutex
	cookie        string
	rootPath      string
	offlineDir    string
	userAgent     string
	mode          string
	ttlSec        int64
	client        pan115Client
	qrSessions    map[string]qrSessionEntry
	httpFactory   func(timeout ...time.Duration) *http.Client
	clientFactory func(httpCli *http.Client, ua string, cr *driver.Credential) pan115Client
}

func newPan115Adapter() *pan115Adapter {
	return &pan115Adapter{
		rootPath:    "/",
		offlineDir:  "/",
		userAgent:   driver.UA115Browser,
		mode:        "proxy",
		ttlSec:      300,
		qrSessions:  make(map[string]qrSessionEntry),
		httpFactory: plugin.HTTPClient,
	}
}

func (a *pan115Adapter) Configure(_ context.Context, cfg map[string]string) error {
	cookie := strings.TrimSpace(cfg["cookie"])

	rootPath := cleanLogicalPath(cfg["root_path"])
	offlineDir := strings.TrimSpace(cfg["offline_dir"])
	if offlineDir == "" {
		offlineDir = rootPath
	} else {
		offlineDir = cleanLogicalPath(offlineDir)
	}

	ua := strings.TrimSpace(cfg["user_agent"])
	if ua == "" {
		ua = driver.UA115Browser
	}

	mode := strings.ToLower(strings.TrimSpace(cfg["mode"]))
	if mode != "redirect" {
		mode = "proxy"
	}

	ttlSec := int64(300)
	if rawTTL := strings.TrimSpace(cfg["ttl_sec"]); rawTTL != "" {
		if parsed, err := strconv.ParseInt(rawTTL, 10, 64); err == nil && parsed > 0 {
			ttlSec = parsed
		}
	}
	if ttlSec < 30 {
		ttlSec = 30
	}

	var cli pan115Client
	if cookie != "" {
		built, err := a.buildClient(cookie, ua)
		if err != nil {
			return err
		}
		cli = built
	}

	a.mu.Lock()
	a.cookie = cookie
	a.rootPath = rootPath
	a.offlineDir = offlineDir
	a.userAgent = ua
	a.mode = mode
	a.ttlSec = ttlSec
	a.client = cli
	a.mu.Unlock()
	return nil
}

func (a *pan115Adapter) newDriverClient(ua string, cr *driver.Credential) pan115Client {
	factory := a.httpFactory
	if factory == nil {
		factory = plugin.HTTPClient
	}
	httpCli := factory(30 * time.Second)
	if a.clientFactory != nil {
		return a.clientFactory(httpCli, ua, cr)
	}

	cli := driver.New(driver.WithClient(httpCli), driver.UA(ua))
	if cr != nil {
		cli.ImportCredential(cr)
		if parts := strings.SplitN(strings.TrimSpace(cr.UID), "_", 2); len(parts) > 0 {
			if uid, err := strconv.ParseInt(parts[0], 10, 64); err == nil && uid > 0 {
				cli.UserID = uid
			}
		}
	}
	return cli
}

func (a *pan115Adapter) buildClient(cookie, ua string) (pan115Client, error) {
	if err := plugin.CheckNetworkPermission(pan115Manifest.Permissions, driver.ApiFileList); err != nil {
		return nil, fmt.Errorf("网络权限校验失败: %w", err)
	}
	cr := &driver.Credential{}
	if err := cr.FromCookie(cookie); err != nil {
		return nil, fmt.Errorf("解析 115 Cookie 失败（需包含 UID/CID/SEID）: %w", err)
	}
	return a.newDriverClient(ua, cr), nil
}

func (a *pan115Adapter) snapshot() (pan115Client, string, string, string, string, int64, error) {
	a.mu.RLock()
	cli := a.client
	rootPath := a.rootPath
	offlineDir := a.offlineDir
	ua := a.userAgent
	mode := a.mode
	ttlSec := a.ttlSec
	a.mu.RUnlock()
	if cli == nil {
		return nil, "", "", "", "", 0, fmt.Errorf("尚未配置 115 Cookie，请在插件配置中扫码获取或手动填写")
	}
	return cli, rootPath, offlineDir, ua, mode, ttlSec, nil
}

func (a *pan115Adapter) Health(_ context.Context) (bool, string) {
	cli, _, _, _, _, _, err := a.snapshot()
	if err != nil {
		return false, err.Error()
	}
	if err := plugin.CheckNetworkPermission(pan115Manifest.Permissions, driver.ApiStatusCheck); err != nil {
		return false, err.Error()
	}
	if err := cli.CookieCheck(); err != nil {
		return false, fmt.Sprintf("115 Cookie 校验失败: %v", err)
	}
	return true, "ok"
}

func (a *pan115Adapter) ListDir(_ context.Context, req plugin.ListDirRequest) (*plugin.ListDirResponse, error) {
	cli, rootPath, _, _, _, _, err := a.snapshot()
	if err != nil {
		return nil, err
	}
	if err := plugin.CheckNetworkPermission(pan115Manifest.Permissions, driver.ApiFileList); err != nil {
		return nil, err
	}

	targetPath := strings.TrimSpace(req.Path)
	if targetPath == "" {
		targetPath = rootPath
	} else if !strings.HasPrefix(targetPath, "/") && !isDigits(targetPath) {
		targetPath = joinLogicalPath(rootPath, targetPath)
	}
	cid, err := resolveDirCID(cli, targetPath)
	if err != nil {
		return nil, err
	}

	offset := int64(0)
	if strings.TrimSpace(req.Cursor) != "" {
		parsed, err := strconv.ParseInt(strings.TrimSpace(req.Cursor), 10, 64)
		if err != nil || parsed < 0 {
			return nil, fmt.Errorf("无效的分页 cursor: %q", req.Cursor)
		}
		offset = parsed
	}

	limit := int64(req.PageSize)
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}

	filesPtr, err := cli.ListPage(cid, offset, limit)
	if err != nil {
		return nil, fmt.Errorf("列举 115 目录失败 (cid=%s): %w", cid, err)
	}

	entries := make([]plugin.DirEntry, 0)
	if filesPtr != nil {
		for _, f := range *filesPtr {
			entryID := strings.TrimSpace(f.PickCode)
			if f.IsDirectory || entryID == "" {
				entryID = strings.TrimSpace(f.FileID)
			}
			modUnix := f.UpdateTime.Unix()
			if modUnix <= 0 {
				modUnix = f.CreateTime.Unix()
			}
			entries = append(entries, plugin.DirEntry{
				FileID:       entryID,
				Name:         f.Name,
				IsDir:        f.IsDirectory,
				SizeBytes:    f.Size,
				ModifiedUnix: modUnix,
			})
		}
	}

	hasMore := int64(len(entries)) == limit
	nextCursor := ""
	if hasMore {
		nextCursor = strconv.FormatInt(offset+int64(len(entries)), 10)
	}

	return &plugin.ListDirResponse{
		Entries:    entries,
		NextCursor: nextCursor,
		HasMore:    hasMore,
	}, nil
}

func (a *pan115Adapter) GetPlayURL(_ context.Context, req plugin.GetPlayURLRequest) (*plugin.GetPlayURLResponse, error) {
	cli, _, _, ua, mode, ttlSec, err := a.snapshot()
	if err != nil {
		return nil, err
	}
	if err := plugin.CheckNetworkPermission(pan115Manifest.Permissions, driver.ApiDownloadGetUrl); err != nil {
		return nil, err
	}

	pickCode, err := resolvePickCode(cli, req.FileID)
	if err != nil {
		return nil, err
	}

	info, err := cli.DownloadWithUA(pickCode, ua)
	if err != nil {
		return nil, fmt.Errorf("获取 115 直链失败 (pickcode=%s): %w", pickCode, err)
	}
	playURL := strings.TrimSpace(info.Url.Url)
	if playURL == "" {
		return nil, fmt.Errorf("115 返回的播放直链为空 (pickcode=%s)", pickCode)
	}

	headers := map[string]string{
		"User-Agent": ua,
	}
	for k, vals := range info.Header {
		if len(vals) == 0 {
			continue
		}
		if strings.EqualFold(k, "Cookie") || strings.EqualFold(k, "User-Agent") {
			headers[k] = strings.Join(vals, "; ")
		}
	}

	return &plugin.GetPlayURLResponse{
		URL:           playURL,
		ExpiresAtUnix: time.Now().Add(time.Duration(ttlSec) * time.Second).Unix(),
		Headers:       headers,
		Mode:          mode,
		Kind:          "original",
	}, nil
}

func (a *pan115Adapter) Search(_ context.Context, req plugin.SearchRequest) (*plugin.SearchResponse, error) {
	cli, rootPath, _, _, _, _, err := a.snapshot()
	if err != nil {
		return nil, err
	}
	if err := plugin.CheckNetworkPermission(pan115Manifest.Permissions, driver.ApiFileSearch); err != nil {
		return nil, err
	}

	keyword := strings.TrimSpace(req.Keyword)
	if keyword == "" {
		return &plugin.SearchResponse{Items: []plugin.SearchResultItem{}}, nil
	}

	cid := "0"
	if rootPath != "" && rootPath != "/" {
		resolved, err := resolveDirCID(cli, rootPath)
		if err != nil {
			return nil, err
		}
		cid = resolved
	}

	fileType := 0
	switch strings.ToLower(strings.TrimSpace(req.MediaType)) {
	case "video", "movie", "tv", "series":
		fileType = 4
	case "audio", "music":
		fileType = 5
	}

	res, err := cli.Search(&driver.SearchOption{
		SearchValue:  keyword,
		Cid:          cid,
		Offset:       0,
		Limit:        50,
		Type:         fileType,
		CountFolders: 1,
		Order:        "file_name",
		Asc:          1,
	})
	if err != nil {
		return nil, fmt.Errorf("115 网盘搜索失败: %w", err)
	}

	items := make([]plugin.SearchResultItem, 0, len(res.Files))
	for _, f := range res.Files {
		resID := strings.TrimSpace(f.PickCode)
		if resID == "" {
			resID = strings.TrimSpace(f.FileID)
		}
		items = append(items, plugin.SearchResultItem{
			ResourceID: resID,
			Title:      f.Name,
			SizeBytes:  f.Size,
			Extra:      fmt.Sprintf("pickcode=%s cid=%s", resID, strings.TrimSpace(f.ParentID)),
		})
	}

	return &plugin.SearchResponse{
		Items: items,
	}, nil
}

func (a *pan115Adapter) AddOffline(_ context.Context, req plugin.AddOfflineRequest) (*plugin.AddOfflineResponse, error) {
	cli, _, offlineDir, _, _, _, err := a.snapshot()
	if err != nil {
		return nil, err
	}
	if err := plugin.CheckNetworkPermission(pan115Manifest.Permissions, driver.ApiAddOfflineUrl); err != nil {
		return nil, err
	}

	rawURL := strings.TrimSpace(req.Resource)
	if rawURL == "" {
		return nil, fmt.Errorf("离线下载 resource/URL 不能为空")
	}

	saveTarget := strings.TrimSpace(req.TargetDir)
	if saveTarget == "" {
		saveTarget = offlineDir
	}
	saveCID, err := resolveDirCID(cli, saveTarget)
	if err != nil {
		return nil, err
	}

	hashes, err := cli.AddOfflineTaskURIs([]string{rawURL}, saveCID)
	if err != nil {
		return nil, fmt.Errorf("添加 115 离线任务失败: %w", err)
	}
	taskID := ""
	if len(hashes) > 0 {
		taskID = strings.TrimSpace(hashes[0])
	}
	if taskID == "" {
		return nil, fmt.Errorf("115 未返回离线任务 info_hash")
	}

	return &plugin.AddOfflineResponse{
		TaskID: taskID,
	}, nil
}

func (a *pan115Adapter) Download(_ context.Context, _ plugin.DownloadRequest) (*plugin.DownloadResponse, error) {
	return nil, fmt.Errorf("pan115-plugin 未启用 L2.Download 本地落盘能力，请通过 L1.GetPlayURL 获取直链播放")
}

func (a *pan115Adapter) TaskStatus(_ context.Context, req plugin.TaskStatusRequest) (*plugin.TaskStatusResponse, error) {
	cli, _, _, _, _, _, err := a.snapshot()
	if err != nil {
		return nil, err
	}
	if err := plugin.CheckNetworkPermission(pan115Manifest.Permissions, driver.ApiListOfflineUrl); err != nil {
		return nil, err
	}

	targetID := strings.TrimSpace(req.TaskID)
	if targetID == "" {
		return nil, fmt.Errorf("task_id 不能为空")
	}

	const maxPages int64 = 10
	for page := int64(1); page <= maxPages; page++ {
		resp, err := cli.ListOfflineTask(page)
		if err != nil {
			return nil, fmt.Errorf("查询 115 离线任务列表失败 (page=%d): %w", page, err)
		}
		for _, task := range resp.Tasks {
			if task == nil {
				continue
			}
			if !strings.EqualFold(task.InfoHash, targetID) && task.FileId != targetID {
				continue
			}
			state := mapOfflineState(task)
			pct := task.Percent
			if state == "completed" && pct < 100 {
				pct = 100
			}
			msg := strings.TrimSpace(task.Name)
			if statusText := task.GetStatus(); statusText != "" {
				if msg != "" {
					msg = fmt.Sprintf("%s: %s", msg, statusText)
				} else {
					msg = statusText
				}
			}
			return &plugin.TaskStatusResponse{
				TaskID:      task.InfoHash,
				State:       state,
				ProgressPct: pct,
				Message:     msg,
			}, nil
		}
		if page >= resp.PageCount || len(resp.Tasks) == 0 {
			break
		}
	}

	return nil, fmt.Errorf("未找到对应的 115 离线任务: %s", targetID)
}

func mapOfflineState(task *driver.OfflineTask) string {
	switch {
	case task.IsDone():
		return "completed"
	case task.IsFailed():
		return "failed"
	case task.IsRunning():
		return "running"
	case task.IsTodo():
		return "pending"
	default:
		return "pending"
	}
}

func resolveDirCID(cli pan115Client, logicalPath string) (string, error) {
	clean := cleanLogicalPath(logicalPath)
	if clean == "/" {
		return "0", nil
	}
	trimmed := strings.TrimPrefix(clean, "/")
	if isDigits(trimmed) {
		return trimmed, nil
	}

	resp, err := cli.DirName2CID("/" + trimmed)
	if err != nil {
		return "", fmt.Errorf("解析 115 目录路径 %q 失败: %w", logicalPath, err)
	}
	cid := strings.TrimSpace(string(resp.CategoryID))
	if cid == "" || cid == "0" {
		return "", fmt.Errorf("未找到 115 目录: %s", logicalPath)
	}
	return cid, nil
}

func resolvePickCode(cli pan115Client, rawFileID string) (string, error) {
	cleaned := strings.TrimSpace(strings.TrimLeft(rawFileID, "/"))
	if cleaned == "" {
		return "", fmt.Errorf("file_id / pickcode 不能为空")
	}
	// Accept optional "<pickcode>/<filename>" form if any caller appends display filename.
	if idx := strings.IndexByte(cleaned, '/'); idx > 0 {
		cleaned = cleaned[:idx]
	}
	// Numeric ID fallback: resolve to PickCode via 115 GetFile API.
	if isDigits(cleaned) {
		file, err := cli.GetFile(cleaned)
		if err != nil {
			return "", fmt.Errorf("根据文件 ID %s 查询 115 pickcode 失败: %w", cleaned, err)
		}
		if strings.TrimSpace(file.PickCode) != "" {
			return strings.TrimSpace(file.PickCode), nil
		}
	}
	return cleaned, nil
}

func cleanLogicalPath(raw string) string {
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

func joinLogicalPath(rootPath, reqPath string) string {
	base := cleanLogicalPath(rootPath)
	rel := strings.TrimSpace(reqPath)
	if rel == "" || rel == "/" {
		return base
	}
	relClean := cleanLogicalPath(rel)
	relTrim := strings.TrimPrefix(relClean, "/")
	if isDigits(relTrim) {
		return relClean
	}
	if base == "/" {
		return relClean
	}
	if relClean == base || strings.HasPrefix(relClean, base+"/") {
		return relClean
	}
	return path.Clean(base + "/" + relTrim)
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

func (a *pan115Adapter) StartQRAuth(_ context.Context, req plugin.QRAuthStartRequest) (*plugin.QRAuthStartResponse, error) {
	if err := plugin.CheckNetworkPermission(pan115Manifest.Permissions, driver.ApiQrcodeToken); err != nil {
		return nil, err
	}

	a.mu.RLock()
	ua := a.userAgent
	a.mu.RUnlock()
	if ua == "" {
		ua = driver.UA115Browser
	}

	cli := a.newDriverClient(ua, nil)
	sess, err := cli.QRCodeStart()
	if err != nil {
		return nil, fmt.Errorf("获取 115 登录二维码失败: %w", err)
	}
	pngBytes, err := sess.QRCode()
	if err != nil {
		return nil, fmt.Errorf("生成 115 二维码图像失败: %w", err)
	}
	imgDataURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBytes)

	app := normalizeQRLoginApp(req.App)
	a.mu.Lock()
	now := time.Now()
	for k, v := range a.qrSessions {
		if now.Sub(v.createdAt) > 15*time.Minute {
			delete(a.qrSessions, k)
		}
	}
	a.qrSessions[sess.UID] = qrSessionEntry{
		session:   sess,
		app:       app,
		ua:        ua,
		createdAt: now,
	}
	a.mu.Unlock()

	return &plugin.QRAuthStartResponse{
		SessionID:    sess.UID,
		QRCodeData:   sess.QrcodeContent,
		QRCodeImage:  imgDataURL,
		ExpiresInSec: 300,
		Message:      "请使用手机 115 App 扫描二维码",
	}, nil
}

func (a *pan115Adapter) PollQRAuth(_ context.Context, req plugin.QRAuthPollRequest) (*plugin.QRAuthPollResponse, error) {
	if err := plugin.CheckNetworkPermission(pan115Manifest.Permissions, driver.ApiQrcodeStatus); err != nil {
		return nil, err
	}

	sid := strings.TrimSpace(req.SessionID)
	a.mu.RLock()
	entry, ok := a.qrSessions[sid]
	a.mu.RUnlock()
	if !ok || entry.session == nil {
		return &plugin.QRAuthPollResponse{
			State:   "expired",
			Message: "扫码会话不存在或已过期，请重新获取二维码",
		}, nil
	}

	cli := a.newDriverClient(entry.ua, nil)
	status, err := cli.QRCodeStatus(entry.session)
	if err != nil {
		return nil, fmt.Errorf("查询 115 扫码状态失败: %w", err)
	}

	switch {
	case status.IsAllowed():
		if err := plugin.CheckNetworkPermission(pan115Manifest.Permissions, driver.ApiQrcodeLogin); err != nil {
			return nil, err
		}
		cr, err := cli.QRCodeLoginWithApp(entry.session, entry.app)
		if err != nil {
			return nil, fmt.Errorf("换取 115 登录凭据失败: %w", err)
		}
		cookieStr := cr.Cookie()
		built, err := a.buildClient(cookieStr, entry.ua)
		if err != nil {
			return nil, err
		}
		a.mu.Lock()
		a.cookie = cookieStr
		a.client = built
		delete(a.qrSessions, sid)
		a.mu.Unlock()
		return &plugin.QRAuthPollResponse{
			State:   "confirmed",
			Message: "扫码登录成功，Cookie 已自动保存",
			ConfigUpdates: map[string]string{
				"cookie": cookieStr,
			},
		}, nil
	case status.IsScanned():
		return &plugin.QRAuthPollResponse{
			State:   "scanned",
			Message: "已扫码，请在手机 115 App 中点击确认登录",
		}, nil
	case status.IsCanceled():
		a.mu.Lock()
		delete(a.qrSessions, sid)
		a.mu.Unlock()
		return &plugin.QRAuthPollResponse{
			State:   "canceled",
			Message: "手机端已取消登录",
		}, nil
	case status.IsExpired():
		a.mu.Lock()
		delete(a.qrSessions, sid)
		a.mu.Unlock()
		return &plugin.QRAuthPollResponse{
			State:   "expired",
			Message: "二维码已过期，请刷新重试",
		}, nil
	default:
		return &plugin.QRAuthPollResponse{
			State:   "waiting",
			Message: "等待手机扫码...",
		}, nil
	}
}

func main() {
	if err := plugin.Serve(pan115Manifest, newPan115Adapter()); err != nil {
		log.Printf("pan115-plugin exit error: %v", err)
		os.Exit(1)
	}
}
