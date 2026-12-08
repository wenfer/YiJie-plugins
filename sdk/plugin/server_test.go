//go:build linux

package plugin

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
)

type testL1L2Impl struct {
	failCfg bool
	failL2  bool
}

func (t *testL1L2Impl) Configure(_ context.Context, cfg map[string]string) error {
	if t.failCfg || cfg["bad"] == "1" {
		return errors.New("bad config")
	}
	return nil
}

func (t *testL1L2Impl) Health(context.Context) (bool, string) {
	return true, "ok"
}

func (t *testL1L2Impl) ListDir(_ context.Context, req ListDirRequest) (*ListDirResponse, error) {
	return &ListDirResponse{
		Entries: []DirEntry{{FileID: req.Path + "/a.mkv", Name: "a.mkv", SizeBytes: 123}},
		HasMore: false,
	}, nil
}

func (t *testL1L2Impl) GetPlayURL(_ context.Context, req GetPlayURLRequest) (*GetPlayURLResponse, error) {
	return &GetPlayURLResponse{URL: "https://cdn.example.net/" + req.FileID}, nil
}

func (t *testL1L2Impl) Search(_ context.Context, req SearchRequest) (*SearchResponse, error) {
	if t.failL2 {
		return nil, errors.New("search err")
	}
	return &SearchResponse{Items: []SearchResultItem{{ResourceID: "r1", Title: req.Keyword}}}, nil
}

func (t *testL1L2Impl) AddOffline(_ context.Context, req AddOfflineRequest) (*AddOfflineResponse, error) {
	return &AddOfflineResponse{TaskID: "off-" + req.Resource}, nil
}

func (t *testL1L2Impl) Download(_ context.Context, req DownloadRequest) (*DownloadResponse, error) {
	return &DownloadResponse{TaskID: "dl-" + req.Filename}, nil
}

func (t *testL1L2Impl) TaskStatus(_ context.Context, req TaskStatusRequest) (*TaskStatusResponse, error) {
	return &TaskStatusResponse{TaskID: req.TaskID, State: "completed", ProgressPct: 100}, nil
}

func TestManifestValidationBranchesAndContract12(t *testing.T) {
	base := Manifest{
		ID:              "demo-12",
		Name:            "Demo12",
		Version:         "0.3.0",
		ContractVersion: "1.2",
		Entrypoint:      "demo-bin",
		Capabilities:    []string{"L1.ListDir"},
		Permissions: Permissions{
			NetworkDomains: []string{"*"},
			WriteDirs:      []string{"/tmp/allowed"},
		},
		Sandbox: &SandboxMeta{RequireOutboundProxy: true},
	}
	if err := ValidateManifest(base); err != nil {
		t.Fatalf("expected 1.2 manifest valid: %v", err)
	}
	if err := CheckNetworkPermission(base.Permissions, "https://any.example.org/x"); err != nil {
		t.Fatalf("expected wildcard '*' allowed: %v", err)
	}
	if err := CheckPathPermission(base.Permissions, "/tmp/allowed/sub/file", true); err != nil {
		t.Fatalf("expected write path allowed: %v", err)
	}
	if err := CheckPathPermission(base.Permissions, "/tmp/other/file", true); err == nil {
		t.Fatalf("expected outside write path rejected")
	}

	invalidCases := []Manifest{
		func() Manifest { m := base; m.ID = "INVALID"; return m }(),
		func() Manifest { m := base; m.Name = ""; return m }(),
		func() Manifest { m := base; m.Version = ""; return m }(),
		func() Manifest { m := base; m.Capabilities = nil; return m }(),
	}
	for i, mc := range invalidCases {
		if err := ValidateManifest(mc); err == nil {
			t.Fatalf("case %d expected validation error", i)
		}
	}
}

