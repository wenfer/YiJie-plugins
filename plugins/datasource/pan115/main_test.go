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

	"github.com/SheltonZhu/115driver/pkg/driver"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/wenfer/YiJie-plugins/internal/cloudguard"
	"github.com/wenfer/YiJie-plugins/sdk/pluginv2"
)

type mock115Backend struct {
	mu sync.Mutex

	cookieErr   error
	cookieCalls atomic.Int32
	probeErr    error
	probeCalls  atomic.Int32
	dirCalls    atomic.Int32
	listCalls   atomic.Int32
	listErr     error

	dirCIDs map[string]string
	dirs    map[string][]driver.File
	files   map[string]*driver.File

	downloadFn func(pickCode, ua string) (*driver.DownloadInfo, error)

	submittedURIs  [][]string
	submittedDirs  []string
	addOfflineFn   func(uris []string, saveDirID string) ([]string, error)
	offlinePages   map[int64]driver.OfflineTaskResp
	deletedHashes  [][]string
	deleteOfflineE error

	qrSession   *driver.QRCodeSession
	qrStatuses  []*driver.QRCodeStatus
	qrStatusIdx int
	qrCred      *driver.Credential
	qrAppSeen   driver.LoginApp
}

func newMock115Backend() *mock115Backend {
	return &mock115Backend{
		dirCIDs:      make(map[string]string),
		dirs:         make(map[string][]driver.File),
		files:        make(map[string]*driver.File),
		offlinePages: make(map[int64]driver.OfflineTaskResp),
	}
}

func (m *mock115Backend) CookieCheck() error {
	m.cookieCalls.Add(1)
	m.mu.Lock()
	err := m.cookieErr
	m.mu.Unlock()
	return err
}

func (m *mock115Backend) ProbeDir() error {
	m.probeCalls.Add(1)
	m.mu.Lock()
	err := m.probeErr
	m.mu.Unlock()
	return err
}

func (m *mock115Backend) DirName2CID(dir string) (string, error) {
	m.dirCalls.Add(1)
	m.mu.Lock()
	defer m.mu.Unlock()
	if cid, ok := m.dirCIDs[dir]; ok {
		return cid, nil
	}
	return "", driver.ErrNotExist
}

func (m *mock115Backend) List(cid string) ([]driver.File, error) {
	m.listCalls.Add(1)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.listErr != nil {
		return nil, m.listErr
	}
	items, ok := m.dirs[cid]
	if !ok {
		return nil, nil
	}
	out := make([]driver.File, len(items))
	copy(out, items)
	return out, nil
}

func (m *mock115Backend) GetFile(fileID string) (*driver.File, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	f, ok := m.files[fileID]
	if !ok {
		return nil, driver.ErrNotExist
	}
	cp := *f
	return &cp, nil
}

func (m *mock115Backend) DownloadWithUA(pickCode, ua string) (*driver.DownloadInfo, error) {
	m.mu.Lock()
	fn := m.downloadFn
	m.mu.Unlock()
	if fn != nil {
		return fn(pickCode, ua)
	}
	return &driver.DownloadInfo{
		FileName: "movie.mkv",
		FileSize: 2048,
		PickCode: pickCode,
		Url: driver.FileDownloadUrl{
			Url:   "https://cdn.115cdn.net/dl/" + pickCode + "?t=4102444800",
			Valid: true,
		},
		Header: http.Header{
			"Cookie": {"acw_tc=demo123"},
		},
	}, nil
}

func (m *mock115Backend) AddOfflineTaskURIs(uris []string, saveDirID string) ([]string, error) {
	m.mu.Lock()
	m.submittedURIs = append(m.submittedURIs, append([]string(nil), uris...))
	m.submittedDirs = append(m.submittedDirs, saveDirID)
	fn := m.addOfflineFn
	m.mu.Unlock()
	if fn != nil {
		return fn(uris, saveDirID)
	}
	return []string{"hash-001"}, nil
}

func (m *mock115Backend) ListOfflineTask(page int64) (driver.OfflineTaskResp, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if resp, ok := m.offlinePages[page]; ok {
		return resp, nil
	}
	return driver.OfflineTaskResp{PageCount: 1}, nil
}

func (m *mock115Backend) DeleteOfflineTasks(hashes []string, _ bool) error {
	m.mu.Lock()
	m.deletedHashes = append(m.deletedHashes, append([]string(nil), hashes...))
	err := m.deleteOfflineE
	m.mu.Unlock()
	return err
}

func (m *mock115Backend) QRCodeStart() (*driver.QRCodeSession, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.qrSession != nil {
		return m.qrSession, nil
	}
	return &driver.QRCodeSession{
		UID:           "qr-uid-1",
		QrcodeContent: "https://115.com/scan?uid=qr-uid-1",
		Sign:          "sign-1",
		Time:          1700000000,
	}, nil
}

func (m *mock115Backend) QRCodeStatus(_ *driver.QRCodeSession) (*driver.QRCodeStatus, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.qrStatuses) == 0 {
		return &driver.QRCodeStatus{Status: 0}, nil
	}
	idx := m.qrStatusIdx
	if idx >= len(m.qrStatuses) {
		idx = len(m.qrStatuses) - 1
	} else {
		m.qrStatusIdx++
	}
	return m.qrStatuses[idx], nil
}

func (m *mock115Backend) QRCodeLoginWithApp(_ *driver.QRCodeSession, app driver.LoginApp) (*driver.Credential, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.qrAppSeen = app
	if m.qrCred != nil {
		return m.qrCred, nil
	}
	return &driver.Credential{
		UID:  "10001_A1_1700000000",
		CID:  "cid-xyz",
		SEID: "seid-xyz",
		KID:  "kid-xyz",
	}, nil
}

func newTestPlugin(mock *mock115Backend) (*pan115Plugin, *time.Time) {
	now := time.Unix(1700000000, 0)
	p := newPan115Plugin()
	p.nowFunc = func() time.Time { return now }
	p.backendFactory = func(_, _ string) (pan115Backend, error) {
		return mock, nil
	}
	return p, &now
}

func TestManifestValidation(t *testing.T) {
	m := pan115Manifest()
	if err := pluginv2.ValidateManifest(m); err != nil {
		t.Fatalf("ValidateManifest failed: %v", err)
	}
	if m.ContractVersion != pluginv2.ContractVersion {
		t.Fatalf("unexpected contract_version: %s", m.ContractVersion)
	}
	if m.Version == "" || m.Version != pluginVersion {
		t.Fatalf("unexpected version: %s", m.Version)
	}
	if !pluginv2.HasCapability(m.Capabilities, pluginv2.CapabilityStorage) ||
		!pluginv2.HasCapability(m.Capabilities, pluginv2.CapabilityTransfer) ||
		!pluginv2.HasCapability(m.Capabilities, pluginv2.CapabilityQRAuth) {
		t.Fatalf("missing expected capabilities: %v", m.Capabilities)
	}
	if m.Permissions.ResourceLimits == nil || m.Permissions.ResourceLimits.MaxMemoryMB == 0 {
		t.Fatalf("expected non-nil ResourceLimits")
	}
	if m.Sandbox == nil || !m.Sandbox.RequireOutboundProxy {
		t.Fatalf("expected RequireOutboundProxy=true")
	}

	var buf bytes.Buffer
	if err := pluginv2.ServeArgs(m, newPan115Plugin(), []string{"--print-manifest"}, &buf); err != nil {
		t.Fatalf("ServeArgs --print-manifest failed: %v", err)
	}
	var parsed pluginv2.Manifest
	if err := json.Unmarshal(buf.Bytes(), &parsed); err != nil {
		t.Fatalf("invalid manifest JSON: %v", err)
	}
	if err := pluginv2.ValidateManifest(parsed); err != nil {
		t.Fatalf("printed manifest invalid: %v", err)
	}

	if len(m.ConfigSchema) != 4 {
		t.Fatalf("expected 4 simplified ConfigSchema fields, got %d: %+v", len(m.ConfigSchema), m.ConfigSchema)
	}
	wantOrder := []string{"cookie", "root_path", "offline_dir", "mode"}
	fieldMap := make(map[string]pluginv2.ConfigField, len(m.ConfigSchema))
	for i, f := range m.ConfigSchema {
		if f.Key != wantOrder[i] {
			t.Fatalf("ConfigSchema[%d].Key = %q, want %q", i, f.Key, wantOrder[i])
		}
		if f.Type == "string" {
			t.Fatalf("unexpected free-text string ConfigField %q", f.Key)
		}
		fieldMap[f.Key] = f
	}
	if fieldMap["cookie"].Type != "secret" || fieldMap["cookie"].AuthMethod != "qrcode" {
		t.Fatalf("unexpected cookie field: %+v", fieldMap["cookie"])
	}
	for _, key := range []string{"root_path", "offline_dir"} {
		f := fieldMap[key]
		if f.Type != "remote_dir" {
			t.Fatalf("expected %q field type remote_dir, got %q", key, f.Type)
		}
		if f.Default != "/" {
			t.Fatalf("expected %q default '/', got %q", key, f.Default)
		}
	}
	if fieldMap["mode"].Type != "select" || len(fieldMap["mode"].Options) != 2 {
		t.Fatalf("unexpected mode field: %+v", fieldMap["mode"])
	}
}

