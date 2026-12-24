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

	"github.com/wenfer/YiJie-plugins/sdk/pluginv2"
)

func TestAlipanManifestAndHealthStates(t *testing.T) {
	m := alipanManifest()
	if err := pluginv2.ValidateManifest(m); err != nil {
		t.Fatalf("ValidateManifest failed: %v", err)
	}

	p := newAlipanPlugin()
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

	if _, err := cli.Handshake(ctx, pluginv2.HandshakeRequest{
		CoreVersion:     "test",
		ContractVersion: pluginv2.ContractVersion,
		Config: map[string]string{
			"client_id":     "cid",
			"client_secret": "csec",
		},
	}); err != nil {
		t.Fatalf("Handshake failed: %v", err)
	}

	h2, err := cli.Health(ctx)
	if err != nil || !h2.Healthy || h2.Message != "awaiting_auth" {
		t.Fatalf("expected awaiting_auth, got %+v err=%v", h2, err)
	}
}

func TestAlipanQRAuthAndStorageFlows(t *testing.T) {
	var pollStep atomic.Int32
	var usedDriveID string
	var listExtra atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/oauth/authorize/qrcode":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"qrCodeUrl": "https://openapi.alipan.com/oauth/authorize?sid=sid-1",
				"sid":       "sid-1",
			})

		case "/oauth/qrcode/sid-1/status":
			step := pollStep.Add(1)
			switch step {
			case 1:
				_ = json.NewEncoder(w).Encode(map[string]any{"status": "WaitLogin"})
			case 2:
				_ = json.NewEncoder(w).Encode(map[string]any{"status": "ScanSuccess"})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"status": "LoginSuccess", "authCode": "code-xyz"})
			}

		case "/oauth/access_token":
			var req map[string]any
			_ = json.NewDecoder(r.Body).Decode(&req)
			switch req["grant_type"] {
			case "authorization_code":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"access_token":  "acc-1",
					"refresh_token": "ref-1",
					"expires_in":    7200,
				})
			case "refresh_token":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"access_token":  "acc-2",
					"refresh_token": "ref-2",
					"expires_in":    7200,
				})
			default:
				t.Fatalf("unexpected grant_type: %v", req["grant_type"])
			}

		case "/custom-oauth":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "acc-custom",
				"refresh_token": "ref-custom",
				"expires_in":    7200,
			})

		case "/adrive/v1.0/user/getDriveInfo":
			if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"user_id":           "u1",
				"resource_drive_id": "drv-res",
				"backup_drive_id":   "drv-bak",
				"default_drive_id":  "drv-bak",
			})

		case "/adrive/v1.0/openFile/list":
			var req struct {
				DriveID      string `json:"drive_id"`
				ParentFileID string `json:"parent_file_id"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			usedDriveID = req.DriveID
			if req.ParentFileID == "root" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"items": []map[string]any{
						{"file_id": "f-movies", "name": "Movies", "type": "folder"},
					},
				})
				return
			}
			items := []map[string]any{
				{"file_id": "f-1", "name": "Dune.mkv", "type": "file", "size": 500000, "updated_at": "2026-12-12T10:00:00Z"},
			}
			if listExtra.Load() {
				items = append(items, map[string]any{
					"file_id": "f-2", "name": "Dune2.mkv", "type": "file", "size": 600000, "updated_at": "2026-12-13T10:00:00Z",
				})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": items})

		case "/adrive/v1.0/openFile/getDownloadUrl":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"url":        "https://cdn.alipan.com/file/Dune.mkv?x-oss-expires=1999999999",
				"expiration": "2030-01-01T00:00:00Z",
				"size":       500000,
			})

		case "/adrive/v1.0/openFile/getVideoPreviewPlayInfo":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"video_preview_play_info": map[string]any{
					"live_transcoding_task_list": []map[string]any{
						{"template_id": "SD", "status": "finished", "url": "https://cdn.alipan.com/sd.m3u8"},
						{"template_id": "FHD", "status": "finished", "url": "https://cdn.alipan.com/fhd.m3u8"},
						{"template_id": "QHD", "status": "running", "url": "https://cdn.alipan.com/qhd.m3u8"},
					},
				},
			})

		default:
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
	}))
	defer srv.Close()

	p := newAlipanPlugin()
	p.backendFactory = func(clientID, clientSecret, oauthTokenURL, refreshToken string) (alipanBackend, error) {
		return &httpAlipanBackend{
			httpCli:       srv.Client(),
			baseURL:       srv.URL,
			clientID:      clientID,
			clientSecret:  clientSecret,
			oauthTokenURL: oauthTokenURL,
			nowFunc:       time.Now,
			refreshToken:  refreshToken,
		}, nil
	}

	cli := pluginv2.StartTestPlugin(t, alipanManifest(), p)
	ctx := context.Background()

	if _, err := cli.Handshake(ctx, pluginv2.HandshakeRequest{
		CoreVersion:     "test",
		ContractVersion: pluginv2.ContractVersion,
		Config: map[string]string{
			"client_id":     "cid-1",
			"client_secret": "sec-1",
			"drive_type":    "resource",
			"root_path":     "/Movies",
			"mode":          "redirect",
		},
	}); err != nil {
		t.Fatalf("Handshake failed: %v", err)
	}

	qrStart, err := cli.QRAuthStart(ctx, pluginv2.QRAuthStartRequest{})
	if err != nil || qrStart.SessionID != "sid-1" || qrStart.QRCodeImage == "" {
		t.Fatalf("QRAuthStart unexpected: %+v err=%v", qrStart, err)
	}

	p1, err := cli.QRAuthPoll(ctx, pluginv2.QRAuthPollRequest{SessionID: "sid-1"})
	if err != nil || p1.State != pluginv2.QRAuthStateWaiting {
		t.Fatalf("expected waiting, got %+v err=%v", p1, err)
	}
	p2, err := cli.QRAuthPoll(ctx, pluginv2.QRAuthPollRequest{SessionID: "sid-1"})
	if err != nil || p2.State != pluginv2.QRAuthStateScanned {
		t.Fatalf("expected scanned, got %+v err=%v", p2, err)
	}
	p3, err := cli.QRAuthPoll(ctx, pluginv2.QRAuthPollRequest{SessionID: "sid-1"})
	if err != nil || p3.State != pluginv2.QRAuthStateConfirmed || p3.ConfigUpdates["refresh_token"] != "ref-1" {
		t.Fatalf("expected confirmed, got %+v err=%v", p3, err)
	}

	listed, err := cli.ListDir(ctx, pluginv2.ListDirRequest{Path: "/"})
	if err != nil || len(listed.Entries) != 1 || usedDriveID != "drv-res" {
		t.Fatalf("unexpected ListDir: %+v usedDriveID=%s err=%v", listed, usedDriveID, err)
	}

	listExtra.Store(true)
	wc, err := cli.WatchChanges(ctx, pluginv2.WatchChangesRequest{RootPath: "/", Cursor: listed.ChangeCursor})
	if err != nil || len(wc.Changes) != 1 || wc.Changes[0].RemoteRef != "f-2" {
		t.Fatalf("unexpected WatchChanges: %+v err=%v", wc, err)
	}

	stOrig, err := cli.ResolveStream(ctx, pluginv2.ResolveStreamRequest{RemoteRef: "f-1"})
	if err != nil || stOrig.DeliveryMode != pluginv2.DeliveryModeRedirect || stOrig.StreamKind != pluginv2.StreamKindOriginal {
		t.Fatalf("unexpected redirect stream: %+v err=%v", stOrig, err)
	}

	stTrans, err := cli.ResolveStream(ctx, pluginv2.ResolveStreamRequest{RemoteRef: "f-1", PreferredMode: pluginv2.StreamKindTranscoded})
	if err != nil || stTrans.URL != "https://cdn.alipan.com/fhd.m3u8" || stTrans.StreamKind != pluginv2.StreamKindTranscoded || stTrans.DeliveryMode != pluginv2.DeliveryModeProxy {
		t.Fatalf("unexpected transcoded stream: %+v err=%v", stTrans, err)
	}

	// Verify oauth_token_url + backup drive_type path.
	if _, err := cli.Handshake(ctx, pluginv2.HandshakeRequest{
		CoreVersion:     "test",
		ContractVersion: pluginv2.ContractVersion,
		Config: map[string]string{
			"refresh_token":   "ref-ext",
			"oauth_token_url": srv.URL + "/custom-oauth",
			"drive_type":      "backup",
			"mode":            "proxy",
		},
	}); err != nil {
		t.Fatalf("custom oauth Handshake failed: %v", err)
	}
	listedBak, err := cli.ListDir(ctx, pluginv2.ListDirRequest{Path: "/"})
	if err != nil || len(listedBak.Entries) != 1 || usedDriveID != "drv-bak" {
		t.Fatalf("unexpected backup drive ListDir: %+v usedDriveID=%s err=%v", listedBak, usedDriveID, err)
	}

	// Verify Chinese drive_type & mode labels.
	if _, err := cli.Handshake(ctx, pluginv2.HandshakeRequest{
		CoreVersion:     "test",
		ContractVersion: pluginv2.ContractVersion,
		Config: map[string]string{
			"refresh_token":   "ref-ext",
			"oauth_token_url": srv.URL + "/custom-oauth",
			"drive_type":      "备份盘",
			"mode":            pluginv2.PlaybackModeLabelProxy,
		},
	}); err != nil {
		t.Fatalf("Chinese config Handshake failed: %v", err)
	}
	listedBakCN, err := cli.ListDir(ctx, pluginv2.ListDirRequest{Path: "/"})
	if err != nil || len(listedBakCN.Entries) != 1 || usedDriveID != "drv-bak" {
		t.Fatalf("unexpected Chinese backup drive ListDir: %+v usedDriveID=%s err=%v", listedBakCN, usedDriveID, err)
	}
}
