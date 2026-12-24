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
	"strings"
	"sync"
	"time"

	"github.com/wenfer/YiJie-plugins/internal/cloudguard"
	"github.com/wenfer/YiJie-plugins/sdk/pluginv2"
)

const (
	defaultPikPakAuthBase  = "https://user.mypikpak.com"
	defaultPikPakDriveBase = "https://api-drive.mypikpak.com"
	pikpakWebClientID      = "YUMx5nI8ZU8Ap8pm"
	pikpakWebClientSecret  = "dbw2OtmVEeuUvIptb1Coyg"
	maxHTTPBodyBytes       = 16 * 1024 * 1024
	maxListPages           = 50
	tokenRefreshMargin     = 5 * time.Minute
	defaultTokenTTL        = 2 * time.Hour
)

var (
	errPikPakAuth      = errors.New("pikpak auth invalid or expired")
	errPikPakCaptcha   = errors.New("账号登录触发安全验证，请在配置中改用刷新令牌（refresh_token）登录")
	errPikPakRateLimit = errors.New("pikpak rate limited")
	errPikPakNotFound  = errors.New("pikpak resource not found")
)

type pikpakMedia struct {
	URL       string
	MimeType  string
	IsDefault bool
}

type pikpakFile struct {
	ID             string
	Name           string
	Kind           string
	IsDir          bool
	Size           int64
	Hash           string
	MimeType       string
	ModifiedUnix   int64
	WebContentLink string
	Medias         []pikpakMedia
}

type pikpakTask struct {
	ID       string
	Phase    string
	Progress int
	FileID   string
	FileName string
	Message  string
}

type pikpakBackend interface {
	CheckAuth(ctx context.Context) error
	List(ctx context.Context, parentID string) ([]pikpakFile, error)
	GetFile(ctx context.Context, fileID string) (*pikpakFile, error)
	CreateOfflineTask(ctx context.Context, rawURL, parentID string) (*pikpakTask, error)
	GetTask(ctx context.Context, taskID string) (*pikpakTask, error)
	DeleteTask(ctx context.Context, taskID string) error
}

type httpPikPakBackend struct {
	httpCli      *http.Client
	authBaseURL  string
	driveBaseURL string
	clientID     string
	clientSecret string
	username     string
	password     string
	nowFunc      func() time.Time

	tokenMu      sync.Mutex
	refreshToken string
	accessToken  string
	tokenExpiry  time.Time
}

func newHTTPPikPakBackend(refreshToken, username, password string) (pikpakBackend, error) {
	return newHTTPPikPakBackendWithGuard(refreshToken, username, password, cloudguard.New(cloudguard.Config{
		MinInterval:   400 * time.Millisecond,
		MaxJitter:     200 * time.Millisecond,
		InitialCool:   3 * time.Minute,
		MaxCool:       30 * time.Minute,
		BackoffFactor: 2.0,
	}))
}

func newHTTPPikPakBackendWithGuard(refreshToken, username, password string, g *cloudguard.Guard) (pikpakBackend, error) {
	httpCli := pluginv2.HTTPClientWithPermissions(pikpakManifest().Permissions, 30*time.Second)
	httpCli.Transport = cloudguard.WrapTransport(httpCli.Transport, cloudguard.TransportOptions{
		Guard:        g,
		CheckHTMLWAF: true,
	})
	return &httpPikPakBackend{
		httpCli:      httpCli,
		authBaseURL:  defaultPikPakAuthBase,
		driveBaseURL: defaultPikPakDriveBase,
		clientID:     pikpakWebClientID,
		clientSecret: pikpakWebClientSecret,
		refreshToken: strings.TrimSpace(refreshToken),
		username:     strings.TrimSpace(username),
		password:     password,
		nowFunc:      time.Now,
	}, nil
}

func (b *httpPikPakBackend) now() time.Time {
	if b.nowFunc != nil {
		return b.nowFunc()
	}
	return time.Now()
}

