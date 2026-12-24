package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/wenfer/YiJie-plugins/internal/cloudguard"
	"github.com/wenfer/YiJie-plugins/sdk/pluginv2"
)

type mockQuarkBackend struct {
	mu sync.Mutex

	checkErr   error
	checkCalls atomic.Int32
	listCalls  atomic.Int32

	dirs map[string][]quarkFile

	downloadFn func(ctx context.Context, fid string) (*quarkDownloadInfo, error)
	playFn     func(ctx context.Context, fid string) (*quarkPlayInfo, error)

	qrSession  *quarkQRSession
	qrPolls    []*quarkQRPollResult
	qrPollIdx  int
}

func newMockQuarkBackend() *mockQuarkBackend {
	return &mockQuarkBackend{
		dirs: make(map[string][]quarkFile),
	}
}

func (m *mockQuarkBackend) CheckAuth(_ context.Context) error {
	m.checkCalls.Add(1)
	m.mu.Lock()
	err := m.checkErr
	m.mu.Unlock()
	return err
}

func (m *mockQuarkBackend) List(_ context.Context, parentFID string) ([]quarkFile, error) {
	m.listCalls.Add(1)
	m.mu.Lock()
	defer m.mu.Unlock()
	items, ok := m.dirs[parentFID]
	if !ok {
		return nil, nil
	}
	out := make([]quarkFile, len(items))
	copy(out, items)
	return out, nil
}

func (m *mockQuarkBackend) GetDownloadURL(ctx context.Context, fid string) (*quarkDownloadInfo, error) {
	m.mu.Lock()
	fn := m.downloadFn
	m.mu.Unlock()
	if fn != nil {
		return fn(ctx, fid)
	}
	return &quarkDownloadInfo{
		URL:       "https://dl-pc.quark.cn/dl/" + fid + "?Expires=4102444800",
		FileName:  "movie.mkv",
		Size:      4096,
		Cookie:    "__pus=abc; __puus=fresh_puus",
		UserAgent: defaultQuarkUA,
		Referer:   defaultQuarkReferer,
	}, nil
}

func (m *mockQuarkBackend) GetPlayStream(ctx context.Context, fid string) (*quarkPlayInfo, error) {
	m.mu.Lock()
	fn := m.playFn
	m.mu.Unlock()
	if fn != nil {
		return fn(ctx, fid)
	}
	return &quarkPlayInfo{
		URL:        "https://video.quark.cn/" + fid + "/media.m3u8?auth_key=4102444800-0-0-abc",
		Size:       1024,
		Format:     "m3u8",
		Resolution: "4k",
		Cookie:     "__pus=abc; __puus=fresh_puus",
		UserAgent:  defaultQuarkUA,
		Referer:    defaultQuarkReferer,
	}, nil
}

func (m *mockQuarkBackend) QRStart(_ context.Context) (*quarkQRSession, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.qrSession != nil {
		return m.qrSession, nil
	}
	return &quarkQRSession{
		Token:     "qk-token-1",
		RequestID: "req-1",
		QRContent: "https://su.quark.cn/4_eMHBJ?token=qk-token-1",
		QRImage:   "data:image/png;base64,iVBORw0KGgo=",
	}, nil
}

func (m *mockQuarkBackend) QRPoll(_ context.Context, _ *quarkQRSession) (*quarkQRPollResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.qrPolls) == 0 {
		return &quarkQRPollResult{State: pluginv2.QRAuthStateWaiting, Message: "等待扫码"}, nil
	}
	idx := m.qrPollIdx
	if idx >= len(m.qrPolls) {
		idx = len(m.qrPolls) - 1
	} else {
		m.qrPollIdx++
	}
	return m.qrPolls[idx], nil
}

func newTestQuarkPlugin(mock *mockQuarkBackend) (*quarkPlugin, *time.Time) {
	now := time.Unix(1700000000, 0)
	p := newQuarkPlugin()
	p.nowFunc = func() time.Time { return now }
	p.backendFactory = func(_ string) (quarkBackend, error) {
		return mock, nil
	}
	return p, &now
}

func TestManifestValidation(t *testing.T) {
	m := quarkManifest()
	if err := pluginv2.ValidateManifest(m); err != nil {
		t.Fatalf("ValidateManifest failed: %v", err)
	}
	if m.ContractVersion != pluginv2.ContractVersion {
		t.Fatalf("unexpected contract_version: %s", m.ContractVersion)
	}
	if !pluginv2.HasCapability(m.Capabilities, pluginv2.CapabilityStorage) ||
		!pluginv2.HasCapability(m.Capabilities, pluginv2.CapabilityQRAuth) {
		t.Fatalf("missing expected capabilities: %v", m.Capabilities)
	}
	if pluginv2.HasCapability(m.Capabilities, pluginv2.CapabilityTransfer) {
		t.Fatalf("did not expect transfer capability in phase 1")
	}
	if m.Sandbox == nil || !m.Sandbox.RequireOutboundProxy {
		t.Fatalf("expected RequireOutboundProxy=true")
	}

	var buf bytes.Buffer
	if err := pluginv2.ServeArgs(m, newQuarkPlugin(), []string{"--print-manifest"}, &buf); err != nil {
		t.Fatalf("ServeArgs --print-manifest failed: %v", err)
	}
	var parsed pluginv2.Manifest
	if err := json.Unmarshal(buf.Bytes(), &parsed); err != nil {
		t.Fatalf("invalid manifest JSON: %v", err)
	}
	if err := pluginv2.ValidateManifest(parsed); err != nil {
		t.Fatalf("printed manifest invalid: %v", err)
	}

	if len(m.ConfigSchema) != 5 {
		t.Fatalf("expected 5 ConfigSchema fields, got %d: %+v", len(m.ConfigSchema), m.ConfigSchema)
	}
	wantKeys := []string{"refresh_token", "device_id", "cookie", "root_path", "mode"}
	for i, f := range m.ConfigSchema {
		if f.Key != wantKeys[i] {
			t.Fatalf("ConfigSchema[%d].Key = %q, want %q", i, f.Key, wantKeys[i])
		}
	}
	if m.ConfigSchema[0].Type != "secret" || m.ConfigSchema[0].AuthMethod != "qrcode" {
		t.Fatalf("unexpected refresh_token field: %+v", m.ConfigSchema[0])
	}
	if m.ConfigSchema[1].Type != "string" {
		t.Fatalf("unexpected device_id field: %+v", m.ConfigSchema[1])
	}
	if m.ConfigSchema[2].Type != "secret" {
		t.Fatalf("unexpected cookie field: %+v", m.ConfigSchema[2])
	}
	if m.ConfigSchema[3].Type != "remote_dir" || m.ConfigSchema[3].Default != "/" {
		t.Fatalf("unexpected root_path field: %+v", m.ConfigSchema[3])
	}
	if m.ConfigSchema[4].Type != "select" || m.ConfigSchema[4].Default != pluginv2.PlaybackModeLabelRedirect || len(m.ConfigSchema[4].Options) != 3 {
		t.Fatalf("unexpected mode field: %+v", m.ConfigSchema[4])
	}
	if m.ConfigSchema[4].Options[0] != pluginv2.PlaybackModeLabelRedirect ||
		m.ConfigSchema[4].Options[1] != pluginv2.PlaybackModeLabelProxy ||
		m.ConfigSchema[4].Options[2] != pluginv2.PlaybackModeLabelTranscoded {
		t.Fatalf("unexpected mode options: %+v", m.ConfigSchema[4].Options)
	}
	hasExtscreen := false
	for _, d := range m.Permissions.NetworkDomains {
		if d == "api.extscreen.com" {
			hasExtscreen = true
			break
		}
	}
	if !hasExtscreen {
		t.Fatalf("expected api.extscreen.com in NetworkDomains: %+v", m.Permissions.NetworkDomains)
	}
}

