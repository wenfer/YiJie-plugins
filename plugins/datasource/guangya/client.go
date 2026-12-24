package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	stdpath "path"
	"strings"
	"sync"
	"time"

	"github.com/wenfer/YiJie-plugins/internal/cloudguard"
	"github.com/wenfer/YiJie-plugins/sdk/pluginv2"
)

const (
	defaultGuangYaAccountBase = "https://account.guangyapan.com"
	defaultGuangYaAPIBase     = "https://api.guangyapan.com"
	defaultGuangYaClientID    = "aMe-8VSlkrbQXpUR."
	maxHTTPBodyBytes          = 16 * 1024 * 1024
	maxListPages              = 50
	listPageSize              = 100
	tokenRefreshMargin        = 5 * time.Minute
	defaultTokenTTL           = 2 * time.Hour
)

var (
	errGuangYaAuth      = errors.New("guangyapan auth invalid or expired")
	errGuangYaRateLimit = errors.New("guangyapan rate limited")
	errGuangYaNotFound  = errors.New("guangyapan resource not found")
)

type guangyaFile struct {
	FileID   string
	Name     string
	IsDir    bool
	Size     int64
	Modified int64
}

type guangyaOfflineTask struct {
	TaskID    string
	FileName  string
	TotalSize int64
	Status    int
	Progress  int
	FileID    string
	IsDir     bool
}

type guangyaBackend interface {
	CheckAuth(ctx context.Context) error
	List(ctx context.Context, parentID string) ([]guangyaFile, error)
	GetDownloadURL(ctx context.Context, fileID string) (string, error)
	CreateOfflineTask(ctx context.Context, rawURL, parentID string) (*guangyaOfflineTask, error)
	ListOfflineTasks(ctx context.Context, taskIDs []string) ([]guangyaOfflineTask, error)
	DeleteOfflineTasks(ctx context.Context, taskIDs []string) error
}

type httpGuangYaBackend struct {
	httpCli        *http.Client
	accountBaseURL string
	apiBaseURL     string
	clientID       string
	deviceID       string
	nowFunc        func() time.Time

	tokenMu      sync.Mutex
	refreshToken string
	accessToken  string
	tokenExpiry  time.Time
}

func newHTTPGuangYaBackend(refreshToken, accessToken, clientID string) (guangyaBackend, error) {
	return newHTTPGuangYaBackendWithGuard(refreshToken, accessToken, clientID, cloudguard.New(cloudguard.Config{
		MinInterval:   400 * time.Millisecond,
		MaxJitter:     200 * time.Millisecond,
		InitialCool:   3 * time.Minute,
		MaxCool:       30 * time.Minute,
		BackoffFactor: 2.0,
	}))
}

func newHTTPGuangYaBackendWithGuard(refreshToken, accessToken, clientID string, g *cloudguard.Guard) (guangyaBackend, error) {
	cid := strings.TrimSpace(clientID)
	if cid == "" {
		cid = defaultGuangYaClientID
	}
	httpCli := pluginv2.HTTPClientWithPermissions(guangyaManifest().Permissions, 30*time.Second)
	httpCli.Transport = cloudguard.WrapTransport(httpCli.Transport, cloudguard.TransportOptions{
		Guard:        g,
		CheckHTMLWAF: true,
	})
	return &httpGuangYaBackend{
		httpCli:        httpCli,
		accountBaseURL: defaultGuangYaAccountBase,
		apiBaseURL:     defaultGuangYaAPIBase,
		clientID:       cid,
		deviceID:       randomDeviceID(),
		nowFunc:        time.Now,
		refreshToken:   strings.TrimSpace(refreshToken),
		accessToken:    strings.TrimSpace(accessToken),
		tokenExpiry:    time.Now().Add(defaultTokenTTL),
	}, nil
}

func randomDeviceID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "0123456789abcdef0123456789abcdef"
	}
	return hex.EncodeToString(b[:])
}

func (b *httpGuangYaBackend) now() time.Time {
	if b.nowFunc != nil {
		return b.nowFunc()
	}
	return time.Now()
}

