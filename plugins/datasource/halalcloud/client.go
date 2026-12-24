package main

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	qrcode "github.com/skip2/go-qrcode"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/wenfer/YiJie-plugins/internal/cloudguard"
	"github.com/wenfer/YiJie-plugins/internal/grpcweb"
	"github.com/wenfer/YiJie-plugins/sdk/pluginv2"
)

const (
	defaultHalalBaseURL    = "https://grpcuserapi.2dland.cn"
	defaultHalalAppID      = "openlist/10001"
	defaultHalalAppVersion = "1.0.0"
	defaultHalalAppSecret  = "bR4SJwOkvnG5WvVJ"
	tokenRefreshMargin     = 5 * time.Minute
	maxListPages           = 50
	listPageLimit          = 100
)

var (
	errHalalAuth      = errors.New("halalcloud auth invalid or expired")
	errHalalRateLimit = errors.New("halalcloud rate limited")
	errHalalNotFound  = errors.New("halalcloud resource not found")
)

type halalFile struct {
	Identity  string
	Parent    string
	Name      string
	Path      string
	MimeType  string
	Size      int64
	UpdateTs  int64
	IsDir     bool
	Deleted   bool
	Trashed   bool
}

type halalDownloadInfo struct {
	URL      string
	ExpireAt int64
	Size     int64
	Name     string
	Path     string
}

type halalOfflineTask struct {
	Identity     string
	Status       int32
	File         string
	URL          string
	Size         int64
	Name         string
	Code         int32
	Message      string
	Progress     int64
	SavePath     string
	SaveIdentity string
}

type halalQRSession struct {
	State   string
	URL     string
	QRImage string
}

type halalQRPollResult struct {
	State        string
	Message      string
	RefreshToken string
	AccessToken  string
}

type halalBackend interface {
	CheckAuth(ctx context.Context) error
	List(ctx context.Context, dirPath string) ([]halalFile, error)
	GetDirectDownloadAddress(ctx context.Context, identity, filePath, clientIP, clientUA string) (*halalDownloadInfo, error)
	AddOfflineTask(ctx context.Context, rawURL, savePath string) (*halalOfflineTask, error)
	ListOfflineTasks(ctx context.Context) ([]halalOfflineTask, error)
	DeleteOfflineTasks(ctx context.Context, identities []string, deleteFiles bool) error
	QRStart(ctx context.Context) (*halalQRSession, error)
	QRPoll(ctx context.Context, sess *halalQRSession) (*halalQRPollResult, error)
}

type httpHalalBackend struct {
	httpCli    *http.Client
	baseURL    string
	appID      string
	appVersion string
	appSecret  string
	nowFunc    func() time.Time

	tokenMu        sync.Mutex
	refreshToken   string
	accessToken    string
	accessExpireMs int64
}

func newHTTPHalalBackend(refreshToken, appID, appSecret string) (halalBackend, error) {
	return newHTTPHalalBackendWithGuard(refreshToken, appID, appSecret, cloudguard.New(cloudguard.Config{
		MinInterval:   400 * time.Millisecond,
		MaxJitter:     200 * time.Millisecond,
		InitialCool:   3 * time.Minute,
		MaxCool:       30 * time.Minute,
		BackoffFactor: 2.0,
	}))
}

func newHTTPHalalBackendWithGuard(refreshToken, appID, appSecret string, g *cloudguard.Guard) (halalBackend, error) {
	id := strings.TrimSpace(appID)
	if id == "" {
		id = defaultHalalAppID
	}
	sec := strings.TrimSpace(appSecret)
	if sec == "" {
		sec = defaultHalalAppSecret
	}
	httpCli := pluginv2.HTTPClientWithPermissions(halalcloudManifest().Permissions, 30*time.Second)
	httpCli.Transport = cloudguard.WrapTransport(httpCli.Transport, cloudguard.TransportOptions{
		Guard:        g,
		CheckHTMLWAF: true,
	})
	return &httpHalalBackend{
		httpCli:      httpCli,
		baseURL:      defaultHalalBaseURL,
		appID:        id,
		appVersion:   defaultHalalAppVersion,
		appSecret:    sec,
		refreshToken: strings.TrimSpace(refreshToken),
		nowFunc:      time.Now,
	}, nil
}

