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
	"net/url"
	"strings"
	"sync"
	"time"

	qrcode "github.com/skip2/go-qrcode"

	"github.com/wenfer/YiJie-plugins/internal/cloudguard"
	"github.com/wenfer/YiJie-plugins/sdk/pluginv2"
)

const (
	defaultAlipanBaseURL = "https://openapi.alipan.com"
	maxHTTPBodyBytes     = 16 * 1024 * 1024
	maxListPages         = 50
	listPageLimit        = 100
	tokenRefreshMargin   = 5 * time.Minute
	defaultTokenTTL      = 2 * time.Hour
)

var (
	errAlipanAuth      = errors.New("alipan auth invalid or expired")
	errAlipanRateLimit = errors.New("alipan rate limited")
	errAlipanNotFound  = errors.New("alipan resource not found")
	errAlipanNotVideo  = errors.New("alipan file has no playable transcoded stream")
)

type alipanFile struct {
	FileID    string
	Name      string
	IsDir     bool
	Size      int64
	SHA1      string
	MimeType  string
	UpdatedAt int64
}

type alipanDriveInfo struct {
	UserID          string
	ResourceDriveID string
	BackupDriveID   string
	DefaultDriveID  string
}

type alipanDownloadInfo struct {
	URL        string
	Expiration string
	Size       int64
}

type alipanPlayInfo struct {
	URL        string
	Resolution string
	Expiration int64
}

type alipanQRSession struct {
	SID       string
	QRCodeURL string
	QRImage   string
}

type alipanQRPollResult struct {
	State        string
	Message      string
	RefreshToken string
	AccessToken  string
	ExpiresIn    int64
}

type alipanBackend interface {
	CheckAuth(ctx context.Context) (*alipanDriveInfo, error)
	List(ctx context.Context, driveID, parentFileID string) ([]alipanFile, error)
	GetDownloadURL(ctx context.Context, driveID, fileID string) (*alipanDownloadInfo, error)
	GetVideoPreviewPlayInfo(ctx context.Context, driveID, fileID string) (*alipanPlayInfo, error)
	QRStart(ctx context.Context) (*alipanQRSession, error)
	QRPoll(ctx context.Context, sess *alipanQRSession) (*alipanQRPollResult, error)
	CurrentRefreshToken() string
}

type httpAlipanBackend struct {
	httpCli       *http.Client
	baseURL       string
	clientID      string
	clientSecret  string
	oauthTokenURL string
	nowFunc       func() time.Time

	tokenMu      sync.Mutex
	refreshToken string
	accessToken  string
	tokenExpiry  time.Time
}

func newHTTPAlipanBackend(clientID, clientSecret, oauthTokenURL, refreshToken string) (alipanBackend, error) {
	return newHTTPAlipanBackendWithGuard(clientID, clientSecret, oauthTokenURL, refreshToken, cloudguard.New(cloudguard.Config{
		MinInterval:   400 * time.Millisecond,
		MaxJitter:     200 * time.Millisecond,
		InitialCool:   3 * time.Minute,
		MaxCool:       30 * time.Minute,
		BackoffFactor: 2.0,
	}))
}

func newHTTPAlipanBackendWithGuard(clientID, clientSecret, oauthTokenURL, refreshToken string, g *cloudguard.Guard) (alipanBackend, error) {
	httpCli := pluginv2.HTTPClientWithPermissions(alipanManifest().Permissions, 30*time.Second)
	httpCli.Transport = cloudguard.WrapTransport(httpCli.Transport, cloudguard.TransportOptions{
		Guard:        g,
		CheckHTMLWAF: true,
	})
	return &httpAlipanBackend{
		httpCli:       httpCli,
		baseURL:       defaultAlipanBaseURL,
		clientID:      strings.TrimSpace(clientID),
		clientSecret:  strings.TrimSpace(clientSecret),
		oauthTokenURL: strings.TrimSpace(oauthTokenURL),
		nowFunc:       time.Now,
		refreshToken:  strings.TrimSpace(refreshToken),
	}, nil
}

func (b *httpAlipanBackend) now() time.Time {
	if b.nowFunc != nil {
		return b.nowFunc()
	}
	return time.Now()
}