func TestHealthLifecycle(t *testing.T) {
	mock := newMock115Backend()
	p, now := newTestPlugin(mock)
	ctx := context.Background()

	// Unconfigured must still report Healthy:true with awaiting_auth and zero CookieCheck calls.
	if err := p.Configure(ctx, map[string]string{}); err != nil {
		t.Fatalf("Configure empty failed: %v", err)
	}
	hl, err := p.Health(ctx)
	if err != nil || !hl.Healthy || hl.Message != "awaiting_auth" {
		t.Fatalf("unexpected unconfigured health: %+v err=%v", hl, err)
	}
	if mock.cookieCalls.Load() != 0 {
		t.Fatalf("expected 0 CookieCheck calls when awaiting auth, got %d", mock.cookieCalls.Load())
	}

	// Configured: CookieCheck should be cached for healthCheckTTL (5 min).
	if err := p.Configure(ctx, map[string]string{"cookie": "UID=1; CID=2; SEID=3"}); err != nil {
		t.Fatalf("Configure cookie failed: %v", err)
	}
	for i := 0; i < 4; i++ {
		hl, err = p.Health(ctx)
		if err != nil || !hl.Healthy || hl.Message != "ready" {
			t.Fatalf("iter %d unexpected health: %+v err=%v", i, hl, err)
		}
		*now = now.Add(30 * time.Second)
	}
	if got := mock.cookieCalls.Load(); got != 1 {
		t.Fatalf("expected cached CookieCheck count=1 within TTL, got %d", got)
	}

	// Advance past TTL and simulate expired cookie -> Healthy:true with auth_expired.
	*now = now.Add(5 * time.Minute)
	mock.mu.Lock()
	mock.cookieErr = driver.ErrBadCookie
	mock.mu.Unlock()

	hl, err = p.Health(ctx)
	if err != nil || !hl.Healthy || hl.Message != "auth_expired" {
		t.Fatalf("expected auth_expired staying healthy, got %+v err=%v", hl, err)
	}

	// Advance past TTL and simulate rate limit -> Healthy:true with RateLimitResetUnix.
	*now = now.Add(6 * time.Minute)
	mock.mu.Lock()
	mock.cookieErr = errors.New("429 too many requests 风控限流")
	mock.mu.Unlock()

	hl, err = p.Health(ctx)
	if err != nil || !hl.Healthy || hl.Message != "rate_limited" || hl.RateLimitResetUnix <= now.Unix() {
		t.Fatalf("expected rate_limited health with reset unix, got %+v err=%v", hl, err)
	}
}

func TestListDirPaginationAndWatchChanges(t *testing.T) {
	mock := newMock115Backend()
	mock.dirCIDs["/Movies"] = "cid-movies"
	mock.dirs["0"] = []driver.File{
		{FileID: "cid-movies", Name: "Movies", IsDirectory: true, UpdateTime: time.Unix(1700000010, 0)},
	}
	mock.dirs["cid-movies"] = []driver.File{
		{FileID: "cid-sub", Name: "Sub", IsDirectory: true, UpdateTime: time.Unix(1700000020, 0)},
		{FileID: "f2", PickCode: "pc-b", Name: "Bravo.mp4", Size: 200, Sha1: "sha-b", UpdateTime: time.Unix(1700000030, 0)},
		{FileID: "f1", PickCode: "pc-a", Name: "Alpha.mkv", Size: 100, Sha1: "sha-a", UpdateTime: time.Unix(1700000040, 0)},
	}
	mock.dirs["cid-sub"] = []driver.File{
		{FileID: "f3", PickCode: "pc-c", Name: "Charlie.mkv", Size: 300, Sha1: "sha-c", UpdateTime: time.Unix(1700000050, 0)},
	}

	p, _ := newTestPlugin(mock)
	ctx := context.Background()
	if err := p.Configure(ctx, map[string]string{"cookie": "UID=1; CID=2; SEID=3"}); err != nil {
		t.Fatal(err)
	}

	// Page 1 (PageSize=2): sorted dirs first ("Sub"), then "Alpha.mkv".
	p1, err := p.ListDir(ctx, pluginv2.ListDirRequest{Path: "/Movies", PageSize: 2})
	if err != nil {
		t.Fatalf("ListDir p1 failed: %v", err)
	}
	if !p1.HasMore || p1.NextCursor == "" || p1.ChangeCursor == "" || len(p1.Entries) != 2 {
		t.Fatalf("unexpected page 1 metadata: %+v", p1)
	}
	if !p1.Entries[0].IsDir || p1.Entries[0].Name != "Sub" {
		t.Fatalf("expected dir first, got %+v", p1.Entries[0])
	}
	if p1.Entries[1].RemoteRef != "pc-a" || p1.Entries[1].MimeType != "video/x-matroska" {
		t.Fatalf("unexpected file entry 1: %+v", p1.Entries[1])
	}

	// Page 2: "Bravo.mp4".
	p2, err := p.ListDir(ctx, pluginv2.ListDirRequest{Path: "/Movies", Cursor: p1.NextCursor, PageSize: 2})
	if err != nil {
		t.Fatalf("ListDir p2 failed: %v", err)
	}
	if p2.HasMore || len(p2.Entries) != 1 || p2.Entries[0].Name != "Bravo.mp4" || p2.Entries[0].MimeType != "video/mp4" {
		t.Fatalf("unexpected page 2: %+v", p2)
	}

	// Simulate BFS crawl visiting subdir "/Movies/Sub" before WatchChanges.
	pSub, err := p.ListDir(ctx, pluginv2.ListDirRequest{Path: "/Movies/Sub", PageSize: 200})
	if err != nil || len(pSub.Entries) != 1 || pSub.Entries[0].Name != "Charlie.mkv" {
		t.Fatalf("ListDir subdir failed: %+v err=%v", pSub, err)
	}

	// WatchChanges with empty or unknown cursor -> ResetRequired:true.
	wcReset, err := p.WatchChanges(ctx, pluginv2.WatchChangesRequest{RootPath: "/Movies", Cursor: ""})
	if err != nil || !wcReset.ResetRequired {
		t.Fatalf("expected ResetRequired for empty cursor, got %+v err=%v", wcReset, err)
	}
	wcUnknown, err := p.WatchChanges(ctx, pluginv2.WatchChangesRequest{RootPath: "/Movies", Cursor: "unknown-cursor"})
	if err != nil || !wcUnknown.ResetRequired {
		t.Fatalf("expected ResetRequired for unknown cursor, got %+v err=%v", wcUnknown, err)
	}

	// Mutate backend: modify Alpha.mkv, delete Bravo.mp4, add Delta.mkv in Sub.
	mock.mu.Lock()
	mock.dirs["cid-movies"] = []driver.File{
		{FileID: "cid-sub", Name: "Sub", IsDirectory: true, UpdateTime: time.Unix(1700000020, 0)},
		{FileID: "f1", PickCode: "pc-a", Name: "Alpha.mkv", Size: 150, Sha1: "sha-a2", UpdateTime: time.Unix(1700000099, 0)},
	}
	mock.dirs["cid-sub"] = []driver.File{
		{FileID: "f3", PickCode: "pc-c", Name: "Charlie.mkv", Size: 300, Sha1: "sha-c", UpdateTime: time.Unix(1700000050, 0)},
		{FileID: "f4", PickCode: "pc-d", Name: "Delta.mkv", Size: 400, Sha1: "sha-d", UpdateTime: time.Unix(1700000080, 0)},
	}
	mock.mu.Unlock()

	wc, err := p.WatchChanges(ctx, pluginv2.WatchChangesRequest{RootPath: "/Movies", Cursor: p1.ChangeCursor})
	if err != nil || wc.ResetRequired || wc.NextCursor == "" {
		t.Fatalf("WatchChanges failed: %+v err=%v", wc, err)
	}
	if len(wc.Changes) != 3 {
		t.Fatalf("expected 3 changes (delete pc-b, upsert pc-a, upsert pc-d), got %d: %+v", len(wc.Changes), wc.Changes)
	}

	// Calling WatchChanges again with NextCursor and no new changes should return 0 changes.
	wc2, err := p.WatchChanges(ctx, pluginv2.WatchChangesRequest{RootPath: "/Movies", Cursor: wc.NextCursor})
	if err != nil || len(wc2.Changes) != 0 {
		t.Fatalf("expected 0 changes on second poll, got %+v err=%v", wc2, err)
	}
}

