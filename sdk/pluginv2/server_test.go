package pluginv2

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type fullTestPlugin struct {
	cfg map[string]string
}

func (p *fullTestPlugin) Configure(_ context.Context, cfg map[string]string) error {
	if cfg["bad"] == "1" {
		return errors.New("invalid plugin config")
	}
	p.cfg = cfg
	return nil
}

func (p *fullTestPlugin) Health(_ context.Context) (*HealthResponse, error) {
	return &HealthResponse{Healthy: true, Message: "ready", RateLimitResetUnix: 0}, nil
}

func (p *fullTestPlugin) QRAuthStart(_ context.Context, req QRAuthStartRequest) (*QRAuthStartResponse, error) {
	return &QRAuthStartResponse{
		SessionID:    "qr-1",
		QRCodeData:   "https://auth.example.com/qr?app=" + req.App,
		ExpiresInSec: 120,
		Message:      "scan to login",
	}, nil
}

func (p *fullTestPlugin) QRAuthPoll(_ context.Context, req QRAuthPollRequest) (*QRAuthPollResponse, error) {
	return &QRAuthPollResponse{
		State:         QRAuthStateConfirmed,
		Message:       "logged in",
		ConfigUpdates: map[string]string{"session_id": req.SessionID},
	}, nil
}

func (p *fullTestPlugin) SearchCatalog(_ context.Context, req SearchCatalogRequest) (*SearchCatalogResponse, error) {
	return &SearchCatalogResponse{
		Items: []WorkCandidate{{
			Kind:          "movie",
			CanonicalKeys: CanonicalKeys{TMDB: "438631"},
			Title:         req.Query,
			Year:          2021,
		}},
		Total:   1,
		HasMore: false,
	}, nil
}

func (p *fullTestPlugin) GetWorkDetail(_ context.Context, req GetWorkDetailRequest) (*GetWorkDetailResponse, error) {
	return &GetWorkDetailResponse{
		Work: WorkCandidate{
			Kind:          "movie",
			CanonicalKeys: req.CanonicalKeys,
			Title:         "Dune",
			Year:          2021,
		},
	}, nil
}

func (p *fullTestPlugin) ListFeed(_ context.Context, req ListFeedRequest) (*ListFeedResponse, error) {
	return &ListFeedResponse{
		FeedID: req.FeedID,
		Title:  "Trending",
		Items: []WorkCandidate{{
			Kind:          "movie",
			CanonicalKeys: CanonicalKeys{TMDB: "438631"},
			Title:         "Dune",
		}},
	}, nil
}

func (p *fullTestPlugin) ListDir(_ context.Context, req ListDirRequest) (*ListDirResponse, error) {
	return &ListDirResponse{
		Entries: []StorageEntry{{
			RemoteRef:    "ref:" + req.Path + "/dune.mkv",
			Path:         req.Path,
			Name:         "dune.mkv",
			IsDir:        false,
			SizeBytes:    1024,
			ModifiedUnix: 1700000000,
		}},
		ChangeCursor: "1",
	}, nil
}

func (p *fullTestPlugin) WatchChanges(_ context.Context, req WatchChangesRequest) (*WatchChangesResponse, error) {
	return &WatchChangesResponse{
		Changes: []StorageChange{{
			Op:        ChangeOpUpsert,
			RemoteRef: "ref:/movies/dune.mkv",
			Entry: &StorageEntry{
				RemoteRef: "ref:/movies/dune.mkv",
				Path:      "/movies",
				Name:      "dune.mkv",
				SizeBytes: 1024,
			},
			EventUnix: 1700000001,
		}},
		NextCursor: req.Cursor + ".next",
	}, nil
}

func (p *fullTestPlugin) ResolveStream(_ context.Context, req ResolveStreamRequest) (*ResolveStreamResponse, error) {
	url := "https://cdn.example.net/" + req.RemoteRef
	if strings.TrimSpace(req.UserAgent) != "" {
		url += "?ua=" + strings.ReplaceAll(req.UserAgent, " ", "_")
	}
	return &ResolveStreamResponse{
		URL:           url,
		ExpiresAtUnix: 1700003600,
	}, nil
}