func TestNormalizeQuarkCookie(t *testing.T) {
	raw := "\"Cookie: __pus=abc==;\n __puus=old; __kp=kp1; __puus=new_puus; ; \""
	got := normalizeQuarkCookie(raw)
	want := "__pus=abc==; __puus=new_puus; __kp=kp1"
	if got != want {
		t.Fatalf("normalizeQuarkCookie = %q, want %q", got, want)
	}
	if normalizeQuarkCookie("   ") != "" {
		t.Fatalf("expected empty cookie for whitespace")
	}
}

func TestHealthLifecycle(t *testing.T) {
	mock := newMockQuarkBackend()
	p, now := newTestQuarkPlugin(mock)
	ctx := context.Background()

	if err := p.Configure(ctx, map[string]string{}); err != nil {
		t.Fatal(err)
	}
	hl, err := p.Health(ctx)
	if err != nil || !hl.Healthy || hl.Message != "awaiting_auth" {
		t.Fatalf("unexpected unconfigured health: %+v err=%v", hl, err)
	}
	if mock.checkCalls.Load() != 0 {
		t.Fatalf("expected 0 CheckAuth calls when awaiting auth, got %d", mock.checkCalls.Load())
	}

	if err := p.Configure(ctx, map[string]string{"cookie": "__pus=1; __puus=2"}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		hl, err = p.Health(ctx)
		if err != nil || !hl.Healthy || hl.Message != "ready" {
			t.Fatalf("iter %d unexpected health: %+v err=%v", i, hl, err)
		}
		*now = now.Add(30 * time.Second)
	}
	if mock.checkCalls.Load() != 1 {
		t.Fatalf("expected cached CheckAuth count=1, got %d", mock.checkCalls.Load())
	}

	*now = now.Add(5 * time.Minute)
	mock.mu.Lock()
	mock.checkErr = errQuarkAuth
	mock.mu.Unlock()
	hl, err = p.Health(ctx)
	if err != nil || !hl.Healthy || hl.Message != "auth_expired" {
		t.Fatalf("expected auth_expired, got %+v err=%v", hl, err)
	}

	*now = now.Add(6 * time.Minute)
	mock.mu.Lock()
	mock.checkErr = errQuarkRateLimit
	mock.mu.Unlock()
	hl, err = p.Health(ctx)
	if err != nil || !hl.Healthy || hl.Message != "rate_limited" || hl.RateLimitResetUnix <= now.Unix() {
		t.Fatalf("expected rate_limited with reset unix, got %+v err=%v", hl, err)
	}
}

func TestListDirPaginationWatchChangesAndRootPath(t *testing.T) {
	mock := newMockQuarkBackend()
	fidMovies := "abcdef0123456789"
	fidSub := "1111222233334444"
	fidRootSub := "9999888877776666"
	mock.dirs["0"] = []quarkFile{
		{FID: fidMovies, Name: "Movies", IsDir: true, UpdatedAtMs: 1700000010000},
		{FID: fidRootSub, Name: "Sub", IsDir: true, UpdatedAtMs: 1700000015000},
	}
	mock.dirs[fidMovies] = []quarkFile{
		{FID: fidSub, Name: "Sub", IsDir: true, UpdatedAtMs: 1700000020000},
		{FID: "f2", Name: "Bravo.mp4", IsDir: false, Size: 200, SHA1: "sha-b", UpdatedAtMs: 1700000030000},
		{FID: "f1", Name: "Alpha.mkv", IsDir: false, Size: 100, SHA1: "sha-a", UpdatedAtMs: 1700000040000},
	}
	mock.dirs[fidSub] = []quarkFile{
		{FID: "f3", Name: "Charlie.mkv", IsDir: false, Size: 300, SHA1: "sha-c", UpdatedAtMs: 1700000050000},
	}
	mock.dirs[fidRootSub] = []quarkFile{
		{FID: "f9", Name: "RootSub.mkv", IsDir: false, Size: 900, UpdatedAtMs: 1700000055000},
	}

	p, _ := newTestQuarkPlugin(mock)
	ctx := context.Background()
	if err := p.Configure(ctx, map[string]string{
		"cookie":    "__pus=1; __puus=2",
		"root_path": "/Movies",
	}); err != nil {
		t.Fatal(err)
	}

	// Pagination under root_path="/Movies".
	p1, err := p.ListDir(ctx, pluginv2.ListDirRequest{Path: "/", PageSize: 2})
	if err != nil || !p1.HasMore || p1.NextCursor == "" || p1.ChangeCursor == "" || len(p1.Entries) != 2 {
		t.Fatalf("ListDir p1 failed: %+v err=%v", p1, err)
	}
	if !p1.Entries[0].IsDir || p1.Entries[0].Name != "Sub" {
		t.Fatalf("expected dir Sub first, got %+v", p1.Entries[0])
	}
	if p1.Entries[1].RemoteRef != "f1" || p1.Entries[1].MimeType != "video/x-matroska" {
		t.Fatalf("unexpected entry 1: %+v", p1.Entries[1])
	}

	p2, err := p.ListDir(ctx, pluginv2.ListDirRequest{Path: "/", Cursor: p1.NextCursor, PageSize: 2})
	if err != nil || p2.HasMore || len(p2.Entries) != 1 || p2.Entries[0].Name != "Bravo.mp4" {
		t.Fatalf("ListDir p2 failed: %+v err=%v", p2, err)
	}
	// Page 2 should be served from cached directory snapshot without re-calling List (only 1 for /Movies resolution + 1 for /Movies listing).
	if got := mock.listCalls.Load(); got != 2 {
		t.Fatalf("expected listCalls=2 across root resolve + p1 + cached p2, got %d", got)
	}

	pSub, err := p.ListDir(ctx, pluginv2.ListDirRequest{Path: "/Sub"})
	if err != nil || len(pSub.Entries) != 1 || pSub.Entries[0].Name != "Charlie.mkv" {
		t.Fatalf("ListDir /Sub failed: %+v err=%v", pSub, err)
	}

	// WatchChanges diffing.
	mock.mu.Lock()
	mock.dirs[fidMovies] = []quarkFile{
		{FID: fidSub, Name: "Sub", IsDir: true, UpdatedAtMs: 1700000020000},
		{FID: "f1", Name: "Alpha.mkv", IsDir: false, Size: 150, SHA1: "sha-a2", UpdatedAtMs: 1700000099000},
	}
	mock.dirs[fidSub] = append(mock.dirs[fidSub], quarkFile{
		FID: "f4", Name: "Delta.mkv", IsDir: false, Size: 400, SHA1: "sha-d", UpdatedAtMs: 1700000080000,
	})
	mock.mu.Unlock()

	wc, err := p.WatchChanges(ctx, pluginv2.WatchChangesRequest{RootPath: "/", Cursor: p1.ChangeCursor})
	if err != nil || wc.ResetRequired || len(wc.Changes) != 3 {
		t.Fatalf("WatchChanges failed: %+v err=%v", wc, err)
	}
	wc2, err := p.WatchChanges(ctx, pluginv2.WatchChangesRequest{RootPath: "/", Cursor: wc.NextCursor})
	if err != nil || len(wc2.Changes) != 0 {
		t.Fatalf("expected 0 changes on second poll, got %+v err=%v", wc2, err)
	}

	// Passing full path "/Movies/Sub" does not double-prefix.
	pFullSub, err := p.ListDir(ctx, pluginv2.ListDirRequest{Path: "/Movies/Sub"})
	if err != nil || len(pFullSub.Entries) != 2 || pFullSub.Entries[0].Name != "Charlie.mkv" {
		t.Fatalf("ListDir('/Movies/Sub') failed: %+v err=%v", pFullSub, err)
	}

	// fidCache isolation: switching root_path to "/" must resolve "/Sub" to fidRootSub, not fidSub.
	if err := p.Configure(ctx, map[string]string{
		"cookie":    "__pus=1; __puus=2",
		"root_path": "/",
	}); err != nil {
		t.Fatal(err)
	}
	pRootSub, err := p.ListDir(ctx, pluginv2.ListDirRequest{Path: "/Sub"})
	if err != nil || len(pRootSub.Entries) != 1 || pRootSub.Entries[0].Name != "RootSub.mkv" {
		t.Fatalf("expected /Sub under root=/ to return RootSub.mkv, got %+v err=%v", pRootSub, err)
	}
}