func (b *httpHalalBackend) now() time.Time {
	if b.nowFunc != nil {
		return b.nowFunc()
	}
	return time.Now()
}

func (b *httpHalalBackend) signHeaders(method, accessToken string) map[string]string {
	ts := strconv.FormatInt(b.now().UnixMilli(), 10)
	var buf bytes.Buffer
	buf.WriteString(method)
	buf.WriteString(ts)
	buf.WriteString(b.appID)
	buf.WriteString(b.appVersion)

	headers := map[string]string{
		"timestamp":  ts,
		"appid":      b.appID,
		"appversion": b.appVersion,
	}
	if accessToken != "" {
		auth := "Bearer " + accessToken
		headers["authorization"] = auth
		buf.WriteString(auth)
	}
	buf.WriteString(b.appSecret)
	sum := md5.Sum(buf.Bytes())
	headers["sign"] = hex.EncodeToString(sum[:])
	return headers
}

func (b *httpHalalBackend) ensureAccessToken(ctx context.Context, forceRefresh bool) (string, error) {
	b.tokenMu.Lock()
	defer b.tokenMu.Unlock()

	nowMs := b.now().UnixMilli()
	if !forceRefresh && b.accessToken != "" && (b.accessExpireMs == 0 || nowMs+tokenRefreshMargin.Milliseconds() < b.accessExpireMs) {
		return b.accessToken, nil
	}
	if b.refreshToken == "" {
		return "", errHalalAuth
	}

	const method = "/v6.services.pub.PubUser/Refresh"
	reqBytes := encodeTokenRefreshReq(b.refreshToken)
	respBytes, err := grpcweb.CallUnary(
		ctx,
		b.httpCli,
		strings.TrimRight(b.baseURL, "/")+method,
		b.signHeaders(method, ""),
		reqBytes,
	)
	if err != nil {
		return "", classifyGRPCWebErr(err)
	}

	acc, ref, accExp, _ := decodeTokenMsg(respBytes)
	if strings.TrimSpace(acc) == "" {
		return "", errHalalAuth
	}
	b.accessToken = strings.TrimSpace(acc)
	if strings.TrimSpace(ref) != "" {
		b.refreshToken = strings.TrimSpace(ref)
	}
	b.accessExpireMs = accExp
	return b.accessToken, nil
}

func (b *httpHalalBackend) callAuthed(ctx context.Context, method string, reqPayload []byte) ([]byte, error) {
	for attempt := 0; attempt < 2; attempt++ {
		tok, err := b.ensureAccessToken(ctx, attempt > 0)
		if err != nil {
			return nil, err
		}
		respBytes, err := grpcweb.CallUnary(
			ctx,
			b.httpCli,
			strings.TrimRight(b.baseURL, "/")+method,
			b.signHeaders(method, tok),
			reqPayload,
		)
		if err != nil {
			classified := classifyGRPCWebErr(err)
			if errors.Is(classified, errHalalAuth) && attempt == 0 && b.refreshToken != "" {
				continue
			}
			return nil, classified
		}
		return respBytes, nil
	}
	return nil, errHalalAuth
}

func (b *httpHalalBackend) CheckAuth(ctx context.Context) error {
	const method = "/v6.services.pub.PubUser/Get"
	respBytes, err := b.callAuthed(ctx, method, encodeUserReq(""))
	if err != nil {
		return err
	}
	identity, _ := decodeUserResp(respBytes)
	if strings.TrimSpace(identity) == "" {
		return errHalalAuth
	}
	return nil
}

func (b *httpHalalBackend) List(ctx context.Context, dirPath string) ([]halalFile, error) {
	const method = "/v6.services.pub.PubUserFile/List"
	var out []halalFile
	cursor := ""

	for page := 0; page < maxListPages; page++ {
		reqBytes := encodeFileListReq(dirPath, cursor, listPageLimit)
		respBytes, err := b.callAuthed(ctx, method, reqBytes)
		if err != nil {
			return nil, err
		}
		files, nextCursor := decodeFileListResp(respBytes)
		for _, f := range files {
			if f.Deleted || f.Trashed {
				continue
			}
			out = append(out, f)
		}
		if strings.TrimSpace(nextCursor) == "" {
			break
		}
		cursor = nextCursor
	}
	return out, nil
}

