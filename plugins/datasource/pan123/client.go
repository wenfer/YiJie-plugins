package main

import (
	"bytes"
	"context"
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
	defaultPan123BaseURL = "https://open-api.123pan.com"
	maxHTTPBodyBytes     = 16 * 1024 * 1024
	maxListPages         = 50
	listPageLimit        = 100
	tokenRefreshMargin   = 5 * time.Minute
	defaultTokenTTL      = 24 * time.Hour
)

var (
	errPan123Auth      = errors.New("123pan auth invalid or expired")
	errPan123RateLimit = errors.New("123pan rate limited")
	errPan123NotFound  = errors.New("123pan resource not found")
)

type pan123File struct {
	FileID   int64
	Name     string
	IsDir    bool
	Size     int64
	ETag     string
	UpdateAt int64
}

type pan123Backend interface {
	CheckAuth(ctx context.Context) error
	List(ctx context.Context, parentFileID int64) ([]pan123File, error)
	GetDownloadURL(ctx context.Context, fileID int64) (string, error)
}

type httpPan123Backend struct {
	httpCli      *http.Client
	baseURL      string
	clientID     string
	clientSecret string
	nowFunc      func() time.Time

	tokenMu     sync.Mutex
	accessToken string
	tokenExpiry time.Time
}

func newHTTPPan123Backend(clientID, clientSecret string) (pan123Backend, error) {
	return newHTTPPan123BackendWithGuard(clientID, clientSecret, cloudguard.New(cloudguard.Config{
		MinInterval:   400 * time.Millisecond,
		MaxJitter:     200 * time.Millisecond,
		InitialCool:   3 * time.Minute,
		MaxCool:       30 * time.Minute,
		BackoffFactor: 2.0,
	}))
}

func newHTTPPan123BackendWithGuard(clientID, clientSecret string, g *cloudguard.Guard) (pan123Backend, error) {
	httpCli := pluginv2.HTTPClientWithPermissions(pan123Manifest().Permissions, 30*time.Second)
	httpCli.Transport = cloudguard.WrapTransport(httpCli.Transport, cloudguard.TransportOptions{
		Guard:        g,
		CheckHTMLWAF: true,
	})
	return &httpPan123Backend{
		httpCli:      httpCli,
		baseURL:      defaultPan123BaseURL,
		clientID:     strings.TrimSpace(clientID),
		clientSecret: strings.TrimSpace(clientSecret),
		nowFunc:      time.Now,
	}, nil
}

func (b *httpPan123Backend) now() time.Time {
	if b.nowFunc != nil {
		return b.nowFunc()
	}
	return time.Now()
}

