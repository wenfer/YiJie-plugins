package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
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
	defaultDriveBaseURL = "https://drive-pc.quark.cn"
	defaultPanBaseURL   = "https://pan.quark.cn"
	defaultUOPBaseURL   = "https://uop.quark.cn"
	defaultQuarkReferer = "https://pan.quark.cn/"
	defaultQuarkOrigin  = "https://pan.quark.cn"
	defaultQuarkUA      = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) quark-cloud-drive/2.5.20 Chrome/100.0.4896.160 Electron/18.3.5.4-b478491100 Safari/537.36 Channel/pckk_other_ch"
	qrCodeURLTemplate   = "https://su.quark.cn/4_eMHBJ?uc_param_str=&token=%s&client_id=532&ssb=weblogin&uc_biz_str=S%%3Acustom%%7CC%%3Atitlebar_fix"

	defaultMinReqInterval = 200 * time.Millisecond
	maxHTTPBodyBytes      = 16 * 1024 * 1024
	maxListPages          = 20
	listPageSize          = 100
)

var (
	errQuarkAuth        = errors.New("quark auth invalid or expired")
	errQuarkRateLimit   = errors.New("quark rate limited")
	errQuarkNotFound    = errors.New("quark resource not found")
	errQuarkSizeLimit   = errors.New("quark download size limit exceeded")
	errQuarkTranscoding = errors.New("quark video is transcoding")
	errQuarkNotVideo    = errors.New("quark file is not a playable video")
)

type quarkFile struct {
	FID         string
	Name        string
	IsDir       bool
	Size        int64
	UpdatedAtMs int64
	CreatedAtMs int64
	FormatType  string
	SHA1        string
}

type quarkDownloadInfo struct {
	URL        string
	FileName   string
	Size       int64
	FormatType string
	Cookie     string
	UserAgent  string
	Referer    string
	Direct     bool
}

type quarkPlayInfo struct {
	URL        string
	Size       int64
	Format     string
	Resolution string
	Cookie     string
	UserAgent  string
	Referer    string
}

type quarkQRSession struct {
	Token     string
	RequestID string
	DeviceID  string
	IsTV      bool
	QRContent string
	QRImage   string
}

type quarkQRPollResult struct {
	State        string
	Message      string
	Cookie       string
	RefreshToken string
	AccessToken  string
	ExpiresIn    int
	DeviceID     string
}

// quarkBackend isolates Quark API calls so unit tests can mock all network calls.
type quarkBackend interface {
	CheckAuth(ctx context.Context) error
	List(ctx context.Context, parentFID string) ([]quarkFile, error)
	GetDownloadURL(ctx context.Context, fid string) (*quarkDownloadInfo, error)
	GetPlayStream(ctx context.Context, fid string) (*quarkPlayInfo, error)
	QRStart(ctx context.Context) (*quarkQRSession, error)
	QRPoll(ctx context.Context, sess *quarkQRSession) (*quarkQRPollResult, error)
}

type cookieStore struct {
	mu      sync.RWMutex
	keys    []string
	vals    map[string]string
	origKey map[string]string
}

func newCookieStore(raw string) *cookieStore {
	cs := &cookieStore{
		vals:    make(map[string]string),
		origKey: make(map[string]string),
	}
	s := strings.TrimSpace(raw)
	if s == "" {
		return cs
	}
	s = strings.NewReplacer("\r", "", "\n", " ").Replace(s)
	s = strings.TrimSpace(s)
	if len(s) >= 2 && ((s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'')) {
		s = strings.TrimSpace(s[1 : len(s)-1])
	}
	if len(s) >= 7 && strings.EqualFold(s[:7], "cookie:") {
		s = strings.TrimSpace(s[7:])
	}

	for _, item := range strings.Split(s, ";") {
		part := strings.TrimSpace(item)
		if part == "" {
			continue
		}
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		key := strings.TrimSpace(k)
		if key == "" {
			continue
		}
		lower := strings.ToLower(key)
		if _, exists := cs.vals[lower]; !exists {
			cs.keys = append(cs.keys, lower)
			cs.origKey[lower] = key
		}
		cs.vals[lower] = strings.TrimSpace(v)
	}
	return cs
}

// normalizeQuarkCookie cleans a user-pasted Cookie header and deduplicates keys while preserving order.
func normalizeQuarkCookie(raw string) string {
	return newCookieStore(raw).header()
}