func (b *httpHalalBackend) GetDirectDownloadAddress(ctx context.Context, identity, filePath, clientIP, clientUA string) (*halalDownloadInfo, error) {
	const method = "/v6.services.pub.PubUserFile/GetDirectDownloadAddress"
	reqBytes := encodeDirectDownloadReq(identity, filePath, clientIP, clientUA)
	respBytes, err := b.callAuthed(ctx, method, reqBytes)
	if err != nil {
		return nil, err
	}
	info := decodeDirectDownloadResp(respBytes)
	if strings.TrimSpace(info.URL) == "" {
		return nil, errors.New("halalcloud returned empty download_address")
	}
	return &info, nil
}

func (b *httpHalalBackend) AddOfflineTask(ctx context.Context, rawURL, savePath string) (*halalOfflineTask, error) {
	const method = "/v6.services.pub.PubOfflineTask/Add"
	reqBytes := encodeUserTaskReq(rawURL, savePath)
	respBytes, err := b.callAuthed(ctx, method, reqBytes)
	if err != nil {
		return nil, err
	}
	task := decodeUserTask(respBytes)
	if strings.TrimSpace(task.Identity) == "" {
		return nil, errors.New("halalcloud returned empty offline task identity")
	}
	return &task, nil
}

func (b *httpHalalBackend) ListOfflineTasks(ctx context.Context) ([]halalOfflineTask, error) {
	const method = "/v6.services.pub.PubOfflineTask/List"
	reqBytes := encodeOfflineTaskListReq(100)
	respBytes, err := b.callAuthed(ctx, method, reqBytes)
	if err != nil {
		return nil, err
	}
	return decodeOfflineTaskListResp(respBytes), nil
}

func (b *httpHalalBackend) DeleteOfflineTasks(ctx context.Context, identities []string, deleteFiles bool) error {
	if len(identities) == 0 {
		return nil
	}
	const method = "/v6.services.pub.PubOfflineTask/Delete"
	_, err := b.callAuthed(ctx, method, encodeOfflineTaskDeleteReq(identities, deleteFiles))
	return err
}

func (b *httpHalalBackend) QRStart(ctx context.Context) (*halalQRSession, error) {
	const method = "/v6.services.pub.PubUser/CreateAuthToken"
	state := fmt.Sprintf("hl-%d", b.now().UnixNano())
	respBytes, err := grpcweb.CallUnary(
		ctx,
		b.httpCli,
		strings.TrimRight(b.baseURL, "/")+method,
		b.signHeaders(method, ""),
		encodeCreateAuthTokenReq(2, state),
	)
	if err != nil {
		return nil, classifyGRPCWebErr(err)
	}
	authURL, retState := decodeOauthTokenResp(respBytes)
	if strings.TrimSpace(retState) != "" {
		state = strings.TrimSpace(retState)
	}
	if strings.TrimSpace(authURL) == "" {
		return nil, errors.New("halalcloud CreateAuthToken returned empty url")
	}

	qrImg := ""
	if pngBytes, qErr := qrcode.Encode(authURL, qrcode.Medium, 256); qErr == nil {
		qrImg = "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBytes)
	}
	return &halalQRSession{
		State:   state,
		URL:     strings.TrimSpace(authURL),
		QRImage: qrImg,
	}, nil
}