func TestJSONCodecAndUDSServerClientRoundTrip(t *testing.T) {
	c := jsonCodec{}
	if c.Name() != "json" {
		t.Fatalf("unexpected codec name %q", c.Name())
	}
	raw, err := c.Marshal(map[string]string{"k": "v"})
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]string
	if err := c.Unmarshal(raw, &out); err != nil || out["k"] != "v" {
		t.Fatalf("unmarshal failed: %+v err=%v", out, err)
	}

	sock := filepath.Join(t.TempDir(), "p.sock")
	lis, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer lis.Close()

	m := Manifest{
		ID: "test-l2", Name: "Test", Version: "1.0", ContractVersion: "1.2",
		Entrypoint: "test-l2", Capabilities: []string{"L1.ListDir", "L1.GetPlayURL", "L2.Search", "L2.AddOffline", "L2.Download", "L2.TaskStatus"},
	}
	impl := &testL1L2Impl{}
	srv := grpc.NewServer(grpc.ForceServerCodec(jsonCodec{}))
	srv.RegisterService(&storageServiceDesc, &storageServerAdapter{manifest: m, impl: impl})
	srv.RegisterService(&extendedServiceDesc, &extendedServerAdapter{impl: impl})
	go func() { _ = srv.Serve(lis) }()
	defer srv.Stop()

	cli, err := Dial("unix://" + sock)
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	hs, err := cli.Handshake(ctx, HandshakeRequest{CoreVersion: "0.3.0-dev", ContractVersion: "1.2", Config: map[string]string{"ok": "1"}})
	if err != nil || hs.PluginID != "test-l2" {
		t.Fatalf("handshake failed: %+v err=%v", hs, err)
	}
	if _, err := cli.Handshake(ctx, HandshakeRequest{Config: map[string]string{"bad": "1"}}); err == nil {
		t.Fatalf("expected bad config handshake failure")
	}
	hl, err := cli.Health(ctx)
	if err != nil || !hl.Healthy {
		t.Fatalf("health failed: %+v err=%v", hl, err)
	}
	ld, err := cli.ListDir(ctx, ListDirRequest{Path: "/movies"})
	if err != nil || len(ld.Entries) != 1 {
		t.Fatalf("listdir failed: %+v err=%v", ld, err)
	}
	pu, err := cli.GetPlayURL(ctx, GetPlayURLRequest{FileID: "movies/a.mkv"})
	if err != nil || pu.Mode != "redirect" || pu.Kind != "original" {
		t.Fatalf("getplayurl failed: %+v err=%v", pu, err)
	}
	sr, err := cli.Search(ctx, SearchRequest{Keyword: "Dune"})
	if err != nil || len(sr.Items) != 1 {
		t.Fatalf("search failed: %+v err=%v", sr, err)
	}
	off, err := cli.AddOffline(ctx, AddOfflineRequest{Resource: "r1"})
	if err != nil || off.TaskID != "off-r1" {
		t.Fatalf("addoffline failed: %+v err=%v", off, err)
	}
	dl, err := cli.Download(ctx, DownloadRequest{Filename: "a.mkv"})
	if err != nil || dl.TaskID != "dl-a.mkv" {
		t.Fatalf("download failed: %+v err=%v", dl, err)
	}
	ts, err := cli.TaskStatus(ctx, TaskStatusRequest{TaskID: "off-r1"})
	if err != nil || ts.State != "completed" {
		t.Fatalf("taskstatus failed: %+v err=%v", ts, err)
	}
}

func TestHTTPClientViaOutboundProxySocket(t *testing.T) {
	// Start a mock HTTP proxy on UDS and verify plugin.HTTPClient routes requests through it.
	sock := filepath.Join(t.TempDir(), "proxy.sock")
	lis, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer lis.Close()

	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("proxied:" + r.URL.Host))
	})}
	go func() { _ = srv.Serve(lis) }()
	defer srv.Close()

	old := os.Getenv(EnvOutboundProxySock)
	_ = os.Setenv(EnvOutboundProxySock, sock)
	defer func() { _ = os.Setenv(EnvOutboundProxySock, old) }()

	cli := HTTPClient(2 * time.Second)
	resp, err := cli.Get("http://api.example.com/v1/test")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "proxied:api.example.com") {
		t.Fatalf("expected request routed over UDS proxy, got %q", string(body))
	}
}
