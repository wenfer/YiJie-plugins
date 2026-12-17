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

func TestGuangYaManifestAndUnauthHealth(t *testing.T) {
	m := guangyaManifest()
	if err := pluginv2.ValidateManifest(m); err != nil {
		t.Fatalf("ValidateManifest failed: %v", err)
	}

	cli := pluginv2.StartTestPlugin(t, m, newGuangYaPlugin())
	ctx := context.Background()

	if _, err := cli.Handshake(ctx, pluginv2.HandshakeRequest{
		CoreVersion:     "test",
		ContractVersion: pluginv2.ContractVersion,
	}); err != nil {
		t.Fatalf("Handshake failed: %v", err)
	}

	h, err := cli.Health(ctx)
	if err != nil || !h.Healthy || h.Message != "awaiting_auth" {
		t.Fatalf("expected awaiting_auth, got %+v err=%v", h, err)
	}
}

func TestGuangYaStorageAndOfflineFlows(t *testing.T) {
	var tokenRefreshCount atomic.Int32
	var activeAccess = "gy-acc-1"
	var extraFile atomic.Bool
	var pollStep atomic.Int32
	var deletedTasks atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/auth/token":
			n := tokenRefreshCount.Add(1)
			if r.Header.Get("X-Client-Id") == "" || r.Header.Get("X-Device-Id") == "" {
				t.Fatalf("missing account headers: %+v", r.Header)
			}
			if n > 1 {
				activeAccess = "gy-acc-2"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  activeAccess,
				"refresh_token": "gy-ref-2",
				"expires_in":    7200,
			})

		case "/v1/user/me":
			if r.Header.Get("Authorization") != "Bearer "+activeAccess {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"sub": "user-123"})

		case "/userres/v1/file/get_file_list":
			var req struct {
				ParentID string `json:"parentId"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			switch req.ParentID {
			case "":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 200, "msg": "success",
					"data": map[string]any{
						"total": 2,
						"list": []map[string]any{
							{"fileId": "1001", "fileName": "Series", "resType": 2},
							{"fileId": "1002", "fileName": "Offline", "resType": 2},
						},
					},
				})
			case "1001":
				items := []map[string]any{
					{"fileId": "2001", "fileName": "Ep01.mkv", "fileSize": 1000000, "resType": 1, "utime": 1700000000},
				}
				if extraFile.Load() {
					items = append(items, map[string]any{
						"fileId": "2002", "fileName": "Ep02.mkv", "fileSize": 1000000, "resType": 1, "utime": 1700000100,
					})
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 200, "msg": "success",
					"data": map[string]any{"total": len(items), "list": items},
				})
			case "3000":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 200, "msg": "success",
					"data": map[string]any{
						"total": 2,
						"list": []map[string]any{
							{"fileId": "3001", "fileName": "Feature.mkv", "fileSize": 500000000, "resType": 1},
							{"fileId": "3002", "fileName": "trailer.mp4", "fileSize": 1000000, "resType": 1},
						},
					},
				})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "msg": "success", "data": map[string]any{"total": 0, "list": []any{}}})
			}

		case "/nd.bizuserres.s/v1/get_res_download_url":
			if r.Header.Get("Authorization") != "Bearer gy-acc-2" {
				// First call triggers refresh on 401.
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 200, "msg": "success",
				"data": map[string]any{
					"signedURL": "https://cdn.guangyapan.com/dl/Ep01.mkv?Expires=1999999999",
				},
			})

		case "/cloudcollection/v1/resolve_res":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 200, "msg": "success",
				"data": map[string]any{
					"url": "magnet:?xt=urn:btih:abc",
					"btResInfo": map[string]any{
						"fileName": "FeaturePack",
						"subfiles": []map[string]any{{"fileIndex": 0}},
					},
				},
			})

		case "/cloudcollection/v1/create_task":
			var req map[string]any
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req["parentId"] != "1002" {
				t.Fatalf("expected parentId=1002, got %v", req["parentId"])
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 200, "msg": "success",
				"data": map[string]any{"taskId": "gy-task-1"},
			})

		case "/cloudcollection/v1/list_task":
			if pollStep.Add(1) == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 200, "msg": "success",
					"data": map[string]any{
						"list": []map[string]any{
							{"taskId": "gy-task-1", "fileName": "FeaturePack", "status": 1, "progress": 60},
						},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 200, "msg": "success",
				"data": map[string]any{
					"list": []map[string]any{
						{"taskId": "gy-task-1", "fileName": "FeaturePack", "status": 2, "progress": 100, "fileId": "3000", "isDir": true},
					},
				},
			})

		case "/cloudcollection/v2/delete_task":
			deletedTasks.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "msg": "success"})

		default:
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
	}))
	defer srv.Close()

	p := newGuangYaPlugin()
	p.backendFactory = func(refreshToken, accessToken, clientID string) (guangyaBackend, error) {
		cid := clientID
		if cid == "" {
			cid = defaultGuangYaClientID
		}
		return &httpGuangYaBackend{
			httpCli:        srv.Client(),
			accountBaseURL: srv.URL,
			apiBaseURL:     srv.URL,
			clientID:       cid,
			deviceID:       "0123456789abcdef0123456789abcdef",
			nowFunc:        time.Now,
			refreshToken:   refreshToken,
			accessToken:    accessToken,
			tokenExpiry:    time.Now().Add(time.Hour),
		}, nil
	}

	cli := pluginv2.StartTestPlugin(t, guangyaManifest(), p)
	ctx := context.Background()

	if _, err := cli.Handshake(ctx, pluginv2.HandshakeRequest{
		CoreVersion:     "test",
		ContractVersion: pluginv2.ContractVersion,
		Config: map[string]string{
			"refresh_token": "gy-ref-1",
			"root_path":     "/Series",
			"offline_dir":   "/Offline",
			"mode":          "redirect",
		},
	}); err != nil {
		t.Fatalf("Handshake failed: %v", err)
	}

	h, err := cli.Health(ctx)
	if err != nil || !h.Healthy || h.Message != "ready" {
		t.Fatalf("expected ready, got %+v err=%v", h, err)
	}

	listed, err := cli.ListDir(ctx, pluginv2.ListDirRequest{Path: "/"})
	if err != nil || len(listed.Entries) != 1 || listed.Entries[0].RemoteRef != "2001" {
		t.Fatalf("unexpected ListDir: %+v err=%v", listed, err)
	}

	extraFile.Store(true)
	wc, err := cli.WatchChanges(ctx, pluginv2.WatchChangesRequest{RootPath: "/", Cursor: listed.ChangeCursor})
	if err != nil || len(wc.Changes) != 1 || wc.Changes[0].RemoteRef != "2002" {
		t.Fatalf("unexpected WatchChanges: %+v err=%v", wc, err)
	}

	st, err := cli.ResolveStream(ctx, pluginv2.ResolveStreamRequest{RemoteRef: "2001"})
	if err != nil || st.DeliveryMode != pluginv2.DeliveryModeRedirect || tokenRefreshCount.Load() != 2 {
		t.Fatalf("unexpected ResolveStream=%+v refreshCount=%d err=%v", st, tokenRefreshCount.Load(), err)
	}

	sub, err := cli.SubmitTransfer(ctx, pluginv2.SubmitTransferRequest{
		WorkID:        "w-gy",
		ResourceToken: "magnet:?xt=urn:btih:abc",
	})
	if err != nil || sub.TransferID != "gy-task-1" {
		t.Fatalf("unexpected SubmitTransfer: %+v err=%v", sub, err)
	}

	stRun, err := cli.GetTransferStatus(ctx, pluginv2.GetTransferStatusRequest{TransferID: "gy-task-1"})
	if err != nil || stRun.State != pluginv2.TransferStateRunning || stRun.ProgressPct != 60 {
		t.Fatalf("unexpected running status: %+v err=%v", stRun, err)
	}

	stDone, err := cli.GetTransferStatus(ctx, pluginv2.GetTransferStatusRequest{TransferID: "gy-task-1"})
	if err != nil || stDone.State != pluginv2.TransferStateCompleted || len(stDone.Artifacts) != 1 || stDone.Artifacts[0].RemoteRef != "3001" {
		t.Fatalf("unexpected completed status: %+v err=%v", stDone, err)
	}

	can, err := cli.CancelTransfer(ctx, pluginv2.CancelTransferRequest{TransferID: "gy-task-1"})
	if err != nil || !can.Canceled || deletedTasks.Load() != 1 {
		t.Fatalf("unexpected CancelTransfer: %+v err=%v", can, err)
	}
}