func (p *fullTestPlugin) ResolveCandidates(_ context.Context, req ResolveCandidatesRequest) (*ResolveCandidatesResponse, error) {
	return &ResolveCandidatesResponse{
		Candidates: []ResourceCandidate{{
			CandidateID:   "cand-1",
			Title:         req.Title + " 2160p DV",
			ResourceToken: "tok-1",
			ProviderHint:  "demo",
			TechProfile:   TechProfile{Resolution: "2160p", VideoCodec: "hevc", HDR: "dv"},
			Confidence:    0.96,
		}},
	}, nil
}

func (p *fullTestPlugin) SubmitTransfer(_ context.Context, req SubmitTransferRequest) (*SubmitTransferResponse, error) {
	return &SubmitTransferResponse{
		TransferID: "tr-" + req.WorkID,
		State:      TransferStateRunning,
		Message:    "submitted",
	}, nil
}

func (p *fullTestPlugin) GetTransferStatus(_ context.Context, req GetTransferStatusRequest) (*GetTransferStatusResponse, error) {
	return &GetTransferStatusResponse{
		TransferID:       req.TransferID,
		WorkID:           strings.TrimPrefix(req.TransferID, "tr-"),
		State:            TransferStateCompleted,
		ProgressPct:      100,
		RemoteRef:        "ref:/movies/dune.mkv",
		TargetProviderID: "demo-storage",
	}, nil
}

func (p *fullTestPlugin) CancelTransfer(_ context.Context, req CancelTransferRequest) (*CancelTransferResponse, error) {
	return &CancelTransferResponse{
		TransferID: req.TransferID,
		Canceled:   true,
		State:      TransferStateCanceled,
		Message:    "canceled",
	}, nil
}

func (p *fullTestPlugin) ListCoverStyles(_ context.Context, _ ListCoverStylesRequest) (*ListCoverStylesResponse, error) {
	return &ListCoverStylesResponse{
		Styles: []CoverStyle{{
			ID:                 "poster-collage",
			Name:               "影院拼贴",
			RecommendedPosters: 4,
			DefaultWidth:       1280,
			DefaultHeight:      720,
		}},
	}, nil
}

func (p *fullTestPlugin) GenerateCover(_ context.Context, req GenerateCoverRequest) (*GenerateCoverResponse, error) {
	styleID := req.StyleID
	if styleID == "" {
		styleID = "poster-collage"
	}
	return &GenerateCoverResponse{
		ImageBase64: "iVBORw0KGgo=",
		ContentType: "image/png",
		Width:       1280,
		Height:      720,
		StyleID:     styleID,
		AccentColor: "#E5A93C",
	}, nil
}

type storageOnlyPlugin struct{}

func (storageOnlyPlugin) Configure(context.Context, map[string]string) error { return nil }
func (storageOnlyPlugin) Health(context.Context) (*HealthResponse, error) {
	return &HealthResponse{Healthy: true, Message: "storage-ok"}, nil
}
func (storageOnlyPlugin) ListDir(context.Context, ListDirRequest) (*ListDirResponse, error) {
	return &ListDirResponse{}, nil
}
func (storageOnlyPlugin) WatchChanges(context.Context, WatchChangesRequest) (*WatchChangesResponse, error) {
	return &WatchChangesResponse{}, nil
}
func (storageOnlyPlugin) ResolveStream(context.Context, ResolveStreamRequest) (*ResolveStreamResponse, error) {
	return &ResolveStreamResponse{URL: "https://cdn.example.net/stream"}, nil
}

