package main

import (
	"context"
	"crypto/md5"
	"encoding/binary"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"

	"github.com/wenfer/YiJie-plugins/internal/grpcweb"
	"github.com/wenfer/YiJie-plugins/sdk/pluginv2"
)

func writeGRPCWebOK(w http.ResponseWriter, msg []byte) {
	w.Header().Set("Content-Type", "application/grpc-web+proto")
	_, _ = w.Write(grpcweb.Frame(msg))
	trailer := "grpc-status: 0\r\n"
	tf := make([]byte, 5+len(trailer))
	tf[0] = 0x80
	binary.BigEndian.PutUint32(tf[1:5], uint32(len(trailer)))
	copy(tf[5:], trailer)
	_, _ = w.Write(tf)
}

func writeGRPCWebErr(w http.ResponseWriter, code int, message string) {
	w.Header().Set("Content-Type", "application/grpc-web+proto")
	w.Header().Set("Grpc-Status", string(rune('0'+code)))
	if code >= 10 {
		w.Header().Set("Grpc-Status", "16")
	}
	w.Header().Set("Grpc-Message", message)
	w.WriteHeader(http.StatusOK)
}

func verifyHalalSign(t *testing.T, r *http.Request, appSecret string) {
	t.Helper()
	ts := r.Header.Get("timestamp")
	appID := r.Header.Get("appid")
	appVer := r.Header.Get("appversion")
	auth := r.Header.Get("authorization")
	gotSign := r.Header.Get("sign")
	raw := r.URL.Path + ts + appID + appVer + auth + appSecret
	sum := md5.Sum([]byte(raw))
	wantSign := hex.EncodeToString(sum[:])
	if gotSign != wantSign {
		t.Fatalf("signature mismatch on %s: got=%s want=%s", r.URL.Path, gotSign, wantSign)
	}
}

func encodeHalalFile(f halalFile) []byte {
	var b []byte
	b = appendStringField(b, 1, f.Identity)
	b = appendStringField(b, 3, f.Parent)
	b = appendStringField(b, 4, f.Name)
	b = appendStringField(b, 5, f.Path)
	b = appendStringField(b, 6, f.MimeType)
	b = appendVarintField(b, 7, uint64(f.Size))
	b = appendVarintField(b, 10, uint64(f.UpdateTs))
	b = appendBoolField(b, 12, f.Deleted)
	b = appendBoolField(b, 13, f.IsDir)
	b = appendBoolField(b, 18, f.Trashed)
	return b
}

func encodeHalalTask(task halalOfflineTask) []byte {
	var b []byte
	b = appendStringField(b, 1, task.Identity)
	b = appendVarintField(b, 3, uint64(task.Status))
	b = appendStringField(b, 6, task.File)
	b = appendStringField(b, 8, task.URL)
	b = appendVarintField(b, 9, uint64(task.Size))
	b = appendStringField(b, 10, task.Name)
	b = appendVarintField(b, 12, uint64(task.Code))
	b = appendStringField(b, 13, task.Message)
	b = appendVarintField(b, 16, uint64(task.Progress))
	b = appendStringField(b, 20, task.SavePath)
	b = appendStringField(b, 23, task.SaveIdentity)
	return b
}