func (b *httpHalalBackend) QRPoll(ctx context.Context, sess *halalQRSession) (*halalQRPollResult, error) {
	if sess == nil || sess.State == "" {
		return &halalQRPollResult{State: pluginv2.QRAuthStateExpired, Message: "二维码已过期，请重新获取"}, nil
	}
	const method = "/v6.services.pub.PubUser/CheckAuthStatus"
	respBytes, err := grpcweb.CallUnary(
		ctx,
		b.httpCli,
		strings.TrimRight(b.baseURL, "/")+method,
		b.signHeaders(method, ""),
		encodeCheckAuthStatusReq(sess.State),
	)
	if err != nil {
		return nil, classifyGRPCWebErr(err)
	}

	statusCode, msg, acc, ref, accExp := decodeCheckAuthStatusResp(respBytes)
	if strings.TrimSpace(ref) != "" {
		b.tokenMu.Lock()
		b.refreshToken = strings.TrimSpace(ref)
		b.accessToken = strings.TrimSpace(acc)
		b.accessExpireMs = accExp
		b.tokenMu.Unlock()
		return &halalQRPollResult{
			State:        pluginv2.QRAuthStateConfirmed,
			Message:      "登录成功",
			RefreshToken: strings.TrimSpace(ref),
			AccessToken:  strings.TrimSpace(acc),
		}, nil
	}

	lowMsg := strings.ToLower(msg)
	switch {
	case statusCode == 2 || strings.Contains(lowMsg, "scan"):
		return &halalQRPollResult{State: pluginv2.QRAuthStateScanned, Message: "已扫码，请在手机端确认登录"}, nil
	case statusCode < 0 || strings.Contains(lowMsg, "expir"):
		return &halalQRPollResult{State: pluginv2.QRAuthStateExpired, Message: "二维码已过期，请重新获取"}, nil
	case strings.Contains(lowMsg, "cancel"):
		return &halalQRPollResult{State: pluginv2.QRAuthStateCanceled, Message: "已取消登录"}, nil
	default:
		return &halalQRPollResult{State: pluginv2.QRAuthStateWaiting, Message: "等待扫码"}, nil
	}
}

func classifyGRPCWebErr(err error) error {
	var se *grpcweb.StatusError
	if !errors.As(err, &se) {
		return err
	}
	low := strings.ToLower(se.Message)
	switch se.Code {
	case 16: // Unauthenticated
		return fmt.Errorf("%w: %s", errHalalAuth, se.Message)
	case 8: // ResourceExhausted
		return fmt.Errorf("%w: %s", errHalalRateLimit, se.Message)
	case 5: // NotFound
		return fmt.Errorf("%w: %s", errHalalNotFound, se.Message)
	default:
		if strings.Contains(low, "accesstoken") || strings.Contains(low, "token") || strings.Contains(low, "unauthenticated") {
			return fmt.Errorf("%w: %s", errHalalAuth, se.Message)
		}
		return err
	}
}

// -----------------------------------------------------------------------------
// Protobuf Wire Encoders / Decoders (matching v6-public-rpc-proto)
// -----------------------------------------------------------------------------

func appendStringField(b []byte, num protowire.Number, v string) []byte {
	if v == "" {
		return b
	}
	b = protowire.AppendTag(b, num, protowire.BytesType)
	return protowire.AppendString(b, v)
}

func appendBytesField(b []byte, num protowire.Number, v []byte) []byte {
	if len(v) == 0 {
		return b
	}
	b = protowire.AppendTag(b, num, protowire.BytesType)
	return protowire.AppendBytes(b, v)
}

func appendVarintField(b []byte, num protowire.Number, v uint64) []byte {
	if v == 0 {
		return b
	}
	b = protowire.AppendTag(b, num, protowire.VarintType)
	return protowire.AppendVarint(b, v)
}

func appendBoolField(b []byte, num protowire.Number, v bool) []byte {
	if !v {
		return b
	}
	return appendVarintField(b, num, 1)
}

func consumeField(b []byte) (protowire.Number, protowire.Type, uint64, []byte, int, error) {
	num, typ, n := protowire.ConsumeTag(b)
	if n < 0 {
		return 0, 0, 0, nil, 0, protowire.ParseError(n)
	}
	rest := b[n:]
	switch typ {
	case protowire.VarintType:
		v, m := protowire.ConsumeVarint(rest)
		if m < 0 {
			return 0, 0, 0, nil, 0, protowire.ParseError(m)
		}
		return num, typ, v, nil, n + m, nil
	case protowire.BytesType:
		v, m := protowire.ConsumeBytes(rest)
		if m < 0 {
			return 0, 0, 0, nil, 0, protowire.ParseError(m)
		}
		return num, typ, 0, v, n + m, nil
	default:
		m := protowire.ConsumeFieldValue(num, typ, rest)
		if m < 0 {
			return 0, 0, 0, nil, 0, protowire.ParseError(m)
		}
		return num, typ, 0, nil, n + m, nil
	}
}

func encodeUserReq(identity string) []byte {
	return appendStringField(nil, 1, identity)
}