func shortTempSocket(t *testing.T, name string) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "yjv2-*")
	if err != nil {
		t.Fatalf("mkdirtemp failed: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, name)
}

func TestUDSFullFourSlotRoundTrip(t *testing.T) {
	m := validV2Manifest()
	srv, err := NewServer(m, &fullTestPlugin{})
	if err != nil {
		t.Fatalf("NewServer failed: %v", err)
	}
	defer srv.Stop()

	sock := shortTempSocket(t, "p.sock")
	lis, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen unix failed: %v", err)
	}
	defer lis.Close()
	go func() { _ = srv.Serve(lis) }()

	cli, err := Dial(sock)
	if err != nil {
		t.Fatalf("Dial failed: %v", err)
	}
	defer cli.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Strict contract_version "2.0" handshake enforcement.
	if _, err := cli.Handshake(ctx, HandshakeRequest{CoreVersion: "2.0.0", ContractVersion: "1.2"}); err == nil {
		t.Fatalf("expected legacy 1.2 handshake rejected")
	}
	if _, err := cli.Handshake(ctx, HandshakeRequest{CoreVersion: "2.0.0", ContractVersion: ContractVersion, Config: map[string]string{"bad": "1"}}); err == nil {
		t.Fatalf("expected invalid config rejected")
	}
	hs, err := cli.Handshake(ctx, HandshakeRequest{CoreVersion: "2.0.0", ContractVersion: ContractVersion, Config: map[string]string{"ok": "1"}})
	if err != nil || hs.PluginID != m.ID || hs.ContractVersion != ContractVersion || len(hs.Capabilities) != 6 {
		t.Fatalf("unexpected handshake response: %+v err=%v", hs, err)
	}

	hl, err := cli.Health(ctx)
	if err != nil || !hl.Healthy || hl.Message != "ready" {
		t.Fatalf("unexpected health response: %+v err=%v", hl, err)
	}

	// Optional QRAuth over PluginCore.
	qrStart, err := cli.QRAuthStart(ctx, QRAuthStartRequest{App: "web"})
	if err != nil || qrStart.SessionID != "qr-1" {
		t.Fatalf("QRAuthStart failed: %+v err=%v", qrStart, err)
	}
	qrPoll, err := cli.QRAuthPoll(ctx, QRAuthPollRequest{SessionID: qrStart.SessionID})
	if err != nil || qrPoll.State != QRAuthStateConfirmed {
		t.Fatalf("QRAuthPoll failed: %+v err=%v", qrPoll, err)
	}

	// Slot 1: CatalogPlugin.
	sc, err := cli.SearchCatalog(ctx, SearchCatalogRequest{Query: "Dune"})
	if err != nil || len(sc.Items) != 1 || sc.Items[0].CanonicalKeys.TMDB != "438631" {
		t.Fatalf("SearchCatalog failed: %+v err=%v", sc, err)
	}
	wd, err := cli.GetWorkDetail(ctx, GetWorkDetailRequest{CanonicalKeys: CanonicalKeys{TMDB: "438631"}})
	if err != nil || wd.Work.Title != "Dune" {
		t.Fatalf("GetWorkDetail failed: %+v err=%v", wd, err)
	}
	lf, err := cli.ListFeed(ctx, ListFeedRequest{FeedID: "trending"})
	if err != nil || len(lf.Items) != 1 {
		t.Fatalf("ListFeed failed: %+v err=%v", lf, err)
	}

	// Slot 2: StoragePlugin.
	ld, err := cli.ListDir(ctx, ListDirRequest{Path: "/movies"})
	if err != nil || len(ld.Entries) != 1 || ld.ChangeCursor != "1" {
		t.Fatalf("ListDir failed: %+v err=%v", ld, err)
	}
	wc, err := cli.WatchChanges(ctx, WatchChangesRequest{Cursor: "1"})
	if err != nil || len(wc.Changes) != 1 || wc.Changes[0].Op != ChangeOpUpsert {
		t.Fatalf("WatchChanges failed: %+v err=%v", wc, err)
	}
	rs, err := cli.ResolveStream(ctx, ResolveStreamRequest{
		RemoteRef: "ref:/movies/dune.mkv",
		UserAgent: "Infuse/8.1",
	})
	if err != nil || rs.DeliveryMode != DeliveryModeRedirect || rs.StreamKind != StreamKindOriginal || !strings.Contains(rs.URL, "ua=Infuse/8.1") {
		t.Fatalf("ResolveStream defaults/UA failed: %+v err=%v", rs, err)
	}

	// Slot 3: ResolverPlugin.
	rc, err := cli.ResolveCandidates(ctx, ResolveCandidatesRequest{
		WorkID:        "work-1",
		Kind:          "movie",
		CanonicalKeys: CanonicalKeys{TMDB: "438631"},
		Title:         "Dune",
	})
	if err != nil || len(rc.Candidates) != 1 || rc.Candidates[0].ResourceToken != "tok-1" {
		t.Fatalf("ResolveCandidates failed: %+v err=%v", rc, err)
	}

	// Slot 4: TransferPlugin.
	st, err := cli.SubmitTransfer(ctx, SubmitTransferRequest{
		WorkID:           "work-1",
		ResourceToken:    "tok-1",
		TargetProviderID: "demo-storage",
	})
	if err != nil || st.TransferID != "tr-work-1" {
		t.Fatalf("SubmitTransfer failed: %+v err=%v", st, err)
	}
	ts, err := cli.GetTransferStatus(ctx, GetTransferStatusRequest{TransferID: st.TransferID})
	if err != nil || ts.State != TransferStateCompleted || ts.WorkID != "work-1" || ts.RemoteRef != "ref:/movies/dune.mkv" {
		t.Fatalf("GetTransferStatus failed: %+v err=%v", ts, err)
	}
	ct, err := cli.CancelTransfer(ctx, CancelTransferRequest{TransferID: st.TransferID})
	if err != nil || !ct.Canceled || ct.State != TransferStateCanceled {
		t.Fatalf("CancelTransfer failed: %+v err=%v", ct, err)
	}

	// Slot 5: ArtworkPlugin.
	styles, err := cli.ListCoverStyles(ctx, ListCoverStylesRequest{})
	if err != nil || len(styles.Styles) != 1 || styles.Styles[0].ID != "poster-collage" {
		t.Fatalf("ListCoverStyles failed: %+v err=%v", styles, err)
	}
	cover, err := cli.GenerateCover(ctx, GenerateCoverRequest{LibraryName: "精选电影"})
	if err != nil || cover.ContentType != "image/png" || cover.StyleID != "poster-collage" {
		t.Fatalf("GenerateCover failed: %+v err=%v", cover, err)
	}
}

