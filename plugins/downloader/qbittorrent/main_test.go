package main

import (
	"context"
	"crypto/sha1"
	"encoding/base32"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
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

	"github.com/wenfer/YiJie-plugins/internal/dlutil"
	"github.com/wenfer/YiJie-plugins/sdk/pluginv2"
)

func buildMinimalBencodedTorrent(t *testing.T, name string) (raw []byte, expectedHash string) {
	t.Helper()
	infoDict := fmt.Sprintf("d4:name%d:%s12:piece lengthi16384e6:pieces20:12345678901234567890e", len(name), name)
	sum := sha1.Sum([]byte(infoDict))
	expectedHash = hex.EncodeToString(sum[:])
	raw = []byte("d8:announce21:http://tracker.local/4:info" + infoDict + "e")
	return raw, expectedHash
}

func TestManifestValidationAndHashHelpers(t *testing.T) {
	m := qbittorrentManifest()
	if err := pluginv2.ValidateManifest(m); err != nil {
		t.Fatalf("manifest invalid: %v", err)
	}
	if m.ID != "qbittorrent-transfer" || m.Version == "" || m.Version != pluginVersion || m.ContractVersion != pluginv2.ContractVersion {
		t.Fatalf("unexpected manifest identity: %+v", m)
	}

	hexHash := "0123456789abcdef0123456789abcdef01234567"
	gotHex, ok := dlutil.ExtractMagnetBTIH("magnet:?xt=urn:btih:" + strings.ToUpper(hexHash) + "&dn=Test")
	if !ok || gotHex != hexHash {
		t.Fatalf("hex magnet btih mismatch: ok=%v got=%q", ok, gotHex)
	}

	rawHashBytes, _ := hex.DecodeString(hexHash)
	b32Hash := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(rawHashBytes)
	gotB32, ok := dlutil.ExtractMagnetBTIH("magnet:?xt=urn:btih:" + b32Hash + "&dn=TestB32")
	if !ok || gotB32 != hexHash {
		t.Fatalf("base32 magnet btih mismatch: ok=%v got=%q want=%q", ok, gotB32, hexHash)
	}

	rawTorrent, wantTorrentHash := buildMinimalBencodedTorrent(t, "Dune.2024")
	gotTorrentHash, err := dlutil.ComputeTorrentInfoHash(rawTorrent)
	if err != nil || gotTorrentHash != wantTorrentHash {
		t.Fatalf("ComputeTorrentInfoHash mismatch: err=%v got=%q want=%q", err, gotTorrentHash, wantTorrentHash)
	}
}