func (b *httpGuangYaBackend) setAccountHeaders(req *http.Request) {
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Client-Id", b.clientID)
	req.Header.Set("X-Device-Id", b.deviceID)
	req.Header.Set("X-Device-Sign", "wdi10."+b.deviceID)
	req.Header.Set("X-Platform-Version", "1")
	req.Header.Set("X-Protocol-Version", "301")
}

func (b *httpGuangYaBackend) ensureAccessToken(ctx context.Context, forceRefresh bool) (string, error) {
	b.tokenMu.Lock()
	defer b.tokenMu.Unlock()

	now := b.now()
	if !forceRefresh && b.accessToken != "" && now.Add(tokenRefreshMargin).Before(b.tokenExpiry) {
		return b.accessToken, nil
	}
	if b.refreshToken == "" {
		if b.accessToken != "" && !forceRefresh {
			return b.accessToken, nil
		}
		return "", errGuangYaAuth
	}

	raw, err := json.Marshal(map[string]any{
		"client_id":     b.clientID,
		"grant_type":    "refresh_token",
		"refresh_token": b.refreshToken,
	})
	if err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(b.accountBaseURL, "/")+"/v1/auth/token", bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	b.setAccountHeaders(req)

	resp, err := b.httpCli.Do(req)
	if err != nil {
		return "", fmt.Errorf("request guangyapan token failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxHTTPBodyBytes))
	if err != nil {
		return "", err
	}
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusMethodNotAllowed {
		return "", errGuangYaRateLimit
	}

	var parsed struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
		Error        string `json:"error"`
		ErrorCode    int    `json:"error_code"`
		ErrorDesc    string `json:"error_description"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return "", errGuangYaAuth
		}
		return "", fmt.Errorf("decode guangyapan token (HTTP %d): %w", resp.StatusCode, err)
	}
	if resp.StatusCode >= 400 || parsed.Error != "" || strings.TrimSpace(parsed.AccessToken) == "" {
		msg := strings.TrimSpace(parsed.ErrorDesc)
		if msg == "" {
			msg = strings.TrimSpace(parsed.Error)
		}
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusBadRequest || strings.Contains(strings.ToLower(parsed.Error), "invalid") {
			return "", fmt.Errorf("%w: %s", errGuangYaAuth, msg)
		}
		return "", fmt.Errorf("guangyapan token error (HTTP %d code=%d): %s", resp.StatusCode, parsed.ErrorCode, msg)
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

func (b *httpGuangYaBackend) CheckAuth(ctx context.Context) error {
	for attempt := 0; attempt < 2; attempt++ {
		tok, err := b.ensureAccessToken(ctx, attempt > 0)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(b.accountBaseURL, "/")+"/v1/user/me", nil)
		if err != nil {
			return err
		}
		b.setAccountHeaders(req)
		req.Header.Set("Authorization", "Bearer "+tok)

		resp, err := b.httpCli.Do(req)
		if err != nil {
			return err
		}
		body, rErr := io.ReadAll(io.LimitReader(resp.Body, maxHTTPBodyBytes))
		_ = resp.Body.Close()
		if rErr != nil {
			return rErr
		}
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusMethodNotAllowed {
			return errGuangYaRateLimit
		}
		if resp.StatusCode == http.StatusUnauthorized {
			if attempt == 0 && b.refreshToken != "" {
				continue
			}
			return errGuangYaAuth
		}
		if resp.StatusCode >= 400 {
			return fmt.Errorf("guangyapan /v1/user/me HTTP %d", resp.StatusCode)
		}
		var me struct {
			Sub string `json:"sub"`
		}
		if err := json.Unmarshal(body, &me); err != nil {
			return err
		}
		if strings.TrimSpace(me.Sub) == "" {
			return errGuangYaAuth
		}
		return nil
	}
	return errGuangYaAuth
}

func (b *httpGuangYaBackend) postAPI(ctx context.Context, endpointPath string, reqBody any, out any) error {
	for attempt := 0; attempt < 2; attempt++ {
		tok, err := b.ensureAccessToken(ctx, attempt > 0)
		if err != nil {
			return err
		}

		raw, err := json.Marshal(reqBody)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(b.apiBaseURL, "/")+endpointPath, bytes.NewReader(raw))
		if err != nil {
			return err
		}
		req.Header.Set("Accept", "application/json, text/plain, */*")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Did", b.deviceID)
		req.Header.Set("Dt", "4")

		resp, err := b.httpCli.Do(req)
		if err != nil {
			return err
		}
		respBody, rErr := io.ReadAll(io.LimitReader(resp.Body, maxHTTPBodyBytes))
		_ = resp.Body.Close()
		if rErr != nil {
			return rErr
		}

		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusMethodNotAllowed {
			return errGuangYaRateLimit
		}
		if resp.StatusCode == http.StatusUnauthorized {
			if attempt == 0 && b.refreshToken != "" {
				continue
			}
			return errGuangYaAuth
		}

		var envelope struct {
			Code int             `json:"code"`
			Msg  string          `json:"msg"`
			Data json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(respBody, &envelope); err != nil {
			return fmt.Errorf("guangyapan %s invalid JSON (HTTP %d): %w", endpointPath, resp.StatusCode, err)
		}
		if envelope.Code == 401 {
			if attempt == 0 && b.refreshToken != "" {
				continue
			}
			return errGuangYaAuth
		}
		if envelope.Code == 429 {
			return errGuangYaRateLimit
		}
		msg := strings.TrimSpace(envelope.Msg)
		if (envelope.Code != 0 && envelope.Code != 200) || (msg != "" && !strings.EqualFold(msg, "success")) {
			low := strings.ToLower(msg)
			if strings.Contains(low, "not found") || strings.Contains(low, "不存在") {
				return fmt.Errorf("%w: %s", errGuangYaNotFound, msg)
			}
			if strings.Contains(low, "token") || strings.Contains(low, "auth") || strings.Contains(low, "登录") {
				return fmt.Errorf("%w: %s", errGuangYaAuth, msg)
			}
			return fmt.Errorf("guangyapan %s error (code=%d): %s", endpointPath, envelope.Code, msg)
		}

		if out != nil && len(envelope.Data) > 0 && string(envelope.Data) != "null" {
			if err := json.Unmarshal(envelope.Data, out); err != nil {
				return fmt.Errorf("guangyapan %s decode data: %w", endpointPath, err)
			}
		}
		return nil
	}
	return errGuangYaAuth
}

func (b *httpGuangYaBackend) List(ctx context.Context, parentID string) ([]guangyaFile, error) {
	var out []guangyaFile
	for page := 0; page < maxListPages; page++ {
		var data struct {
			Total int `json:"total"`
			List  []struct {
				FileID   string `json:"fileId"`
				FileName string `json:"fileName"`
				FileSize int64  `json:"fileSize"`
				ResType  int    `json:"resType"`
				CTime    int64  `json:"ctime"`
				UTime    int64  `json:"utime"`
			} `json:"list"`
		}
		if err := b.postAPI(ctx, "/userres/v1/file/get_file_list", map[string]any{
			"parentId": parentID,
			"page":     page,
			"pageSize": listPageSize,
			"orderBy":  3,
			"sortType": 1,
		}, &data); err != nil {
			return nil, err
		}

		for _, item := range data.List {
			mod := item.UTime
			if mod <= 0 {
				mod = item.CTime
			}
			out = append(out, guangyaFile{
				FileID:   strings.TrimSpace(item.FileID),
				Name:     item.FileName,
				IsDir:    item.ResType == 2,
				Size:     item.FileSize,
				Modified: mod,
			})
		}
		if len(data.List) < listPageSize {
			break
		}
		if data.Total > 0 && len(out) >= data.Total {
			break
		}
	}
	return out, nil
}

func (b *httpGuangYaBackend) GetDownloadURL(ctx context.Context, fileID string) (string, error) {
	var data struct {
		SignedURL   string `json:"signedURL"`
		DownloadURL string `json:"downloadUrl"`
	}
	if err := b.postAPI(ctx, "/nd.bizuserres.s/v1/get_res_download_url", map[string]any{
		"fileId": strings.TrimSpace(fileID),
	}, &data); err != nil {
		return "", err
	}
	u := strings.TrimSpace(data.SignedURL)
	if u == "" {
		u = strings.TrimSpace(data.DownloadURL)
	}
	if u == "" {
		return "", errors.New("guangyapan returned empty download url")
	}
	return u, nil
}

type guangyaResolveData struct {
	URL       string `json:"url"`
	BTResInfo *struct {
		FileName string `json:"fileName"`
		Subfiles []struct {
			FileIndex *int `json:"fileIndex"`
		} `json:"subfiles"`
	} `json:"btResInfo"`
}

func (b *httpGuangYaBackend) CreateOfflineTask(ctx context.Context, rawURL, parentID string) (*guangyaOfflineTask, error) {
	var resolved guangyaResolveData
	if err := b.postAPI(ctx, "/cloudcollection/v1/resolve_res", map[string]any{
		"url": rawURL,
	}, &resolved); err != nil {
		return nil, err
	}

	taskURL := strings.TrimSpace(resolved.URL)
	if taskURL == "" {
		taskURL = rawURL
	}
	name := deriveGuangYaTaskName(resolved, taskURL)

	body := map[string]any{
		"url":      taskURL,
		"parentId": parentID,
		"newName":  name,
	}
	if resolved.BTResInfo != nil && len(resolved.BTResInfo.Subfiles) > 0 {
		indexes := make([]int, 0, len(resolved.BTResInfo.Subfiles))
		for i, sf := range resolved.BTResInfo.Subfiles {
			if sf.FileIndex != nil {
				indexes = append(indexes, *sf.FileIndex)
			} else {
				indexes = append(indexes, i)
			}
		}
		body["fileIndexes"] = indexes
	}

	var data struct {
		TaskID string `json:"taskId"`
	}
	if err := b.postAPI(ctx, "/cloudcollection/v1/create_task", body, &data); err != nil {
		return nil, err
	}
	if strings.TrimSpace(data.TaskID) == "" {
		return nil, errors.New("guangyapan returned empty offline taskId")
	}
	return &guangyaOfflineTask{
		TaskID:   strings.TrimSpace(data.TaskID),
		FileName: name,
	}, nil
}

func (b *httpGuangYaBackend) ListOfflineTasks(ctx context.Context, taskIDs []string) ([]guangyaOfflineTask, error) {
	body := map[string]any{}
	if len(taskIDs) > 0 {
		body["taskIds"] = taskIDs
	}
	var data struct {
		List []struct {
			TaskID    string `json:"taskId"`
			FileName  string `json:"fileName"`
			TotalSize int64  `json:"totalSize"`
			Status    int    `json:"status"`
			Progress  int    `json:"progress"`
			FileID    string `json:"fileId"`
			IsDir     bool   `json:"isDir"`
		} `json:"list"`
	}
	if err := b.postAPI(ctx, "/cloudcollection/v1/list_task", body, &data); err != nil {
		return nil, err
	}
	out := make([]guangyaOfflineTask, 0, len(data.List))
	for _, t := range data.List {
		out = append(out, guangyaOfflineTask{
			TaskID:    strings.TrimSpace(t.TaskID),
			FileName:  t.FileName,
			TotalSize: t.TotalSize,
			Status:    t.Status,
			Progress:  t.Progress,
			FileID:    strings.TrimSpace(t.FileID),
			IsDir:     t.IsDir,
		})
	}
	return out, nil
}

func (b *httpGuangYaBackend) DeleteOfflineTasks(ctx context.Context, taskIDs []string) error {
	if len(taskIDs) == 0 {
		return nil
	}
	return b.postAPI(ctx, "/cloudcollection/v2/delete_task", map[string]any{
		"taskIds": taskIDs,
	}, nil)
}

func deriveGuangYaTaskName(resolved guangyaResolveData, rawURL string) string {
	if resolved.BTResInfo != nil && strings.TrimSpace(resolved.BTResInfo.FileName) != "" {
		return strings.TrimSpace(resolved.BTResInfo.FileName)
	}
	if u, err := url.Parse(rawURL); err == nil {
		base := strings.TrimSpace(stdpath.Base(u.Path))
		if base != "" && base != "." && base != "/" {
			if decoded, uErr := url.PathUnescape(base); uErr == nil {
				base = decoded
			}
			return base
		}
	}
	return "offline_download"
}
