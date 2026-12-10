package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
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

	"github.com/wenfer/YiJie-plugins/sdk/pluginv2"
)

func TestAria2ManifestAndHealthCache(t *testing.T) {
	m := aria2Manifest()
	if err := pluginv2.ValidateManifest(m); err != nil {
		t.Fatalf("manifest invalid: %v", err)
	}
	if m.ID != "aria2-transfer" || m.Version == "" || m.Version != pluginVersion || m.ContractVersion != pluginv2.ContractVersion {
		t.Fatalf("unexpected manifest: %+v", m)
	}

	ctx := context.Background()
	p := newAria2Plugin()
	h, err := p.Health(ctx)
	if err != nil || !h.Healthy || h.Message != "awaiting_config" {
		t.Fatalf("expected awaiting_config healthy, got %+v err=%v", h, err)
	}

	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/jsonrpc" {
			http.NotFound(w, r)
			return
		}
		calls.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      "1",
			"result":  map[string]any{"version": "1.37.0"},
		})
	}))
	defer srv.Close()

	if err := p.Configure(ctx, map[string]string{"base_url": srv.URL}); err != nil {
		t.Fatal(err)
	}
	h1, err := p.Health(ctx)
	if err != nil || !h1.Healthy || !strings.Contains(h1.Message, "1.37.0") {
		t.Fatalf("expected connected aria2 1.37.0, got %+v err=%v", h1, err)
	}
	h2, err := p.Health(ctx)
	if err != nil || !h2.Healthy {
		t.Fatalf("expected cached health ok, got %+v err=%v", h2, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected 1 RPC call due to health cache, got %d", calls.Load())
	}
}

func TestAria2MockJSONRPCLifecycleFollowByAndCancel(t *testing.T) {
	ctx := context.Background()

	var (
		mu             sync.Mutex
		sawSecretToken bool
		sawAddUri      bool
		sawAddTorrent  bool
		sawForceRemove bool
		dataStep       int
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req aria2RPCRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if len(req.Params) == 0 {
			http.Error(w, "missing token param", http.StatusBadRequest)
			return
		}
		tok, _ := req.Params[0].(string)
		if tok != "token:mysecret" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"error":   map[string]any{"code": 1, "message": "Unauthorized"},
			})
			return
		}

		mu.Lock()
		defer mu.Unlock()
		sawSecretToken = true

		switch req.Method {
		case "aria2.addUri":
			sawAddUri = true
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  "gid-meta-1",
			})
		case "aria2.addTorrent":
			sawAddTorrent = true
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  "gid-tor-2",
			})
		case "aria2.tellStatus":
			gid, _ := req.Params[1].(string)
			switch gid {
			case "gid-meta-1":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result": map[string]any{
						"gid":        "gid-meta-1",
						"status":     "complete",
						"followedBy": []string{"gid-data-1"},
					},
				})
			case "gid-data-1":
				if dataStep == 0 {
					dataStep++
					_ = json.NewEncoder(w).Encode(map[string]any{
						"jsonrpc": "2.0",
						"id":      req.ID,
						"result": map[string]any{
							"gid":             "gid-data-1",
							"status":          "active",
							"totalLength":     "1000",
							"completedLength": "400",
						},
					})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result": map[string]any{
						"gid":             "gid-data-1",
						"status":          "complete",
						"totalLength":     "1000",
						"completedLength": "1000",
						"dir":             "/downloads/a2",
						"files": []map[string]any{
							{"path": "/downloads/a2/Andor/Andor.S01E02.mkv", "length": "943718400", "selected": "true"},
							{"path": "/downloads/a2/Andor/sample-clip.mkv", "length": "20971520", "selected": "true"},
							{"path": "/downloads/a2/Andor/Andor.S01E01.mkv", "length": "891289600", "selected": "true"},
							{"path": "/downloads/a2/Andor/Andor.S01E03.mkv", "length": "891289600", "selected": "false"},
						},
					},
				})
			}
		case "aria2.forceRemove":
			if req.Params[1] == "gid-data-1" {
				sawForceRemove = true
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  req.Params[1],
			})
		}
	}))
	defer srv.Close()

	p := newAria2Plugin()
	if err := p.Configure(ctx, map[string]string{
		"base_url":      srv.URL,
		"rpc_secret":    "mysecret",
		"download_dir":  "/downloads/a2",
		"path_mappings": "/downloads/a2=/host_dl/a2",
	}); err != nil {
		t.Fatal(err)
	}

	subUri, err := p.SubmitTransfer(ctx, pluginv2.SubmitTransferRequest{
		WorkID:        "w_a2_1",
		ResourceToken: "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
	})
	if err != nil || subUri.TransferID != "gid-meta-1" {
		t.Fatalf("SubmitTransfer magnet failed: %+v err=%v", subUri, err)
	}
	subTor, err := p.SubmitTransfer(ctx, pluginv2.SubmitTransferRequest{
		WorkID:        "w_a2_2",
		ResourceToken: "torrent+base64:" + base64.StdEncoding.EncodeToString([]byte("d4:infoe")),
	})
	if err != nil || subTor.TransferID != "gid-tor-2" {
		t.Fatalf("SubmitTransfer torrent+base64 failed: %+v err=%v", subTor, err)
	}

	// Poll 1: follows gid-meta-1 -> gid-data-1 and returns active 40%.
	st1, err := p.GetTransferStatus(ctx, pluginv2.GetTransferStatusRequest{TransferID: "gid-meta-1"})
	if err != nil || st1.State != pluginv2.TransferStateRunning || int(st1.ProgressPct) != 40 {
		t.Fatalf("expected running 40%%, got %+v err=%v", st1, err)
	}

	// Poll 2: follows gid-meta-1 -> gid-data-1 and returns completed local mapped artifacts.
	st2, err := p.GetTransferStatus(ctx, pluginv2.GetTransferStatusRequest{TransferID: "gid-meta-1"})
	if err != nil || st2.State != pluginv2.TransferStateCompleted || st2.StorageKind != pluginv2.StorageKindLocal {
		t.Fatalf("expected completed local transfer, got %+v err=%v", st2, err)
	}
	if len(st2.Artifacts) != 2 {
		t.Fatalf("expected 2 filtered selected video artifacts, got %+v", st2.Artifacts)
	}
	wantE01 := filepath.Clean("/host_dl/a2/Andor/Andor.S01E01.mkv")
	wantE02 := filepath.Clean("/host_dl/a2/Andor/Andor.S01E02.mkv")
	if st2.Artifacts[0].LocalPath != wantE01 || st2.Artifacts[1].LocalPath != wantE02 || st2.LocalPath != wantE01 {
		t.Fatalf("unexpected mapped paths: %+v", st2.Artifacts)
	}

	cancelResp, err := p.CancelTransfer(ctx, pluginv2.CancelTransferRequest{TransferID: "gid-meta-1"})
	if err != nil || !cancelResp.Canceled {
		t.Fatalf("CancelTransfer failed: %+v err=%v", cancelResp, err)
	}

	mu.Lock()
	defer mu.Unlock()
	if !sawSecretToken || !sawAddUri || !sawAddTorrent || !sawForceRemove {
		t.Fatalf("missing expected aria2 RPC behavior: secret=%v uri=%v tor=%v remove=%v", sawSecretToken, sawAddUri, sawAddTorrent, sawForceRemove)
	}
}

