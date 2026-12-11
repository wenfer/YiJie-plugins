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

func TestTransmissionManifestAndHealthCache(t *testing.T) {
	m := transmissionManifest()
	if err := pluginv2.ValidateManifest(m); err != nil {
		t.Fatalf("manifest invalid: %v", err)
	}
	if m.ID != "transmission-transfer" || m.Version == "" || m.Version != pluginVersion || m.ContractVersion != pluginv2.ContractVersion {
		t.Fatalf("unexpected manifest: %+v", m)
	}

	ctx := context.Background()
	p := newTransmissionPlugin()
	h, err := p.Health(ctx)
	if err != nil || !h.Healthy || h.Message != "awaiting_config" {
		t.Fatalf("expected awaiting_config healthy, got %+v err=%v", h, err)
	}

	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/transmission/rpc" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("X-Transmission-Session-Id") != "sid-1" {
			w.Header().Set("X-Transmission-Session-Id", "sid-1")
			w.WriteHeader(http.StatusConflict)
			return
		}
		calls.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"result":    "success",
			"arguments": map[string]any{"version": "4.0.6 (abcdef)"},
		})
	}))
	defer srv.Close()

	if err := p.Configure(ctx, map[string]string{"base_url": srv.URL}); err != nil {
		t.Fatal(err)
	}
	h1, err := p.Health(ctx)
	if err != nil || !h1.Healthy || !strings.Contains(h1.Message, "4.0.6") {
		t.Fatalf("expected connected Transmission 4.0.6, got %+v err=%v", h1, err)
	}
	h2, err := p.Health(ctx)
	if err != nil || !h2.Healthy {
		t.Fatalf("expected cached health ok, got %+v err=%v", h2, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected 1 RPC call due to health TTL cache, got %d", calls.Load())
	}
}

func TestTransmissionMockRPCLifecycleAndCancel(t *testing.T) {
	ctx := context.Background()

	var (
		mu             sync.Mutex
		sawMetainfo    bool
		sawMagnet      bool
		sawBasicAuth   bool
		sawDeleteFalse bool
		statusCalls    int
	)
	const wantHash = "1111111111111111111111111111111111111111"
	const dupHash = "2222222222222222222222222222222222222222"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "truser" || pass != "trpass" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Header.Get("X-Transmission-Session-Id") != "tr-sid-42" {
			w.Header().Set("X-Transmission-Session-Id", "tr-sid-42")
			w.WriteHeader(http.StatusConflict)
			return
		}

		var req trRPCRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		argsMap, _ := req.Arguments.(map[string]any)

		mu.Lock()
		defer mu.Unlock()
		sawBasicAuth = true

		switch req.Method {
		case "torrent-add":
			if mi, _ := argsMap["metainfo"].(string); mi != "" {
				sawMetainfo = true
				_ = json.NewEncoder(w).Encode(map[string]any{
					"result": "success",
					"arguments": map[string]any{
						"torrent-added": map[string]any{"id": 1, "hashString": wantHash, "name": "Andor"},
					},
				})
				return
			}
			if fn, _ := argsMap["filename"].(string); strings.HasPrefix(fn, "magnet:") {
				sawMagnet = true
				_ = json.NewEncoder(w).Encode(map[string]any{
					"result": "success",
					"arguments": map[string]any{
						"torrent-duplicate": map[string]any{"id": 2, "hashString": dupHash, "name": "DupFilm"},
					},
				})
				return
			}
			http.Error(w, "missing metainfo/filename", http.StatusBadRequest)

		case "torrent-get":
			statusVal := 4
			done := 0.45
			finished := false
			if statusCalls >= 1 {
				statusVal = 6
				done = 1.0
				finished = true
			}
			statusCalls++
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": "success",
				"arguments": map[string]any{
					"torrents": []map[string]any{
						{
							"id":          1,
							"hashString":  wantHash,
							"name":        "Andor.S01",
							"status":      statusVal,
							"percentDone": done,
							"isFinished":  finished,
							"downloadDir": "/downloads/tr",
							"files": []map[string]any{
								{"name": "Andor.S01/Andor.S01E02.mkv", "length": 900 * 1024 * 1024},
								{"name": "Andor.S01/Sample/sample.mkv", "length": 30 * 1024 * 1024},
								{"name": "Andor.S01/Andor.S01E01.mkv", "length": 850 * 1024 * 1024},
								{"name": "Andor.S01/Andor.S01E03.mkv", "length": 800 * 1024 * 1024},
							},
							"fileStats": []map[string]any{
								{"wanted": true},
								{"wanted": true},
								{"wanted": true},
								{"wanted": false},
							},
						},
					},
				},
			})

		case "torrent-remove":
			delFlag, _ := argsMap["delete-local-data"].(bool)
			sawDeleteFalse = !delFlag
			_ = json.NewEncoder(w).Encode(map[string]any{"result": "success"})
		}
	}))
	defer srv.Close()

	p := newTransmissionPlugin()
	if err := p.Configure(ctx, map[string]string{
		"base_url":               srv.URL,
		"username":               "truser",
		"password":               "trpass",
		"download_dir":           "/downloads/tr",
		"path_mappings":          "/downloads/tr=/host_dl/tr",
		"delete_files_on_cancel": "false",
	}); err != nil {
		t.Fatal(err)
	}

	sub1, err := p.SubmitTransfer(ctx, pluginv2.SubmitTransferRequest{
		WorkID:        "wrk_tr_1",
		ResourceToken: "torrent+base64:" + base64.StdEncoding.EncodeToString([]byte("d4:infoe")),
	})
	if err != nil || sub1.TransferID != wantHash {
		t.Fatalf("SubmitTransfer torrent+base64 failed: %+v err=%v", sub1, err)
	}
	subDup, err := p.SubmitTransfer(ctx, pluginv2.SubmitTransferRequest{
		WorkID:        "wrk_tr_2",
		ResourceToken: "magnet:?xt=urn:btih:" + dupHash,
	})
	if err != nil || subDup.TransferID != dupHash {
		t.Fatalf("SubmitTransfer magnet duplicate failed: %+v err=%v", subDup, err)
	}

	st1, err := p.GetTransferStatus(ctx, pluginv2.GetTransferStatusRequest{TransferID: wantHash})
	if err != nil || st1.State != pluginv2.TransferStateRunning || int(st1.ProgressPct) != 45 {
		t.Fatalf("expected running 45%%, got %+v err=%v", st1, err)
	}
	st2, err := p.GetTransferStatus(ctx, pluginv2.GetTransferStatusRequest{TransferID: wantHash})
	if err != nil || st2.State != pluginv2.TransferStateCompleted || st2.StorageKind != pluginv2.StorageKindLocal {
		t.Fatalf("expected completed local transfer, got %+v err=%v", st2, err)
	}
	if len(st2.Artifacts) != 2 {
		t.Fatalf("expected 2 filtered wanted artifacts, got %+v", st2.Artifacts)
	}
	wantE01 := filepath.Clean("/host_dl/tr/Andor.S01/Andor.S01E01.mkv")
	wantE02 := filepath.Clean("/host_dl/tr/Andor.S01/Andor.S01E02.mkv")
	if st2.Artifacts[0].LocalPath != wantE01 || st2.Artifacts[1].LocalPath != wantE02 || st2.LocalPath != wantE01 {
		t.Fatalf("unexpected mapped paths: %+v", st2.Artifacts)
	}

	cancelResp, err := p.CancelTransfer(ctx, pluginv2.CancelTransferRequest{TransferID: wantHash})
	if err != nil || !cancelResp.Canceled {
		t.Fatalf("CancelTransfer failed: %+v err=%v", cancelResp, err)
	}

	mu.Lock()
	defer mu.Unlock()
	if !sawBasicAuth || !sawMetainfo || !sawMagnet || !sawDeleteFalse {
		t.Fatalf("missing expected RPC behavior: auth=%v meta=%v magnet=%v delFalse=%v", sawBasicAuth, sawMetainfo, sawMagnet, sawDeleteFalse)
	}
}