func decodeUserResp(b []byte) (identity, name string) {
	for len(b) > 0 {
		num, typ, _, data, n, err := consumeField(b)
		if err != nil {
			break
		}
		b = b[n:]
		if typ == protowire.BytesType {
			switch num {
			case 1:
				identity = string(data)
			case 7:
				name = string(data)
			}
		}
	}
	return identity, name
}

func encodeTokenRefreshReq(refreshToken string) []byte {
	return appendStringField(nil, 6, refreshToken)
}

func decodeTokenMsg(b []byte) (accessToken, refreshToken string, accessExp, refreshExp int64) {
	for len(b) > 0 {
		num, typ, u, data, n, err := consumeField(b)
		if err != nil {
			break
		}
		b = b[n:]
		switch {
		case num == 5 && typ == protowire.BytesType:
			accessToken = string(data)
		case num == 6 && typ == protowire.BytesType:
			refreshToken = string(data)
		case num == 8 && typ == protowire.VarintType:
			accessExp = int64(u)
		case num == 9 && typ == protowire.VarintType:
			refreshExp = int64(u)
		}
	}
	return accessToken, refreshToken, accessExp, refreshExp
}

func encodeCreateAuthTokenReq(returnType int32, state string) []byte {
	var b []byte
	b = appendVarintField(b, 8, uint64(returnType))
	b = appendStringField(b, 10, state)
	return b
}

func decodeOauthTokenResp(b []byte) (authURL, state string) {
	for len(b) > 0 {
		num, typ, _, data, n, err := consumeField(b)
		if err != nil {
			break
		}
		b = b[n:]
		if typ == protowire.BytesType {
			switch num {
			case 1:
				authURL = string(data)
			case 9:
				state = string(data)
			}
		}
	}
	return authURL, state
}

func encodeCheckAuthStatusReq(state string) []byte {
	return appendStringField(nil, 10, state)
}

func decodeCheckAuthStatusResp(b []byte) (statusCode int32, message, accessToken, refreshToken string, accessExp int64) {
	for len(b) > 0 {
		num, typ, u, data, n, err := consumeField(b)
		if err != nil {
			break
		}
		b = b[n:]
		switch {
		case num == 1 && typ == protowire.BytesType:
			accessToken, refreshToken, accessExp = decodeLoginRespToken(data)
		case num == 3 && typ == protowire.VarintType:
			statusCode = int32(u)
		case num == 4 && typ == protowire.BytesType:
			message = string(data)
		}
	}
	return statusCode, message, accessToken, refreshToken, accessExp
}

func decodeLoginRespToken(b []byte) (accessToken, refreshToken string, accessExp int64) {
	for len(b) > 0 {
		num, typ, _, data, n, err := consumeField(b)
		if err != nil {
			break
		}
		b = b[n:]
		if num == 1 && typ == protowire.BytesType {
			accessToken, refreshToken, accessExp, _ = decodeTokenMsg(data)
		}
	}
	return accessToken, refreshToken, accessExp
}

func encodeScanListReq(token string, limit int64) []byte {
	var b []byte
	b = appendStringField(b, 1, token)
	b = appendVarintField(b, 2, uint64(limit))
	return b
}

func decodeScanListReq(b []byte) (token string) {
	for len(b) > 0 {
		num, typ, _, data, n, err := consumeField(b)
		if err != nil {
			break
		}
		b = b[n:]
		if num == 1 && typ == protowire.BytesType {
			token = string(data)
		}
	}
	return token
}

func encodeFileListReq(dirPath, cursor string, limit int64) []byte {
	parent := appendStringField(nil, 5, dirPath)
	listInfo := encodeScanListReq(cursor, limit)
	var b []byte
	b = appendBytesField(b, 1, parent)
	b = appendBytesField(b, 3, listInfo)
	return b
}

func decodeFileListResp(b []byte) (files []halalFile, nextToken string) {
	for len(b) > 0 {
		num, typ, _, data, n, err := consumeField(b)
		if err != nil {
			break
		}
		b = b[n:]
		if typ != protowire.BytesType {
			continue
		}
		switch num {
		case 1:
			files = append(files, decodeHalalFile(data))
		case 2:
			nextToken = decodeScanListReq(data)
		}
	}
	return files, nextToken
}