func (cs *cookieStore) header() string {
	if cs == nil {
		return ""
	}
	cs.mu.RLock()
	defer cs.mu.RUnlock()
	if len(cs.keys) == 0 {
		return ""
	}
	parts := make([]string, 0, len(cs.keys))
	for _, lk := range cs.keys {
		if val, ok := cs.vals[lk]; ok {
			parts = append(parts, cs.origKey[lk]+"="+val)
		}
	}
	return strings.Join(parts, "; ")
}

func (cs *cookieStore) hasAnyKey(names ...string) bool {
	if cs == nil {
		return false
	}
	cs.mu.RLock()
	defer cs.mu.RUnlock()
	for _, name := range names {
		if val, ok := cs.vals[strings.ToLower(name)]; ok && val != "" {
			return true
		}
	}
	return false
}

func (cs *cookieStore) merge(cookies []*http.Cookie) {
	if cs == nil || len(cookies) == 0 {
		return
	}
	cs.mu.Lock()
	defer cs.mu.Unlock()
	for _, c := range cookies {
		if c == nil {
			continue
		}
		name := strings.TrimSpace(c.Name)
		if name == "" {
			continue
		}
		lower := strings.ToLower(name)
		if c.MaxAge < 0 {
			delete(cs.vals, lower)
			delete(cs.origKey, lower)
			for i, k := range cs.keys {
				if k == lower {
					cs.keys = append(cs.keys[:i], cs.keys[i+1:]...)
					break
				}
			}
			continue
		}
		if _, exists := cs.vals[lower]; !exists {
			cs.keys = append(cs.keys, lower)
			cs.origKey[lower] = name
		}
		cs.vals[lower] = c.Value
	}
}

type httpQuarkBackend struct {
	httpCli        *http.Client
	guard          *cloudguard.Guard
	driveBaseURL   string
	panBaseURL     string
	uopBaseURL     string
	referer        string
	origin         string
	userAgent      string
	cookies        *cookieStore
	rateMu         sync.Mutex
	lastReqAt      time.Time
	minReqInterval time.Duration
}

func newHTTPQuarkBackend(cookie string) (quarkBackend, error) {
	return newHTTPQuarkBackendWithGuard(cookie, cloudguard.New(cloudguard.Config{
		MinInterval:   600 * time.Millisecond,
		MaxJitter:     300 * time.Millisecond,
		InitialCool:   3 * time.Minute,
		MaxCool:       30 * time.Minute,
		BackoffFactor: 2.0,
	}))
}

func newHTTPQuarkBackendWithGuard(cookie string, g *cloudguard.Guard) (quarkBackend, error) {
	httpCli := pluginv2.HTTPClientWithPermissions(quarkManifest().Permissions, 30*time.Second)
	httpCli.Transport = cloudguard.WrapTransport(httpCli.Transport, cloudguard.TransportOptions{
		Guard:        g,
		CheckHTMLWAF: true,
	})
	return &httpQuarkBackend{
		httpCli:        httpCli,
		guard:          g,
		driveBaseURL:   defaultDriveBaseURL,
		panBaseURL:     defaultPanBaseURL,
		uopBaseURL:     defaultUOPBaseURL,
		referer:        defaultQuarkReferer,
		origin:         defaultQuarkOrigin,
		userAgent:      defaultQuarkUA,
		cookies:        newCookieStore(cookie),
		minReqInterval: defaultMinReqInterval,
	}, nil
}

func (b *httpQuarkBackend) waitRateSlot(ctx context.Context) error {
	if b.guard != nil || b.minReqInterval <= 0 {
		return nil
	}
	b.rateMu.Lock()
	defer b.rateMu.Unlock()
	now := time.Now()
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
	b.lastReqAt = time.Now()
	return nil
}

func (b *httpQuarkBackend) doRequest(
	ctx context.Context,
	method string,
	rawURL string,
	body any,
	store *cookieStore,
) ([]byte, int, error) {
	if err := b.waitRateSlot(ctx); err != nil {
		return nil, 0, err
	}

	var bodyReader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, 0, err
		}
		bodyReader = bytes.NewReader(raw)
	}

	req, err := http.NewRequestWithContext(ctx, method, rawURL, bodyReader)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("User-Agent", b.userAgent)
	req.Header.Set("Accept", "application/json, text/plain, */*")
	if b.referer != "" {
		req.Header.Set("Referer", b.referer)
	}
	if b.origin != "" {
		req.Header.Set("Origin", b.origin)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if store != nil {
		if ch := store.header(); ch != "" {
			req.Header.Set("Cookie", ch)
		}
	}

	resp, err := b.httpCli.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()

	if store != nil {
		store.merge(resp.Cookies())
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxHTTPBodyBytes))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	return data, resp.StatusCode, nil
}