func (b *httpPan123Backend) getAccessToken(ctx context.Context, forceRefresh bool) (string, error) {
	if b.clientID == "" || b.clientSecret == "" {
		return "", errPan123Auth
	}

	b.tokenMu.Lock()
	defer b.tokenMu.Unlock()

	now := b.now()
	if !forceRefresh && b.accessToken != "" && now.Add(tokenRefreshMargin).Before(b.tokenExpiry) {
		return b.accessToken, nil
	}

	payload, err := json.Marshal(map[string]string{
		"clientID":     b.clientID,
		"clientSecret": b.clientSecret,
	})
	if err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(b.baseURL, "/")+"/api/v1/access_token", bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Platform", "open_platform")

	resp, err := b.httpCli.Do(req)
	if err != nil {
		return "", fmt.Errorf("request 123pan access_token failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxHTTPBodyBytes))
	if err != nil {
		return "", err
	}

	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusMethodNotAllowed {
		return "", errPan123RateLimit
	}

	var parsed struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Data    struct {
			AccessToken string `json:"accessToken"`
			ExpiredAt   string `json:"expiredAt"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return "", errPan123Auth
		}
		return "", fmt.Errorf("decode 123pan access_token (HTTP %d): %w", resp.StatusCode, err)
	}

	if resp.StatusCode == http.StatusUnauthorized || parsed.Code == 401 {
		return "", errPan123Auth
	}
	if parsed.Code == 429 {
		return "", errPan123RateLimit
	}
	if parsed.Code != 0 || strings.TrimSpace(parsed.Data.AccessToken) == "" {
		msg := strings.TrimSpace(parsed.Message)
		if isPan123AuthMessage(msg) {
			return "", fmt.Errorf("%w: %s", errPan123Auth, msg)
		}
		return "", fmt.Errorf("123pan access_token error (code=%d): %s", parsed.Code, msg)
	}

	exp := parse123Time(parsed.Data.ExpiredAt)
	if exp.IsZero() {
		exp = now.Add(defaultTokenTTL)
	}
	b.accessToken = strings.TrimSpace(parsed.Data.AccessToken)
	b.tokenExpiry = exp
	return b.accessToken, nil
}

func (b *httpPan123Backend) doAPI(ctx context.Context, method, endpointPath string, query url.Values, bodyObj any, out any) error {
	for attempt := 0; attempt < 2; attempt++ {
		tok, err := b.getAccessToken(ctx, attempt > 0)
		if err != nil {
			return err
		}

		fullURL := strings.TrimRight(b.baseURL, "/") + endpointPath
		if len(query) > 0 {
			fullURL += "?" + query.Encode()
		}

		var bodyReader io.Reader
		if bodyObj != nil {
			raw, mErr := json.Marshal(bodyObj)
			if mErr != nil {
				return mErr
			}
			bodyReader = bytes.NewReader(raw)
		}

		req, err := http.NewRequestWithContext(ctx, method, fullURL, bodyReader)
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Platform", "open_platform")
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
			return errPan123RateLimit
		}
		if resp.StatusCode == http.StatusUnauthorized {
			if attempt == 0 {
				continue
			}
			return errPan123Auth
		}

		var envelope struct {
			Code    int             `json:"code"`
			Message string          `json:"message"`
			Data    json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(rawBody, &envelope); err != nil {
			return fmt.Errorf("123pan %s invalid JSON (HTTP %d): %w", endpointPath, resp.StatusCode, err)
		}

		if envelope.Code == 401 {
			if attempt == 0 {
				continue
			}
			return errPan123Auth
		}
		if envelope.Code == 429 {
			return errPan123RateLimit
		}
		if envelope.Code != 0 {
			msg := strings.TrimSpace(envelope.Message)
			if isPan123NotFoundMessage(msg) {
				return fmt.Errorf("%w: %s", errPan123NotFound, msg)
			}
			if isPan123AuthMessage(msg) {
				return fmt.Errorf("%w: %s", errPan123Auth, msg)
			}
			return fmt.Errorf("123pan %s error (code=%d): %s", endpointPath, envelope.Code, msg)
		}

		if out != nil && len(envelope.Data) > 0 && string(envelope.Data) != "null" {
			if err := json.Unmarshal(envelope.Data, out); err != nil {
				return fmt.Errorf("123pan %s decode data: %w", endpointPath, err)
			}
		}
		return nil
	}
	return errPan123Auth
}

func (b *httpPan123Backend) CheckAuth(ctx context.Context) error {
	var data struct {
		UID int64 `json:"uid"`
	}
	return b.doAPI(ctx, http.MethodGet, "/api/v1/user/info", nil, nil, &data)
}

func (b *httpPan123Backend) List(ctx context.Context, parentFileID int64) ([]pan123File, error) {
	var files []pan123File
	lastFileID := int64(0)

	for page := 0; page < maxListPages; page++ {
		q := url.Values{}
		q.Set("parentFileId", strconv.FormatInt(parentFileID, 10))
		q.Set("limit", strconv.Itoa(listPageLimit))
		if lastFileID > 0 {
			q.Set("lastFileId", strconv.FormatInt(lastFileID, 10))
		}

		var data struct {
			LastFileId int64 `json:"lastFileId"`
			FileList   []struct {
				FileID   int64  `json:"fileId"`
				Filename string `json:"filename"`
				Type     int    `json:"type"`
				Size     int64  `json:"size"`
				ETag     string `json:"etag"`
				Trashed  int    `json:"trashed"`
				UpdateAt string `json:"updateAt"`
				CreateAt string `json:"createAt"`
			} `json:"fileList"`
		}
		if err := b.doAPI(ctx, http.MethodGet, "/api/v2/file/list", q, nil, &data); err != nil {
			return nil, err
		}

		for _, item := range data.FileList {
			if item.Trashed != 0 || item.FileID <= 0 {
				continue
			}
			ts := parse123Time(item.UpdateAt)
			if ts.IsZero() {
				ts = parse123Time(item.CreateAt)
			}
			var modUnix int64
			if !ts.IsZero() {
				modUnix = ts.Unix()
			}
			files = append(files, pan123File{
				FileID:   item.FileID,
				Name:     item.Filename,
				IsDir:    item.Type == 1,
				Size:     item.Size,
				ETag:     strings.TrimSpace(item.ETag),
				UpdateAt: modUnix,
			})
		}

		if data.LastFileId <= 0 {
			break
		}
		lastFileID = data.LastFileId
	}
	return files, nil
}

func (b *httpPan123Backend) GetDownloadURL(ctx context.Context, fileID int64) (string, error) {
	q := url.Values{}
	q.Set("fileId", strconv.FormatInt(fileID, 10))
	var data struct {
		DownloadURL string `json:"downloadUrl"`
	}
	if err := b.doAPI(ctx, http.MethodGet, "/api/v1/file/download_info", q, nil, &data); err != nil {
		return "", err
	}
	dl := strings.TrimSpace(data.DownloadURL)
	if dl == "" {
		return "", errors.New("123pan returned empty downloadUrl")
	}
	return dl, nil
}

func parse123Time(raw string) time.Time {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}
	}
	for _, layout := range []string{
		time.RFC3339,
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05",
	} {
		if layout == time.RFC3339 {
			if t, err := time.Parse(layout, s); err == nil {
				return t
			}
			continue
		}
		if t, err := time.ParseInLocation(layout, s, time.FixedZone("CST", 8*3600)); err == nil {
			return t
		}
	}
	return time.Time{}
}

func isPan123AuthMessage(msg string) bool {
	low := strings.ToLower(msg)
	return strings.Contains(low, "token") || strings.Contains(low, "client") || strings.Contains(low, "auth") || strings.Contains(low, "密钥") || strings.Contains(low, "凭证")
}

func isPan123NotFoundMessage(msg string) bool {
	low := strings.ToLower(msg)
	return strings.Contains(low, "not found") || strings.Contains(low, "不存在")
}