func TestResolveStreamModesFallbackAndErrors(t *testing.T) {
	mock := newMockQuarkBackend()
	p, now := newTestQuarkPlugin(mock)
	ctx := context.Background()

	if err := p.Configure(ctx, map[string]string{
		"cookie": "__pus=1; __puus=2",
		"mode":   pluginv2.DeliveryModeProxy,
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Original proxy mode with Expires parsing and required headers.
	rs1, err := p.ResolveStream(ctx, pluginv2.ResolveStreamRequest{RemoteRef: "fid-1"})
	if err != nil {
		t.Fatalf("ResolveStream proxy failed: %v", err)
	}
	if rs1.DeliveryMode != pluginv2.DeliveryModeProxy ||
		rs1.StreamKind != pluginv2.StreamKindOriginal ||
		rs1.ExpiresAtUnix != 4102444800 ||
		rs1.Headers["Cookie"] != "__pus=abc; __puus=fresh_puus" ||
		rs1.Headers["Referer"] != defaultQuarkReferer ||
		rs1.Headers["User-Agent"] != defaultQuarkUA ||
		rs1.ContentType != "video/x-matroska" {
		t.Fatalf("unexpected ResolveStream proxy response: %+v", rs1)
	}

	// 2. Error 23018 (size limit) falls back automatically to transcoded HLS stream.
	mock.mu.Lock()
	mock.downloadFn = func(_ context.Context, _ string) (*quarkDownloadInfo, error) {
		return nil, errQuarkSizeLimit
	}
	mock.mu.Unlock()

	rsFallback, err := p.ResolveStream(ctx, pluginv2.ResolveStreamRequest{RemoteRef: "fid-big"})
	if err != nil {
		t.Fatalf("ResolveStream 23018 fallback failed: %v", err)
	}
	if rsFallback.DeliveryMode != pluginv2.DeliveryModeProxy ||
		rsFallback.StreamKind != pluginv2.StreamKindTranscoded ||
		rsFallback.ContentType != "application/vnd.apple.mpegurl" ||
		rsFallback.ExpiresAtUnix != 4102444800 {
		t.Fatalf("unexpected fallback response: %+v", rsFallback)
	}

	// 3. Explicit transcoded mode.
	if err := p.Configure(ctx, map[string]string{
		"cookie": "__pus=1; __puus=2",
		"mode":   pluginv2.StreamKindTranscoded,
	}); err != nil {
		t.Fatal(err)
	}
	rsTrans, err := p.ResolveStream(ctx, pluginv2.ResolveStreamRequest{RemoteRef: "fid-trans"})
	if err != nil || rsTrans.StreamKind != pluginv2.StreamKindTranscoded {
		t.Fatalf("expected transcoded stream, got %+v err=%v", rsTrans, err)
	}

	// 4. Rate limit error -> ResourceExhausted + Health updates RateLimitResetUnix.
	mock.mu.Lock()
	mock.playFn = func(_ context.Context, _ string) (*quarkPlayInfo, error) {
		return nil, errQuarkRateLimit
	}
	mock.mu.Unlock()
	if _, err := p.ResolveStream(ctx, pluginv2.ResolveStreamRequest{RemoteRef: "fid-trans"}); status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("expected ResourceExhausted, got %v", err)
	}
	hl, hErr := p.Health(ctx)
	if hErr != nil || !hl.Healthy || hl.Message != "rate_limited" || hl.RateLimitResetUnix <= now.Unix() {
		t.Fatalf("expected Health rate_limited, got %+v err=%v", hl, hErr)
	}
}

func TestQRAuthLifecycle(t *testing.T) {
	mock := newMockQuarkBackend()
	mock.dirs["0"] = []quarkFile{
		{FID: "f1", Name: "Ready.mkv", Size: 100},
	}
	mock.qrPolls = []*quarkQRPollResult{
		{State: pluginv2.QRAuthStateWaiting, Message: "等待扫码"},
		{State: pluginv2.QRAuthStateScanned, Message: "已扫码，请在手机端确认登录"},
		{State: pluginv2.QRAuthStateConfirmed, Message: "登录成功", Cookie: "__pus=new; __puus=new2"},
	}

	p, _ := newTestQuarkPlugin(mock)
	ctx := context.Background()
	if err := p.Configure(ctx, map[string]string{}); err != nil {
		t.Fatal(err)
	}

	startResp, err := p.QRAuthStart(ctx, pluginv2.QRAuthStartRequest{App: "web"})
	if err != nil || startResp.SessionID != "qk-token-1" || !strings.HasPrefix(startResp.QRCodeImage, "data:image/png;base64,") {
		t.Fatalf("QRAuthStart failed: %+v err=%v", startResp, err)
	}

	if r, err := p.QRAuthPoll(ctx, pluginv2.QRAuthPollRequest{SessionID: startResp.SessionID}); err != nil || r.State != pluginv2.QRAuthStateWaiting {
		t.Fatalf("expected waiting, got %+v err=%v", r, err)
	}
	if r, err := p.QRAuthPoll(ctx, pluginv2.QRAuthPollRequest{SessionID: startResp.SessionID}); err != nil || r.State != pluginv2.QRAuthStateScanned {
		t.Fatalf("expected scanned, got %+v err=%v", r, err)
	}

	// Seed stale caches before confirmation and verify they are cleared.
	p.mu.Lock()
	p.fidCache["0:/Stale"] = fidCacheEntry{fid: "stale", expiresAt: time.Now().Add(time.Hour)}
	p.dirFIDs["/Stale"] = "stale"
	p.mu.Unlock()

	done, err := p.QRAuthPoll(ctx, pluginv2.QRAuthPollRequest{SessionID: startResp.SessionID})
	if err != nil || done.State != pluginv2.QRAuthStateConfirmed || done.ConfigUpdates["cookie"] != "__pus=new; __puus=new2" {
		t.Fatalf("expected confirmed with cookie, got %+v err=%v", done, err)
	}

	p.mu.RLock()
	_, hasStaleCache := p.fidCache["0:/Stale"]
	_, hasStaleDir := p.dirFIDs["/Stale"]
	p.mu.RUnlock()
	if hasStaleCache || hasStaleDir {
		t.Fatalf("expected stale fidCache and dirFIDs cleared after QR confirmation")
	}

	// Immediately usable for ListDir without Configure.
	ld, err := p.ListDir(ctx, pluginv2.ListDirRequest{Path: "/"})
	if err != nil || len(ld.Entries) != 1 || ld.Entries[0].RemoteRef != "f1" {
		t.Fatalf("expected ListDir to work immediately after QRAuth, got %+v err=%v", ld, err)
	}

	// Expired & canceled states.
	mock.mu.Lock()
	mock.qrSession = &quarkQRSession{Token: "qk-exp", QRContent: "https://su.quark.cn/exp", QRImage: "data:image/png;base64,a"}
	mock.qrPolls = []*quarkQRPollResult{{State: pluginv2.QRAuthStateExpired, Message: "expired"}}
	mock.qrPollIdx = 0
	mock.mu.Unlock()
	sExp, _ := p.QRAuthStart(ctx, pluginv2.QRAuthStartRequest{App: "web"})
	if r, err := p.QRAuthPoll(ctx, pluginv2.QRAuthPollRequest{SessionID: sExp.SessionID}); err != nil || r.State != pluginv2.QRAuthStateExpired {
		t.Fatalf("expected expired, got %+v err=%v", r, err)
	}

	mock.mu.Lock()
	mock.qrSession = &quarkQRSession{Token: "qk-can", QRContent: "https://su.quark.cn/can", QRImage: "data:image/png;base64,a"}
	mock.qrPolls = []*quarkQRPollResult{{State: pluginv2.QRAuthStateCanceled, Message: "canceled"}}
	mock.qrPollIdx = 0
	mock.mu.Unlock()
	sCan, _ := p.QRAuthStart(ctx, pluginv2.QRAuthStartRequest{App: "web"})
	if r, err := p.QRAuthPoll(ctx, pluginv2.QRAuthPollRequest{SessionID: sCan.SessionID}); err != nil || r.State != pluginv2.QRAuthStateCanceled {
		t.Fatalf("expected canceled, got %+v err=%v", r, err)
	}
}

func TestHTTPClientIntegration(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/cas/ajax/getTokenForQrcodeLogin", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": 2000000,
			"data": map[string]any{
				"members": map[string]any{"token": "qr-tok-99"},
			},
		})
	})
	mux.HandleFunc("/cas/ajax/getServiceTicketByQrcodeToken", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": 2000000,
			"data": map[string]any{
				"members": map[string]any{"service_ticket": "st-99"},
			},
		})
	})
	mux.HandleFunc("/account/info", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "__pus", Value: "pus_from_qr", Path: "/"})
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true})
	})
	mux.HandleFunc("/1/clouddrive/file/sort", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Referer") != defaultQuarkReferer {
			t.Errorf("unexpected Referer: %q", r.Header.Get("Referer"))
		}
		http.SetCookie(w, &http.Cookie{Name: "__puus", Value: "puus_refreshed", Path: "/"})
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": 200,
			"code":   0,
			"data": map[string]any{
				"list": []map[string]any{
					{"fid": "fid-1", "pdir_fid": "0", "file_name": "Demo.mkv", "dir": false, "size": 2048, "l_updated_at": 1700000000000},
				},
			},
			"metadata": map[string]any{"_total": 1, "_size": 100, "_page": 1, "_count": 1},
		})
	})
	mux.HandleFunc("/1/clouddrive/file/download", func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Cookie"), "__puus=puus_refreshed") {
			t.Errorf("expected refreshed __puus in Cookie header, got %q", r.Header.Get("Cookie"))
		}
		http.SetCookie(w, &http.Cookie{Name: "__puus", Value: "puus_v2", Path: "/"})
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": 200,
			"code":   0,
			"data": []map[string]any{
				{"fid": "fid-1", "file_name": "Demo.mkv", "size": 2048, "download_url": "https://cdn.quark.cn/file/Demo.mkv?Expires=4102444800"},
			},
		})
	})
	mux.HandleFunc("/1/clouddrive/file/v2/play", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": 200,
			"code":   0,
			"data": map[string]any{
				"fid":       "fid-1",
				"file_name": "Demo.mkv",
				"video_list": []map[string]any{
					{"resolution": "low", "video_info": map[string]any{"url": "https://v.quark.cn/low.m3u8", "format": "m3u8", "size": 100}},
					{"resolution": "4k", "video_info": map[string]any{"url": "https://v.quark.cn/4k.m3u8?auth_key=4102444800-0-0-x", "format": "m3u8", "size": 500}},
				},
			},
		})
	})

	ts := httptest.NewServer(mux)
	defer ts.Close()

	ctx := context.Background()
	unauth := &httpQuarkBackend{
		httpCli:      ts.Client(),
		driveBaseURL: ts.URL,
		panBaseURL:   ts.URL,
		uopBaseURL:   ts.URL,
		referer:      defaultQuarkReferer,
		origin:       defaultQuarkOrigin,
		userAgent:    defaultQuarkUA,
		cookies:      newCookieStore(""),
	}

	sess, err := unauth.QRStart(ctx)
	if err != nil || sess.Token != "qr-tok-99" || !strings.HasPrefix(sess.QRImage, "data:image/png;base64,") {
		t.Fatalf("HTTP QRStart failed: %+v err=%v", sess, err)
	}
	poll, err := unauth.QRPoll(ctx, sess)
	if err != nil || poll.State != pluginv2.QRAuthStateConfirmed || !strings.Contains(poll.Cookie, "__pus=pus_from_qr") || !strings.Contains(poll.Cookie, "__puus=puus_refreshed") {
		t.Fatalf("HTTP QRPoll failed: %+v err=%v", poll, err)
	}

	authed := &httpQuarkBackend{
		httpCli:      ts.Client(),
		driveBaseURL: ts.URL,
		panBaseURL:   ts.URL,
		uopBaseURL:   ts.URL,
		referer:      defaultQuarkReferer,
		origin:       defaultQuarkOrigin,
		userAgent:    defaultQuarkUA,
		cookies:      newCookieStore(poll.Cookie),
	}
	files, err := authed.List(ctx, "0")
	if err != nil || len(files) != 1 || files[0].Name != "Demo.mkv" {
		t.Fatalf("HTTP List failed: %+v err=%v", files, err)
	}
	dl, err := authed.GetDownloadURL(ctx, "fid-1")
	if err != nil || !strings.Contains(dl.Cookie, "__puus=puus_v2") {
		t.Fatalf("HTTP GetDownloadURL failed: %+v err=%v", dl, err)
	}
	play, err := authed.GetPlayStream(ctx, "fid-1")
	if err != nil || play.Resolution != "4k" || !strings.Contains(play.URL, "4k.m3u8") {
		t.Fatalf("HTTP GetPlayStream failed: %+v err=%v", play, err)
	}
}

