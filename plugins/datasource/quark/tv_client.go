package main

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wenfer/YiJie-plugins/internal/cloudguard"
	"github.com/wenfer/YiJie-plugins/sdk/pluginv2"
)

const (
	defaultQuarkTVAPIBaseURL = "https://open-api-drive.quark.cn"
	defaultQuarkTVTokenURL   = "https://api.extscreen.com/quarkdrive/token"
	defaultQuarkTVClientID   = "d3194e61504e493eb6222857bccfed94"
	defaultQuarkTVSignKey    = "kw2dvtd7p4t3pjl2d9ed9yc8yej8kw2d"
	defaultQuarkTVAppVer     = "1.8.2.2"
	defaultQuarkTVChannel    = "GENERAL"
	defaultQuarkTVUA         = "Mozilla/5.0 (Linux; U; Android 13; zh-cn; M2004J7AC Build/UKQ1.231108.001) AppleWebKit/533.1 (KHTML, like Gecko) Mobile Safari/533.1"

	tvDeviceBrand  = "Xiaomi"
	tvPlatform     = "tv"
	tvDeviceName   = "M2004J7AC"
	tvDeviceModel  = "M2004J7AC"
	tvBuildDevice  = "M2004J7AC"
	tvBuildProduct = "M2004J7AC"
	tvDeviceGPU    = "Adreno (TM) 550"
	tvActivityRect = "{}"
)

type httpQuarkTVBackend struct {
	httpCli        *http.Client
	guard          *cloudguard.Guard
	apiBaseURL     string
	tokenURL       string
	clientID       string
	signKey        string
	appVer         string
	channel        string
	userAgent      string
	nowFunc        func() time.Time
	mu             sync.RWMutex
	refreshMu      sync.Mutex
	refreshToken   string
	deviceID       string
	accessToken    string
	accessExpiresAt time.Time
	rateMu         sync.Mutex
	lastReqAt      time.Time
	minReqInterval time.Duration
}

func newHTTPQuarkTVBackendWithGuard(
	refreshToken string,
	deviceID string,
	accessToken string,
	accessExpiresAt time.Time,
	g *cloudguard.Guard,
) (quarkBackend, error) {
	httpCli := pluginv2.HTTPClientWithPermissions(quarkManifest().Permissions, 30*time.Second)
	httpCli.Transport = cloudguard.WrapTransport(httpCli.Transport, cloudguard.TransportOptions{
		Guard:        g,
		CheckHTMLWAF: true,
	})
	rt := strings.TrimSpace(refreshToken)
	devID := strings.TrimSpace(deviceID)
	if devID == "" && rt != "" {
		devID = md5Hex(rt)
	}
	return &httpQuarkTVBackend{
		httpCli:         httpCli,
		guard:           g,
		apiBaseURL:      defaultQuarkTVAPIBaseURL,
		tokenURL:        defaultQuarkTVTokenURL,
		clientID:        defaultQuarkTVClientID,
		signKey:         defaultQuarkTVSignKey,
		appVer:          defaultQuarkTVAppVer,
		channel:         defaultQuarkTVChannel,
		userAgent:       defaultQuarkTVUA,
		nowFunc:         time.Now,
		refreshToken:    rt,
		deviceID:        devID,
		accessToken:     strings.TrimSpace(accessToken),
		accessExpiresAt: accessExpiresAt,
		minReqInterval:  defaultMinReqInterval,
	}, nil
}