func TestResolveStreamModesAndErrors(t *testing.T) {
	mock := newMock115Backend()
	p, now := newTestPlugin(mock)
	ctx := context.Background()

	if err := p.Configure(ctx, map[string]string{
		"cookie":     "UID=1; CID=2; SEID=3",
		"user_agent": "CustomUA/1.0",
		"mode":       pluginv2.DeliveryModeProxy,
	}); err != nil {
		t.Fatal(err)
	}

	// Default mode (proxy) and explicit t= expiry.
	rs1, err := p.ResolveStream(ctx, pluginv2.ResolveStreamRequest{RemoteRef: "pc-movie"})
	if err != nil {
		t.Fatalf("ResolveStream failed: %v", err)
	}
	if rs1.DeliveryMode != pluginv2.DeliveryModeProxy ||
		rs1.StreamKind != pluginv2.StreamKindOriginal ||
		rs1.ExpiresAtUnix != 4102444800 ||
		rs1.Headers["User-Agent"] != "CustomUA/1.0" ||
		rs1.Headers["Cookie"] != "acw_tc=demo123" ||
		rs1.ContentType != "video/x-matroska" {
		t.Fatalf("unexpected ResolveStream proxy response: %+v", rs1)
	}

	// PreferredMode redirect + client UserAgent -> true 302 direct playback using client UA and nil Headers.
	var seenUA string
	mock.mu.Lock()
	mock.downloadFn = func(pickCode, ua string) (*driver.DownloadInfo, error) {
		seenUA = ua
		return &driver.DownloadInfo{
			FileName: "clip.mp4",
			FileSize: 4096,
			PickCode: pickCode,
			Url:      driver.FileDownloadUrl{Url: "https://cdn.115cdn.net/dl/no-ts", Valid: true},
		}, nil
	}
	mock.mu.Unlock()

	rs2, err := p.ResolveStream(ctx, pluginv2.ResolveStreamRequest{
		RemoteRef:     "pc-clip",
		UserAgent:     "Infuse-Direct/8.1",
		PreferredMode: pluginv2.DeliveryModeRedirect,
	})
	if err != nil {
		t.Fatalf("ResolveStream redirect failed: %v", err)
	}
	if rs2.DeliveryMode != pluginv2.DeliveryModeRedirect || len(rs2.Headers) != 0 || seenUA != "Infuse-Direct/8.1" || rs2.ExpiresAtUnix != now.Unix()+1800 {
		t.Fatalf("unexpected ResolveStream redirect response: %+v seenUA=%q", rs2, seenUA)
	}

	// PreferredMode redirect with empty client UserAgent falls back safely to proxy + configured CustomUA/1.0.
	rs2Fallback, err := p.ResolveStream(ctx, pluginv2.ResolveStreamRequest{
		RemoteRef:     "pc-clip",
		PreferredMode: pluginv2.DeliveryModeRedirect,
	})
	if err != nil {
		t.Fatalf("ResolveStream redirect empty-UA fallback failed: %v", err)
	}
	if rs2Fallback.DeliveryMode != pluginv2.DeliveryModeProxy || rs2Fallback.Headers["User-Agent"] != "CustomUA/1.0" || seenUA != "CustomUA/1.0" {
		t.Fatalf("expected proxy fallback when client UA is empty, got %+v seenUA=%q", rs2Fallback, seenUA)
	}

	// Risk-control error -> codes.ResourceExhausted + Health reports RateLimitResetUnix.
	mock.mu.Lock()
	mock.downloadFn = func(_, _ string) (*driver.DownloadInfo, error) {
		return nil, errors.New("触发 115 风控限流 429")
	}
	mock.mu.Unlock()

	_, err = p.ResolveStream(ctx, pluginv2.ResolveStreamRequest{RemoteRef: "pc-clip"})
	if status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("expected ResourceExhausted, got %v", err)
	}
	hl, hErr := p.Health(ctx)
	if hErr != nil || !hl.Healthy || hl.Message != "rate_limited" || hl.RateLimitResetUnix <= now.Unix() {
		t.Fatalf("expected Health rate_limited after risk control error, got %+v err=%v", hl, hErr)
	}
}