func (b *httpQuarkBackend) doJSON(
	ctx context.Context,
	method string,
	rawURL string,
	reqBody any,
	store *cookieStore,
	out any,
) error {
	raw, httpCode, err := b.doRequest(ctx, method, rawURL, reqBody, store)
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		if httpCode >= 400 {
			return classifyHTTPAndQuarkCode(httpCode, 0, http.StatusText(httpCode))
		}
		return fmt.Errorf("quark api returned empty response body (http=%d)", httpCode)
	}
	var st quarkAPIStatus
	if err := json.Unmarshal(raw, &st); err != nil {
		if httpCode >= 400 {
			return classifyHTTPAndQuarkCode(httpCode, 0, http.StatusText(httpCode))
		}
		return fmt.Errorf("decode quark status: %w", err)
	}
	if err := classifyHTTPAndQuarkCode(httpCode, st.Code, st.Message); err != nil {
		return err
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("decode quark response: %w", err)
		}
	}
	return nil
}

type quarkAPIStatus struct {
	Status  int    `json:"status"`
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func classifyHTTPAndQuarkCode(httpStatus, code int, msg string) error {
	if httpStatus == http.StatusTooManyRequests || httpStatus == http.StatusMethodNotAllowed || code == 23008 || code == 23012 {
		return fmt.Errorf("%w: %s (http=%d code=%d)", errQuarkRateLimit, msg, httpStatus, code)
	}
	if httpStatus == http.StatusUnauthorized || code == 401 || code == 23002 || code == 23003 || code == 41001 || code == 41002 {
		return fmt.Errorf("%w: %s (http=%d code=%d)", errQuarkAuth, msg, httpStatus, code)
	}
	if httpStatus == http.StatusNotFound || code == 23006 || code == 23007 || code == 404 {
		return fmt.Errorf("%w: %s (http=%d code=%d)", errQuarkNotFound, msg, httpStatus, code)
	}
	if code == 23018 {
		return fmt.Errorf("%w: %s", errQuarkSizeLimit, msg)
	}
	if code == 21002 {
		return fmt.Errorf("%w: %s", errQuarkTranscoding, msg)
	}
	if code == 21005 {
		return fmt.Errorf("%w: %s", errQuarkNotVideo, msg)
	}
	if httpStatus >= 400 || code != 0 {
		if msg == "" {
			msg = fmt.Sprintf("http=%d code=%d", httpStatus, code)
		}
		return fmt.Errorf("quark api error: %s (http=%d code=%d)", msg, httpStatus, code)
	}
	return nil
}

type quarkSortResp struct {
	Data struct {
		List []struct {
			FID        string `json:"fid"`
			FileName   string `json:"file_name"`
			Dir        bool   `json:"dir"`
			Size       int64  `json:"size"`
			LUpdatedAt int64  `json:"l_updated_at"`
			LCreatedAt int64  `json:"l_created_at"`
			FormatType string `json:"format_type"`
			SHA1       string `json:"sha1"`
		} `json:"list"`
	} `json:"data"`
	Metadata struct {
		Total int `json:"_total"`
	} `json:"metadata"`
}

func (b *httpQuarkBackend) listPage(ctx context.Context, parentFID string, page, size int, store *cookieStore) (*quarkSortResp, error) {
	if strings.TrimSpace(parentFID) == "" {
		parentFID = "0"
	}
	u := fmt.Sprintf(
		"%s/1/clouddrive/file/sort?pr=ucpro&fr=pc&uc_param_str=&pdir_fid=%s&_page=%d&_size=%d&_fetch_total=1&_fetch_sub_dirs=0&_sort=file_type:asc,file_name:asc",
		strings.TrimRight(b.driveBaseURL, "/"),
		url.QueryEscape(parentFID),
		page,
		size,
	)
	var parsed quarkSortResp
	if err := b.doJSON(ctx, http.MethodGet, u, nil, store, &parsed); err != nil {
		return nil, err
	}
	return &parsed, nil
}

func (b *httpQuarkBackend) CheckAuth(ctx context.Context) error {
	_, err := b.listPage(ctx, "0", 1, 1, b.cookies)
	return err
}

func (b *httpQuarkBackend) List(ctx context.Context, parentFID string) ([]quarkFile, error) {
	var all []quarkFile
	for page := 1; page <= maxListPages; page++ {
		resp, err := b.listPage(ctx, parentFID, page, listPageSize, b.cookies)
		if err != nil {
			return nil, err
		}
		if len(resp.Data.List) == 0 {
			break
		}
		for _, item := range resp.Data.List {
			all = append(all, quarkFile{
				FID:         strings.TrimSpace(item.FID),
				Name:        item.FileName,
				IsDir:       item.Dir,
				Size:        item.Size,
				UpdatedAtMs: item.LUpdatedAt,
				CreatedAtMs: item.LCreatedAt,
				FormatType:  strings.TrimSpace(item.FormatType),
				SHA1:        strings.TrimSpace(item.SHA1),
			})
		}
		if resp.Metadata.Total > 0 && len(all) >= resp.Metadata.Total {
			break
		}
		if len(resp.Data.List) < listPageSize {
			break
		}
	}
	return all, nil
}

func (b *httpQuarkBackend) GetDownloadURL(ctx context.Context, fid string) (*quarkDownloadInfo, error) {
	u := fmt.Sprintf("%s/1/clouddrive/file/download?pr=ucpro&fr=pc&sys=win32&ve=2.5.20", strings.TrimRight(b.driveBaseURL, "/"))
	var parsed struct {
		Data []struct {
			FileName    string `json:"file_name"`
			Size        int64  `json:"size"`
			FormatType  string `json:"format_type"`
			DownloadURL string `json:"download_url"`
		} `json:"data"`
	}
	if err := b.doJSON(ctx, http.MethodPost, u, map[string]any{"fids": []string{fid}}, b.cookies, &parsed); err != nil {
		return nil, err
	}
	if len(parsed.Data) == 0 || strings.TrimSpace(parsed.Data[0].DownloadURL) == "" {
		return nil, errors.New("quark download response missing download_url")
	}
	item := parsed.Data[0]
	return &quarkDownloadInfo{
		URL:        strings.TrimSpace(item.DownloadURL),
		FileName:   item.FileName,
		Size:       item.Size,
		FormatType: strings.TrimSpace(item.FormatType),
		Cookie:     b.cookies.header(),
		UserAgent:  b.userAgent,
		Referer:    b.referer,
	}, nil
}

type quarkVideoInfo struct {
	URL       string `json:"url"`
	BackupURL string `json:"backup_url"`
	Format    string `json:"format"`
	Size      int64  `json:"size"`
}

var playResPriority = map[string]int{
	"4k":     6,
	"2k":     5,
	"super":  4,
	"high":   3,
	"normal": 2,
	"low":    1,
}

func (b *httpQuarkBackend) GetPlayStream(ctx context.Context, fid string) (*quarkPlayInfo, error) {
	u := fmt.Sprintf("%s/1/clouddrive/file/v2/play?pr=ucpro&fr=pc", strings.TrimRight(b.driveBaseURL, "/"))
	payload := map[string]any{
		"fid":         fid,
		"resolutions": "4k,2k,super,high,normal,low",
		"supports":    "fmp4,m3u8",
	}
	var parsed struct {
		Data struct {
			VideoList []struct {
				Resolution string         `json:"resolution"`
				VideoInfo  quarkVideoInfo `json:"video_info"`
			} `json:"video_list"`
		} `json:"data"`
	}
	if err := b.doJSON(ctx, http.MethodPost, u, payload, b.cookies, &parsed); err != nil {
		return nil, err
	}

	bestScore := -1
	var best *quarkPlayInfo
	for _, item := range parsed.Data.VideoList {
		candidate := strings.TrimSpace(item.VideoInfo.URL)
		if candidate == "" {
			candidate = strings.TrimSpace(item.VideoInfo.BackupURL)
		}
		if candidate == "" {
			continue
		}
		score := playResPriority[strings.ToLower(strings.TrimSpace(item.Resolution))]
		if score > bestScore {
			bestScore = score
			best = &quarkPlayInfo{
				URL:        candidate,
				Size:       item.VideoInfo.Size,
				Format:     strings.TrimSpace(item.VideoInfo.Format),
				Resolution: strings.TrimSpace(item.Resolution),
				Cookie:     b.cookies.header(),
				UserAgent:  b.userAgent,
				Referer:    b.referer,
			}
		}
	}
	if best == nil {
		return nil, errors.New("quark play response missing playable stream url")
	}
	return best, nil
}

func randomRequestID() string {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return fmt.Sprintf("qk%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(buf[:])
}

func (b *httpQuarkBackend) QRStart(ctx context.Context) (*quarkQRSession, error) {
	reqID := randomRequestID()
	u := fmt.Sprintf(
		"%s/cas/ajax/getTokenForQrcodeLogin?client_id=532&v=1.2&request_id=%s",
		strings.TrimRight(b.uopBaseURL, "/"),
		url.QueryEscape(reqID),
	)
	raw, httpCode, err := b.doRequest(ctx, http.MethodGet, u, nil, nil)
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Status  int    `json:"status"`
		Message string `json:"message"`
		Data    struct {
			Members struct {
				Token string `json:"token"`
			} `json:"members"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("decode quark qr start response (http=%d): %w", httpCode, err)
	}
	token := strings.TrimSpace(parsed.Data.Members.Token)
	if parsed.Status != 2000000 || token == "" {
		return nil, fmt.Errorf("quark qr start failed: status=%d msg=%s", parsed.Status, parsed.Message)
	}

	qrURL := fmt.Sprintf(qrCodeURLTemplate, url.QueryEscape(token))
	pngBytes, err := qrcode.Encode(qrURL, qrcode.Medium, 256)
	if err != nil {
		return nil, fmt.Errorf("encode quark qr image: %w", err)
	}
	dataURI := "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBytes)

	return &quarkQRSession{
		Token:     token,
		RequestID: reqID,
		QRContent: qrURL,
		QRImage:   dataURI,
	}, nil
}

func (b *httpQuarkBackend) QRPoll(ctx context.Context, sess *quarkQRSession) (*quarkQRPollResult, error) {
	if sess == nil || strings.TrimSpace(sess.Token) == "" {
		return &quarkQRPollResult{
			State:   pluginv2.QRAuthStateExpired,
			Message: "二维码已过期，请重新获取",
		}, nil
	}
	u := fmt.Sprintf(
		"%s/cas/ajax/getServiceTicketByQrcodeToken?client_id=532&v=1.2&token=%s&request_id=%s",
		strings.TrimRight(b.uopBaseURL, "/"),
		url.QueryEscape(sess.Token),
		url.QueryEscape(sess.RequestID),
	)
	raw, httpCode, err := b.doRequest(ctx, http.MethodGet, u, nil, nil)
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Status  int    `json:"status"`
		Message string `json:"message"`
		Data    struct {
			Members struct {
				ServiceTicket string `json:"service_ticket"`
			} `json:"members"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("decode quark qr poll response (http=%d): %w", httpCode, err)
	}

	switch parsed.Status {
	case 50004001:
		return &quarkQRPollResult{State: pluginv2.QRAuthStateWaiting, Message: "等待扫码"}, nil
	case 50004002:
		return &quarkQRPollResult{State: pluginv2.QRAuthStateScanned, Message: "已扫码，请在手机端确认登录"}, nil
	case 50004003:
		return &quarkQRPollResult{State: pluginv2.QRAuthStateExpired, Message: "二维码已过期，请重新获取"}, nil
	case 50004004:
		return &quarkQRPollResult{State: pluginv2.QRAuthStateCanceled, Message: "已取消登录"}, nil
	case 2000000:
		st := strings.TrimSpace(parsed.Data.Members.ServiceTicket)
		if st == "" {
			return nil, errors.New("quark qr login succeeded without service_ticket")
		}
		store := newCookieStore("")
		infoURL := fmt.Sprintf(
			"%s/account/info?st=%s&lw=scan",
			strings.TrimRight(b.panBaseURL, "/"),
			url.QueryEscape(st),
		)
		_, infoCode, err := b.doRequest(ctx, http.MethodGet, infoURL, nil, store)
		if err != nil {
			return nil, fmt.Errorf("exchange quark service_ticket: %w", err)
		}
		if infoCode >= 400 {
			return nil, fmt.Errorf("exchange quark service_ticket failed: http=%d", infoCode)
		}
		// Seed __puus into the cookie store and verify auth if __pus wasn't set directly.
		_, listErr := b.listPage(ctx, "0", 1, 1, store)
		if !store.hasAnyKey("__pus", "__puus") && listErr != nil {
			return nil, fmt.Errorf("quark login response missing session cookie: %w", listErr)
		}

		cookieStr := store.header()
		if cookieStr == "" {
			return nil, errors.New("quark login response did not set session cookie")
		}
		return &quarkQRPollResult{
			State:   pluginv2.QRAuthStateConfirmed,
			Message: "登录成功",
			Cookie:  cookieStr,
		}, nil
	default:
		if parsed.Status == 0 && httpCode >= 400 {
			return nil, classifyHTTPAndQuarkCode(httpCode, 0, http.StatusText(httpCode))
		}
		return &quarkQRPollResult{State: pluginv2.QRAuthStateWaiting, Message: "等待扫码"}, nil
	}
}
