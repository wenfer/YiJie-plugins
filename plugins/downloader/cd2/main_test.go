package main

import (
	"context"
	"encoding/binary"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"

	"github.com/wenfer/YiJie-plugins/internal/grpcweb"
	"github.com/wenfer/YiJie-plugins/sdk/pluginv2"
)

func writeCD2GRPCWebOK(w http.ResponseWriter, msgs ...[]byte) {
	w.Header().Set("Content-Type", "application/grpc-web+proto")
	for _, m := range msgs {
		_, _ = w.Write(grpcweb.Frame(m))
	}
	trailer := "grpc-status: 0\r\n"
	tf := make([]byte, 5+len(trailer))
	tf[0] = 0x80
	binary.BigEndian.PutUint32(tf[1:5], uint32(len(trailer)))
	copy(tf[5:], trailer)
	_, _ = w.Write(tf)
}

func writeCD2GRPCWebErr(w http.ResponseWriter, codeStr, message string) {
	w.Header().Set("Content-Type", "application/grpc-web+proto")
	w.Header().Set("Grpc-Status", codeStr)
	w.Header().Set("Grpc-Message", message)
	w.WriteHeader(http.StatusOK)
}

func encodeTestSystemInfo(isLogin, ready bool) []byte {
	var b []byte
	b = appendBoolField(b, 1, isLogin)
	b = appendStringField(b, 2, "admin")
	b = appendBoolField(b, 3, ready)
	return b
}

func encodeTestJWTToken(ok bool, token string) []byte {
	var b []byte
	b = appendBoolField(b, 1, ok)
	b = appendStringField(b, 3, token)
	return b
}

func encodeTestFileOpResult(ok bool, errMsg string) []byte {
	var b []byte
	b = appendBoolField(b, 1, ok)
	b = appendStringField(b, 2, errMsg)
	return b
}

func encodeTestOfflineFile(f cd2OfflineFile) []byte {
	var b []byte
	b = appendStringField(b, 1, f.Name)
	b = protowire.AppendTag(b, 2, protowire.VarintType)
	b = protowire.AppendVarint(b, f.Size)
	b = appendStringField(b, 3, f.URL)
	b = protowire.AppendTag(b, 4, protowire.VarintType)
	b = protowire.AppendVarint(b, uint64(f.Status))
	b = appendStringField(b, 5, f.InfoHash)
	b = protowire.AppendTag(b, 9, protowire.Fixed64Type)
	b = protowire.AppendFixed64(b, math.Float64bits(f.PercentDone))
	return b
}

func encodeTestCloudDriveFile(f cd2File) []byte {
	var b []byte
	b = appendStringField(b, 1, f.ID)
	b = appendStringField(b, 2, f.Name)
	b = appendStringField(b, 3, f.FullPathName)
	b = protowire.AppendTag(b, 4, protowire.VarintType)
	b = protowire.AppendVarint(b, uint64(f.Size))
	b = protowire.AppendTag(b, 5, protowire.VarintType)
	b = protowire.AppendVarint(b, uint64(f.FileType))
	if f.CloudAPI != nil {
		var api []byte
		api = appendStringField(api, 1, f.CloudAPI.Name)
		api = appendStringField(api, 2, f.CloudAPI.UserName)
		b = protowire.AppendTag(b, 9, protowire.BytesType)
		b = protowire.AppendBytes(b, api)
	}
	b = appendBoolField(b, 30, f.IsDirectory)
	return b
}