func TestUDSGRPCRoundTrip(t *testing.T) {
	mock := newMockQuarkBackend()
	mock.dirs["0"] = []quarkFile{
		{FID: "fid-movie", Name: "Movie.mkv", Size: 1024, UpdatedAtMs: 1700000010000},
	}
	mock.qrPolls = []*quarkQRPollResult{
		{State: pluginv2.QRAuthStateConfirmed, Message: "登录成功", Cookie: "__pus=1; __puus=2"},
	}

	p, _ := newTestQuarkPlugin(mock)
	srv, err := pluginv2.NewServer(quarkManifest(), p)
	if err != nil {
		t.Fatalf("NewServer failed: %v", err)
	}
	defer srv.Stop()

	sockDir, err := os.MkdirTemp("/tmp", "pq-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "p.sock")

	lis, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer lis.Close()
	go func() { _ = srv.Serve(lis) }()

	cli, err := pluginv2.Dial(sock)
	if err != nil {
		t.Fatalf("Dial failed: %v", err)
	}
	defer cli.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if _, err := cli.Handshake(ctx, pluginv2.HandshakeRequest{CoreVersion: "2.0.0", ContractVersion: "1.2"}); err == nil {
		t.Fatalf("expected 1.2 handshake to be rejected")
	}

	hs, err := cli.Handshake(ctx, pluginv2.HandshakeRequest{
		CoreVersion:     "2.0.0",
		ContractVersion: pluginv2.ContractVersion,
		Config:          map[string]string{},
	})
	if err != nil || hs.PluginID != pluginIDQuark || hs.ContractVersion != pluginv2.ContractVersion {
		t.Fatalf("Handshake failed: %+v err=%v", hs, err)
	}

	hl, err := cli.Health(ctx)
	if err != nil || !hl.Healthy || hl.Message != "awaiting_auth" {
		t.Fatalf("unexpected initial Health: %+v err=%v", hl, err)
	}

	qrStart, err := cli.QRAuthStart(ctx, pluginv2.QRAuthStartRequest{App: "web"})
	if err != nil {
		t.Fatalf("QRAuthStart failed: %v", err)
	}
	qrPoll, err := cli.QRAuthPoll(ctx, pluginv2.QRAuthPollRequest{SessionID: qrStart.SessionID})
	if err != nil || qrPoll.State != pluginv2.QRAuthStateConfirmed {
		t.Fatalf("QRAuthPoll failed: %+v err=%v", qrPoll, err)
	}

	ld, err := cli.ListDir(ctx, pluginv2.ListDirRequest{Path: "/"})
	if err != nil || len(ld.Entries) != 1 || ld.ChangeCursor == "" {
		t.Fatalf("ListDir failed: %+v err=%v", ld, err)
	}

	wc, err := cli.WatchChanges(ctx, pluginv2.WatchChangesRequest{RootPath: "/", Cursor: ld.ChangeCursor})
	if err != nil || wc.ResetRequired {
		t.Fatalf("WatchChanges failed: %+v err=%v", wc, err)
	}

	rs, err := cli.ResolveStream(ctx, pluginv2.ResolveStreamRequest{RemoteRef: ld.Entries[0].RemoteRef})
	if err != nil || rs.DeliveryMode != pluginv2.DeliveryModeProxy || !strings.Contains(rs.URL, "fid-movie") {
		t.Fatalf("ResolveStream failed: %+v err=%v", rs, err)
	}

	// Undeclared slots must return codes.Unimplemented.
	if _, err := cli.SubmitTransfer(ctx, pluginv2.SubmitTransferRequest{WorkID: "w1", ResourceToken: fmt.Sprintf("https://example.com/%d.torrent", 1)}); status.Code(err) != codes.Unimplemented {
		t.Fatalf("expected Unimplemented for SubmitTransfer, got %v", err)
	}
	if _, err := cli.SearchCatalog(ctx, pluginv2.SearchCatalogRequest{Query: "Dune"}); status.Code(err) != codes.Unimplemented {
		t.Fatalf("expected Unimplemented for SearchCatalog, got %v", err)
	}
	if _, err := cli.ResolveCandidates(ctx, pluginv2.ResolveCandidatesRequest{Title: "Dune"}); status.Code(err) != codes.Unimplemented {
		t.Fatalf("expected Unimplemented for ResolveCandidates, got %v", err)
	}
}

func TestCookieStoreDeletionAndReAdd(t *testing.T) {
	cs := newCookieStore("a=1; b=2")
	cs.merge([]*http.Cookie{{Name: "a", Value: "", MaxAge: -1}})
	if got := cs.header(); got != "b=2" {
		t.Fatalf("expected 'b=2' after deleting 'a', got %q", got)
	}
	cs.merge([]*http.Cookie{{Name: "a", Value: "3", MaxAge: 3600}})
	if got := cs.header(); got != "b=2; a=3" {
		t.Fatalf("expected 'b=2; a=3' without duplicates after re-adding 'a', got %q", got)
	}
}

func TestHTTPClientEdgeCasesAndErrors(t *testing.T) {
	var mode string
	mux := http.NewServeMux()
	mux.HandleFunc("/1/clouddrive/file/sort", func(w http.ResponseWriter, r *http.Request) {
		switch mode {
		case "empty_200":
			w.WriteHeader(http.StatusOK)
		case "401":
			w.WriteHeader(http.StatusUnauthorized)
		case "429":
			w.WriteHeader(http.StatusTooManyRequests)
		case "404":
			w.WriteHeader(http.StatusNotFound)
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"list": []any{}}})
		}
	})
	mux.HandleFunc("/1/clouddrive/file/download", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 23018, "message": "file too large"})
	})
	mux.HandleFunc("/1/clouddrive/file/v2/play", func(w http.ResponseWriter, r *http.Request) {
		if mode == "transcoding" {
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 21002, "message": "transcoding"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 21005, "message": "not video"})
	})
	mux.HandleFunc("/cas/ajax/getServiceTicketByQrcodeToken", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": 2000000,
			"data":   map[string]any{"members": map[string]any{"service_ticket": "st-err"}},
		})
	})
	mux.HandleFunc("/account/info", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "acw_tc", Value: "1"})
		w.WriteHeader(http.StatusInternalServerError)
	})

	ts := httptest.NewServer(mux)
	defer ts.Close()

	b := &httpQuarkBackend{
		httpCli:      ts.Client(),
		driveBaseURL: ts.URL,
		panBaseURL:   ts.URL,
		uopBaseURL:   ts.URL,
		referer:      defaultQuarkReferer,
		origin:       defaultQuarkOrigin,
		userAgent:    defaultQuarkUA,
		cookies:      newCookieStore("__pus=1"),
	}
	ctx := context.Background()

	mode = "empty_200"
	if _, err := b.List(ctx, "0"); err == nil {
		t.Fatalf("expected error on HTTP 200 empty body")
	}

	for _, tc := range []struct {
		m    string
		want error
	}{
		{"401", errQuarkAuth},
		{"429", errQuarkRateLimit},
		{"404", errQuarkNotFound},
	} {
		mode = tc.m
		if err := b.CheckAuth(ctx); !errors.Is(err, tc.want) {
			t.Fatalf("mode=%s: got err=%v, want %v", tc.m, err, tc.want)
		}
	}

	if _, err := b.GetDownloadURL(ctx, "f1"); !errors.Is(err, errQuarkSizeLimit) {
		t.Fatalf("expected errQuarkSizeLimit for code 23018, got %v", err)
	}
	mode = "transcoding"
	if _, err := b.GetPlayStream(ctx, "f1"); !errors.Is(err, errQuarkTranscoding) {
		t.Fatalf("expected errQuarkTranscoding for code 21002, got %v", err)
	}
	mode = "not_video"
	if _, err := b.GetPlayStream(ctx, "f1"); !errors.Is(err, errQuarkNotVideo) {
		t.Fatalf("expected errQuarkNotVideo for code 21005, got %v", err)
	}

	if _, err := b.QRPoll(ctx, &quarkQRSession{Token: "t1", RequestID: "r1"}); err == nil {
		t.Fatalf("expected error when account/info returns HTTP 500")
	}
}