func TestTransferLifecycleAndArtifacts(t *testing.T) {
	mock := newMock115Backend()
	mock.dirCIDs["/Downloads"] = "cid-dl"
	mock.files["file-single"] = &driver.File{
		FileID:      "file-single",
		PickCode:    "pc-single",
		Name:        "Dune.2021.mkv",
		Size:        10 << 30,
		IsDirectory: false,
	}
	mock.files["dir-show"] = &driver.File{
		FileID:      "dir-show",
		Name:        "Andor.S01",
		IsDirectory: true,
	}
	mock.dirs["dir-show"] = []driver.File{
		{FileID: "nfo-1", PickCode: "pc-nfo", Name: "poster.nfo", Size: 512, IsDirectory: false},
		{FileID: "ep-1", PickCode: "pc-ep1", Name: "Andor.S01E01.mkv", Size: 2 << 30, IsDirectory: false},
		{FileID: "ep-2", PickCode: "pc-ep2", Name: "Andor.S01E02.mkv", Size: 3 << 30, IsDirectory: false},
	}

	p, _ := newTestPlugin(mock)
	ctx := context.Background()
	if err := p.Configure(ctx, map[string]string{
		"cookie":          "UID=1; CID=2; SEID=3",
		"offline_dir_cid": "999",
	}); err != nil {
		t.Fatal(err)
	}

	// Submit with explicit TargetDir path.
	sub1, err := p.SubmitTransfer(ctx, pluginv2.SubmitTransferRequest{
		WorkID:        "work-1",
		ResourceToken: "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
		TargetDir:     "/Downloads",
	})
	if err != nil || sub1.TransferID != "hash-001" || sub1.State != pluginv2.TransferStateQueued {
		t.Fatalf("SubmitTransfer failed: %+v err=%v", sub1, err)
	}
	if len(mock.submittedDirs) != 1 || mock.submittedDirs[0] != "cid-dl" {
		t.Fatalf("expected saveDir cid-dl, got %v", mock.submittedDirs)
	}

	// Duplicate magnet submission when 115 returns ErrOfflineTaskExisted should succeed idempotently.
	btih := "0123456789abcdef0123456789abcdef01234567"
	mock.mu.Lock()
	mock.addOfflineFn = func(_ []string, _ string) ([]string, error) {
		return nil, driver.ErrOfflineTaskExisted
	}
	mock.mu.Unlock()
	subDup, err := p.SubmitTransfer(ctx, pluginv2.SubmitTransferRequest{
		WorkID:        "work-dup",
		ResourceToken: "magnet:?xt=urn:btih:" + btih,
	})
	if err != nil || subDup.TransferID != btih {
		t.Fatalf("expected idempotent BTIH transferID %q, got %+v err=%v", btih, subDup, err)
	}
	if mock.submittedDirs[1] != "999" {
		t.Fatalf("expected fallback offline_dir_cid=999, got %s", mock.submittedDirs[1])
	}

	// Queued -> Running -> Failed -> Completed single file -> Completed folder.
	mock.mu.Lock()
	mock.offlinePages[1] = driver.OfflineTaskResp{
		PageCount: 1,
		Tasks: []*driver.OfflineTask{
			{InfoHash: "hash-001", Name: "Dune", Status: 1, Percent: 45},
			{InfoHash: "hash-fail", Name: "Broken", Status: -1, Percent: 10},
			{InfoHash: "hash-show", Name: "Andor.S01", Status: 2, Percent: 100, FileId: "dir-show"},
		},
	}
	mock.mu.Unlock()

	tsRun, err := p.GetTransferStatus(ctx, pluginv2.GetTransferStatusRequest{TransferID: "hash-001"})
	if err != nil || tsRun.State != pluginv2.TransferStateRunning || tsRun.WorkID != "work-1" || tsRun.ProgressPct != 45 {
		t.Fatalf("unexpected running transfer status: %+v err=%v", tsRun, err)
	}

	tsFail, err := p.GetTransferStatus(ctx, pluginv2.GetTransferStatusRequest{TransferID: "hash-fail"})
	if err != nil || tsFail.State != pluginv2.TransferStateFailed || tsFail.ErrorCode == "" {
		t.Fatalf("unexpected failed transfer status: %+v err=%v", tsFail, err)
	}

	// Update hash-001 to completed single file.
	mock.mu.Lock()
	mock.offlinePages[1].Tasks[0] = &driver.OfflineTask{
		InfoHash: "hash-001", Name: "Dune", Status: 2, Percent: 100, FileId: "file-single",
	}
	mock.mu.Unlock()
	tsSingle, err := p.GetTransferStatus(ctx, pluginv2.GetTransferStatusRequest{TransferID: "hash-001"})
	if err != nil || tsSingle.State != pluginv2.TransferStateCompleted || tsSingle.RemoteRef != "pc-single" || len(tsSingle.Artifacts) != 1 {
		t.Fatalf("unexpected completed single-file transfer: %+v err=%v", tsSingle, err)
	}

	// Folder transfer should filter out .nfo and pick largest video ("pc-ep2") as primary RemoteRef while returning both episodes.
	tsShow, err := p.GetTransferStatus(ctx, pluginv2.GetTransferStatusRequest{TransferID: "hash-show"})
	if err != nil || tsShow.State != pluginv2.TransferStateCompleted || tsShow.RemoteRef != "pc-ep2" || len(tsShow.Artifacts) != 2 {
		t.Fatalf("unexpected completed folder transfer: %+v err=%v", tsShow, err)
	}

	// CancelTransfer.
	ct, err := p.CancelTransfer(ctx, pluginv2.CancelTransferRequest{TransferID: "hash-001"})
	if err != nil || !ct.Canceled || ct.State != pluginv2.TransferStateCanceled {
		t.Fatalf("CancelTransfer failed: %+v err=%v", ct, err)
	}
	if len(mock.deletedHashes) != 1 || mock.deletedHashes[0][0] != "hash-001" {
		t.Fatalf("expected DeleteOfflineTasks called with hash-001, got %v", mock.deletedHashes)
	}
}

func TestQRAuthLifecycle(t *testing.T) {
	mock := newMock115Backend()
	mock.dirs["0"] = []driver.File{
		{FileID: "f1", PickCode: "pc-1", Name: "Ready.mkv", Size: 100},
	}
	mock.qrStatuses = []*driver.QRCodeStatus{
		{Status: 0},
		{Status: 1},
		{Status: 2},
	}

	p, _ := newTestPlugin(mock)
	ctx := context.Background()
	if err := p.Configure(ctx, map[string]string{}); err != nil {
		t.Fatal(err)
	}

	startResp, err := p.QRAuthStart(ctx, pluginv2.QRAuthStartRequest{App: "tv"})
	if err != nil || startResp.SessionID != "qr-uid-1" || !strings.HasPrefix(startResp.QRCodeImage, "data:image/png;base64,") {
		t.Fatalf("QRAuthStart failed: %+v err=%v", startResp, err)
	}

	pWait, err := p.QRAuthPoll(ctx, pluginv2.QRAuthPollRequest{SessionID: startResp.SessionID})
	if err != nil || pWait.State != pluginv2.QRAuthStateWaiting {
		t.Fatalf("expected waiting state, got %+v err=%v", pWait, err)
	}

	pScan, err := p.QRAuthPoll(ctx, pluginv2.QRAuthPollRequest{SessionID: startResp.SessionID})
	if err != nil || pScan.State != pluginv2.QRAuthStateScanned {
		t.Fatalf("expected scanned state, got %+v err=%v", pScan, err)
	}

	// Verify stale directory/CID caches from prior session are cleared on QR confirmation.
	p.mu.Lock()
	p.cidCache["0:/Stale"] = cidCacheEntry{cid: "stale-cid", expiresAt: time.Now().Add(time.Hour)}
	p.dirCIDs["/Stale"] = "stale-cid"
	p.mu.Unlock()

	pDone, err := p.QRAuthPoll(ctx, pluginv2.QRAuthPollRequest{SessionID: startResp.SessionID})
	if err != nil || pDone.State != pluginv2.QRAuthStateConfirmed || pDone.ConfigUpdates["cookie"] == "" {
		t.Fatalf("expected confirmed state with cookie, got %+v err=%v", pDone, err)
	}
	if mock.qrAppSeen != driver.LoginAppTV {
		t.Fatalf("expected LoginAppTV passed to QRCodeLoginWithApp, got %q", mock.qrAppSeen)
	}
	p.mu.RLock()
	_, hasStaleCache := p.cidCache["0:/Stale"]
	_, hasStaleDir := p.dirCIDs["/Stale"]
	p.mu.RUnlock()
	if hasStaleCache || hasStaleDir {
		t.Fatalf("expected stale cidCache and dirCIDs cleared after QR confirmation")
	}

	// Immediately usable after QR confirmation without requiring separate Configure call.
	ld, err := p.ListDir(ctx, pluginv2.ListDirRequest{Path: "/"})
	if err != nil || len(ld.Entries) != 1 || ld.Entries[0].RemoteRef != "pc-1" {
		t.Fatalf("expected ListDir to work immediately after QRAuth confirmed, got %+v err=%v", ld, err)
	}

	// Expired and canceled sessions.
	mock.mu.Lock()
	mock.qrSession = &driver.QRCodeSession{UID: "qr-exp", QrcodeContent: "https://115.com/scan?uid=qr-exp"}
	mock.qrStatuses = []*driver.QRCodeStatus{{Status: -1}}
	mock.qrStatusIdx = 0
	mock.mu.Unlock()
	sExp, _ := p.QRAuthStart(ctx, pluginv2.QRAuthStartRequest{})
	pExp, err := p.QRAuthPoll(ctx, pluginv2.QRAuthPollRequest{SessionID: sExp.SessionID})
	if err != nil || pExp.State != pluginv2.QRAuthStateExpired {
		t.Fatalf("expected expired state, got %+v err=%v", pExp, err)
	}

	mock.mu.Lock()
	mock.qrSession = &driver.QRCodeSession{UID: "qr-can", QrcodeContent: "https://115.com/scan?uid=qr-can"}
	mock.qrStatuses = []*driver.QRCodeStatus{{Status: -2}}
	mock.qrStatusIdx = 0
	mock.mu.Unlock()
	sCan, _ := p.QRAuthStart(ctx, pluginv2.QRAuthStartRequest{})
	pCan, err := p.QRAuthPoll(ctx, pluginv2.QRAuthPollRequest{SessionID: sCan.SessionID})
	if err != nil || pCan.State != pluginv2.QRAuthStateCanceled {
		t.Fatalf("expected canceled state, got %+v err=%v", pCan, err)
	}
}

