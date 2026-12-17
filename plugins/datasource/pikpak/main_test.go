package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/wenfer/YiJie-plugins/sdk/pluginv2"
)

func TestPikPakManifestAndUnauthHealth(t *testing.T) {
	m := pikpakManifest()
	if err := pluginv2.ValidateManifest(m); err != nil {
		t.Fatalf("ValidateManifest failed: %v", err)
	}

	cli := pluginv2.StartTestPlugin(t, m, newPikPakPlugin())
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

func TestPikPakCaptchaErrorInstructsRefreshToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error":             "captcha_invalid",
			"error_code":        9,
			"error_description": "verification required",
		})
	}))
	defer srv.Close()

	p := newPikPakPlugin()
	p.backendFactory = func(refreshToken, username, password string) (pikpakBackend, error) {
		return &httpPikPakBackend{
			httpCli:      srv.Client(),
			authBaseURL:  srv.URL,
			driveBaseURL: srv.URL,
			clientID:     pikpakWebClientID,
			clientSecret: pikpakWebClientSecret,
			refreshToken: refreshToken,
			username:     username,
			password:     password,
			nowFunc:      time.Now,
		}, nil
	}

	cli := pluginv2.StartTestPlugin(t, pikpakManifest(), p)
	ctx := context.Background()
	if _, err := cli.Handshake(ctx, pluginv2.HandshakeRequest{
		CoreVersion:     "test",
		ContractVersion: pluginv2.ContractVersion,
		Config: map[string]string{
			"username": "u@example.com",
			"password": "pw",
		},
	}); err != nil {
		t.Fatalf("Handshake failed: %v", err)
	}

	_, err := cli.ListDir(ctx, pluginv2.ListDirRequest{Path: "/"})
	if status.Code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), "refresh_token") {
		t.Fatalf("expected FailedPrecondition instructing refresh_token, got %v", err)
	}
}