func (b *httpAlipanBackend) CurrentRefreshToken() string {
	b.tokenMu.Lock()
	defer b.tokenMu.Unlock()
	return b.refreshToken
}

func (b *httpAlipanBackend) getAccessToken(ctx context.Context, forceRefresh bool) (string, error) {
	b.tokenMu.Lock()
	defer b.tokenMu.Unlock()

	now := b.now()
	if !forceRefresh && b.accessToken != "" && now.Add(tokenRefreshMargin).Before(b.tokenExpiry) {
		return b.accessToken, nil
	}
	if b.refreshToken == "" {
		return "", errAlipanAuth
	}

	var targetURL string
	var bodyMap map[string]any
	if b.clientID != "" && b.clientSecret != "" {
		targetURL = strings.TrimRight(b.baseURL, "/") + "/oauth/access_token"
		bodyMap = map[string]any{
			"client_id":     b.clientID,
			"client_secret": b.clientSecret,
			"grant_type":    "refresh_token",
			"refresh_token": b.refreshToken,
		}
	} else if b.oauthTokenURL != "" {
		targetURL = b.oauthTokenURL
		bodyMap = map[string]any{
			"grant_type":    "refresh_token",
			"refresh_token": b.refreshToken,
		}
	} else {
		return "", errors.New("未配置 client_id/client_secret 或 oauth_token_url")
	}

	raw, err := json.Marshal(bodyMap)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := b.httpCli.Do(req)
	if err != nil {
		return "", fmt.Errorf("request alipan oauth token failed: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, maxHTTPBodyBytes))
	if err != nil {
		return "", err
	}
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusMethodNotAllowed {
		return "", errAlipanRateLimit
	}

	var parsed struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
		Code         string `json:"code"`
		Message      string `json:"message"`
	}
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return "", errAlipanAuth
		}
		return "", fmt.Errorf("decode alipan token response (HTTP %d): %w", resp.StatusCode, err)
	}
	if resp.StatusCode >= 400 || parsed.Code != "" {
		if isAlipanAuthCode(parsed.Code, parsed.Message) || resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusBadRequest {
			return "", fmt.Errorf("%w: %s %s", errAlipanAuth, parsed.Code, parsed.Message)
		}
		return "", fmt.Errorf("alipan oauth error (HTTP %d %s): %s", resp.StatusCode, parsed.Code, parsed.Message)
	}
	if strings.TrimSpace(parsed.AccessToken) == "" {
		return "", errAlipanAuth
	}

	b.accessToken = strings.TrimSpace(parsed.AccessToken)
	if rt := strings.TrimSpace(parsed.RefreshToken); rt != "" {
		b.refreshToken = rt
	}
	ttl := time.Duration(parsed.ExpiresIn) * time.Second
	if ttl <= 0 {
		ttl = defaultTokenTTL
	}
	b.tokenExpiry = now.Add(ttl)
	return b.accessToken, nil
}

func (b *httpAlipanBackend) doAPI(ctx context.Context, method, endpointPath string, reqBody any, out any) error {
	for attempt := 0; attempt < 2; attempt++ {
		tok, err := b.getAccessToken(ctx, attempt > 0)
		if err != nil {
			return err
		}

		var bodyReader io.Reader
		if reqBody != nil {
			raw, mErr := json.Marshal(reqBody)
			if mErr != nil {
				return mErr
			}
			bodyReader = bytes.NewReader(raw)
		} else {
			bodyReader = bytes.NewReader([]byte("{}"))
		}

		req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(b.baseURL, "/")+endpointPath, bodyReader)
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+tok)

		resp, err := b.httpCli.Do(req)
		if err != nil {
			return err
		}
		rawBody, rErr := io.ReadAll(io.LimitReader(resp.Body, maxHTTPBodyBytes))
		_ = resp.Body.Close()
		if rErr != nil {
			return rErr
		}

		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusMethodNotAllowed {
			return errAlipanRateLimit
		}
		if resp.StatusCode == http.StatusUnauthorized {
			if attempt == 0 {
				continue
			}
			return errAlipanAuth
		}

		if resp.StatusCode >= 400 {
			var errObj struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			}
			_ = json.Unmarshal(rawBody, &errObj)
			if isAlipanAuthCode(errObj.Code, errObj.Message) {
				if attempt == 0 {
					continue
				}
				return fmt.Errorf("%w: %s", errAlipanAuth, errObj.Message)
			}
			if isAlipanNotFoundCode(errObj.Code, errObj.Message) {
				return fmt.Errorf("%w: %s", errAlipanNotFound, errObj.Message)
			}
			if isAlipanRateLimitCode(errObj.Code, errObj.Message) {
				return errAlipanRateLimit
			}
			return fmt.Errorf("alipan %s HTTP %d (%s): %s", endpointPath, resp.StatusCode, errObj.Code, errObj.Message)
		}

		if out != nil && len(rawBody) > 0 {
			if err := json.Unmarshal(rawBody, out); err != nil {
				return fmt.Errorf("alipan %s decode response: %w", endpointPath, err)
			}
		}
		return nil
	}
	return errAlipanAuth
}