func TestUDSGRPCRoundTrip(t *testing.T) {
	mock := newMock115Backend()
	mock.dirs["0"] = []driver.File{
		{FileID: "f1", PickCode: "pc-1", Name: "Movie.mkv", Size: 1024, UpdateTime: time.Unix(1700000010, 0)},
	}
	mock.qrStatuses = []*driver.QRCodeStatus{{Status: 2}}
	mock.files["f-done"] = &driver.File{FileID: "f-done", PickCode: "pc-done", Name: "Movie.mkv", Size: 1024}
	mock.offlinePages[1] = driver.OfflineTaskResp{
		PageCount: 1,
		Tasks:     []*driver.OfflineTask{{InfoHash: "hash-001", Name: "Movie", Status: 2, Percent: 100, FileId: "f-done"}},
	}

	p, _ := newTestPlugin(mock)
	srv, err := pluginv2.NewServer(pan115Manifest(), p)
	if err != nil {
		t.Fatalf("NewServer failed: %v", err)
	}
	defer srv.Stop()

	sockDir, err := os.MkdirTemp("/tmp", "p115-*")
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

	// Reject legacy v1.2 handshake.
	if _, err := cli.Handshake(ctx, pluginv2.HandshakeRequest{CoreVersion: "2.0.0", ContractVersion: "1.2"}); err == nil {
		t.Fatalf("expected 1.2 handshake to be rejected")
	}

	// Accept v2.0 handshake without cookie (QR auth readiness).
	hs, err := cli.Handshake(ctx, pluginv2.HandshakeRequest{
		CoreVersion:     "2.0.0",
		ContractVersion: pluginv2.ContractVersion,
		Config:          map[string]string{},
	})
	if err != nil || hs.PluginID != pluginIDPan115 || hs.ContractVersion != pluginv2.ContractVersion {
		t.Fatalf("Handshake failed: %+v err=%v", hs, err)
	}

	hl, err := cli.Health(ctx)
	if err != nil || !hl.Healthy || hl.Message != "awaiting_auth" {
		t.Fatalf("unexpected initial Health: %+v err=%v", hl, err)
	}

	qrStart, err := cli.QRAuthStart(ctx, pluginv2.QRAuthStartRequest{})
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
	if err != nil || rs.DeliveryMode != pluginv2.DeliveryModeProxy || !strings.Contains(rs.URL, "pc-1") {
		t.Fatalf("ResolveStream failed: %+v err=%v", rs, err)
	}

	st, err := cli.SubmitTransfer(ctx, pluginv2.SubmitTransferRequest{
		WorkID:        "w1",
		ResourceToken: fmt.Sprintf("https://example.com/%d.torrent", 1),
	})
	if err != nil || st.TransferID != "hash-001" {
		t.Fatalf("SubmitTransfer failed: %+v err=%v", st, err)
	}
	ts, err := cli.GetTransferStatus(ctx, pluginv2.GetTransferStatusRequest{TransferID: st.TransferID})
	if err != nil || ts.State != pluginv2.TransferStateCompleted || ts.RemoteRef != "pc-done" {
		t.Fatalf("GetTransferStatus failed: %+v err=%v", ts, err)
	}
	ct, err := cli.CancelTransfer(ctx, pluginv2.CancelTransferRequest{TransferID: st.TransferID})
	if err != nil || !ct.Canceled {
		t.Fatalf("CancelTransfer failed: %+v err=%v", ct, err)
	}

	// Undeclared slots must return codes.Unimplemented.
	if _, err := cli.SearchCatalog(ctx, pluginv2.SearchCatalogRequest{Query: "Dune"}); status.Code(err) != codes.Unimplemented {
		t.Fatalf("expected Unimplemented for SearchCatalog, got %v", err)
	}
	if _, err := cli.ResolveCandidates(ctx, pluginv2.ResolveCandidatesRequest{Title: "Dune"}); status.Code(err) != codes.Unimplemented {
		t.Fatalf("expected Unimplemented for ResolveCandidates, got %v", err)
	}
}