func TestHealthAwaitingConfigAndTTLCache(t *testing.T) {
	ctx := context.Background()
	p := newQBittorrentPlugin()

	// Unconfigured plugin must stay healthy in awaiting_config so host monitor loop does not crash-loop it.
	h, err := p.Health(ctx)
	if err != nil || !h.Healthy || h.Message != "awaiting_config" {
		t.Fatalf("expected awaiting_config healthy, got %+v err=%v", h, err)
	}

	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/auth/login":
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: "sid1", Path: "/"})
			_, _ = w.Write([]byte("Ok."))
		case "/api/v2/app/version":
			calls.Add(1)
			_, _ = w.Write([]byte("v4.6.5"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	if err := p.Configure(ctx, map[string]string{
		"base_url": srv.URL,
		"username": "admin",
		"password": "secret",
	}); err != nil {
		t.Fatal(err)
	}

	h1, err := p.Health(ctx)
	if err != nil || !h1.Healthy || !strings.Contains(h1.Message, "v4.6.5") {
		t.Fatalf("expected connected v4.6.5, got %+v err=%v", h1, err)
	}
	h2, err := p.Health(ctx)
	if err != nil || !h2.Healthy {
		t.Fatalf("expected cached health success, got %+v err=%v", h2, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected Health TTL cache to avoid duplicate version calls, got %d", calls.Load())
	}
}

func TestMockQBittorrentTransferLifecycleReloginAndPathMapping(t *testing.T) {
	ctx := context.Background()

	var (
		mu              sync.Mutex
		loginCount      int
		expireOnce      bool
		addedCategory   string
		addedTags       string
		addedSavePath   string
		addedTorrentLen int
		lastDeleteForm  string
		stateStep       int
	)
	validSID := "sid-initial"
	torrentBytes, torrentHash := buildMinimalBencodedTorrent(t, "AndorS01")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()

		switch r.URL.Path {
		case "/api/v2/auth/login":
			_ = r.ParseForm()
			if r.FormValue("username") != "qbuser" || r.FormValue("password") != "qbpass" {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("Fails."))
				return
			}
			loginCount++
			validSID = "sid-v" + strings.Repeat("x", loginCount)
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: validSID, Path: "/"})
			_, _ = w.Write([]byte("Ok."))

		case "/api/v2/torrents/add":
			c, cErr := r.Cookie("SID")
			if cErr != nil || c.Value != validSID {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			if err := r.ParseMultipartForm(4 << 20); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			addedCategory = r.FormValue("category")
			addedTags = r.FormValue("tags")
			addedSavePath = r.FormValue("savepath")
			if fh, _, fErr := r.FormFile("torrents"); fErr == nil {
				raw, _ := io.ReadAll(fh)
				_ = fh.Close()
				addedTorrentLen = len(raw)
			}
			_, _ = w.Write([]byte("Ok."))

		case "/api/v2/torrents/info":
			c, cErr := r.Cookie("SID")
			if cErr != nil || c.Value != validSID || !expireOnce {
				if !expireOnce {
					// Simulate stale session cookie once to verify automatic 403 relogin.
					expireOnce = true
					w.WriteHeader(http.StatusForbidden)
					return
				}
				w.WriteHeader(http.StatusForbidden)
				return
			}
			state := "downloading"
			prog := 0.45
			if stateStep >= 1 {
				state = "uploading"
				prog = 1.0
			}
			stateStep++
			_ = json.NewEncoder(w).Encode([]qbTorrentInfo{
				{
					Hash:     torrentHash,
					Name:     "Andor.S01",
					Progress: prog,
					State:    state,
					SavePath: "/downloads/series",
				},
			})

		case "/api/v2/torrents/files":
			c, cErr := r.Cookie("SID")
			if cErr != nil || c.Value != validSID {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			_ = json.NewEncoder(w).Encode([]qbTorrentFile{
				{Index: 0, Name: "Andor.S01/Sample/sample-ep1.mkv", Size: 20 * 1024 * 1024, Priority: 1},
				{Index: 1, Name: "Andor.S01/Andor.S01E02.mkv", Size: 900 * 1024 * 1024, Priority: 1},
				{Index: 2, Name: "Andor.S01/Andor.S01E01.mkv", Size: 850 * 1024 * 1024, Priority: 1},
				{Index: 3, Name: "Andor.S01/poster.jpg", Size: 500 * 1024, Priority: 1},
				{Index: 4, Name: "Andor.S01/Andor.S01E03.mkv", Size: 800 * 1024 * 1024, Priority: 0},
			})

		case "/api/v2/torrents/delete":
			raw, _ := io.ReadAll(r.Body)
			lastDeleteForm = string(raw)
			_, _ = w.Write([]byte(""))

		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	p := newQBittorrentPlugin()
	if err := p.Configure(ctx, map[string]string{
		"base_url":               srv.URL,
		"username":               "qbuser",
		"password":               "qbpass",
		"category":               "anime",
		"save_path":              "/downloads/series",
		"path_mappings":          "/downloads=/host_media/downloads\n",
		"delete_files_on_cancel": "false",
	}); err != nil {
		t.Fatal(err)
	}

	// Submit via torrent+base64 -> should extract exact SHA-1 infohash and upload multipart .torrent.
	subResp, err := p.SubmitTransfer(ctx, pluginv2.SubmitTransferRequest{
		WorkID:        "wrk_123",
		ResourceToken: "torrent+base64:" + base64.StdEncoding.EncodeToString(torrentBytes),
	})
	if err != nil {
		t.Fatalf("SubmitTransfer failed: %v", err)
	}
	if subResp.TransferID != torrentHash {
		t.Fatalf("expected TransferID=%q, got %q", torrentHash, subResp.TransferID)
	}

	mu.Lock()
	if addedCategory != "anime" || !strings.Contains(addedTags, "yijie-work-wrk_123") || addedSavePath != "/downloads/series" || addedTorrentLen != len(torrentBytes) {
		t.Fatalf("unexpected multipart fields: cat=%q tags=%q save=%q len=%d", addedCategory, addedTags, addedSavePath, addedTorrentLen)
	}
	mu.Unlock()

	// Poll 1: triggers simulated 403 -> automatic relogin -> downloading 45%.
	st1, err := p.GetTransferStatus(ctx, pluginv2.GetTransferStatusRequest{TransferID: subResp.TransferID})
	if err != nil {
		t.Fatalf("GetTransferStatus step 1 failed: %v", err)
	}
	if st1.State != pluginv2.TransferStateRunning || int(st1.ProgressPct) != 45 {
		t.Fatalf("expected running 45%%, got %+v", st1)
	}
	mu.Lock()
	if loginCount != 2 {
		t.Fatalf("expected 403 relogin to increment loginCount to 2, got %d", loginCount)
	}
	mu.Unlock()

	// Poll 2: uploading -> completed with filtered sorted local artifacts and mapped paths.
	st2, err := p.GetTransferStatus(ctx, pluginv2.GetTransferStatusRequest{TransferID: subResp.TransferID})
	if err != nil {
		t.Fatalf("GetTransferStatus step 2 failed: %v", err)
	}
	if st2.State != pluginv2.TransferStateCompleted || st2.StorageKind != pluginv2.StorageKindLocal {
		t.Fatalf("expected completed local transfer, got %+v", st2)
	}
	if len(st2.Artifacts) != 2 {
		t.Fatalf("expected 2 filtered video artifacts (excluding sample, jpg, priority=0), got %+v", st2.Artifacts)
	}
	wantE01 := filepath.Clean("/host_media/downloads/series/Andor.S01/Andor.S01E01.mkv")
	wantE02 := filepath.Clean("/host_media/downloads/series/Andor.S01/Andor.S01E02.mkv")
	if st2.Artifacts[0].LocalPath != wantE01 || st2.Artifacts[1].LocalPath != wantE02 {
		t.Fatalf("unexpected mapped artifact paths: got [%q, %q], want [%q, %q]", st2.Artifacts[0].LocalPath, st2.Artifacts[1].LocalPath, wantE01, wantE02)
	}
	if st2.LocalPath != wantE01 || st2.TargetProviderID != pluginIDQB {
		t.Fatalf("unexpected top-level local fields: %+v", st2)
	}

	// Cancel must default to deleteFiles=false to protect PT seeding.
	cancelResp, err := p.CancelTransfer(ctx, pluginv2.CancelTransferRequest{TransferID: subResp.TransferID})
	if err != nil || !cancelResp.Canceled {
		t.Fatalf("CancelTransfer failed: %+v err=%v", cancelResp, err)
	}
	mu.Lock()
	if !strings.Contains(lastDeleteForm, "deleteFiles=false") || !strings.Contains(lastDeleteForm, torrentHash) {
		t.Fatalf("expected deleteFiles=false in cancel form, got %q", lastDeleteForm)
	}
	mu.Unlock()
}

func TestQBittorrentUDSGRPCRoundTrip(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	mockQB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/app/version":
			_, _ = w.Write([]byte("v5.0.1"))
		case "/api/v2/torrents/add":
			_, _ = w.Write([]byte("Ok."))
		case "/api/v2/torrents/info":
			_ = json.NewEncoder(w).Encode([]qbTorrentInfo{
				{
					Hash:     "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
					Progress: 1,
					State:    "pausedUP",
					SavePath: "/downloads",
				},
			})
		case "/api/v2/torrents/files":
			_ = json.NewEncoder(w).Encode([]qbTorrentFile{
				{Index: 0, Name: "Movie.2024.mkv", Size: 2048, Priority: 1},
			})
		case "/api/v2/torrents/delete":
			_, _ = w.Write([]byte(""))
		}
	}))
	defer mockQB.Close()

	sockDir, err := os.MkdirTemp("/tmp", "yj-qb-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sockDir)
	sockPath := filepath.Join(sockDir, "qb.sock")

	lis, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer lis.Close()

	srv, err := pluginv2.NewServer(qbittorrentManifest(), newQBittorrentPlugin())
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
		Config:          map[string]string{"base_url": mockQB.URL},
	}); err != nil {
		t.Fatalf("Handshake failed: %v", err)
	}
	h, err := cli.Health(ctx)
	if err != nil || !h.Healthy {
		t.Fatalf("Health via gRPC failed: %+v err=%v", h, err)
	}
	sub, err := cli.SubmitTransfer(ctx, pluginv2.SubmitTransferRequest{
		WorkID:        "w_movie",
		ResourceToken: "magnet:?xt=urn:btih:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa&dn=Movie",
	})
	if err != nil {
		t.Fatalf("SubmitTransfer via gRPC failed: %v", err)
	}
	st, err := cli.GetTransferStatus(ctx, pluginv2.GetTransferStatusRequest{TransferID: sub.TransferID})
	if err != nil || st.State != pluginv2.TransferStateCompleted || st.StorageKind != pluginv2.StorageKindLocal || st.LocalPath != "/downloads/Movie.2024.mkv" {
		t.Fatalf("GetTransferStatus via gRPC unexpected: %+v err=%v", st, err)
	}
}