func md5Hex(raw string) string {
	sum := md5.Sum([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func sha256Hex(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func (b *httpQuarkTVBackend) now() time.Time {
	if b.nowFunc != nil {
		return b.nowFunc()
	}
	return time.Now()
}

func (b *httpQuarkTVBackend) waitRateSlot(ctx context.Context) error {
	if b.guard != nil || b.minReqInterval <= 0 {
		return nil
	}
	b.rateMu.Lock()
	defer b.rateMu.Unlock()
	now := b.now()
	if !b.lastReqAt.IsZero() {
		wait := b.lastReqAt.Add(b.minReqInterval).Sub(now)
		if wait > 0 {
			timer := time.NewTimer(wait)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-timer.C:
			}
		}
	}
	b.lastReqAt = b.now()
	return nil
}

func (b *httpQuarkTVBackend) signRequest(method, pathname, deviceID string) (tm, xPanToken, reqID string) {
	tm = strconv.FormatInt(b.now().UnixMilli(), 10)
	reqID = md5Hex(deviceID + tm)
	xPanToken = sha256Hex(method + "&" + pathname + "&" + tm + "&" + b.signKey)
	return tm, xPanToken, reqID
}

type tvCommonResp struct {
	Status    int    `json:"status"`
	Errno     int    `json:"errno"`
	ErrorInfo string `json:"error_info"`
	ReqID     string `json:"req_id"`
}

type tvTokenData struct {
	Status       int    `json:"status"`
	Errno        int    `json:"errno"`
	ErrorInfo    string `json:"error_info"`
	ReqID        string `json:"req_id"`
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int    `json:"expires_in"`
	Scope        string `json:"scope"`
}

type tvTokenResp struct {
	Code    int         `json:"code"`
	Message string      `json:"message"`
	Data    tvTokenData `json:"data"`
}

func isTVTokenInvalid(statusCode, errno int, errInfo string) bool {
	if statusCode == -1 && (errno == 10001 || errno == 11001) {
		return true
	}
	lower := strings.ToLower(strings.TrimSpace(errInfo))
	if lower == "" {
		return false
	}
	return strings.Contains(lower, "access token") ||
		strings.Contains(lower, "access_token") ||
		strings.Contains(lower, "token无效") ||
		strings.Contains(lower, "token 无效") ||
		strings.Contains(lower, "token expired")
}

func classifyTVError(httpStatus, statusCode, errno int, errInfo string) error {
	if httpStatus == http.StatusTooManyRequests || httpStatus == http.StatusMethodNotAllowed {
		return fmt.Errorf("%w: %s (http=%d errno=%d)", errQuarkRateLimit, errInfo, httpStatus, errno)
	}
	if httpStatus == http.StatusUnauthorized || errno == 10001 || errno == 11001 || errno == 11004 || errno == 11005 {
		return fmt.Errorf("%w: %s (http=%d errno=%d)", errQuarkAuth, errInfo, httpStatus, errno)
	}
	lower := strings.ToLower(strings.TrimSpace(errInfo))
	if httpStatus == http.StatusNotFound || errno == 31001 ||
		strings.Contains(lower, "不存在") || strings.Contains(lower, "not found") {
		return fmt.Errorf("%w: %s (http=%d errno=%d)", errQuarkNotFound, errInfo, httpStatus, errno)
	}
	if strings.Contains(lower, "invalid") || strings.Contains(lower, "expired") ||
		strings.Contains(lower, "无效") || strings.Contains(lower, "过期") {
		return fmt.Errorf("%w: %s (http=%d errno=%d)", errQuarkAuth, errInfo, httpStatus, errno)
	}
	if httpStatus >= 400 || statusCode != 0 || errno != 0 {
		msg := strings.TrimSpace(errInfo)
		if msg == "" {
			msg = fmt.Sprintf("http=%d status=%d errno=%d", httpStatus, statusCode, errno)
		}
		return fmt.Errorf("quark tv api error: %s (http=%d status=%d errno=%d)", msg, httpStatus, statusCode, errno)
	}
	return nil
}

func (b *httpQuarkTVBackend) exchangeToken(ctx context.Context, deviceID, code, refreshToken string) (*tvTokenData, error) {
	if err := b.waitRateSlot(ctx); err != nil {
		return nil, err
	}

	_, _, reqID := b.signRequest(http.MethodPost, "/token", deviceID)
	payload := map[string]string{
		"req_id":        reqID,
		"app_ver":       b.appVer,
		"device_id":     deviceID,
		"device_brand":  tvDeviceBrand,
		"platform":      tvPlatform,
		"device_name":   tvDeviceName,
		"device_model":  tvDeviceModel,
		"build_device":  tvBuildDevice,
		"build_product": tvBuildProduct,
		"device_gpu":    tvDeviceGPU,
		"activity_rect": tvActivityRect,
		"channel":       b.channel,
	}
	if strings.TrimSpace(code) != "" {
		payload["code"] = strings.TrimSpace(code)
	} else {
		payload["refresh_token"] = strings.TrimSpace(refreshToken)
	}

	rawBody, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.tokenURL, bytes.NewReader(rawBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("User-Agent", b.userAgent)

	resp, err := b.httpCli.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxHTTPBodyBytes))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusMethodNotAllowed {
		return nil, fmt.Errorf("%w: http=%d", errQuarkRateLimit, resp.StatusCode)
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, fmt.Errorf("%w: http=%d", errQuarkAuth, resp.StatusCode)
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("quark tv token endpoint failed: http=%d", resp.StatusCode)
	}

	var parsed tvTokenResp
	if err := json.Unmarshal(data, &parsed); err != nil {
		return nil, fmt.Errorf("decode quark tv token response: %w", err)
	}
	if parsed.Code != 200 {
		msg := strings.TrimSpace(parsed.Message)
		if msg == "" {
			msg = fmt.Sprintf("code=%d", parsed.Code)
		}
		return nil, fmt.Errorf("quark tv token exchange failed: %s", msg)
	}
	if parsed.Data.Status != 0 || parsed.Data.Errno != 0 {
		return nil, classifyTVError(resp.StatusCode, parsed.Data.Status, parsed.Data.Errno, parsed.Data.ErrorInfo)
	}
	if strings.TrimSpace(parsed.Data.AccessToken) == "" {
		return nil, fmt.Errorf("%w: quark tv token response missing access_token", errQuarkAuth)
	}
	return &parsed.Data, nil
}

func (b *httpQuarkTVBackend) ensureAccessToken(ctx context.Context, forceRefresh bool) (string, string, error) {
	now := b.now()
	b.mu.RLock()
	at := b.accessToken
	devID := b.deviceID
	exp := b.accessExpiresAt
	rt := b.refreshToken
	b.mu.RUnlock()

	if !forceRefresh && at != "" && (exp.IsZero() || now.Before(exp)) {
		return at, devID, nil
	}

	b.refreshMu.Lock()
	defer b.refreshMu.Unlock()

	now = b.now()
	b.mu.RLock()
	at = b.accessToken
	devID = b.deviceID
	exp = b.accessExpiresAt
	rt = b.refreshToken
	b.mu.RUnlock()

	if !forceRefresh && at != "" && (exp.IsZero() || now.Before(exp)) {
		return at, devID, nil
	}
	if rt == "" {
		return "", devID, fmt.Errorf("%w: missing quark tv refresh_token", errQuarkAuth)
	}
	if devID == "" {
		devID = md5Hex(rt)
	}

	tok, err := b.exchangeToken(ctx, devID, "", rt)
	if err != nil {
		return "", devID, err
	}

	ttlSec := tok.ExpiresIn
	var nextExp time.Time
	if ttlSec > 0 {
		lead := 300
		if ttlSec <= lead+60 {
			lead = ttlSec / 5
		}
		remain := ttlSec - lead
		if remain < 60 {
			remain = 60
		}
		nextExp = b.now().Add(time.Duration(remain) * time.Second)
	}

	b.mu.Lock()
	b.accessToken = strings.TrimSpace(tok.AccessToken)
	if strings.TrimSpace(tok.RefreshToken) != "" {
		b.refreshToken = strings.TrimSpace(tok.RefreshToken)
	}
	b.deviceID = devID
	b.accessExpiresAt = nextExp
	at = b.accessToken
	b.mu.Unlock()

	return at, devID, nil
}

func (b *httpQuarkTVBackend) doTVRequestRaw(
	ctx context.Context,
	method string,
	pathname string,
	extraQuery map[string]string,
	accessToken string,
	deviceID string,
) ([]byte, int, error) {
	if err := b.waitRateSlot(ctx); err != nil {
		return nil, 0, err
	}

	tm, xPanToken, reqID := b.signRequest(method, pathname, deviceID)
	q := url.Values{}
	q.Set("req_id", reqID)
	q.Set("access_token", accessToken)
	q.Set("app_ver", b.appVer)
	q.Set("device_id", deviceID)
	q.Set("device_brand", tvDeviceBrand)
	q.Set("platform", tvPlatform)
	q.Set("device_name", tvDeviceName)
	q.Set("device_model", tvDeviceModel)
	q.Set("build_device", tvBuildDevice)
	q.Set("build_product", tvBuildProduct)
	q.Set("device_gpu", tvDeviceGPU)
	q.Set("activity_rect", tvActivityRect)
	q.Set("channel", b.channel)
	for k, v := range extraQuery {
		q.Set(k, v)
	}

	fullURL := strings.TrimRight(b.apiBaseURL, "/") + pathname + "?" + q.Encode()
	req, err := http.NewRequestWithContext(ctx, method, fullURL, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("User-Agent", b.userAgent)
	req.Header.Set("x-pan-tm", tm)
	req.Header.Set("x-pan-token", xPanToken)
	req.Header.Set("x-pan-client-id", b.clientID)

	resp, err := b.httpCli.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxHTTPBodyBytes))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	return data, resp.StatusCode, nil
}

func (b *httpQuarkTVBackend) doTVAPI(
	ctx context.Context,
	method string,
	pathname string,
	extraQuery map[string]string,
	withAuth bool,
	overrideDeviceID string,
	out any,
) error {
	for attempt := 0; attempt < 2; attempt++ {
		var accessToken, devID string
		if withAuth {
			var err error
			accessToken, devID, err = b.ensureAccessToken(ctx, attempt > 0)
			if err != nil {
				return err
			}
		} else {
			devID = strings.TrimSpace(overrideDeviceID)
			if devID == "" {
				b.mu.RLock()
				devID = b.deviceID
				b.mu.RUnlock()
			}
			if devID == "" {
				devID = randomRequestID()
			}
		}

		raw, httpCode, err := b.doTVRequestRaw(ctx, method, pathname, extraQuery, accessToken, devID)
		if err != nil {
			return err
		}
		if len(bytes.TrimSpace(raw)) == 0 {
			if httpCode >= 400 {
				return classifyTVError(httpCode, 0, 0, http.StatusText(httpCode))
			}
			return fmt.Errorf("quark tv api returned empty response body (http=%d)", httpCode)
		}

		var st tvCommonResp
		if err := json.Unmarshal(raw, &st); err != nil {
			if httpCode >= 400 {
				return classifyTVError(httpCode, 0, 0, http.StatusText(httpCode))
			}
			return fmt.Errorf("decode quark tv status: %w", err)
		}

		if withAuth && attempt == 0 && isTVTokenInvalid(st.Status, st.Errno, st.ErrorInfo) {
			continue
		}

		if err := classifyTVError(httpCode, st.Status, st.Errno, st.ErrorInfo); err != nil {
			return err
		}
		if out != nil {
			if err := json.Unmarshal(raw, out); err != nil {
				return fmt.Errorf("decode quark tv response: %w", err)
			}
		}
		return nil
	}
	return fmt.Errorf("%w: access_token refresh exhausted", errQuarkAuth)
}

func (b *httpQuarkTVBackend) CheckAuth(ctx context.Context) error {
	return b.doTVAPI(ctx, http.MethodGet, "/user", map[string]string{
		"method": "user_info",
	}, true, "", nil)
}

type tvListResp struct {
	Data struct {
		TotalCount int64 `json:"total_count"`
		Files      []struct {
			FID       string `json:"fid"`
			Filename  string `json:"filename"`
			Size      int64  `json:"size"`
			FileType  string `json:"file_type"`
			Isdir     int    `json:"isdir"`
			CreatedAt int64  `json:"created_at"`
			UpdatedAt int64  `json:"updated_at"`
		} `json:"files"`
	} `json:"data"`
}

func normalizeTVTimestampMs(ts int64) int64 {
	if ts > 0 && ts < 1e11 {
		return ts * 1000
	}
	return ts
}

func (b *httpQuarkTVBackend) List(ctx context.Context, parentFID string) ([]quarkFile, error) {
	if strings.TrimSpace(parentFID) == "" {
		parentFID = "0"
	}
	var all []quarkFile
	for pageIdx := 0; pageIdx < maxListPages; pageIdx++ {
		var parsed tvListResp
		err := b.doTVAPI(ctx, http.MethodGet, "/file", map[string]string{
			"method":     "list",
			"parent_fid": parentFID,
			"order_by":   "1",
			"desc":       "0",
			"category":   "",
			"source":     "",
			"ex_source":  "",
			"list_all":   "0",
			"page_size":  strconv.Itoa(listPageSize),
			"page_index": strconv.Itoa(pageIdx),
		}, true, "", &parsed)
		if err != nil {
			return nil, err
		}
		if len(parsed.Data.Files) == 0 {
			break
		}
		for _, item := range parsed.Data.Files {
			all = append(all, quarkFile{
				FID:         strings.TrimSpace(item.FID),
				Name:        item.Filename,
				IsDir:       item.Isdir == 1,
				Size:        item.Size,
				UpdatedAtMs: normalizeTVTimestampMs(item.UpdatedAt),
				CreatedAtMs: normalizeTVTimestampMs(item.CreatedAt),
				FormatType:  strings.TrimSpace(item.FileType),
			})
		}
		if parsed.Data.TotalCount > 0 && int64(len(all)) >= parsed.Data.TotalCount {
			break
		}
		if len(parsed.Data.Files) < listPageSize {
			break
		}
	}
	return all, nil
}

func (b *httpQuarkTVBackend) GetDownloadURL(ctx context.Context, fid string) (*quarkDownloadInfo, error) {
	var parsed struct {
		Data struct {
			FID         string `json:"fid"`
			FileName    string `json:"file_name"`
			Size        int64  `json:"size"`
			DownloadURL string `json:"download_url"`
		} `json:"data"`
	}
	err := b.doTVAPI(ctx, http.MethodGet, "/file", map[string]string{
		"method":     "download",
		"group_by":   "source",
		"fid":        fid,
		"resolution": "low,normal,high,super,2k,4k",
		"support":    "dolby_vision",
	}, true, "", &parsed)
	if err != nil {
		return nil, err
	}
	dlURL := strings.TrimSpace(parsed.Data.DownloadURL)
	if dlURL == "" {
		return nil, errors.New("quark tv download response missing download_url")
	}
	return &quarkDownloadInfo{
		URL:       dlURL,
		FileName:  parsed.Data.FileName,
		Size:      parsed.Data.Size,
		UserAgent: b.userAgent,
		Direct:    true,
	}, nil
}

func (b *httpQuarkTVBackend) GetPlayStream(ctx context.Context, fid string) (*quarkPlayInfo, error) {
	var parsed struct {
		Data struct {
			VideoInfo []struct {
				Resolution string `json:"resolution"`
				Accessable int    `json:"accessable"`
				Size       int64  `json:"size"`
				Format     string `json:"format"`
				URL        string `json:"url"`
			} `json:"video_info"`
		} `json:"data"`
	}
	err := b.doTVAPI(ctx, http.MethodGet, "/file", map[string]string{
		"method":     "streaming",
		"group_by":   "source",
		"fid":        fid,
		"resolution": "low,normal,high,super,2k,4k",
		"support":    "dolby_vision",
	}, true, "", &parsed)
	if err != nil {
		return nil, err
	}

	bestScore := -1
	bestAccess := -1
	var best *quarkPlayInfo
	for _, item := range parsed.Data.VideoInfo {
		candidate := strings.TrimSpace(item.URL)
		if candidate == "" {
			continue
		}
		score := playResPriority[strings.ToLower(strings.TrimSpace(item.Resolution))]
		acc := 0
		if item.Accessable != 0 {
			acc = 1
		}
		if score > bestScore || (score == bestScore && acc > bestAccess) {
			bestScore = score
			bestAccess = acc
			best = &quarkPlayInfo{
				URL:        candidate,
				Size:       item.Size,
				Format:     strings.TrimSpace(item.Format),
				Resolution: strings.TrimSpace(item.Resolution),
				UserAgent:  b.userAgent,
			}
		}
	}
	if best == nil {
		return nil, errors.New("quark tv streaming response missing playable stream url")
	}
	return best, nil
}

func (b *httpQuarkTVBackend) QRStart(ctx context.Context) (*quarkQRSession, error) {
	devID := randomRequestID()
	var parsed struct {
		QrData     string `json:"qr_data"`
		QueryToken string `json:"query_token"`
	}
	err := b.doTVAPI(ctx, http.MethodGet, "/oauth/authorize", map[string]string{
		"auth_type": "code",
		"client_id": b.clientID,
		"scope":     "netdisk",
		"qrcode":    "1",
		"qr_width":  "460",
		"qr_height": "460",
	}, false, devID, &parsed)
	if err != nil {
		return nil, err
	}
	qt := strings.TrimSpace(parsed.QueryToken)
	qrData := strings.TrimSpace(parsed.QrData)
	if qt == "" || qrData == "" {
		return nil, errors.New("quark tv qr start response missing query_token or qr_data")
	}

	dataURI := qrData
	if !strings.HasPrefix(qrData, "data:image/") {
		mimeType := "image/png"
		if strings.HasPrefix(qrData, "/9j/") {
			mimeType = "image/jpeg"
		}
		dataURI = "data:" + mimeType + ";base64," + qrData
	}

	return &quarkQRSession{
		Token:     qt,
		DeviceID:  devID,
		IsTV:      true,
		QRContent: dataURI,
		QRImage:   dataURI,
	}, nil
}

func (b *httpQuarkTVBackend) QRPoll(ctx context.Context, sess *quarkQRSession) (*quarkQRPollResult, error) {
	if sess == nil || strings.TrimSpace(sess.Token) == "" {
		return &quarkQRPollResult{
			State:   pluginv2.QRAuthStateExpired,
			Message: "二维码已过期，请重新获取",
		}, nil
	}
	devID := strings.TrimSpace(sess.DeviceID)
	if devID == "" {
		devID = randomRequestID()
	}

	raw, httpCode, err := b.doTVRequestRaw(ctx, http.MethodGet, "/oauth/code", map[string]string{
		"client_id":   b.clientID,
		"scope":       "netdisk",
		"query_token": sess.Token,
	}, "", devID)
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		if httpCode >= 400 {
			return nil, classifyTVError(httpCode, 0, 0, http.StatusText(httpCode))
		}
		return &quarkQRPollResult{State: pluginv2.QRAuthStateWaiting, Message: "等待扫码"}, nil
	}

	var parsed struct {
		Status    int    `json:"status"`
		Errno     int    `json:"errno"`
		ErrorInfo string `json:"error_info"`
		Code      string `json:"code"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("decode quark tv qr poll response (http=%d): %w", httpCode, err)
	}

	errLower := strings.ToLower(strings.TrimSpace(parsed.ErrorInfo))
	if parsed.Errno == 11003 || strings.Contains(errLower, "未确认") || strings.Contains(errLower, "未扫码") || strings.Contains(errLower, "waiting") {
		return &quarkQRPollResult{
			State:   pluginv2.QRAuthStateWaiting,
			Message: "等待扫码",
		}, nil
	}
	if parsed.Errno == 11002 || strings.Contains(errLower, "过期") || strings.Contains(errLower, "expired") {
		return &quarkQRPollResult{
			State:   pluginv2.QRAuthStateExpired,
			Message: "二维码已过期，请重新获取",
		}, nil
	}
	if parsed.Status == 0 && parsed.Errno == 0 && strings.TrimSpace(parsed.Code) != "" {
		tok, err := b.exchangeToken(ctx, devID, parsed.Code, "")
		if err != nil {
			return nil, err
		}
		return &quarkQRPollResult{
			State:        pluginv2.QRAuthStateConfirmed,
			Message:      "登录成功",
			RefreshToken: strings.TrimSpace(tok.RefreshToken),
			AccessToken:  strings.TrimSpace(tok.AccessToken),
			ExpiresIn:    tok.ExpiresIn,
			DeviceID:     devID,
		}, nil
	}

	if err := classifyTVError(httpCode, parsed.Status, parsed.Errno, parsed.ErrorInfo); err != nil {
		return nil, err
	}
	return &quarkQRPollResult{
		State:   pluginv2.QRAuthStateWaiting,
		Message: "等待扫码",
	}, nil
}