func TestPathConfigAndDirectoryPickerResolution(t *testing.T) {
	mock := newMock115Backend()
	mock.dirCIDs["/Movies"] = "100"
	mock.dirCIDs["/Sub"] = "999"
	mock.dirs["0"] = []driver.File{
		{FileID: "100", Name: "Movies", IsDirectory: true, UpdateTime: time.Unix(1700000010, 0)},
		{FileID: "999", Name: "Sub", IsDirectory: true, UpdateTime: time.Unix(1700000015, 0)},
	}
	mock.dirs["100"] = []driver.File{
		{FileID: "200", Name: "Sub", IsDirectory: true, UpdateTime: time.Unix(1700000020, 0)},
		{FileID: "f1", PickCode: "pc-m1", Name: "Movie1.mkv", Size: 100, UpdateTime: time.Unix(1700000030, 0)},
	}
	mock.dirs["200"] = []driver.File{
		{FileID: "f2", PickCode: "pc-s1", Name: "Sub1.mkv", Size: 200, UpdateTime: time.Unix(1700000040, 0)},
	}
	mock.dirs["999"] = []driver.File{
		{FileID: "f3", PickCode: "pc-root-sub", Name: "RootSub.mkv", Size: 300, UpdateTime: time.Unix(1700000050, 0)},
	}

	p, _ := newTestPlugin(mock)
	ctx := context.Background()

	// 1. Configure with path-based root_path ("/Movies").
	if err := p.Configure(ctx, map[string]string{
		"cookie":    "UID=1; CID=2; SEID=3",
		"root_path": "/Movies",
	}); err != nil {
		t.Fatalf("Configure root_path failed: %v", err)
	}

	ldRoot, err := p.ListDir(ctx, pluginv2.ListDirRequest{Path: "/"})
	if err != nil || len(ldRoot.Entries) != 2 || ldRoot.Entries[0].Name != "Sub" || ldRoot.Entries[1].Name != "Movie1.mkv" {
		t.Fatalf("ListDir('/') under root_path=/Movies unexpected: %+v err=%v", ldRoot, err)
	}

	ldSub, err := p.ListDir(ctx, pluginv2.ListDirRequest{Path: "/Sub"})
	if err != nil || len(ldSub.Entries) != 1 || ldSub.Entries[0].Name != "Sub1.mkv" {
		t.Fatalf("ListDir('/Sub') under root_path=/Movies unexpected: %+v err=%v", ldSub, err)
	}

	// WatchChanges should work under path-based root_path.
	mock.mu.Lock()
	mock.dirs["200"] = append(mock.dirs["200"], driver.File{
		FileID: "f4", PickCode: "pc-s2", Name: "Sub2.mkv", Size: 250, UpdateTime: time.Unix(1700000060, 0),
	})
	mock.mu.Unlock()
	wc, err := p.WatchChanges(ctx, pluginv2.WatchChangesRequest{RootPath: "/", Cursor: ldRoot.ChangeCursor})
	if err != nil || wc.ResetRequired || len(wc.Changes) != 1 || wc.Changes[0].RemoteRef != "pc-s2" {
		t.Fatalf("WatchChanges under root_path=/Movies failed: %+v err=%v", wc, err)
	}

	// Passing full path "/Movies" or "/Movies/Sub" should not double-prefix.
	ldMovies, err := p.ListDir(ctx, pluginv2.ListDirRequest{Path: "/Movies"})
	if err != nil || len(ldMovies.Entries) != 2 || ldMovies.Entries[1].Name != "Movie1.mkv" {
		t.Fatalf("ListDir('/Movies') unexpected: %+v err=%v", ldMovies, err)
	}
	ldMoviesSub, err := p.ListDir(ctx, pluginv2.ListDirRequest{Path: "/Movies/Sub"})
	if err != nil || len(ldMoviesSub.Entries) != 2 || ldMoviesSub.Entries[0].Name != "Sub1.mkv" {
		t.Fatalf("ListDir('/Movies/Sub') unexpected: %+v err=%v", ldMoviesSub, err)
	}

	// 2. cidCache isolation: resolving "/Sub" under rootCID "100" must not pollute "/Sub" under "0".
	if err := p.Configure(ctx, map[string]string{
		"cookie":    "UID=1; CID=2; SEID=3",
		"root_path": "/",
	}); err != nil {
		t.Fatal(err)
	}
	ldRootSub, err := p.ListDir(ctx, pluginv2.ListDirRequest{Path: "/Sub"})
	if err != nil || len(ldRootSub.Entries) != 1 || ldRootSub.Entries[0].Name != "RootSub.mkv" {
		t.Fatalf("expected /Sub under root_path=/ to list RootSub.mkv, got %+v err=%v", ldRootSub, err)
	}

	// 3. Legacy root_cid fallback when root_path is absent, and root_path precedence when present.
	if err := p.Configure(ctx, map[string]string{
		"cookie":   "UID=1; CID=2; SEID=3",
		"root_cid": "100",
	}); err != nil {
		t.Fatal(err)
	}
	ldLegacy, err := p.ListDir(ctx, pluginv2.ListDirRequest{Path: "/"})
	if err != nil || len(ldLegacy.Entries) != 2 || ldLegacy.Entries[1].Name != "Movie1.mkv" {
		t.Fatalf("legacy root_cid fallback failed: %+v err=%v", ldLegacy, err)
	}

	// Explicit empty root_path overrides stale root_cid and resets to "/".
	if err := p.Configure(ctx, map[string]string{
		"cookie":    "UID=1; CID=2; SEID=3",
		"root_path": "",
		"root_cid":  "100",
	}); err != nil {
		t.Fatal(err)
	}
	ldReset, err := p.ListDir(ctx, pluginv2.ListDirRequest{Path: "/"})
	if err != nil || len(ldReset.Entries) != 2 || ldReset.Entries[0].Name != "Movies" {
		t.Fatalf("expected explicit empty root_path to reset to '/', got %+v err=%v", ldReset, err)
	}
}