func TestOrthogonalSlotEnforcement(t *testing.T) {
	// Declaring a slot that impl does not implement must fail fast in NewServer.
	mMismatch := validV2Manifest()
	mMismatch.Capabilities = []string{CapabilityStorage, CapabilityResolver}
	if _, err := NewServer(mMismatch, storageOnlyPlugin{}); err == nil {
		t.Fatalf("expected NewServer error when declared resolver slot is not implemented")
	}

	// A storage-only plugin must register StoragePlugin and reject undeclared slots & QRAuth as Unimplemented.
	mStorage := validV2Manifest()
	mStorage.Capabilities = []string{CapabilityStorage}
	srv, err := NewServer(mStorage, storageOnlyPlugin{})
	if err != nil {
		t.Fatalf("NewServer storage-only failed: %v", err)
	}
	defer srv.Stop()

	sock := shortTempSocket(t, "s.sock")
	lis, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer lis.Close()
	go func() { _ = srv.Serve(lis) }()

	cli, err := Dial("unix://" + sock)
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	if _, err := cli.ResolveCandidates(ctx, ResolveCandidatesRequest{Title: "Dune"}); status.Code(err) != codes.Unimplemented {
		t.Fatalf("expected Unimplemented for undeclared resolver slot, got: %v", err)
	}
	if _, err := cli.ListCoverStyles(ctx, ListCoverStylesRequest{}); status.Code(err) != codes.Unimplemented {
		t.Fatalf("expected Unimplemented for undeclared artwork slot, got: %v", err)
	}
	if _, err := cli.QRAuthStart(ctx, QRAuthStartRequest{}); status.Code(err) != codes.Unimplemented {
		t.Fatalf("expected Unimplemented for undeclared auth.qrcode, got: %v", err)
	}
	if _, err := cli.ResolveStream(ctx, ResolveStreamRequest{RemoteRef: "a"}); err != nil {
		t.Fatalf("expected declared storage slot to work: %v", err)
	}
}

func TestServeArgsPrintManifest(t *testing.T) {
	m := validV2Manifest()
	var buf bytes.Buffer
	if err := ServeArgs(m, &fullTestPlugin{}, []string{"--print-manifest"}, &buf); err != nil {
		t.Fatalf("ServeArgs --print-manifest failed: %v", err)
	}
	var parsed Manifest
	if err := json.Unmarshal(buf.Bytes(), &parsed); err != nil {
		t.Fatalf("invalid printed manifest JSON: %v", err)
	}
	if err := ValidateManifest(parsed); err != nil {
		t.Fatalf("printed manifest failed validation: %v", err)
	}
	if parsed.ID != m.ID || parsed.ContractVersion != ContractVersion {
		t.Fatalf("unexpected printed manifest: %+v", parsed)
	}
}