func decodeHalalFile(b []byte) halalFile {
	var f halalFile
	for len(b) > 0 {
		num, typ, u, data, n, err := consumeField(b)
		if err != nil {
			break
		}
		b = b[n:]
		switch {
		case num == 1 && typ == protowire.BytesType:
			f.Identity = string(data)
		case num == 3 && typ == protowire.BytesType:
			f.Parent = string(data)
		case num == 4 && typ == protowire.BytesType:
			f.Name = string(data)
		case num == 5 && typ == protowire.BytesType:
			f.Path = string(data)
		case num == 6 && typ == protowire.BytesType:
			f.MimeType = string(data)
		case num == 7 && typ == protowire.VarintType:
			f.Size = int64(u)
		case num == 10 && typ == protowire.VarintType:
			f.UpdateTs = int64(u)
		case num == 12 && typ == protowire.VarintType:
			f.Deleted = u != 0
		case num == 13 && typ == protowire.VarintType:
			f.IsDir = u != 0
		case num == 18 && typ == protowire.VarintType:
			f.Trashed = u != 0
		}
	}
	return f
}

func encodeDirectDownloadReq(identity, filePath, clientIP, clientUA string) []byte {
	var b []byte
	b = appendStringField(b, 1, identity)
	b = appendStringField(b, 3, filePath)
	b = appendStringField(b, 5, clientIP)
	b = appendStringField(b, 6, clientUA)
	return b
}

func decodeDirectDownloadResp(b []byte) halalDownloadInfo {
	var info halalDownloadInfo
	for len(b) > 0 {
		num, typ, u, data, n, err := consumeField(b)
		if err != nil {
			break
		}
		b = b[n:]
		switch {
		case num == 1 && typ == protowire.BytesType:
			info.URL = string(data)
		case num == 2 && typ == protowire.VarintType:
			info.ExpireAt = int64(u)
		case num == 7 && typ == protowire.VarintType:
			info.Size = int64(u)
		case num == 8 && typ == protowire.BytesType:
			info.Path = string(data)
		case num == 9 && typ == protowire.BytesType:
			info.Name = string(data)
		}
	}
	return info
}

func encodeUserTaskReq(rawURL, savePath string) []byte {
	var b []byte
	b = appendStringField(b, 8, rawURL)
	b = appendStringField(b, 20, savePath)
	return b
}

func decodeUserTask(b []byte) halalOfflineTask {
	var t halalOfflineTask
	for len(b) > 0 {
		num, typ, u, data, n, err := consumeField(b)
		if err != nil {
			break
		}
		b = b[n:]
		switch {
		case num == 1 && typ == protowire.BytesType:
			t.Identity = string(data)
		case num == 3 && typ == protowire.VarintType:
			t.Status = int32(u)
		case num == 6 && typ == protowire.BytesType:
			t.File = string(data)
		case num == 8 && typ == protowire.BytesType:
			t.URL = string(data)
		case num == 9 && typ == protowire.VarintType:
			t.Size = int64(u)
		case num == 10 && typ == protowire.BytesType:
			t.Name = string(data)
		case num == 12 && typ == protowire.VarintType:
			t.Code = int32(u)
		case num == 13 && typ == protowire.BytesType:
			t.Message = string(data)
		case num == 16 && typ == protowire.VarintType:
			t.Progress = int64(u)
		case num == 20 && typ == protowire.BytesType:
			t.SavePath = string(data)
		case num == 23 && typ == protowire.BytesType:
			t.SaveIdentity = string(data)
		}
	}
	return t
}

func encodeOfflineTaskListReq(limit int64) []byte {
	return appendBytesField(nil, 3, encodeScanListReq("", limit))
}

func decodeOfflineTaskListResp(b []byte) []halalOfflineTask {
	var out []halalOfflineTask
	for len(b) > 0 {
		num, typ, _, data, n, err := consumeField(b)
		if err != nil {
			break
		}
		b = b[n:]
		if num == 1 && typ == protowire.BytesType {
			out = append(out, decodeUserTask(data))
		}
	}
	return out
}

func encodeOfflineTaskDeleteReq(identities []string, deleteFiles bool) []byte {
	var b []byte
	for _, id := range identities {
		b = appendStringField(b, 1, id)
	}
	b = appendBoolField(b, 2, deleteFiles)
	return b
}