func TestOfflineDirPathAndFallback(t *testing.T) {
	mock := newMock115Backend()
	mock.dirCIDs["/Downloads"] = "cid-dl"
	mock.dirCIDs["/Movies"] = "100"
	mock.dirs["0"] = []driver.File{
		{FileID: "100", Name: "Movies", IsDirectory: true},
		{FileID: "cid-dl", Name: "Downloads", IsDirectory: true},
	}
	mock.dirs["100"] = []driver.File{
		{FileID: "200", Name: "Sub", IsDirectory: true},
	}

	p, _ := newTestPlugin(mock)
	ctx := context.Background()

	// 1. offline_dir="/Downloads" resolves to "cid-dl".
	if err := p.Configure(ctx, map[string]string{
		"cookie":      "UID=1; CID=2; SEID=3",
		"offline_dir": "/Downloads",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.SubmitTransfer(ctx, pluginv2.SubmitTransferRequest{
		WorkID:        "w-dl",
		ResourceToken: "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
	}); err != nil {
		t.Fatal(err)
	}

	// 2. offline_dir="/" submits empty saveDirID (account default).
	if err := p.Configure(ctx, map[string]string{
		"cookie":      "UID=1; CID=2; SEID=3",
		"offline_dir": "/",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.SubmitTransfer(ctx, pluginv2.SubmitTransferRequest{
		WorkID:        "w-root",
		ResourceToken: "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
	}); err != nil {
		t.Fatal(err)
	}

	// 3. With root_path="/Movies": "/Sub" resolves under rootCID ("200"),
	// "/Movies/Sub" resolves without double-prefix ("200"),
	// "/Downloads" falls back to "0" ("cid-dl").
	for _, tc := range []struct {
		offlineDir string
		wantCID    string
	}{
		{offlineDir: "/Sub", wantCID: "200"},
		{offlineDir: "/Movies/Sub", wantCID: "200"},
		{offlineDir: "/Downloads", wantCID: "cid-dl"},
	} {
		if err := p.Configure(ctx, map[string]string{
			"cookie":      "UID=1; CID=2; SEID=3",
			"root_path":   "/Movies",
			"offline_dir": tc.offlineDir,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := p.SubmitTransfer(ctx, pluginv2.SubmitTransferRequest{
			WorkID:        "w-" + tc.offlineDir,
			ResourceToken: "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
		}); err != nil {
			t.Fatalf("SubmitTransfer for offline_dir=%q failed: %v", tc.offlineDir, err)
		}
	}

	// 4. offline_dir overrides legacy offline_dir_cid.
	if err := p.Configure(ctx, map[string]string{
		"cookie":          "UID=1; CID=2; SEID=3",
		"offline_dir":     "/Downloads",
		"offline_dir_cid": "999",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.SubmitTransfer(ctx, pluginv2.SubmitTransferRequest{
		WorkID:        "w-override",
		ResourceToken: "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
	}); err != nil {
		t.Fatal(err)
	}

	wantDirs := []string{"cid-dl", "", "200", "200", "cid-dl", "cid-dl"}
	if len(mock.submittedDirs) != len(wantDirs) {
		t.Fatalf("unexpected submittedDirs len: got %v want %v", mock.submittedDirs, wantDirs)
	}
	for i, want := range wantDirs {
		if mock.submittedDirs[i] != want {
			t.Fatalf("submittedDirs[%d] = %q, want %q (all=%v)", i, mock.submittedDirs[i], want, mock.submittedDirs)
		}
	}
}

func TestNormalizePan115Cookie(t *testing.T) {
	fullBrowser := "\"Cookie: acw_tc=abc==; uid=10001_A1; cid=cid123;\n seid=seid456; kid=kid789; extra=val=1; \""
	got := normalizePan115Cookie(fullBrowser)
	want := "UID=10001_A1; CID=cid123; SEID=seid456; KID=kid789"
	if got != want {
		t.Fatalf("normalizePan115Cookie = %q, want %q", got, want)
	}
	var cr driver.Credential
	if err := cr.FromCookie(got); err != nil {
		t.Fatalf("Credential.FromCookie failed for normalized full cookie: %v", err)
	}

	noKID := normalizePan115Cookie("UID=10001_A1; CID=cid123; SEID=seid456;")
	if noKID != "UID=10001_A1; CID=cid123; SEID=seid456" {
		t.Fatalf("unexpected no-KID normalized cookie: %q", noKID)
	}
	if err := cr.FromCookie(noKID); err != nil {
		t.Fatalf("Credential.FromCookie failed without KID: %v", err)
	}

	incomplete := normalizePan115Cookie("UID=10001_A1; CID=cid123")
	if err := cr.FromCookie(incomplete); err == nil {
		t.Fatalf("expected Credential.FromCookie to fail for incomplete cookie")
	}
}

func TestListDirCachingRemoteRefAndCooldown(t *testing.T) {
	mock := newMock115Backend()
	mock.dirs["cid-tv"] = []driver.File{
		{FileID: "f1", PickCode: "pc-1", Name: "Ep01.mkv", Size: 100},
		{FileID: "f2", PickCode: "pc-2", Name: "Ep02.mkv", Size: 200},
		{FileID: "f3", PickCode: "pc-3", Name: "Ep03.mkv", Size: 300},
	}

	p, now := newTestPlugin(mock)
	ctx := context.Background()
	if err := p.Configure(ctx, map[string]string{"cookie": "UID=1; CID=2; SEID=3"}); err != nil {
		t.Fatal(err)
	}

	// RemoteRef must bypass DirName2CID completely.
	p1, err := p.ListDir(ctx, pluginv2.ListDirRequest{Path: "/整理后/电视剧/国产剧", RemoteRef: "cid-tv", PageSize: 2})
	if err != nil || !p1.HasMore || len(p1.Entries) != 2 || p1.ChangeCursor == "" {
		t.Fatalf("unexpected page 1: %+v err=%v", p1, err)
	}
	if mock.dirCalls.Load() != 0 || mock.listCalls.Load() != 1 {
		t.Fatalf("expected dirCalls=0 listCalls=1, got dir=%d list=%d", mock.dirCalls.Load(), mock.listCalls.Load())
	}

	// Pagination (offset > 0) must reuse cached directory listing.
	p2, err := p.ListDir(ctx, pluginv2.ListDirRequest{Path: "/整理后/电视剧/国产剧", RemoteRef: "cid-tv", Cursor: p1.NextCursor, PageSize: 2})
	if err != nil || p2.HasMore || len(p2.Entries) != 1 {
		t.Fatalf("unexpected page 2: %+v err=%v", p2, err)
	}
	if mock.listCalls.Load() != 1 {
		t.Fatalf("expected pagination cache hit (listCalls=1), got %d", mock.listCalls.Load())
	}

	// Repeated offset=0 within dirFreshCacheTTL (30s) must hit cache and still issue ChangeCursor.
	*now = now.Add(10 * time.Second)
	pFresh, err := p.ListDir(ctx, pluginv2.ListDirRequest{Path: "/整理后/电视剧/国产剧", RemoteRef: "cid-tv", PageSize: 2})
	if err != nil || len(pFresh.Entries) != 2 || pFresh.ChangeCursor == "" {
		t.Fatalf("unexpected fresh cache hit: %+v err=%v", pFresh, err)
	}
	if mock.listCalls.Load() != 1 {
		t.Fatalf("expected fresh cache hit (listCalls=1), got %d", mock.listCalls.Load())
	}

	// After 30s, offset=0 must refetch.
	*now = now.Add(25 * time.Second)
	if _, err := p.ListDir(ctx, pluginv2.ListDirRequest{Path: "/整理后/电视剧/国产剧", RemoteRef: "cid-tv", PageSize: 2}); err != nil {
		t.Fatalf("refetch after TTL failed: %v", err)
	}
	if mock.listCalls.Load() != 2 {
		t.Fatalf("expected refetch after fresh TTL (listCalls=2), got %d", mock.listCalls.Load())
	}

	// Simulate Aliyun WAF 405 HTML -> ResourceExhausted, no HTML leak, Health rate_limited, cooldown blocks subsequent RPCs.
	wafHTML := `<!doctypehtml><html lang="zh-cn"><title>405</title><body><div id="block_message">很抱歉，您的访问被阻断。</div><script>errors.aliyun.com</script></body></html>`
	*now = now.Add(40 * time.Second)
	mock.mu.Lock()
	mock.listErr = errors.New(wafHTML)
	mock.mu.Unlock()

	_, err = p.ListDir(ctx, pluginv2.ListDirRequest{Path: "/整理后/电视剧/国产剧", RemoteRef: "cid-tv"})
	if status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("expected ResourceExhausted for WAF 405 HTML, got %v", err)
	}
	if strings.Contains(strings.ToLower(err.Error()), "doctype") || strings.Contains(err.Error(), "block_message") {
		t.Fatalf("error leaked HTML: %v", err)
	}

	hl, hErr := p.Health(ctx)
	if hErr != nil || !hl.Healthy || hl.Message != "rate_limited" || hl.RateLimitResetUnix <= now.Unix() {
		t.Fatalf("expected Health rate_limited, got %+v err=%v", hl, hErr)
	}

	callsBefore := mock.listCalls.Load()
	if _, err := p.ListDir(ctx, pluginv2.ListDirRequest{Path: "/其他目录", RemoteRef: "cid-other"}); status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("expected cooldown ResourceExhausted on ListDir, got %v", err)
	}
	if _, err := p.WatchChanges(ctx, pluginv2.WatchChangesRequest{RootPath: "/整理后/电视剧/国产剧", Cursor: p1.ChangeCursor}); status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("expected cooldown ResourceExhausted on WatchChanges, got %v", err)
	}
	if _, err := p.ResolveStream(ctx, pluginv2.ResolveStreamRequest{RemoteRef: "pc-1"}); status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("expected cooldown ResourceExhausted on ResolveStream, got %v", err)
	}
	if mock.listCalls.Load() != callsBefore {
		t.Fatalf("expected 0 upstream List calls during cooldown, before=%d after=%d", callsBefore, mock.listCalls.Load())
	}
}

func TestDriverBackendHTTP405WAFAndCookieCheck(t *testing.T) {
	wafHTML := `<!doctypehtml><html lang="zh-cn"><title>405</title><body><div id="block_message">很抱歉，您的访问被阻断。</div></body></html>`
	var seenReferer atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenReferer.Store(r.Header.Get("Referer"))
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusMethodNotAllowed)
		_, _ = io.WriteString(w, wafHTML)
	}))
	defer srv.Close()

	now := time.Unix(1700000000, 0)
	g := cloudguard.New(cloudguard.Config{
		InitialCool: 5 * time.Minute,
		MaxCool:     30 * time.Minute,
		NowFunc:     func() time.Time { return now },
	})
	baseTransport := srv.Client().Transport
	httpCli := &http.Client{
		Transport: cloudguard.WrapTransport(&rewriteHostTransport{base: baseTransport, target: srv.URL}, cloudguard.TransportOptions{
			Guard: g,
			DefaultHeaders: map[string]string{
				"Referer": "https://115.com/",
				"Accept":  "application/json, text/plain, */*",
			},
			HeaderHosts:  []string{"115.com", ".115.com"},
			CheckHTMLWAF: true,
		}),
	}
	cli := driver.New()
	cli.SetHttpClient(httpCli)
	db := &driverBackend{cli: cli, guard: g}

	p := newPan115Plugin()
	p.nowFunc = func() time.Time { return now }
	p.guard = g
	p.backendFactory = func(_, _ string) (pan115Backend, error) { return db, nil }

	ctx := context.Background()
	if err := p.Configure(ctx, map[string]string{"cookie": "UID=1; CID=2; SEID=3"}); err != nil {
		t.Fatal(err)
	}

	// CookieCheck must surface rate limit rather than auth_expired on HTTP 405 WAF.
	hl, err := p.Health(ctx)
	if err != nil || !hl.Healthy || hl.Message != "rate_limited" || hl.RateLimitResetUnix != now.Add(5*time.Minute).Unix() {
		t.Fatalf("expected Health rate_limited (not auth_expired), got %+v err=%v", hl, err)
	}
	if got, _ := seenReferer.Load().(string); got != "https://115.com/" {
		t.Fatalf("expected Referer https://115.com/, got %q", got)
	}

	// Reset and verify List also returns ResourceExhausted with clean message.
	g.Reset()
	_, err = p.ListDir(ctx, pluginv2.ListDirRequest{Path: "/", RemoteRef: "0"})
	if status.Code(err) != codes.ResourceExhausted || strings.Contains(strings.ToLower(err.Error()), "doctype") {
		t.Fatalf("expected clean ResourceExhausted on ListDir HTTP 405, got %v", err)
	}
}