func TestHTTPClientViaOutboundProxySocketAndPermissions(t *testing.T) {
	sock := shortTempSocket(t, "px.sock")
	lis, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer lis.Close()

	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("proxied:" + r.URL.Host))
	})}
	go func() { _ = srv.Serve(lis) }()
	defer srv.Close()

	old := os.Getenv(EnvOutboundProxySock)
	_ = os.Setenv(EnvOutboundProxySock, sock)
	defer func() { _ = os.Setenv(EnvOutboundProxySock, old) }()

	cli := HTTPClient(2 * time.Second)
	resp, err := cli.Get("http://api.example.com/v2/test")
	if err != nil {
		t.Fatalf("HTTPClient via UDS proxy failed: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "proxied:api.example.com") {
		t.Fatalf("expected proxied response, got %q", string(body))
	}

	perms := Permissions{NetworkDomains: []string{"api.example.com"}}
	pCli := HTTPClientWithPermissions(perms, 2*time.Second)
	if _, err := pCli.Get("http://forbidden.example.org/secret"); err == nil {
		t.Fatalf("expected disallowed domain to be blocked by HTTPClientWithPermissions")
	}
	okResp, err := pCli.Get("http://api.example.com/v2/ok")
	if err != nil {
		t.Fatalf("expected allowed domain via proxy to succeed: %v", err)
	}
	okResp.Body.Close()
}

func TestGetTransferStatusLocalStorageRoundTrip(t *testing.T) {
	srv, err := NewServer(validV2Manifest(), &fullTestPlugin{})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Stop()

	sock := shortTempSocket(t, "local.sock")
	lis, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer lis.Close()
	go func() { _ = srv.Serve(lis) }()

	cli, err := Dial("unix://" + sock)
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()

	// Also verify JSON marshaling/unmarshaling preserves StorageKind & LocalPath while keeping default empty compatible.
	raw, err := json.Marshal(GetTransferStatusResponse{
		TransferID:       "tx-1",
		WorkID:           "w-1",
		State:            TransferStateCompleted,
		ProgressPct:      100,
		TargetProviderID: "qbittorrent-transfer",
		StorageKind:      StorageKindLocal,
		LocalPath:        "/downloads/Dune.2024.mkv",
		Artifacts: []BoundArtifact{
			{
				RemoteRef:   "deadbeef/Dune.2024.mkv",
				Path:        "Dune.2024.mkv",
				Name:        "Dune.2024.mkv",
				SizeBytes:   4096,
				StorageKind: StorageKindLocal,
				LocalPath:   "/downloads/Dune.2024.mkv",
			},
		},
	})
	if err != nil {
		t.Fatalf("marshal failed: %v", err)
	}
	var decoded GetTransferStatusResponse
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	if decoded.StorageKind != StorageKindLocal || decoded.LocalPath != "/downloads/Dune.2024.mkv" {
		t.Fatalf("unexpected decoded top-level local fields: %+v", decoded)
	}
	if len(decoded.Artifacts) != 1 || decoded.Artifacts[0].StorageKind != StorageKindLocal || decoded.Artifacts[0].LocalPath != "/downloads/Dune.2024.mkv" {
		t.Fatalf("unexpected decoded artifact local fields: %+v", decoded.Artifacts)
	}

	var compat GetTransferStatusResponse
	if err := json.Unmarshal([]byte(`{"transfer_id":"tx-0","state":"completed","remote_ref":"115://abc"}`), &compat); err != nil {
		t.Fatalf("unmarshal legacy response: %v", err)
	}
	if compat.StorageKind != "" || compat.LocalPath != "" {
		t.Fatalf("expected legacy empty storage_kind/local_path, got %+v", compat)
	}
}

func TestStartTestPluginHelper(t *testing.T) {
	cli := StartTestPlugin(t, validV2Manifest(), &fullTestPlugin{})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	hs, err := cli.Handshake(ctx, HandshakeRequest{
		CoreVersion:     "test",
		ContractVersion: ContractVersion,
	})
	if err != nil || hs.PluginID != validV2Manifest().ID {
		t.Fatalf("Handshake via StartTestPlugin failed: %+v err=%v", hs, err)
	}
	h, err := cli.Health(ctx)
	if err != nil || !h.Healthy {
		t.Fatalf("Health via StartTestPlugin failed: %+v err=%v", h, err)
	}
}