func (b *httpAlipanBackend) CheckAuth(ctx context.Context) (*alipanDriveInfo, error) {
	var parsed struct {
		UserID          string `json:"user_id"`
		ResourceDriveID string `json:"resource_drive_id"`
		BackupDriveID   string `json:"backup_drive_id"`
		DefaultDriveID  string `json:"default_drive_id"`
	}
	if err := b.doAPI(ctx, http.MethodPost, "/adrive/v1.0/user/getDriveInfo", map[string]any{}, &parsed); err != nil {
		return nil, err
	}
	return &alipanDriveInfo{
		UserID:          strings.TrimSpace(parsed.UserID),
		ResourceDriveID: strings.TrimSpace(parsed.ResourceDriveID),
		BackupDriveID:   strings.TrimSpace(parsed.BackupDriveID),
		DefaultDriveID:  strings.TrimSpace(parsed.DefaultDriveID),
	}, nil
}

func (b *httpAlipanBackend) List(ctx context.Context, driveID, parentFileID string) ([]alipanFile, error) {
	if strings.TrimSpace(parentFileID) == "" {
		parentFileID = "root"
	}
	var out []alipanFile
	marker := ""

	for page := 0; page < maxListPages; page++ {
		payload := map[string]any{
			"drive_id":       driveID,
			"parent_file_id": parentFileID,
			"limit":          listPageLimit,
			"order_by":       "name",
			"order_direction": "ASC",
		}
		if marker != "" {
			payload["marker"] = marker
		}

		var resp struct {
			Items []struct {
				FileID      string `json:"file_id"`
				Name        string `json:"name"`
				Type        string `json:"type"`
				Size        int64  `json:"size"`
				ContentHash string `json:"content_hash"`
				MimeType    string `json:"mime_type"`
				UpdatedAt   string `json:"updated_at"`
				CreatedAt   string `json:"created_at"`
			} `json:"items"`
			NextMarker string `json:"next_marker"`
		}
		if err := b.doAPI(ctx, http.MethodPost, "/adrive/v1.0/openFile/list", payload, &resp); err != nil {
			return nil, err
		}

		for _, item := range resp.Items {
			var modUnix int64
			if t, err := time.Parse(time.RFC3339, strings.TrimSpace(item.UpdatedAt)); err == nil {
				modUnix = t.Unix()
			} else if t, err := time.Parse(time.RFC3339, strings.TrimSpace(item.CreatedAt)); err == nil {
				modUnix = t.Unix()
			}
			out = append(out, alipanFile{
				FileID:    strings.TrimSpace(item.FileID),
				Name:      item.Name,
				IsDir:     strings.EqualFold(item.Type, "folder"),
				Size:      item.Size,
				SHA1:      strings.TrimSpace(item.ContentHash),
				MimeType:  strings.TrimSpace(item.MimeType),
				UpdatedAt: modUnix,
			})
		}

		marker = strings.TrimSpace(resp.NextMarker)
		if marker == "" {
			break
		}
	}
	return out, nil
}

func (b *httpAlipanBackend) GetDownloadURL(ctx context.Context, driveID, fileID string) (*alipanDownloadInfo, error) {
	var resp struct {
		URL        string `json:"url"`
		Expiration string `json:"expiration"`
		Size       int64  `json:"size"`
	}
	if err := b.doAPI(ctx, http.MethodPost, "/adrive/v1.0/openFile/getDownloadUrl", map[string]any{
		"drive_id":   driveID,
		"file_id":    fileID,
		"expire_sec": 14400,
	}, &resp); err != nil {
		return nil, err
	}
	u := strings.TrimSpace(resp.URL)
	if u == "" {
		return nil, errors.New("alipan returned empty download url")
	}
	return &alipanDownloadInfo{
		URL:        u,
		Expiration: strings.TrimSpace(resp.Expiration),
		Size:       resp.Size,
	}, nil
}