func TestIsAuthErrAndSanitizeErr(t *testing.T) {
	if isAuthErr(errors.New("quark login response did not set session cookie")) {
		t.Fatalf("isAuthErr should not misclassify unrelated 'cookie' mention as auth_expired")
	}
	if !isAuthErr(errQuarkAuth) {
		t.Fatalf("isAuthErr should match errQuarkAuth")
	}

	rawErr := errors.New(`Get "https://drive-pc.quark.cn/1/clouddrive/file/sort?pdir_fid=0&st=secret_st&refresh_token=rt_secret&access_token=at_secret&query_token=qt_secret": dial tcp 127.0.0.1:443: connection refused (__puus=my_puus_val)`)
	san := sanitizeErr(rawErr)
	if strings.Contains(san, "pdir_fid=0") || strings.Contains(san, "secret_st") || strings.Contains(san, "my_puus_val") ||
		strings.Contains(san, "rt_secret") || strings.Contains(san, "at_secret") || strings.Contains(san, "qt_secret") {
		t.Fatalf("sanitizeErr leaked sensitive data: %q", san)
	}
	if !strings.Contains(san, "connection refused") {
		t.Fatalf("sanitizeErr stripped trailing error message: %q", san)
	}
}

func TestQuarkHTTP405WAFRemoteRefAndCooldown(t *testing.T) {
	mock := newMockQuarkBackend()
	mock.dirs["fid-tv"] = []quarkFile{
		{FID: "f1", Name: "Ep01.mkv", Size: 100},
	}

	p, now := newTestQuarkPlugin(mock)
	ctx := context.Background()
	if err := p.Configure(ctx, map[string]string{"cookie": "__pus=1; __puus=2"}); err != nil {
		t.Fatal(err)
	}

	// Non-empty RemoteRef must skip parent directory traversal even when Path is non-root.
	ld, err := p.ListDir(ctx, pluginv2.ListDirRequest{Path: "/整理后/电视剧", RemoteRef: "fid-tv"})
	if err != nil || len(ld.Entries) != 1 || mock.listCalls.Load() != 1 {
		t.Fatalf("expected direct RemoteRef lookup with 1 List call, got len=%d calls=%d err=%v", len(ld.Entries), mock.listCalls.Load(), err)
	}

	// Fresh cache hit within 30s still issues ChangeCursor without hitting backend.
	*now = now.Add(5 * time.Second)
	ldCached, err := p.ListDir(ctx, pluginv2.ListDirRequest{Path: "/整理后/电视剧", RemoteRef: "fid-tv"})
	if err != nil || ldCached.ChangeCursor == "" || mock.listCalls.Load() != 1 {
		t.Fatalf("expected fresh cache hit with ChangeCursor, got calls=%d cursor=%q err=%v", mock.listCalls.Load(), ldCached.ChangeCursor, err)
	}

	// HTTP 405 WAF interception at transport layer must trigger cooldown and hide HTML.
	wafHTML := `<!doctypehtml><html lang="zh-cn"><title>405</title><body><div id="block_message">您的访问被阻断</div></body></html>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusMethodNotAllowed)
		_, _ = io.WriteString(w, wafHTML)
	}))
	defer srv.Close()

	g := cloudguard.New(cloudguard.Config{
		InitialCool: 3 * time.Minute,
		MaxCool:     30 * time.Minute,
		NowFunc:     func() time.Time { return *now },
	})
	httpCli := srv.Client()
	httpCli.Transport = cloudguard.WrapTransport(httpCli.Transport, cloudguard.TransportOptions{
		Guard:        g,
		CheckHTMLWAF: true,
	})
	hb := &httpQuarkBackend{
		httpCli:      httpCli,
		guard:        g,
		driveBaseURL: srv.URL,
		panBaseURL:   srv.URL,
		uopBaseURL:   srv.URL,
		cookies:      newCookieStore("__pus=1; __puus=2"),
	}
	pq := newQuarkPlugin()
	pq.nowFunc = func() time.Time { return *now }
	pq.guard = g
	pq.backendFactory = func(_ string) (quarkBackend, error) { return hb, nil }
	if err := pq.Configure(ctx, map[string]string{"cookie": "__pus=1; __puus=2"}); err != nil {
		t.Fatal(err)
	}

	_, err = pq.ListDir(ctx, pluginv2.ListDirRequest{Path: "/", RemoteRef: "0"})
	if status.Code(err) != codes.ResourceExhausted || strings.Contains(strings.ToLower(err.Error()), "doctype") {
		t.Fatalf("expected clean ResourceExhausted on HTTP 405 WAF, got %v", err)
	}

	// During cooldown, subsequent ListDir and ResolveStream must fail fast with ResourceExhausted.
	if _, err := pq.ListDir(ctx, pluginv2.ListDirRequest{Path: "/other", RemoteRef: "fid-x"}); status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("expected cooldown ResourceExhausted on ListDir, got %v", err)
	}
	if _, err := pq.ResolveStream(ctx, pluginv2.ResolveStreamRequest{RemoteRef: "f1"}); status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("expected cooldown ResourceExhausted on ResolveStream, got %v", err)
	}
}

func TestQuarkTVQRAuthAndDirectStream(t *testing.T) {
	tvMock := newMockQuarkBackend()
	tvMock.dirs["0"] = []quarkFile{
		{FID: "tv-f1", Name: "4KMovie.mkv", Size: 8192, UpdatedAtMs: 1700000010000},
	}
	tvMock.downloadFn = func(_ context.Context, fid string) (*quarkDownloadInfo, error) {
		return &quarkDownloadInfo{
			URL:       "https://dl-tv.quark.cn/direct/" + fid + "?Expires=4102444800",
			FileName:  "4KMovie.mkv",
			Size:      8192,
			UserAgent: defaultQuarkTVUA,
			Direct:    true,
		}, nil
	}
	tvMock.qrSession = &quarkQRSession{
		Token:     "tv-qt-1",
		DeviceID:  "dev-abc-123",
		IsTV:      true,
		QRContent: "data:image/png;base64,iVBORw0KGgo=",
		QRImage:   "data:image/png;base64,iVBORw0KGgo=",
	}
	tvMock.qrPolls = []*quarkQRPollResult{
		{State: pluginv2.QRAuthStateWaiting, Message: "等待扫码"},
		{State: pluginv2.QRAuthStateConfirmed, Message: "登录成功", RefreshToken: "tv-rt-1", AccessToken: "tv-at-1", ExpiresIn: 3600, DeviceID: "dev-abc-123"},
	}

	cookieMock := newMockQuarkBackend()
	p, _ := newTestQuarkPlugin(cookieMock)
	var seenRT, seenDevID, seenAT string
	p.tvBackendFactory = func(rt, devID, at string, _ time.Time) (quarkBackend, error) {
		if rt != "" {
			seenRT = rt
			seenDevID = devID
			seenAT = at
		}
		return tvMock, nil
	}

	ctx := context.Background()
	if err := p.Configure(ctx, map[string]string{"mode": pluginv2.PlaybackModeLabelRedirect}); err != nil {
		t.Fatal(err)
	}

	// Default QRAuthStart uses Quark TV flow.
	startResp, err := p.QRAuthStart(ctx, pluginv2.QRAuthStartRequest{})
	if err != nil || startResp.SessionID != "tv-qt-1" || startResp.ExpiresInSec != 120 {
		t.Fatalf("TV QRAuthStart failed: %+v err=%v", startResp, err)
	}
	if pWait, err := p.QRAuthPoll(ctx, pluginv2.QRAuthPollRequest{SessionID: startResp.SessionID}); err != nil || pWait.State != pluginv2.QRAuthStateWaiting {
		t.Fatalf("expected waiting, got %+v err=%v", pWait, err)
	}
	done, err := p.QRAuthPoll(ctx, pluginv2.QRAuthPollRequest{SessionID: startResp.SessionID})
	if err != nil || done.State != pluginv2.QRAuthStateConfirmed ||
		done.ConfigUpdates["refresh_token"] != "tv-rt-1" ||
		done.ConfigUpdates["device_id"] != "dev-abc-123" {
		t.Fatalf("expected TV confirmed updates, got %+v err=%v", done, err)
	}
	if seenRT != "tv-rt-1" || seenDevID != "dev-abc-123" || seenAT != "tv-at-1" {
		t.Fatalf("unexpected TV backend args: rt=%q dev=%q at=%q", seenRT, seenDevID, seenAT)
	}

	// TV direct playback (客户端直连 -> DeliveryModeRedirect, nil Headers).
	rsDirect, err := p.ResolveStream(ctx, pluginv2.ResolveStreamRequest{RemoteRef: "tv-f1"})
	if err != nil || rsDirect.DeliveryMode != pluginv2.DeliveryModeRedirect ||
		rsDirect.StreamKind != pluginv2.StreamKindOriginal ||
		len(rsDirect.Headers) != 0 ||
		!strings.Contains(rsDirect.URL, "dl-tv.quark.cn/direct/tv-f1") {
		t.Fatalf("unexpected TV redirect ResolveStream: %+v err=%v", rsDirect, err)
	}

	// TV proxy playback via PreferredMode="服务端中转".
	rsProxy, err := p.ResolveStream(ctx, pluginv2.ResolveStreamRequest{
		RemoteRef:     "tv-f1",
		PreferredMode: pluginv2.PlaybackModeLabelProxy,
	})
	if err != nil || rsProxy.DeliveryMode != pluginv2.DeliveryModeProxy || rsProxy.Headers["User-Agent"] != defaultQuarkTVUA {
		t.Fatalf("unexpected TV proxy ResolveStream: %+v err=%v", rsProxy, err)
	}

	// TV transcoded playback via PreferredMode="云端转码".
	rsTrans, err := p.ResolveStream(ctx, pluginv2.ResolveStreamRequest{
		RemoteRef:     "tv-f1",
		PreferredMode: pluginv2.PlaybackModeLabelTranscoded,
	})
	if err != nil || rsTrans.DeliveryMode != pluginv2.DeliveryModeProxy || rsTrans.StreamKind != pluginv2.StreamKindTranscoded {
		t.Fatalf("unexpected TV transcoded ResolveStream: %+v err=%v", rsTrans, err)
	}

	// Cookie-only mode configured with "客户端直连" safely falls back to DeliveryModeProxy.
	if err := p.Configure(ctx, map[string]string{
		"cookie": "__pus=1; __puus=2",
		"mode":   pluginv2.PlaybackModeLabelRedirect,
	}); err != nil {
		t.Fatal(err)
	}
	rsCookieFallback, err := p.ResolveStream(ctx, pluginv2.ResolveStreamRequest{RemoteRef: "f-cookie"})
	if err != nil || rsCookieFallback.DeliveryMode != pluginv2.DeliveryModeProxy || rsCookieFallback.Headers["Cookie"] == "" {
		t.Fatalf("expected cookie-only mode to safely fall back to proxy, got %+v err=%v", rsCookieFallback, err)
	}
}

func TestQuarkTVHTTPIntegration(t *testing.T) {
	var (
		pollStep    int
		tokenCalls  int
		fileCalls   int
		tokenInvalid = true
	)

	mux := http.NewServeMux()
	mux.HandleFunc("/oauth/authorize", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-pan-client-id") != defaultQuarkTVClientID ||
			r.Header.Get("x-pan-tm") == "" ||
			len(r.Header.Get("x-pan-token")) != 64 ||
			len(r.URL.Query().Get("req_id")) != 32 {
			t.Errorf("missing or invalid TV signature headers/query: headers=%v query=%v", r.Header, r.URL.Query())
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":      0,
			"req_id":      "req-auth",
			"qr_data":     "iVBORw0KGgoAAAANSUhEUg==",
			"query_token": "qt-http-1",
		})
	})
	mux.HandleFunc("/oauth/code", func(w http.ResponseWriter, r *http.Request) {
		pollStep++
		switch pollStep {
		case 1:
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status":     -1,
				"errno":      11003,
				"error_info": "用户未确认授权",
			})
		case 2:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": 0,
				"errno":  0,
				"code":   "auth-code-99",
			})
		default:
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status":     -1,
				"errno":      11002,
				"error_info": "授权码Code二维码过期",
			})
		}
	})
	mux.HandleFunc("/quarkdrive/token", func(w http.ResponseWriter, r *http.Request) {
		tokenCalls++
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body["code"] == "auth-code-99" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":    200,
				"message": "OK",
				"data": map[string]any{
					"status":        0,
					"errno":         0,
					"access_token":  "at-1",
					"refresh_token": "rt-1",
					"expires_in":    7200,
				},
			})
			return
		}
		if body["refresh_token"] == "rt-1" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":    200,
				"message": "OK",
				"data": map[string]any{
					"status":        0,
					"errno":         0,
					"access_token":  "at-refreshed",
					"refresh_token": "rt-2",
					"expires_in":    7200,
				},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code":    200,
			"message": "OK",
			"data": map[string]any{
				"status":     -1,
				"errno":      11004,
				"error_info": "授权码Code无效",
			},
		})
	})
	mux.HandleFunc("/user", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"status": 0, "errno": 0})
	})
	mux.HandleFunc("/file", func(w http.ResponseWriter, r *http.Request) {
		fileCalls++
		method := r.URL.Query().Get("method")
		if method == "list" && tokenInvalid && r.URL.Query().Get("access_token") == "at-1" {
			tokenInvalid = false
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status":     -1,
				"errno":      10001,
				"error_info": "access token invalid",
			})
			return
		}
		switch method {
		case "list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": 0,
				"errno":  0,
				"data": map[string]any{
					"total_count": 1,
					"files": []map[string]any{
						{"fid": "tv-fid-1", "filename": "Inception.mkv", "size": 4096, "isdir": 0, "updated_at": 1700000000},
					},
				},
			})
		case "download":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": 0,
				"errno":  0,
				"data": map[string]any{
					"fid":          "tv-fid-1",
					"file_name":    "Inception.mkv",
					"size":         4096,
					"download_url": "https://cdn-tv.quark.cn/Inception.mkv?Expires=4102444800",
				},
			})
		case "streaming":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": 0,
				"errno":  0,
				"data": map[string]any{
					"video_info": []map[string]any{
						{"resolution": "high", "accessable": 1, "size": 1000, "format": "mp4", "url": "https://stream.quark.cn/high.mp4"},
						{"resolution": "4k", "accessable": 1, "size": 2000, "format": "mp4", "url": "https://stream.quark.cn/4k.mp4"},
					},
				},
			})
		}
	})

	ts := httptest.NewServer(mux)
	defer ts.Close()

	ctx := context.Background()
	tvUnauth := &httpQuarkTVBackend{
		httpCli:    ts.Client(),
		apiBaseURL: ts.URL,
		tokenURL:   ts.URL + "/quarkdrive/token",
		clientID:   defaultQuarkTVClientID,
		signKey:    defaultQuarkTVSignKey,
		appVer:     defaultQuarkTVAppVer,
		channel:    defaultQuarkTVChannel,
		userAgent:  defaultQuarkTVUA,
		nowFunc:    time.Now,
	}

	sess, err := tvUnauth.QRStart(ctx)
	if err != nil || sess.Token != "qt-http-1" || !strings.HasPrefix(sess.QRImage, "data:image/png;base64,") {
		t.Fatalf("HTTP TV QRStart failed: %+v err=%v", sess, err)
	}
	if p1, err := tvUnauth.QRPoll(ctx, sess); err != nil || p1.State != pluginv2.QRAuthStateWaiting {
		t.Fatalf("expected waiting on 11003, got %+v err=%v", p1, err)
	}
	p2, err := tvUnauth.QRPoll(ctx, sess)
	if err != nil || p2.State != pluginv2.QRAuthStateConfirmed || p2.RefreshToken != "rt-1" || p2.AccessToken != "at-1" {
		t.Fatalf("expected confirmed on code, got %+v err=%v", p2, err)
	}
	if p3, err := tvUnauth.QRPoll(ctx, sess); err != nil || p3.State != pluginv2.QRAuthStateExpired {
		t.Fatalf("expected expired on 11002, got %+v err=%v", p3, err)
	}

	tvAuthed := &httpQuarkTVBackend{
		httpCli:      ts.Client(),
		apiBaseURL:   ts.URL,
		tokenURL:     ts.URL + "/quarkdrive/token",
		clientID:     defaultQuarkTVClientID,
		signKey:      defaultQuarkTVSignKey,
		appVer:       defaultQuarkTVAppVer,
		channel:      defaultQuarkTVChannel,
		userAgent:    defaultQuarkTVUA,
		nowFunc:      time.Now,
		refreshToken: p2.RefreshToken,
		deviceID:     p2.DeviceID,
		accessToken:  p2.AccessToken,
	}
	files, err := tvAuthed.List(ctx, "0")
	if err != nil || len(files) != 1 || files[0].Name != "Inception.mkv" || files[0].UpdatedAtMs != 1700000000000 {
		t.Fatalf("HTTP TV List failed: %+v err=%v", files, err)
	}
	if tokenCalls != 2 || fileCalls != 2 {
		t.Fatalf("expected automatic token refresh & retry, tokenCalls=%d fileCalls=%d", tokenCalls, fileCalls)
	}

	dl, err := tvAuthed.GetDownloadURL(ctx, "tv-fid-1")
	if err != nil || !dl.Direct || !strings.Contains(dl.URL, "Inception.mkv") {
		t.Fatalf("HTTP TV GetDownloadURL failed: %+v err=%v", dl, err)
	}
	play, err := tvAuthed.GetPlayStream(ctx, "tv-fid-1")
	if err != nil || play.Resolution != "4k" || !strings.Contains(play.URL, "4k.mp4") {
		t.Fatalf("HTTP TV GetPlayStream failed: %+v err=%v", play, err)
	}

	// Expired/invalid refresh_token returns errQuarkAuth.
	tvBad := &httpQuarkTVBackend{
		httpCli:      ts.Client(),
		apiBaseURL:   ts.URL,
		tokenURL:     ts.URL + "/quarkdrive/token",
		clientID:     defaultQuarkTVClientID,
		signKey:      defaultQuarkTVSignKey,
		appVer:       defaultQuarkTVAppVer,
		channel:      defaultQuarkTVChannel,
		userAgent:    defaultQuarkTVUA,
		nowFunc:      time.Now,
		refreshToken: "bad-rt",
	}
	if err := tvBad.CheckAuth(ctx); !errors.Is(err, errQuarkAuth) {
		t.Fatalf("expected errQuarkAuth for invalid refresh_token, got %v", err)
	}
}
