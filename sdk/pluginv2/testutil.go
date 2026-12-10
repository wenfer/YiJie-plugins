package pluginv2

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

// StartTestPlugin starts an in-process UDS gRPC server for manifest and impl, returning a
// connected Client and registering tb.Cleanup to tear down the client, server, and socket dir.
func StartTestPlugin(tb testing.TB, manifest Manifest, impl CorePlugin) *Client {
	tb.Helper()

	srv, err := NewServer(manifest, impl)
	if err != nil {
		tb.Fatalf("pluginv2.StartTestPlugin NewServer failed: %v", err)
	}

	// Keep the socket directory short under /tmp to satisfy Unix sun_path limits (104 bytes on macOS).
	sockDir, err := os.MkdirTemp("/tmp", "yj-v2-*")
	if err != nil {
		srv.Stop()
		tb.Fatalf("pluginv2.StartTestPlugin MkdirTemp failed: %v", err)
	}
	sockPath := filepath.Join(sockDir, "p.sock")

	lis, err := net.Listen("unix", sockPath)
	if err != nil {
		srv.Stop()
		_ = os.RemoveAll(sockDir)
		tb.Fatalf("pluginv2.StartTestPlugin Listen failed: %v", err)
	}

	go func() {
		_ = srv.Serve(lis)
	}()

	cli, err := Dial("unix://" + sockPath)
	if err != nil {
		srv.Stop()
		_ = lis.Close()
		_ = os.RemoveAll(sockDir)
		tb.Fatalf("pluginv2.StartTestPlugin Dial failed: %v", err)
	}

	tb.Cleanup(func() {
		_ = cli.Close()
		srv.Stop()
		_ = lis.Close()
		_ = os.RemoveAll(sockDir)
	})

	return cli
}