func (b *httpAlipanBackend) GetVideoPreviewPlayInfo(ctx context.Context, driveID, fileID string) (*alipanPlayInfo, error) {
	var resp struct {
		VideoPreviewPlayInfo struct {
			LiveTranscodingTaskList []struct {
				TemplateID string `json:"template_id"`
				Status     string `json:"status"`
				URL        string `json:"url"`
			} `json:"live_transcoding_task_list"`
		} `json:"video_preview_play_info"`
	}
	if err := b.doAPI(ctx, http.MethodPost, "/adrive/v1.0/openFile/getVideoPreviewPlayInfo", map[string]any{
		"drive_id":       driveID,
		"file_id":        fileID,
		"category":       "live_transcoding",
		"template_id":    "",
		"url_expire_sec": 14400,
	}, &resp); err != nil {
		return nil, err
	}

	bestURL := ""
	bestRes := ""
	bestScore := -1
	for _, task := range resp.VideoPreviewPlayInfo.LiveTranscodingTaskList {
		if !strings.EqualFold(strings.TrimSpace(task.Status), "finished") || strings.TrimSpace(task.URL) == "" {
			continue
		}
		score := templateRank(task.TemplateID)
		if score > bestScore {
			bestScore = score
			bestURL = strings.TrimSpace(task.URL)
			bestRes = strings.TrimSpace(task.TemplateID)
		}
	}
	if bestURL == "" {
		return nil, errAlipanNotVideo
	}
	return &alipanPlayInfo{
		URL:        bestURL,
		Resolution: bestRes,
		Expiration: b.now().Unix() + 14400,
	}, nil
}

func templateRank(tpl string) int {
	switch strings.ToUpper(strings.TrimSpace(tpl)) {
	case "QHD", "264_1440P", "265_1440P":
		return 50
	case "FHD", "264_1080P", "265_1080P":
		return 40
	case "HD", "264_720P", "265_720P":
		return 30
	case "SD", "264_480P", "265_480P":
		return 20
	case "LD", "264_360P":
		return 10
	default:
		return 5
	}
}

func (b *httpAlipanBackend) QRStart(ctx context.Context) (*alipanQRSession, error) {
	if b.clientID == "" || b.clientSecret == "" {
		return nil, errors.New("扫码登录需先在配置中填写 Client ID 与 Client Secret")
	}
	payload, err := json.Marshal(map[string]any{
		"client_id":     b.clientID,
		"client_secret": b.clientSecret,
		"scopes":        []string{"user:base", "file:all:read"},
	})
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(b.baseURL, "/")+"/oauth/authorize/qrcode", bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := b.httpCli.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxHTTPBodyBytes))
	if err != nil {
		return nil, err
	}
	var parsed struct {
		QRCodeURL string `json:"qrCodeUrl"`
		SID       string `json:"sid"`
		Code      string `json:"code"`
		Message   string `json:"message"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("decode alipan qrcode response: %w", err)
	}
	if resp.StatusCode >= 400 || parsed.SID == "" || parsed.QRCodeURL == "" {
		return nil, fmt.Errorf("alipan qrcode error (%s): %s", parsed.Code, parsed.Message)
	}

	qrImg := ""
	if pngBytes, qErr := qrcode.Encode(parsed.QRCodeURL, qrcode.Medium, 256); qErr == nil {
		qrImg = "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBytes)
	}
	return &alipanQRSession{
		SID:       strings.TrimSpace(parsed.SID),
		QRCodeURL: strings.TrimSpace(parsed.QRCodeURL),
		QRImage:   qrImg,
	}, nil
}

func (b *httpAlipanBackend) QRPoll(ctx context.Context, sess *alipanQRSession) (*alipanQRPollResult, error) {
	if sess == nil || sess.SID == "" {
		return &alipanQRPollResult{State: pluginv2.QRAuthStateExpired, Message: "二维码已过期，请重新获取"}, nil
	}

	pollURL := strings.TrimRight(b.baseURL, "/") + "/oauth/qrcode/" + url.PathEscape(sess.SID) + "/status"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pollURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := b.httpCli.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxHTTPBodyBytes))
	if err != nil {
		return nil, err
	}

	var parsed struct {
		Status   string `json:"status"`
		AuthCode string `json:"authCode"`
		Code     string `json:"code"`
		Message  string `json:"message"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("decode alipan qrcode status: %w", err)
	}

	switch parsed.Status {
	case "WaitLogin":
		return &alipanQRPollResult{State: pluginv2.QRAuthStateWaiting, Message: "等待扫码"}, nil
	case "ScanSuccess":
		return &alipanQRPollResult{State: pluginv2.QRAuthStateScanned, Message: "已扫码，请在手机端确认登录"}, nil
	case "QRCodeExpired":
		return &alipanQRPollResult{State: pluginv2.QRAuthStateExpired, Message: "二维码已过期，请重新获取"}, nil
	case "LoginSuccess":
		if strings.TrimSpace(parsed.AuthCode) == "" {
			return nil, errors.New("alipan login succeeded without authCode")
		}
		return b.exchangeAuthCode(ctx, parsed.AuthCode)
	default:
		if parsed.Code != "" {
			return nil, fmt.Errorf("alipan qrcode poll error (%s): %s", parsed.Code, parsed.Message)
		}
		return &alipanQRPollResult{State: pluginv2.QRAuthStateWaiting, Message: "等待扫码"}, nil
	}
}