func (b *httpPikPakBackend) ensureAccessToken(ctx context.Context, forceRefresh bool) (string, error) {
	b.tokenMu.Lock()
	defer b.tokenMu.Unlock()

	now := b.now()
	if !forceRefresh && b.accessToken != "" && now.Add(tokenRefreshMargin).Before(b.tokenExpiry) {
		return b.accessToken, nil
	}

	var endpoint string
	var bodyMap map[string]any
	if b.refreshToken != "" {
		endpoint = strings.TrimRight(b.authBaseURL, "/") + "/v1/auth/token"
		bodyMap = map[string]any{
			"client_id":     b.clientID,
			"client_secret": b.clientSecret,
			"grant_type":    "refresh_token",
			"refresh_token": b.refreshToken,
		}
	} else if b.username != "" && b.password != "" {
		endpoint = strings.TrimRight(b.authBaseURL, "/") + "/v1/auth/signin"
		bodyMap = map[string]any{
			"client_id":     b.clientID,
			"client_secret": b.clientSecret,
			"username":      b.username,
			"password":      b.password,
			"grant_type":    "password",
		}
	} else {
		return "", errPikPakAuth
	}

	raw, err := json.Marshal(bodyMap)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := b.httpCli.Do(req)
	if err != nil {
		return "", fmt.Errorf("request pikpak auth failed: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, maxHTTPBodyBytes))
	if err != nil {
		return "", err
	}
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusMethodNotAllowed {
		return "", errPikPakRateLimit
	}

	var parsed struct {
		AccessToken      string `json:"access_token"`
		RefreshToken     string `json:"refresh_token"`
		ExpiresIn        int64  `json:"expires_in"`
		Error            string `json:"error"`
		ErrorCode        int    `json:"error_code"`
		ErrorDescription string `json:"error_description"`
		CaptchaToken     string `json:"captcha_token"`
	}
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return "", errPikPakAuth
		}
		return "", fmt.Errorf("decode pikpak auth response (HTTP %d): %w", resp.StatusCode, err)
	}

	if isPikPakCaptchaError(parsed.Error, parsed.ErrorDescription, parsed.ErrorCode) {
		return "", errPikPakCaptcha
	}
	if resp.StatusCode >= 400 || parsed.Error != "" || strings.TrimSpace(parsed.AccessToken) == "" {
		msg := strings.TrimSpace(parsed.ErrorDescription)
		if msg == "" {
			msg = strings.TrimSpace(parsed.Error)
		}
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusBadRequest || strings.Contains(strings.ToLower(parsed.Error), "invalid") {
			return "", fmt.Errorf("%w: %s", errPikPakAuth, msg)
		}
		return "", fmt.Errorf("pikpak auth error (HTTP %d code=%d): %s", resp.StatusCode, parsed.ErrorCode, msg)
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

func (b *httpPikPakBackend) doDrive(ctx context.Context, method, endpointPath string, query url.Values, reqBody any, out any) error {
	for attempt := 0; attempt < 2; attempt++ {
		tok, err := b.ensureAccessToken(ctx, attempt > 0)
		if err != nil {
			return err
		}

		fullURL := strings.TrimRight(b.driveBaseURL, "/") + endpointPath
		if len(query) > 0 {
			fullURL += "?" + query.Encode()
		}

		var bodyReader io.Reader
		if reqBody != nil {
			raw, mErr := json.Marshal(reqBody)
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
			return errPikPakRateLimit
		}
		if resp.StatusCode == http.StatusUnauthorized {
			if attempt == 0 {
				continue
			}
			return errPikPakAuth
		}
		if resp.StatusCode == http.StatusNotFound {
			return errPikPakNotFound
		}

		if resp.StatusCode >= 400 {
			var errObj struct {
				Error            string `json:"error"`
				ErrorCode        int    `json:"error_code"`
				ErrorDescription string `json:"error_description"`
			}
			_ = json.Unmarshal(rawBody, &errObj)
			if isPikPakCaptchaError(errObj.Error, errObj.ErrorDescription, errObj.ErrorCode) {
				return errPikPakCaptcha
			}
			msg := strings.TrimSpace(errObj.ErrorDescription)
			if msg == "" {
				msg = strings.TrimSpace(errObj.Error)
			}
			if strings.Contains(strings.ToLower(errObj.Error), "unauthenticated") || strings.Contains(strings.ToLower(errObj.Error), "token") {
				if attempt == 0 {
					continue
				}
				return fmt.Errorf("%w: %s", errPikPakAuth, msg)
			}
			if strings.Contains(strings.ToLower(errObj.Error), "not_found") {
				return fmt.Errorf("%w: %s", errPikPakNotFound, msg)
			}
			return fmt.Errorf("pikpak %s HTTP %d (%s): %s", endpointPath, resp.StatusCode, errObj.Error, msg)
		}

		if out != nil && len(rawBody) > 0 {
			if err := json.Unmarshal(rawBody, out); err != nil {
				return fmt.Errorf("pikpak %s decode response: %w", endpointPath, err)
			}
		}
		return nil
	}
	return errPikPakAuth
}

func (b *httpPikPakBackend) CheckAuth(ctx context.Context) error {
	q := url.Values{}
	q.Set("limit", "1")
	var out struct {
		Files []json.RawMessage `json:"files"`
	}
	return b.doDrive(ctx, http.MethodGet, "/drive/v1/files", q, nil, &out)
}

type rawPikPakFile struct {
	ID             string `json:"id"`
	Kind           string `json:"kind"`
	Name           string `json:"name"`
	Size           string `json:"size"`
	MimeType       string `json:"mime_type"`
	Hash           string `json:"hash"`
	Trashed        bool   `json:"trashed"`
	ModifiedTime   string `json:"modified_time"`
	CreatedTime    string `json:"created_time"`
	WebContentLink string `json:"web_content_link"`
	Medias         []struct {
		Link struct {
			URL string `json:"url"`
		} `json:"link"`
		MimeType  string `json:"mime_type"`
		IsDefault bool   `json:"is_default"`
	} `json:"medias"`
}

func (r rawPikPakFile) toFile() pikpakFile {
	var sz int64
	if s := strings.TrimSpace(r.Size); s != "" {
		_, _ = fmt.Sscan(s, &sz)
	}
	var modUnix int64
	if t, err := time.Parse(time.RFC3339, strings.TrimSpace(r.ModifiedTime)); err == nil {
		modUnix = t.Unix()
	} else if t, err := time.Parse(time.RFC3339, strings.TrimSpace(r.CreatedTime)); err == nil {
		modUnix = t.Unix()
	}
	medias := make([]pikpakMedia, 0, len(r.Medias))
	for _, m := range r.Medias {
		if u := strings.TrimSpace(m.Link.URL); u != "" {
			medias = append(medias, pikpakMedia{
				URL:       u,
				MimeType:  strings.TrimSpace(m.MimeType),
				IsDefault: m.IsDefault,
			})
		}
	}
	return pikpakFile{
		ID:             strings.TrimSpace(r.ID),
		Name:           r.Name,
		Kind:           strings.TrimSpace(r.Kind),
		IsDir:          strings.EqualFold(strings.TrimSpace(r.Kind), "drive#folder"),
		Size:           sz,
		Hash:           strings.TrimSpace(r.Hash),
		MimeType:       strings.TrimSpace(r.MimeType),
		ModifiedUnix:   modUnix,
		WebContentLink: strings.TrimSpace(r.WebContentLink),
		Medias:         medias,
	}
}

func (b *httpPikPakBackend) List(ctx context.Context, parentID string) ([]pikpakFile, error) {
	var out []pikpakFile
	pageToken := ""
	for page := 0; page < maxListPages; page++ {
		q := url.Values{}
		q.Set("parent_id", strings.TrimSpace(parentID))
		q.Set("limit", "100")
		q.Set("filters", `{"trashed":{"eq":false}}`)
		if pageToken != "" {
			q.Set("page_token", pageToken)
		}
		var resp struct {
			Files         []rawPikPakFile `json:"files"`
			NextPageToken string          `json:"next_page_token"`
		}
		if err := b.doDrive(ctx, http.MethodGet, "/drive/v1/files", q, nil, &resp); err != nil {
			return nil, err
		}
		for _, item := range resp.Files {
			if item.Trashed || strings.TrimSpace(item.ID) == "" {
				continue
			}
			out = append(out, item.toFile())
		}
		pageToken = strings.TrimSpace(resp.NextPageToken)
		if pageToken == "" {
			break
		}
	}
	return out, nil
}

func (b *httpPikPakBackend) GetFile(ctx context.Context, fileID string) (*pikpakFile, error) {
	q := url.Values{}
	q.Set("_magic", "2021")
	q.Set("usage", "CACHE")
	q.Set("thumbnail_size", "SIZE_LARGE")
	var resp rawPikPakFile
	if err := b.doDrive(ctx, http.MethodGet, "/drive/v1/files/"+url.PathEscape(strings.TrimSpace(fileID)), q, nil, &resp); err != nil {
		return nil, err
	}
	f := resp.toFile()
	return &f, nil
}

func (b *httpPikPakBackend) CreateOfflineTask(ctx context.Context, rawURL, parentID string) (*pikpakTask, error) {
	payload := map[string]any{
		"kind":        "drive#file",
		"upload_type": "UPLOAD_TYPE_URL",
		"url":         map[string]string{"url": rawURL},
		"parent_id":   strings.TrimSpace(parentID),
		"folder_type": "DOWNLOAD",
	}
	var resp struct {
		Task struct {
			ID       string `json:"id"`
			Phase    string `json:"phase"`
			Progress int    `json:"progress"`
			FileID   string `json:"file_id"`
			FileName string `json:"file_name"`
			Message  string `json:"message"`
		} `json:"task"`
	}
	if err := b.doDrive(ctx, http.MethodPost, "/drive/v1/files", nil, payload, &resp); err != nil {
		return nil, err
	}
	if strings.TrimSpace(resp.Task.ID) == "" {
		return nil, errors.New("pikpak returned empty offline task id")
	}
	return &pikpakTask{
		ID:       strings.TrimSpace(resp.Task.ID),
		Phase:    strings.TrimSpace(resp.Task.Phase),
		Progress: resp.Task.Progress,
		FileID:   strings.TrimSpace(resp.Task.FileID),
		FileName: strings.TrimSpace(resp.Task.FileName),
		Message:  strings.TrimSpace(resp.Task.Message),
	}, nil
}

func (b *httpPikPakBackend) GetTask(ctx context.Context, taskID string) (*pikpakTask, error) {
	var resp struct {
		ID       string `json:"id"`
		Phase    string `json:"phase"`
		Progress int    `json:"progress"`
		FileID   string `json:"file_id"`
		FileName string `json:"file_name"`
		Message  string `json:"message"`
	}
	if err := b.doDrive(ctx, http.MethodGet, "/drive/v1/tasks/"+url.PathEscape(strings.TrimSpace(taskID)), nil, nil, &resp); err != nil {
		return nil, err
	}
	return &pikpakTask{
		ID:       strings.TrimSpace(resp.ID),
		Phase:    strings.TrimSpace(resp.Phase),
		Progress: resp.Progress,
		FileID:   strings.TrimSpace(resp.FileID),
		FileName: strings.TrimSpace(resp.FileName),
		Message:  strings.TrimSpace(resp.Message),
	}, nil
}

func (b *httpPikPakBackend) DeleteTask(ctx context.Context, taskID string) error {
	err := b.doDrive(ctx, http.MethodDelete, "/drive/v1/tasks/"+url.PathEscape(strings.TrimSpace(taskID)), nil, nil, nil)
	if errors.Is(err, errPikPakNotFound) {
		return nil
	}
	return err
}

func isPikPakCaptchaError(errCodeStr, desc string, errCode int) bool {
	combined := strings.ToLower(errCodeStr + " " + desc)
	return errCode == 9 || strings.Contains(combined, "captcha") || strings.Contains(combined, "verification")
}