func TestPikPakStorageAndOfflineTransferFlows(t *testing.T) {
	var extraFile atomic.Bool
	var taskPhase atomic.Int32
	var taskCanceled atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/v1/auth/token":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "pk-acc-1",
				"refresh_token": "pk-ref-2",
				"expires_in":    7200,
			})

		case r.URL.Path == "/drive/v1/files" && r.Method == http.MethodGet:
			parentID := r.URL.Query().Get("parent_id")
			switch parentID {
			case "":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"files": []map[string]any{
						{"id": "dir-media", "kind": "drive#folder", "name": "Media"},
						{"id": "dir-dl", "kind": "drive#folder", "name": "Downloads"},
					},
				})
			case "dir-media":
				items := []map[string]any{
					{"id": "file-1", "kind": "drive#file", "name": "Show.S01E01.mkv", "size": "104857600", "modified_time": "2026-12-10T10:00:00Z"},
				}
				if extraFile.Load() {
					items = append(items, map[string]any{
						"id": "file-2", "kind": "drive#file", "name": "Show.S01E02.mkv", "size": "104857600", "modified_time": "2026-12-11T10:00:00Z",
					})
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"files": items})
			case "dir-pack":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"files": []map[string]any{
						{"id": "v-1", "kind": "drive#file", "name": "Movie.2026.mkv", "size": "2147483648"},
						{"id": "v-sample", "kind": "drive#file", "name": "sample.mkv", "size": "1048576"},
					},
				})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"files": []any{}})
			}

		case r.URL.Path == "/drive/v1/files" && r.Method == http.MethodPost:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["upload_type"] != "UPLOAD_TYPE_URL" || body["parent_id"] != "dir-dl" {
				t.Fatalf("unexpected offline create payload: %+v", body)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"task": map[string]any{
					"id":       "task-100",
					"phase":    "PHASE_TYPE_PENDING",
					"progress": 0,
				},
			})

		case r.URL.Path == "/drive/v1/files/file-1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":               "file-1",
				"kind":             "drive#file",
				"name":             "Show.S01E01.mkv",
				"size":             "104857600",
				"web_content_link": "https://dl.mypikpak.com/Show.S01E01.mkv?Expires=1999999999",
				"medias": []map[string]any{
					{"link": map[string]string{"url": "https://dl.mypikpak.com/trans.m3u8"}, "mime_type": "application/vnd.apple.mpegurl", "is_default": true},
				},
			})

		case r.URL.Path == "/drive/v1/files/dir-pack":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":   "dir-pack",
				"kind": "drive#folder",
				"name": "Movie.2026",
			})

		case r.URL.Path == "/drive/v1/tasks/task-100" && r.Method == http.MethodGet:
			if taskPhase.Add(1) == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id":       "task-100",
					"phase":    "PHASE_TYPE_RUNNING",
					"progress": 45,
					"message":  "downloading",
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":        "task-100",
				"phase":     "PHASE_TYPE_COMPLETE",
				"progress":  100,
				"file_id":   "dir-pack",
				"file_name": "Movie.2026",
			})

		case r.URL.Path == "/drive/v1/tasks/task-100" && r.Method == http.MethodDelete:
			taskCanceled.Store(true)
			w.WriteHeader(http.StatusNoContent)

		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()

	p := newPikPakPlugin()
	p.backendFactory = func(refreshToken, username, password string) (pikpakBackend, error) {
		return &httpPikPakBackend{
			httpCli:      srv.Client(),
			authBaseURL:  srv.URL,
			driveBaseURL: srv.URL,
			clientID:     pikpakWebClientID,
			clientSecret: pikpakWebClientSecret,
			refreshToken: refreshToken,
			username:     username,
			password:     password,
			nowFunc:      time.Now,
		}, nil
	}

	cli := pluginv2.StartTestPlugin(t, pikpakManifest(), p)
	ctx := context.Background()

	if _, err := cli.Handshake(ctx, pluginv2.HandshakeRequest{
		CoreVersion:     "test",
		ContractVersion: pluginv2.ContractVersion,
		Config: map[string]string{
			"refresh_token": "pk-ref-1",
			"root_path":     "/Media",
			"offline_dir":   "/Downloads",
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
	if err != nil || len(listed.Entries) != 1 || listed.Entries[0].RemoteRef != "file-1" {
		t.Fatalf("unexpected ListDir: %+v err=%v", listed, err)
	}

	extraFile.Store(true)
	wc, err := cli.WatchChanges(ctx, pluginv2.WatchChangesRequest{RootPath: "/", Cursor: listed.ChangeCursor})
	if err != nil || len(wc.Changes) != 1 || wc.Changes[0].RemoteRef != "file-2" {
		t.Fatalf("unexpected WatchChanges: %+v err=%v", wc, err)
	}

	orig, err := cli.ResolveStream(ctx, pluginv2.ResolveStreamRequest{RemoteRef: "file-1"})
	if err != nil || orig.DeliveryMode != pluginv2.DeliveryModeRedirect || orig.StreamKind != pluginv2.StreamKindOriginal {
		t.Fatalf("unexpected redirect stream: %+v err=%v", orig, err)
	}
	trans, err := cli.ResolveStream(ctx, pluginv2.ResolveStreamRequest{RemoteRef: "file-1", PreferredMode: pluginv2.StreamKindTranscoded})
	if err != nil || trans.StreamKind != pluginv2.StreamKindTranscoded || trans.DeliveryMode != pluginv2.DeliveryModeProxy {
		t.Fatalf("unexpected transcoded stream: %+v err=%v", trans, err)
	}

	sub, err := cli.SubmitTransfer(ctx, pluginv2.SubmitTransferRequest{
		WorkID:        "w-1",
		ResourceToken: "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
	})
	if err != nil || sub.TransferID != "task-100" || sub.State != pluginv2.TransferStateQueued {
		t.Fatalf("unexpected SubmitTransfer: %+v err=%v", sub, err)
	}

	stRun, err := cli.GetTransferStatus(ctx, pluginv2.GetTransferStatusRequest{TransferID: "task-100"})
	if err != nil || stRun.State != pluginv2.TransferStateRunning || stRun.ProgressPct != 45 {
		t.Fatalf("unexpected running status: %+v err=%v", stRun, err)
	}

	stDone, err := cli.GetTransferStatus(ctx, pluginv2.GetTransferStatusRequest{TransferID: "task-100"})
	if err != nil || stDone.State != pluginv2.TransferStateCompleted || stDone.StorageKind != pluginv2.StorageKindVirtual || len(stDone.Artifacts) != 1 || stDone.Artifacts[0].RemoteRef != "v-1" {
		t.Fatalf("unexpected completed status: %+v err=%v", stDone, err)
	}

	can, err := cli.CancelTransfer(ctx, pluginv2.CancelTransferRequest{TransferID: "task-100"})
	if err != nil || !can.Canceled || !taskCanceled.Load() {
		t.Fatalf("unexpected CancelTransfer: %+v err=%v", can, err)
	}
}