func (b *httpAlipanBackend) exchangeAuthCode(ctx context.Context, authCode string) (*alipanQRPollResult, error) {
	payload, err := json.Marshal(map[string]any{
		"client_id":     b.clientID,
		"client_secret": b.clientSecret,
		"grant_type":    "authorization_code",
		"code":          strings.TrimSpace(authCode),
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(b.baseURL, "/")+"/oauth/access_token", bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := b.httpCli.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxHTTPBodyBytes))
	if err != nil {
		return nil, err
	}
	var parsed struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
		Code         string `json:"code"`
		Message      string `json:"message"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("decode alipan authCode exchange: %w", err)
	}
	if resp.StatusCode >= 400 || strings.TrimSpace(parsed.RefreshToken) == "" {
		return nil, fmt.Errorf("alipan authCode exchange failed (%s): %s", parsed.Code, parsed.Message)
	}

	b.tokenMu.Lock()
	b.refreshToken = strings.TrimSpace(parsed.RefreshToken)
	b.accessToken = strings.TrimSpace(parsed.AccessToken)
	ttl := time.Duration(parsed.ExpiresIn) * time.Second
	if ttl <= 0 {
		ttl = defaultTokenTTL
	}
	b.tokenExpiry = b.now().Add(ttl)
	b.tokenMu.Unlock()

	return &alipanQRPollResult{
		State:        pluginv2.QRAuthStateConfirmed,
		Message:      "登录成功",
		RefreshToken: strings.TrimSpace(parsed.RefreshToken),
		AccessToken:  strings.TrimSpace(parsed.AccessToken),
		ExpiresIn:    parsed.ExpiresIn,
	}, nil
}

func isAlipanAuthCode(code, msg string) bool {
	c := strings.ToLower(strings.TrimSpace(code))
	m := strings.ToLower(strings.TrimSpace(msg))
	for _, needle := range []string{"accesstoken", "tokeninvalid", "tokenexpired", "invalid_grant", "unauthorized"} {
		if strings.Contains(c, needle) || strings.Contains(m, needle) {
			return true
		}
	}
	return false
}

func isAlipanNotFoundCode(code, msg string) bool {
	c := strings.ToLower(strings.TrimSpace(code))
	m := strings.ToLower(strings.TrimSpace(msg))
	return strings.Contains(c, "notfound") || strings.Contains(m, "not found")
}

func isAlipanRateLimitCode(code, msg string) bool {
	c := strings.ToLower(strings.TrimSpace(code))
	m := strings.ToLower(strings.TrimSpace(msg))
	return strings.Contains(c, "toomany") || strings.Contains(m, "too many") || strings.Contains(m, "rate")
}
