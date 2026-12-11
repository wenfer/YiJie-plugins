package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wenfer/YiJie-plugins/sdk/pluginv2"
)

func TestOpenListManifestAndHealthCache(t *testing.T) {
	m := openlistManifest()
	if err := pluginv2.ValidateManifest(m); err != nil {
		t.Fatalf("manifest invalid: %v", err)
	}
	if m.ID != "openlist-bridge" || m.Version == "" || m.Version != pluginVersion || m.ContractVersion != pluginv2.ContractVersion {
		t.Fatalf("unexpected manifest identity: %+v", m)
	}

	ctx := context.Background()
	p := newOpenListPlugin()
	h, err := p.Health(ctx)
	if err != nil || !h.Healthy || h.Message != "awaiting_config" {
		t.Fatalf("expected awaiting_config healthy, got %+v err=%v", h, err)
	}

	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/fs/list":
			calls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":    200,
				"message": "success",
				"data":    map[string]any{"total": 1, "content": []any{}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	if err := p.Configure(ctx, map[string]string{
		"base_url": srv.URL,
		"token":    "static-tok",
	}); err != nil {
		t.Fatal(err)
	}

	h1, err := p.Health(ctx)
	if err != nil || !h1.Healthy || !strings.Contains(h1.Message, "connected openlist") {
		t.Fatalf("expected connected openlist, got %+v err=%v", h1, err)
	}
	h2, err := p.Health(ctx)
	if err != nil || !h2.Healthy {
		t.Fatalf("expected cached health ok, got %+v err=%v", h2, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected Health TTL cache to make 1 call, got %d", calls.Load())
	}
}

func TestOpenListMockAuthRefreshListWatchAndResolve(t *testing.T) {
	ctx := context.Background()

	var (
		mu         sync.Mutex
		loginCount int
		activeTok  string
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()

		switch r.URL.Path {
		case "/api/auth/login":
			var req map[string]string
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req["username"] != "alice" || req["password"] != "secret" {
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 400, "message": "bad creds"})
				return
			}
			loginCount++
			activeTok = "tok-v" + strings.Repeat("x", loginCount)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 200,
				"data": map[string]string{"token": activeTok},
			})

		case "/api/fs/list":
			if r.Header.Get("Authorization") != activeTok || loginCount == 1 && activeTok == "tok-vx" {
				// Expire the first token once on list to verify 401 refresh.
				if loginCount == 1 {
					activeTok = "expired"
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 401, "message": "expired"})
					return
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 200,
				"data": map[string]any{
					"total": 2,
					"content": []map[string]any{
						{"name": "Dune.2024.mkv", "size": 4096, "is_dir": false, "modified": "2026-12-01T10:00:00Z"},
						{"name": "Extras", "size": 0, "is_dir": true, "modified": "2026-12-01T10:00:00Z"},
					},
				},
			})

		case "/api/fs/get":
			var req map[string]string
			_ = json.NewDecoder(r.Body).Decode(&req)
			if strings.HasSuffix(req["path"], "Fallback.mkv") {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 200,
					"data": map[string]any{"raw_url": "", "sign": "sig123", "size": 8192},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 200,
				"data": map[string]any{"raw_url": "https://cdn.example.com/dune.mkv", "size": 4096},
			})
		}
	}))
	defer srv.Close()

	p := newOpenListPlugin()
	cli := pluginv2.StartTestPlugin(t, openlistManifest(), p)
	ctxRPC, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	// Handshake & ListDir (exercises initial login + 401 token refresh + root_path scoping).
	if _, err := cli.Handshake(ctxRPC, pluginv2.HandshakeRequest{
		CoreVersion:     "test",
		ContractVersion: pluginv2.ContractVersion,
		Config: map[string]string{
			"base_url":  srv.URL,
			"username":  "alice",
			"password":  "secret",
			"root_path": "/movies",
			"mode":      "redirect",
			"ttl_sec":   "600",
		},
	}); err != nil {
		t.Fatalf("Handshake failed: %v", err)
	}
	listResp, err := cli.ListDir(ctxRPC, pluginv2.ListDirRequest{Path: "/", PageSize: 50})
	if err != nil || len(listResp.Entries) != 2 {
		t.Fatalf("ListDir failed: %+v err=%v", listResp, err)
	}
	if listResp.Entries[0].RemoteRef != "movies/Dune.2024.mkv" || listResp.Entries[0].Path != "/movies/Dune.2024.mkv" {
		t.Fatalf("unexpected root_path entry mapping: %+v", listResp.Entries[0])
	}

	// WatchChanges
	chgResp, err := cli.WatchChanges(ctxRPC, pluginv2.WatchChangesRequest{RootPath: "/"})
	if err != nil || len(chgResp.Changes) != 2 || chgResp.Changes[0].Op != pluginv2.ChangeOpUpsert {
		t.Fatalf("WatchChanges failed: %+v err=%v", chgResp, err)
	}

	// ResolveStream raw_url & PreferredMode override
	stream1, err := cli.ResolveStream(ctxRPC, pluginv2.ResolveStreamRequest{
		RemoteRef:     "movies/Dune.2024.mkv",
		PreferredMode: pluginv2.DeliveryModeProxy,
	})
	if err != nil || stream1.URL != "https://cdn.example.com/dune.mkv" || stream1.DeliveryMode != pluginv2.DeliveryModeProxy {
		t.Fatalf("ResolveStream raw_url failed: %+v err=%v", stream1, err)
	}

	// ResolveStream /d/ + ?sign= fallback
	stream2, err := cli.ResolveStream(ctxRPC, pluginv2.ResolveStreamRequest{
		RemoteRef: "Fallback.mkv",
	})
	wantFallback := srv.URL + "/d/movies/Fallback.mkv?sign=sig123"
	if err != nil || stream2.URL != wantFallback || stream2.DeliveryMode != pluginv2.DeliveryModeRedirect {
		t.Fatalf("ResolveStream fallback failed: %+v want=%q err=%v", stream2, wantFallback, err)
	}
}