func TestCD2ManifestAndUnconfiguredHealth(t *testing.T) {
	m := cd2Manifest()
	if err := pluginv2.ValidateManifest(m); err != nil {
		t.Fatalf("ValidateManifest failed: %v", err)
	}

	cli := pluginv2.StartTestPlugin(t, m, newCD2Plugin())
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

func TestCD2TransferGRPCWebEndToEnd(t *testing.T) {
	var tokenCalls atomic.Int32
	var listPoll atomic.Int32
	var removedCalled atomic.Bool

	const magnetHash = "0123456789abcdef0123456789abcdef01234567"
	magnetURL := "magnet:?xt=urn:btih:" + magnetHash

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		msgs, _, err := grpcweb.ParseFrames(body)
		if err != nil || len(msgs) != 1 {
			t.Fatalf("invalid grpcweb frame on %s: %v", r.URL.Path, err)
		}
		reqMsg := msgs[0]

		if r.URL.Path == cd2ServicePrefix+"GetToken" {
			tokenCalls.Add(1)
			writeCD2GRPCWebOK(w, encodeTestJWTToken(true, "jwt-cd2-1"))
			return
		}
		if r.Header.Get("Authorization") != "Bearer jwt-cd2-1" {
			writeCD2GRPCWebErr(w, "16", "unauthenticated")
			return
		}

		switch r.URL.Path {
		case cd2ServicePrefix + "GetSystemInfo":
			writeCD2GRPCWebOK(w, encodeTestSystemInfo(true, true))

		case cd2ServicePrefix + "AddOfflineFiles":
			writeCD2GRPCWebOK(w, encodeTestFileOpResult(true, ""))

		case cd2ServicePrefix + "ListOfflineFilesByPath":
			step := listPoll.Add(1)
			var f cd2OfflineFile
			if step == 1 {
				f = cd2OfflineFile{
					Name:        "Movie.2026",
					URL:         magnetURL,
					Status:      1,
					InfoHash:    magnetHash,
					PercentDone: 55.5,
				}
			} else {
				f = cd2OfflineFile{
					Name:        "Movie.2026",
					URL:         magnetURL,
					Status:      2,
					InfoHash:    magnetHash,
					PercentDone: 100,
				}
			}
			var out []byte
			out = protowire.AppendTag(out, 1, protowire.BytesType)
			out = protowire.AppendBytes(out, encodeTestOfflineFile(f))
			writeCD2GRPCWebOK(w, out)

		case cd2ServicePrefix + "FindFileByPath":
			var targetPath string
			for b := reqMsg; len(b) > 0; {
				num, typ, _, data, n, _ := consumeField(b)
				b = b[n:]
				if num == 2 && typ == protowire.BytesType {
					targetPath = string(data)
				}
			}
			if targetPath == "/115/downloads" {
				writeCD2GRPCWebOK(w, encodeTestCloudDriveFile(cd2File{
					ID:           "dir-dl",
					Name:         "downloads",
					FullPathName: "/115/downloads",
					FileType:     0,
					IsDirectory:  true,
					CloudAPI:     &cd2CloudAPI{Name: "115", UserName: "u115"},
				}))
				return
			}
			writeCD2GRPCWebOK(w, encodeTestCloudDriveFile(cd2File{
				ID:           "dir-movie",
				Name:         "Movie.2026",
				FullPathName: "/115/downloads/Movie.2026",
				FileType:     0,
				IsDirectory:  true,
			}))

		case cd2ServicePrefix + "GetSubFiles":
			var msg1 []byte
			msg1 = protowire.AppendTag(msg1, 1, protowire.BytesType)
			msg1 = protowire.AppendBytes(msg1, encodeTestCloudDriveFile(cd2File{
				ID: "f-main", Name: "Movie.2026.mkv", FullPathName: "/115/downloads/Movie.2026/Movie.2026.mkv", Size: 2048000000, FileType: 1,
			}))
			var msg2 []byte
			msg2 = protowire.AppendTag(msg2, 1, protowire.BytesType)
			msg2 = protowire.AppendBytes(msg2, encodeTestCloudDriveFile(cd2File{
				ID: "f-sample", Name: "sample.mkv", FullPathName: "/115/downloads/Movie.2026/sample.mkv", Size: 1024000, FileType: 1,
			}))
			writeCD2GRPCWebOK(w, msg1, msg2)

		case cd2ServicePrefix + "RemoveOfflineFiles":
			removedCalled.Store(true)
			writeCD2GRPCWebOK(w, encodeTestFileOpResult(true, ""))

		default:
			t.Fatalf("unexpected method: %s", r.URL.Path)
		}
	}))
	defer srv.Close()

	p := newCD2Plugin()
	p.backendFactory = func(baseURL, apiToken, username, password string) (cd2Backend, error) {
		return &httpCD2Backend{
			httpCli:  srv.Client(),
			baseURL:  baseURL,
			apiToken: apiToken,
			username: username,
			password: password,
		}, nil
	}

	cli := pluginv2.StartTestPlugin(t, cd2Manifest(), p)
	ctx := context.Background()

	if _, err := cli.Handshake(ctx, pluginv2.HandshakeRequest{
		CoreVersion:     "test",
		ContractVersion: pluginv2.ContractVersion,
		Config: map[string]string{
			"base_url":               srv.URL,
			"username":               "admin",
			"password":               "secret",
			"save_path":              "/115/downloads",
			"path_mappings":          "/115/downloads=/mnt/cd2/115/downloads",
			"delete_files_on_cancel": "false",
		},
	}); err != nil {
		t.Fatalf("Handshake failed: %v", err)
	}

	h, err := cli.Health(ctx)
	if err != nil || !h.Healthy || h.Message != "connected CloudDrive2" {
		t.Fatalf("expected connected CloudDrive2, got %+v err=%v", h, err)
	}

	sub, err := cli.SubmitTransfer(ctx, pluginv2.SubmitTransferRequest{
		WorkID:        "w-cd2",
		ResourceToken: magnetURL,
	})
	if err != nil || sub.TransferID != magnetHash || sub.State != pluginv2.TransferStateQueued {
		t.Fatalf("unexpected SubmitTransfer: %+v err=%v", sub, err)
	}

	stRun, err := cli.GetTransferStatus(ctx, pluginv2.GetTransferStatusRequest{TransferID: magnetHash})
	if err != nil || stRun.State != pluginv2.TransferStateRunning || stRun.ProgressPct != 55.5 {
		t.Fatalf("unexpected running status: %+v err=%v", stRun, err)
	}

	stDone, err := cli.GetTransferStatus(ctx, pluginv2.GetTransferStatusRequest{TransferID: magnetHash})
	if err != nil || stDone.State != pluginv2.TransferStateCompleted || stDone.StorageKind != pluginv2.StorageKindLocal {
		t.Fatalf("unexpected completed status: %+v err=%v", stDone, err)
	}
	wantLocal := "/mnt/cd2/115/downloads/Movie.2026/Movie.2026.mkv"
	if len(stDone.Artifacts) != 1 || stDone.LocalPath != wantLocal || stDone.Artifacts[0].LocalPath != wantLocal {
		t.Fatalf("unexpected mapped artifacts: %+v", stDone)
	}

	can, err := cli.CancelTransfer(ctx, pluginv2.CancelTransferRequest{TransferID: magnetHash})
	if err != nil || !can.Canceled || !removedCalled.Load() || tokenCalls.Load() != 1 {
		t.Fatalf("unexpected CancelTransfer: %+v removed=%v tokenCalls=%d err=%v", can, removedCalled.Load(), tokenCalls.Load(), err)
	}
}