func TestAria2UDSGRPCRoundTrip(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	srvHTTP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req aria2RPCRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		switch req.Method {
		case "aria2.getVersion":
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"version": "1.37"}})
		case "aria2.addUri":
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": "gid-grpc-1"})
		case "aria2.tellStatus":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"gid":             "gid-grpc-1",
					"status":          "complete",
					"totalLength":     "4096",
					"completedLength": "4096",
					"dir":             "/downloads",
					"files": []map[string]any{
						{"path": "/downloads/Movie.2024.mkv", "length": "4096", "selected": "true"},
					},
				},
			})
		}
	}))
	defer srvHTTP.Close()

	sockDir, err := os.MkdirTemp("/tmp", "yj-a2-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sockDir)
	sockPath := filepath.Join(sockDir, "a2.sock")

	lis, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer lis.Close()

	srv, err := pluginv2.NewServer(aria2Manifest(), newAria2Plugin())
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Stop()
	go func() { _ = srv.Serve(lis) }()

	cli, err := pluginv2.Dial("unix://" + sockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()

	if _, err := cli.Handshake(ctx, pluginv2.HandshakeRequest{
		CoreVersion:     "test",
		ContractVersion: pluginv2.ContractVersion,
		Config:          map[string]string{"base_url": srvHTTP.URL + "/jsonrpc"},
	}); err != nil {
		t.Fatal(err)
	}
	sub, err := cli.SubmitTransfer(ctx, pluginv2.SubmitTransferRequest{
		WorkID:        "w_a2",
		ResourceToken: "https://example.com/movie.mkv",
	})
	if err != nil {
		t.Fatal(err)
	}
	st, err := cli.GetTransferStatus(ctx, pluginv2.GetTransferStatusRequest{TransferID: sub.TransferID})
	if err != nil || st.State != pluginv2.TransferStateCompleted || st.StorageKind != pluginv2.StorageKindLocal || st.LocalPath != "/downloads/Movie.2024.mkv" {
		t.Fatalf("unexpected gRPC status: %+v err=%v", st, err)
	}
}
