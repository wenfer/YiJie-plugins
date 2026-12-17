package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wenfer/YiJie-plugins/sdk/pluginv2"
)

func TestPan123ManifestAndHealth(t *testing.T) {
	m := pan123Manifest()
	if err := pluginv2.ValidateManifest(m); err != nil {
		t.Fatalf("ValidateManifest failed: %v", err)
	}

	p := newPan123Plugin()
	cli := pluginv2.StartTestPlugin(t, m, p)
	ctx := context.Background()

	if _, err := cli.Handshake(ctx, pluginv2.HandshakeRequest{
		CoreVersion:     "test",
		ContractVersion: pluginv2.ContractVersion,
	}); err != nil {
		t.Fatalf("Handshake failed: %v", err)
	}

	h, err := cli.Health(ctx)
	if err != nil || !h.Healthy || h.Message != "awaiting_config" {
		t.Fatalf("expected awaiting_config, got %+v err=%v", h, err)
	}
}

func TestPan123EndToEndHTTPAndWatch(t *testing.T) {
	var tokenCalls atomic.Int32
	var listCalls atomic.Int32
	var dlCalls atomic.Int32
	activeTok := "tok-v1"
	extraMovie := false

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Platform") != "open_platform" {
			t.Fatalf("missing Platform header: %q", r.Header.Get("Platform"))
		}
		w.Header().Set("Content-Type", "application/json")

		switch r.URL.Path {
		case "/api/v1/access_token":
			n := tokenCalls.Add(1)
			var req struct {
				ClientID     string `json:"clientID"`
				ClientSecret string `json:"clientSecret"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.ClientID != "cid-1" || req.ClientSecret != "sec-1" {
				t.Fatalf("unexpected credentials: %+v", req)
			}
			if n > 1 {
				activeTok = "tok-v2"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"accessToken": activeTok,
					"expiredAt":   time.Now().Add(2 * time.Hour).Format(time.RFC3339),
				},
			})

		case "/api/v1/user/info":
			if r.Header.Get("Authorization") != "Bearer "+activeTok {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{"uid": 10086},
			})

		case "/api/v2/file/list":
			if r.Header.Get("Authorization") != "Bearer "+activeTok {
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 401, "message": "token expired"})
				return
			}
			listCalls.Add(1)
			parent := r.URL.Query().Get("parentFileId")
			lastID := r.URL.Query().Get("lastFileId")
			switch parent {
			case "0":
				if lastID == "" || lastID == "0" {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"code": 0,
						"data": map[string]any{
							"lastFileId": 10,
							"fileList": []map[string]any{
								{"fileId": 10, "filename": "Movies", "type": 1, "trashed": 0, "updateAt": "2026-12-10T10:00:00+08:00"},
								{"fileId": 99, "filename": "DeletedDir", "type": 1, "trashed": 1},
							},
						},
					})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 0,
					"data": map[string]any{
						"lastFileId": -1,
						"fileList": []map[string]any{
							{"fileId": 11, "filename": "RootClip.mp4", "type": 0, "size": 1024, "trashed": 0},
						},
					},
				})
			case "10":
				items := []map[string]any{
					{"fileId": 101, "filename": "FilmA.mkv", "type": 0, "size": 2048000, "trashed": 0, "updateAt": "2026-12-10 12:00:00"},
				}
				if extraMovie {
					items = append(items, map[string]any{
						"fileId": 102, "filename": "FilmB.mkv", "type": 0, "size": 4096000, "trashed": 0, "updateAt": "2026-12-11 12:00:00",
					})
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 0,
					"data": map[string]any{
						"lastFileId": -1,
						"fileList":   items,
					},
				})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"lastFileId": -1, "fileList": []any{}}})
			}

		case "/api/v1/file/download_info":
			n := dlCalls.Add(1)
			if n == 1 {
				// Simulate expired token to verify transparent refresh & retry.
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if r.Header.Get("Authorization") != "Bearer tok-v2" {
				t.Fatalf("expected refreshed token tok-v2, got %q", r.Header.Get("Authorization"))
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"downloadUrl": "https://cdn.123pan.com/dl/FilmA.mkv?t=1999999999",
				},
			})

		default:
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
	}))
	defer srv.Close()

	p := newPan123Plugin()
	p.backendFactory = func(clientID, clientSecret string) (pan123Backend, error) {
		return &httpPan123Backend{
			httpCli:      srv.Client(),
			baseURL:      srv.URL,
			clientID:     clientID,
			clientSecret: clientSecret,
			nowFunc:      time.Now,
		}, nil
	}

	cli := pluginv2.StartTestPlugin(t, pan123Manifest(), p)
	ctx := context.Background()

	if _, err := cli.Handshake(ctx, pluginv2.HandshakeRequest{
		CoreVersion:     "test",
		ContractVersion: pluginv2.ContractVersion,
		Config: map[string]string{
			"client_id":     "cid-1",
			"client_secret": "sec-1",
			"root_path":     "/Movies",
			"mode":          "proxy",
		},
	}); err != nil {
		t.Fatalf("Handshake failed: %v", err)
	}

	h, err := cli.Health(ctx)
	if err != nil || !h.Healthy || h.Message != "ready" {
		t.Fatalf("expected ready, got %+v err=%v", h, err)
	}

	listed, err := cli.ListDir(ctx, pluginv2.ListDirRequest{Path: "/"})
	if err != nil {
		t.Fatalf("ListDir failed: %v", err)
	}
	if len(listed.Entries) != 1 || listed.Entries[0].Name != "FilmA.mkv" || listed.Entries[0].RemoteRef != "101" {
		t.Fatalf("unexpected entries: %+v", listed.Entries)
	}
	if listed.ChangeCursor == "" {
		t.Fatal("expected non-empty ChangeCursor")
	}

	extraMovie = true
	wc, err := cli.WatchChanges(ctx, pluginv2.WatchChangesRequest{RootPath: "/", Cursor: listed.ChangeCursor})
	if err != nil {
		t.Fatalf("WatchChanges failed: %v", err)
	}
	if len(wc.Changes) != 1 || wc.Changes[0].Op != pluginv2.ChangeOpUpsert || wc.Changes[0].RemoteRef != "102" {
		t.Fatalf("unexpected watch changes: %+v", wc.Changes)
	}

	stream, err := cli.ResolveStream(ctx, pluginv2.ResolveStreamRequest{RemoteRef: "101"})
	if err != nil {
		t.Fatalf("ResolveStream failed: %v", err)
	}
	if stream.DeliveryMode != pluginv2.DeliveryModeProxy || stream.URL == "" || tokenCalls.Load() != 2 {
		t.Fatalf("unexpected stream=%+v tokenCalls=%d", stream, tokenCalls.Load())
	}
	_ = listCalls.Load()
}