func TestTransmissionUDSGRPCRoundTrip(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	const hash = "3333333333333333333333333333333333333333"
	srvHTTP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req trRPCRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		switch req.Method {
		case "session-get":
			_ = json.NewEncoder(w).Encode(map[string]any{"result": "success", "arguments": map[string]any{"version": "4.0"}})
		case "torrent-add":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result":    "success",
				"arguments": map[string]any{"torrent-added": map[string]any{"id": 1, "hashString": hash}},
			})
		case "torrent-get":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": "success",
				"arguments": map[string]any{
					"torrents": []map[string]any{{
						"hashString":  hash,
						"status":      6,
						"percentDone": 1.0,
						"isFinished":  true,
						"downloadDir": "/downloads",
						"files":       []map[string]any{{"name": "Film.2024.mkv", "length": 4096}},
					}},
				},
			})
		}
	}))
	defer srvHTTP.Close()

	sockDir, err := os.MkdirTemp("/tmp", "yj-tr-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sockDir)
	sockPath := filepath.Join(sockDir, "tr.sock")

	lis, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer lis.Close()

	srv, err := pluginv2.NewServer(transmissionManifest(), newTransmissionPlugin())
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
		Config:          map[string]string{"base_url": srvHTTP.URL + "/transmission/rpc"},
	}); err != nil {
		t.Fatal(err)
	}
	sub, err := cli.SubmitTransfer(ctx, pluginv2.SubmitTransferRequest{
		WorkID:        "w_tr",
		ResourceToken: "magnet:?xt=urn:btih:" + hash,
	})
	if err != nil {
		t.Fatal(err)
	}
	st, err := cli.GetTransferStatus(ctx, pluginv2.GetTransferStatusRequest{TransferID: sub.TransferID})
	if err != nil || st.State != pluginv2.TransferStateCompleted || st.StorageKind != pluginv2.StorageKindLocal || st.LocalPath != "/downloads/Film.2024.mkv" {
		t.Fatalf("unexpected gRPC status: %+v err=%v", st, err)
	}
}