func TestHalalManifestAndUnauthHealth(t *testing.T) {
	m := halalcloudManifest()
	if err := pluginv2.ValidateManifest(m); err != nil {
		t.Fatalf("ValidateManifest failed: %v", err)
	}

	cli := pluginv2.StartTestPlugin(t, m, newHalalPlugin())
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

func TestHalalGRPCWebEndToEnd(t *testing.T) {
	var refreshCount atomic.Int32
	var activeAcc = "hl-acc-1"
	var pollStep atomic.Int32
	var extraFile atomic.Bool
	var offlinePoll atomic.Int32
	var deletedCount atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		verifyHalalSign(t, r, defaultHalalAppSecret)
		body, _ := io.ReadAll(r.Body)
		msgs, _, err := grpcweb.ParseFrames(body)
		if err != nil || len(msgs) != 1 {
			t.Fatalf("invalid grpcweb request on %s: %v", r.URL.Path, err)
		}
		reqMsg := msgs[0]

		switch r.URL.Path {
		case "/v6.services.pub.PubUser/CreateAuthToken":
			var resp []byte
			resp = appendStringField(resp, 1, "https://drive.2dland.cn/oauth?state=st-1")
			resp = appendStringField(resp, 9, "st-1")
			writeGRPCWebOK(w, resp)

		case "/v6.services.pub.PubUser/CheckAuthStatus":
			step := pollStep.Add(1)
			if step == 1 {
				var resp []byte
				resp = appendVarintField(resp, 3, 2) // scanned
				resp = appendStringField(resp, 4, "scanned")
				writeGRPCWebOK(w, resp)
				return
			}
			var tok []byte
			tok = appendStringField(tok, 5, activeAcc)
			tok = appendStringField(tok, 6, "hl-ref-1")
			tok = appendVarintField(tok, 8, uint64(time.Now().Add(time.Hour).UnixMilli()))
			login := appendBytesField(nil, 1, tok)
			var resp []byte
			resp = appendBytesField(resp, 1, login)
			resp = appendVarintField(resp, 3, 1)
			writeGRPCWebOK(w, resp)

		case "/v6.services.pub.PubUser/Refresh":
			n := refreshCount.Add(1)
			if n > 1 {
				activeAcc = "hl-acc-2"
			}
			var tok []byte
			tok = appendStringField(tok, 5, activeAcc)
			tok = appendStringField(tok, 6, "hl-ref-2")
			tok = appendVarintField(tok, 8, uint64(time.Now().Add(time.Hour).UnixMilli()))
			writeGRPCWebOK(w, tok)

		case "/v6.services.pub.PubUser/Get":
			if r.Header.Get("authorization") != "Bearer "+activeAcc {
				writeGRPCWebErr(w, 16, "invalid accesstoken")
				return
			}
			var u []byte
			u = appendStringField(u, 1, "u-1")
			u = appendStringField(u, 7, "alice")
			writeGRPCWebOK(w, u)

		case "/v6.services.pub.PubUserFile/List":
			if r.Header.Get("authorization") != "Bearer "+activeAcc {
				writeGRPCWebErr(w, 16, "invalid accesstoken")
				return
			}
			// Extract parent.path (field 1 -> field 5).
			var dirPath string
			for b := reqMsg; len(b) > 0; {
				num, typ, _, data, n, _ := consumeField(b)
				b = b[n:]
				if num == 1 && typ == protowire.BytesType {
					dirPath = decodeHalalFile(data).Path
				}
			}

			var resp []byte
			switch dirPath {
			case "/Media":
				resp = appendBytesField(resp, 1, encodeHalalFile(halalFile{
					Identity: "id-1", Name: "Show.mkv", Path: "/Media/Show.mkv", Size: 2048000, UpdateTs: 1700000000000,
				}))
				resp = appendBytesField(resp, 1, encodeHalalFile(halalFile{
					Identity: "id-del", Name: "Deleted.mkv", Path: "/Media/Deleted.mkv", Size: 100, Trashed: true,
				}))
				if extraFile.Load() {
					resp = appendBytesField(resp, 1, encodeHalalFile(halalFile{
						Identity: "id-2", Name: "Show2.mkv", Path: "/Media/Show2.mkv", Size: 3048000, UpdateTs: 1700000100000,
					}))
				}
			case "/Offline":
				resp = appendBytesField(resp, 1, encodeHalalFile(halalFile{
					Identity: "dir-pack", Name: "AnimePack", Path: "/Offline/AnimePack", IsDir: true,
				}))
			case "/Offline/AnimePack":
				resp = appendBytesField(resp, 1, encodeHalalFile(halalFile{
					Identity: "vid-1", Name: "EP01.mkv", Path: "/Offline/AnimePack/EP01.mkv", Size: 500000000,
				}))
				resp = appendBytesField(resp, 1, encodeHalalFile(halalFile{
					Identity: "vid-sample", Name: "sample.mkv", Path: "/Offline/AnimePack/sample.mkv", Size: 1000000,
				}))
			}
			writeGRPCWebOK(w, resp)

		case "/v6.services.pub.PubUserFile/GetDirectDownloadAddress":
			if r.Header.Get("authorization") != "Bearer hl-acc-2" {
				// Trigger token refresh on 16.
				writeGRPCWebErr(w, 16, "invalid accesstoken")
				return
			}
			var resp []byte
			resp = appendStringField(resp, 1, "https://cdn.2dland.cn/dl/Show.mkv")
			resp = appendVarintField(resp, 2, uint64(time.Now().Add(time.Hour).UnixMilli()))
			resp = appendVarintField(resp, 7, 2048000)
			resp = appendStringField(resp, 9, "Show.mkv")
			writeGRPCWebOK(w, resp)

		case "/v6.services.pub.PubOfflineTask/Add":
			task := halalOfflineTask{
				Identity: "hl-task-1",
				Status:   1,
				Name:     "AnimePack",
				SavePath: "/Offline",
			}
			writeGRPCWebOK(w, encodeHalalTask(task))

		case "/v6.services.pub.PubOfflineTask/List":
			if offlinePoll.Add(1) == 1 {
				task := halalOfflineTask{
					Identity: "hl-task-1",
					Status:   2,
					Progress: 50,
					Name:     "AnimePack",
					SavePath: "/Offline",
				}
				writeGRPCWebOK(w, appendBytesField(nil, 1, encodeHalalTask(task)))
				return
			}
			task := halalOfflineTask{
				Identity:     "hl-task-1",
				Status:       1000,
				Progress:     100,
				Name:         "AnimePack",
				SavePath:     "/Offline",
				SaveIdentity: "dir-pack",
			}
			writeGRPCWebOK(w, appendBytesField(nil, 1, encodeHalalTask(task)))

		case "/v6.services.pub.PubOfflineTask/Delete":
			deletedCount.Add(1)
			writeGRPCWebOK(w, appendVarintField(nil, 1, 1))

		default:
			t.Fatalf("unexpected gRPC-Web method: %s", r.URL.Path)
		}
	}))
	defer srv.Close()

	p := newHalalPlugin()
	p.backendFactory = func(refreshToken, appID, appSecret string) (halalBackend, error) {
		if appID == "" {
			appID = defaultHalalAppID
		}
		if appSecret == "" {
			appSecret = defaultHalalAppSecret
		}
		return &httpHalalBackend{
			httpCli:      srv.Client(),
			baseURL:      srv.URL,
			appID:        appID,
			appVersion:   defaultHalalAppVersion,
			appSecret:    appSecret,
			refreshToken: refreshToken,
			nowFunc:      time.Now,
		}, nil
	}

	cli := pluginv2.StartTestPlugin(t, halalcloudManifest(), p)
	ctx := context.Background()

	if _, err := cli.Handshake(ctx, pluginv2.HandshakeRequest{
		CoreVersion:     "test",
		ContractVersion: pluginv2.ContractVersion,
		Config: map[string]string{
			"root_path":   "/Media",
			"offline_dir": "/Offline",
			"mode":        "redirect",
		},
	}); err != nil {
		t.Fatalf("Handshake failed: %v", err)
	}

	qrStart, err := cli.QRAuthStart(ctx, pluginv2.QRAuthStartRequest{})
	if err != nil || qrStart.SessionID != "st-1" || qrStart.QRCodeImage == "" {
		t.Fatalf("QRAuthStart unexpected: %+v err=%v", qrStart, err)
	}
	p1, err := cli.QRAuthPoll(ctx, pluginv2.QRAuthPollRequest{SessionID: "st-1"})
	if err != nil || p1.State != pluginv2.QRAuthStateScanned {
		t.Fatalf("expected scanned, got %+v err=%v", p1, err)
	}
	p2, err := cli.QRAuthPoll(ctx, pluginv2.QRAuthPollRequest{SessionID: "st-1"})
	if err != nil || p2.State != pluginv2.QRAuthStateConfirmed || p2.ConfigUpdates["refresh_token"] != "hl-ref-1" {
		t.Fatalf("expected confirmed, got %+v err=%v", p2, err)
	}

	h, err := cli.Health(ctx)
	if err != nil || !h.Healthy || h.Message != "ready" {
		t.Fatalf("expected ready, got %+v err=%v", h, err)
	}

	listed, err := cli.ListDir(ctx, pluginv2.ListDirRequest{Path: "/"})
	if err != nil || len(listed.Entries) != 1 || listed.Entries[0].RemoteRef != "id-1" {
		t.Fatalf("unexpected ListDir: %+v err=%v", listed, err)
	}

	extraFile.Store(true)
	wc, err := cli.WatchChanges(ctx, pluginv2.WatchChangesRequest{RootPath: "/", Cursor: listed.ChangeCursor})
	if err != nil || len(wc.Changes) != 1 || wc.Changes[0].RemoteRef != "id-2" {
		t.Fatalf("unexpected WatchChanges: %+v err=%v", wc, err)
	}

	st, err := cli.ResolveStream(ctx, pluginv2.ResolveStreamRequest{RemoteRef: "id-1"})
	if err != nil || st.DeliveryMode != pluginv2.DeliveryModeRedirect || refreshCount.Load() != 2 {
		t.Fatalf("unexpected ResolveStream=%+v refreshCount=%d err=%v", st, refreshCount.Load(), err)
	}

	sub, err := cli.SubmitTransfer(ctx, pluginv2.SubmitTransferRequest{
		WorkID:        "w-hl",
		ResourceToken: "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
	})
	if err != nil || sub.TransferID != "hl-task-1" {
		t.Fatalf("unexpected SubmitTransfer: %+v err=%v", sub, err)
	}

	stRun, err := cli.GetTransferStatus(ctx, pluginv2.GetTransferStatusRequest{TransferID: "hl-task-1"})
	if err != nil || stRun.State != pluginv2.TransferStateRunning || stRun.ProgressPct != 50 {
		t.Fatalf("unexpected running status: %+v err=%v", stRun, err)
	}

	stDone, err := cli.GetTransferStatus(ctx, pluginv2.GetTransferStatusRequest{TransferID: "hl-task-1"})
	if err != nil || stDone.State != pluginv2.TransferStateCompleted || len(stDone.Artifacts) != 1 || stDone.Artifacts[0].RemoteRef != "vid-1" {
		t.Fatalf("unexpected completed status: %+v err=%v", stDone, err)
	}

	can, err := cli.CancelTransfer(ctx, pluginv2.CancelTransferRequest{TransferID: "hl-task-1"})
	if err != nil || !can.Canceled || deletedCount.Load() != 1 {
		t.Fatalf("unexpected CancelTransfer: %+v err=%v", can, err)
	}
}