type rewriteHostTransport struct {
	base   http.RoundTripper
	target string
}

func (t *rewriteHostTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.URL.Scheme = "http"
	clone.URL.Host = strings.TrimPrefix(t.target, "http://")
	return t.base.RoundTrip(clone)
}

func TestWatchChangesTooManyDirsReturnsResetRequired(t *testing.T) {
	mock := newMock115Backend()
	p, _ := newTestPlugin(mock)
	ctx := context.Background()
	if err := p.Configure(ctx, map[string]string{"cookie": "UID=1; CID=2; SEID=3"}); err != nil {
		t.Fatal(err)
	}

	p.mu.Lock()
	cursor := p.issueWatchCursorLocked("/", nil)
	for i := 0; i <= maxWatchDirs; i++ {
		dir := fmt.Sprintf("/d%d", i)
		p.listedDirs[dir] = []pluginv2.StorageEntry{}
	}
	p.mu.Unlock()

	wc, err := p.WatchChanges(ctx, pluginv2.WatchChangesRequest{RootPath: "/", Cursor: cursor})
	if err != nil || !wc.ResetRequired {
		t.Fatalf("expected ResetRequired when baseline exceeds maxWatchDirs, got %+v err=%v", wc, err)
	}
	if mock.listCalls.Load() != 0 {
		t.Fatalf("expected 0 List calls when baseline exceeds maxWatchDirs, got %d", mock.listCalls.Load())
	}
}

func TestHealthPostCooldownRecoveryProbe(t *testing.T) {
	mock := newMock115Backend()
	mock.dirs["0"] = []driver.File{
		{FileID: "f1", PickCode: "pc-1", Name: "Movie.mkv", Size: 100},
	}

	p, now := newTestPlugin(mock)
	ctx := context.Background()
	if err := p.Configure(ctx, map[string]string{"cookie": "UID=1; CID=2; SEID=3"}); err != nil {
		t.Fatal(err)
	}

	// 1. Normal state: Health uses CookieCheck only, not ProbeDir.
	hl, err := p.Health(ctx)
	if err != nil || !hl.Healthy || hl.Message != "ready" {
		t.Fatalf("expected ready, got %+v err=%v", hl, err)
	}
	if mock.cookieCalls.Load() != 1 || mock.probeCalls.Load() != 0 {
		t.Fatalf("expected cookie=1 probe=0, got cookie=%d probe=%d", mock.cookieCalls.Load(), mock.probeCalls.Load())
	}

	// 2. Trigger WAF 405 via ListDir -> during cooldown Health returns rate_limited with 0 calls.
	wafErr := errors.New(`<!doctypehtml><html lang="zh-cn"><title>405</title><body><div id="block_message">您的访问被阻断</div></body></html>`)
	mock.mu.Lock()
	mock.listErr = wafErr
	mock.probeErr = wafErr
	mock.mu.Unlock()

	if _, err := p.ListDir(ctx, pluginv2.ListDirRequest{Path: "/", RemoteRef: "0"}); status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("expected ResourceExhausted, got %v", err)
	}
	hl, err = p.Health(ctx)
	firstReset := now.Add(5 * time.Minute).Unix()
	if err != nil || hl.Message != "rate_limited" || hl.RateLimitResetUnix != firstReset {
		t.Fatalf("expected rate_limited until %d, got %+v err=%v", firstReset, hl, err)
	}
	if mock.cookieCalls.Load() != 1 || mock.probeCalls.Load() != 0 {
		t.Fatalf("expected 0 calls during cooldown, got cookie=%d probe=%d", mock.cookieCalls.Load(), mock.probeCalls.Load())
	}

	// 3. Cooldown expires while WAF still blocks -> Health runs ProbeDir (not CookieCheck) and backs off to 10m.
	*now = now.Add(5 * time.Minute)
	hl, err = p.Health(ctx)
	secondReset := now.Add(10 * time.Minute).Unix()
	if err != nil || hl.Message != "rate_limited" || hl.RateLimitResetUnix != secondReset {
		t.Fatalf("expected backoff rate_limited until %d, got %+v err=%v", secondReset, hl, err)
	}
	if mock.cookieCalls.Load() != 1 || mock.probeCalls.Load() != 1 {
		t.Fatalf("expected cookie=1 probe=1 after first cooldown, got cookie=%d probe=%d", mock.cookieCalls.Load(), mock.probeCalls.Load())
	}

	// 4. Cooldown expires and ProbeDir succeeds -> ready and strikes reset back to 5m on next rate limit.
	*now = now.Add(10 * time.Minute)
	mock.mu.Lock()
	mock.probeErr = nil
	mock.mu.Unlock()
	hl, err = p.Health(ctx)
	if err != nil || hl.Message != "ready" {
		t.Fatalf("expected ready after successful recovery probe, got %+v err=%v", hl, err)
	}
	if mock.cookieCalls.Load() != 1 || mock.probeCalls.Load() != 2 {
		t.Fatalf("expected cookie=1 probe=2, got cookie=%d probe=%d", mock.cookieCalls.Load(), mock.probeCalls.Load())
	}

	// Trigger rate limit again -> should reset to initial 5m cooldown (not 20m).
	if _, err := p.ListDir(ctx, pluginv2.ListDirRequest{Path: "/", RemoteRef: "0"}); status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("expected ResourceExhausted, got %v", err)
	}
	hl, err = p.Health(ctx)
	resetAfterRecovery := now.Add(5 * time.Minute).Unix()
	if err != nil || hl.Message != "rate_limited" || hl.RateLimitResetUnix != resetAfterRecovery {
		t.Fatalf("expected initial 5m cooldown %d after recovery, got %+v err=%v", resetAfterRecovery, hl, err)
	}

	// 5. After cooldown, successful ListDir clears needsRecoveryProbe and caches ready so Health skips ProbeDir.
	*now = now.Add(5 * time.Minute)
	mock.mu.Lock()
	mock.listErr = nil
	mock.mu.Unlock()
	if _, err := p.ListDir(ctx, pluginv2.ListDirRequest{Path: "/", RemoteRef: "0"}); err != nil {
		t.Fatalf("expected ListDir recovery success, got %v", err)
	}
	hl, err = p.Health(ctx)
	if err != nil || hl.Message != "ready" {
		t.Fatalf("expected ready after successful ListDir, got %+v err=%v", hl, err)
	}
	if mock.probeCalls.Load() != 2 {
		t.Fatalf("expected Health to reuse ready cache after ListDir (probeCalls=2), got %d", mock.probeCalls.Load())
	}
}
