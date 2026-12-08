//go:build linux

package plugin

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"google.golang.org/grpc"
)

// L1 gRPC RPC messages matching proto/yijie/plugin/v1/plugin.proto.

type HandshakeRequest struct {
	CoreVersion     string            `json:"core_version"`
	ContractVersion string            `json:"contract_version"`
	Config          map[string]string `json:"config"`
}

type HandshakeResponse struct {
	PluginID        string   `json:"plugin_id"`
	PluginVersion   string   `json:"plugin_version"`
	ContractVersion string   `json:"contract_version"`
	Capabilities    []string `json:"capabilities"`
}

type HealthRequest struct{}

type HealthResponse struct {
	Healthy bool   `json:"healthy"`
	Message string `json:"message,omitempty"`
}

type ListDirRequest struct {
	Path     string `json:"path"`
	Cursor   string `json:"cursor,omitempty"`
	PageSize int32  `json:"page_size,omitempty"`
}

type DirEntry struct {
	FileID       string `json:"file_id"`
	Name         string `json:"name"`
	IsDir        bool   `json:"is_dir"`
	SizeBytes    int64  `json:"size_bytes"`
	ModifiedUnix int64  `json:"modified_unix"`
}

type ListDirResponse struct {
	Entries    []DirEntry `json:"entries"`
	NextCursor string     `json:"next_cursor,omitempty"`
	HasMore    bool       `json:"has_more"`
}

type GetPlayURLRequest struct {
	FileID     string `json:"file_id"`
	ClientName string `json:"client_name,omitempty"`
	RemoteIP   string `json:"remote_ip,omitempty"`
}

type GetPlayURLResponse struct {
	URL           string            `json:"url"`
	ExpiresAtUnix int64             `json:"expires_at_unix"`
	Headers       map[string]string `json:"headers,omitempty"`
	Mode          string            `json:"mode"` // "redirect" or "proxy"
	Kind          string            `json:"kind"` // "original" or "transcoded"
}

// L2 Extended gRPC RPC messages matching proto/yijie/plugin/v1/plugin.proto (V0.3, FR-38).

type SearchRequest struct {
	Keyword   string `json:"keyword"`
	MediaType string `json:"media_type,omitempty"`
}

type SearchResultItem struct {
	ResourceID string `json:"resource_id"`
	Title      string `json:"title"`
	SizeBytes  int64  `json:"size_bytes"`
	Extra      string `json:"extra,omitempty"`
}

type SearchResponse struct {
	Items []SearchResultItem `json:"items"`
}

type AddOfflineRequest struct {
	Resource  string `json:"resource"`
	TargetDir string `json:"target_dir,omitempty"`
}

type AddOfflineResponse struct {
	TaskID string `json:"task_id"`
}

type DownloadRequest struct {
	Resource  string `json:"resource"`
	TargetDir string `json:"target_dir,omitempty"`
	Filename  string `json:"filename,omitempty"`
}

type DownloadResponse struct {
	TaskID string `json:"task_id"`
}

type TaskStatusRequest struct {
	TaskID string `json:"task_id"`
}

type TaskStatusResponse struct {
	TaskID      string  `json:"task_id"`
	State       string  `json:"state"` // pending, running, completed, failed, cancelled
	ProgressPct float64 `json:"progress_pct"`
	Message     string  `json:"message,omitempty"`
}

// Optional QR Auth extension messages (Auth.QRCode capability).

type QRAuthStartRequest struct {
	App string `json:"app,omitempty"`
}

type QRAuthStartResponse struct {
	SessionID    string `json:"session_id"`
	QRCodeData   string `json:"qrcode_data"`
	QRCodeImage  string `json:"qrcode_image,omitempty"`
	ExpiresInSec int64  `json:"expires_in_sec,omitempty"`
	Message      string `json:"message,omitempty"`
}

type QRAuthPollRequest struct {
	SessionID string `json:"session_id"`
}

type QRAuthPollResponse struct {
	State         string            `json:"state"` // waiting, scanned, confirmed, canceled, expired, failed
	Message       string            `json:"message,omitempty"`
	ConfigUpdates map[string]string `json:"config_updates,omitempty"`
}

// StorageAdapter is the interface plugin authors implement for L1 cloud/virtual storage (FR-37).
type StorageAdapter interface {
	Configure(ctx context.Context, cfg map[string]string) error
	Health(ctx context.Context) (bool, string)
	ListDir(ctx context.Context, req ListDirRequest) (*ListDirResponse, error)
	GetPlayURL(ctx context.Context, req GetPlayURLRequest) (*GetPlayURLResponse, error)
}

// ExtendedAdapter is the optional V0.3 L2 extension interface (FR-38).
// Core invokes L2 capabilities only when declared by the plugin manifest.
type ExtendedAdapter interface {
	Search(ctx context.Context, req SearchRequest) (*SearchResponse, error)
	AddOffline(ctx context.Context, req AddOfflineRequest) (*AddOfflineResponse, error)
	Download(ctx context.Context, req DownloadRequest) (*DownloadResponse, error)
	TaskStatus(ctx context.Context, req TaskStatusRequest) (*TaskStatusResponse, error)
}

// QRAuthAdapter is an optional interface for plugins supporting QR-code login (Auth.QRCode).
type QRAuthAdapter interface {
	StartQRAuth(ctx context.Context, req QRAuthStartRequest) (*QRAuthStartResponse, error)
	PollQRAuth(ctx context.Context, req QRAuthPollRequest) (*QRAuthPollResponse, error)
}

const (
	ServiceName         = "yijie.plugin.v1.StoragePlugin"
	ExtendedServiceName = "yijie.plugin.v1.ExtendedPlugin"
	AuthServiceName     = "yijie.plugin.v1.AuthPlugin"
)

type storageServerAdapter struct {
	manifest Manifest
	impl     StorageAdapter
}

func (a *storageServerAdapter) Handshake(ctx context.Context, req *HandshakeRequest) (*HandshakeResponse, error) {
	if !SupportedContracts[req.ContractVersion] {
		return nil, fmt.Errorf("contract version mismatch: core=%s plugin=%s", req.ContractVersion, a.manifest.ContractVersion)
	}
	if err := a.impl.Configure(ctx, req.Config); err != nil {
		return nil, err
	}
	return &HandshakeResponse{
		PluginID:        a.manifest.ID,
		PluginVersion:   a.manifest.Version,
		ContractVersion: a.manifest.ContractVersion,
		Capabilities:    a.manifest.Capabilities,
	}, nil
}

func (a *storageServerAdapter) Health(ctx context.Context, _ *HealthRequest) (*HealthResponse, error) {
	ok, msg := a.impl.Health(ctx)
	return &HealthResponse{Healthy: ok, Message: msg}, nil
}

func (a *storageServerAdapter) ListDir(ctx context.Context, req *ListDirRequest) (*ListDirResponse, error) {
	return a.impl.ListDir(ctx, *req)
}

func (a *storageServerAdapter) GetPlayURL(ctx context.Context, req *GetPlayURLRequest) (*GetPlayURLResponse, error) {
	resp, err := a.impl.GetPlayURL(ctx, *req)
	if err != nil {
		return nil, err
	}
	if resp.Mode == "" {
		resp.Mode = "redirect"
	}
	if resp.Kind == "" {
		resp.Kind = "original"
	}
	return resp, nil
}

var storageServiceDesc = grpc.ServiceDesc{
	ServiceName: ServiceName,
	HandlerType: (*interface{})(nil),
	Methods: []grpc.MethodDesc{
		{
			MethodName: "Handshake",
			Handler: func(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
				in := new(HandshakeRequest)
				if err := dec(in); err != nil {
					return nil, err
				}
				return srv.(*storageServerAdapter).Handshake(ctx, in)
			},
		},
		{
			MethodName: "Health",
			Handler: func(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
				in := new(HealthRequest)
				if err := dec(in); err != nil {
					return nil, err
				}
				return srv.(*storageServerAdapter).Health(ctx, in)
			},
		},
		{
			MethodName: "ListDir",
			Handler: func(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
				in := new(ListDirRequest)
				if err := dec(in); err != nil {
					return nil, err
				}
				return srv.(*storageServerAdapter).ListDir(ctx, in)
			},
		},
		{
			MethodName: "GetPlayURL",
			Handler: func(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
				in := new(GetPlayURLRequest)
				if err := dec(in); err != nil {
					return nil, err
				}
				return srv.(*storageServerAdapter).GetPlayURL(ctx, in)
			},
		},
	},
}

type extendedServerAdapter struct {
	impl ExtendedAdapter
}

func (a *extendedServerAdapter) Search(ctx context.Context, req *SearchRequest) (*SearchResponse, error) {
	return a.impl.Search(ctx, *req)
}

func (a *extendedServerAdapter) AddOffline(ctx context.Context, req *AddOfflineRequest) (*AddOfflineResponse, error) {
	return a.impl.AddOffline(ctx, *req)
}

func (a *extendedServerAdapter) Download(ctx context.Context, req *DownloadRequest) (*DownloadResponse, error) {
	return a.impl.Download(ctx, *req)
}

func (a *extendedServerAdapter) TaskStatus(ctx context.Context, req *TaskStatusRequest) (*TaskStatusResponse, error) {
	return a.impl.TaskStatus(ctx, *req)
}

var extendedServiceDesc = grpc.ServiceDesc{
	ServiceName: ExtendedServiceName,
	HandlerType: (*interface{})(nil),
	Methods: []grpc.MethodDesc{
		{
			MethodName: "Search",
			Handler: func(srv any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
				in := new(SearchRequest)
				if err := dec(in); err != nil {
					return nil, err
				}
				return srv.(*extendedServerAdapter).Search(ctx, in)
			},
		},
		{
			MethodName: "AddOffline",
			Handler: func(srv any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
				in := new(AddOfflineRequest)
				if err := dec(in); err != nil {
					return nil, err
				}
				return srv.(*extendedServerAdapter).AddOffline(ctx, in)
			},
		},
		{
			MethodName: "Download",
			Handler: func(srv any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
				in := new(DownloadRequest)
				if err := dec(in); err != nil {
					return nil, err
				}
				return srv.(*extendedServerAdapter).Download(ctx, in)
			},
		},
		{
			MethodName: "TaskStatus",
			Handler: func(srv any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
				in := new(TaskStatusRequest)
				if err := dec(in); err != nil {
					return nil, err
				}
				return srv.(*extendedServerAdapter).TaskStatus(ctx, in)
			},
		},
	},
}

type authServerAdapter struct {
	impl QRAuthAdapter
}

func (a *authServerAdapter) StartQRAuth(ctx context.Context, req *QRAuthStartRequest) (*QRAuthStartResponse, error) {
	return a.impl.StartQRAuth(ctx, *req)
}

func (a *authServerAdapter) PollQRAuth(ctx context.Context, req *QRAuthPollRequest) (*QRAuthPollResponse, error) {
	return a.impl.PollQRAuth(ctx, *req)
}

var authServiceDesc = grpc.ServiceDesc{
	ServiceName: AuthServiceName,
	HandlerType: (*interface{})(nil),
	Methods: []grpc.MethodDesc{
		{
			MethodName: "StartQRAuth",
			Handler: func(srv any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
				in := new(QRAuthStartRequest)
				if err := dec(in); err != nil {
					return nil, err
				}
				return srv.(*authServerAdapter).StartQRAuth(ctx, in)
			},
		},
		{
			MethodName: "PollQRAuth",
			Handler: func(srv any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
				in := new(QRAuthPollRequest)
				if err := dec(in); err != nil {
					return nil, err
				}
				return srv.(*authServerAdapter).PollQRAuth(ctx, in)
			},
		},
	},
}

// Client calls a running L1 StoragePlugin (and optional L2 ExtendedPlugin) over gRPC.
type Client struct {
	conn *grpc.ClientConn
}

func Dial(target string) (*Client, error) {
	conn, err := grpc.NewClient(target,
		grpc.WithDefaultCallOptions(grpc.CallContentSubtype("json")),
		grpc.WithInsecure(), // loopback or unix socket
	)
	if err != nil {
		return nil, err
	}
	return &Client{conn: conn}, nil
}

func (c *Client) Close() error {
	if c.conn != nil {
		return c.conn.Close()
	}
	return nil
}

func (c *Client) Handshake(ctx context.Context, req HandshakeRequest) (*HandshakeResponse, error) {
	out := new(HandshakeResponse)
	err := c.conn.Invoke(ctx, "/"+ServiceName+"/Handshake", &req, out, grpc.CallContentSubtype("json"))
	return out, err
}

func (c *Client) Health(ctx context.Context) (*HealthResponse, error) {
	out := new(HealthResponse)
	err := c.conn.Invoke(ctx, "/"+ServiceName+"/Health", &HealthRequest{}, out, grpc.CallContentSubtype("json"))
	return out, err
}

func (c *Client) ListDir(ctx context.Context, req ListDirRequest) (*ListDirResponse, error) {
	out := new(ListDirResponse)
	err := c.conn.Invoke(ctx, "/"+ServiceName+"/ListDir", &req, out, grpc.CallContentSubtype("json"))
	return out, err
}

func (c *Client) GetPlayURL(ctx context.Context, req GetPlayURLRequest) (*GetPlayURLResponse, error) {
	out := new(GetPlayURLResponse)
	err := c.conn.Invoke(ctx, "/"+ServiceName+"/GetPlayURL", &req, out, grpc.CallContentSubtype("json"))
	return out, err
}

func (c *Client) Search(ctx context.Context, req SearchRequest) (*SearchResponse, error) {
	out := new(SearchResponse)
	err := c.conn.Invoke(ctx, "/"+ExtendedServiceName+"/Search", &req, out, grpc.CallContentSubtype("json"))
	return out, err
}

func (c *Client) AddOffline(ctx context.Context, req AddOfflineRequest) (*AddOfflineResponse, error) {
	out := new(AddOfflineResponse)
	err := c.conn.Invoke(ctx, "/"+ExtendedServiceName+"/AddOffline", &req, out, grpc.CallContentSubtype("json"))
	return out, err
}

func (c *Client) Download(ctx context.Context, req DownloadRequest) (*DownloadResponse, error) {
	out := new(DownloadResponse)
	err := c.conn.Invoke(ctx, "/"+ExtendedServiceName+"/Download", &req, out, grpc.CallContentSubtype("json"))
	return out, err
}

func (c *Client) TaskStatus(ctx context.Context, req TaskStatusRequest) (*TaskStatusResponse, error) {
	out := new(TaskStatusResponse)
	err := c.conn.Invoke(ctx, "/"+ExtendedServiceName+"/TaskStatus", &req, out, grpc.CallContentSubtype("json"))
	return out, err
}

func (c *Client) StartQRAuth(ctx context.Context, req QRAuthStartRequest) (*QRAuthStartResponse, error) {
	out := new(QRAuthStartResponse)
	err := c.conn.Invoke(ctx, "/"+AuthServiceName+"/StartQRAuth", &req, out, grpc.CallContentSubtype("json"))
	return out, err
}

func (c *Client) PollQRAuth(ctx context.Context, req QRAuthPollRequest) (*QRAuthPollResponse, error) {
	out := new(QRAuthPollResponse)
	err := c.conn.Invoke(ctx, "/"+AuthServiceName+"/PollQRAuth", &req, out, grpc.CallContentSubtype("json"))
	return out, err
}

// Serve runs a plugin gRPC server on the socket path provided via --socket or YIJIE_PLUGIN_SOCKET.
func Serve(manifest Manifest, impl StorageAdapter) error {
	if err := ValidateManifest(manifest); err != nil {
		return fmt.Errorf("invalid manifest: %w", err)
	}
	fs := flag.NewFlagSet("yijie-plugin", flag.ContinueOnError)
	sockFlag := fs.String("socket", os.Getenv("YIJIE_PLUGIN_SOCKET"), "unix socket path or tcp listen address")
	printManifest := fs.Bool("print-manifest", false, "print plugin manifest json and exit")
	_ = fs.Parse(os.Args[1:])

	if *printManifest {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(manifest)
	}

	addr := strings.TrimSpace(*sockFlag)
	if addr == "" {
		return fmt.Errorf("--socket or YIJIE_PLUGIN_SOCKET required")
	}

	network := "tcp"
	if strings.HasPrefix(addr, "unix://") {
		network = "unix"
		addr = strings.TrimPrefix(addr, "unix://")
		_ = os.Remove(addr)
	} else if strings.HasPrefix(addr, "/") {
		network = "unix"
		_ = os.Remove(addr)
	}

	lis, err := net.Listen(network, addr)
	if err != nil {
		return fmt.Errorf("listen %s %s: %w", network, addr, err)
	}
	if network == "unix" {
		_ = os.Chmod(addr, 0o600)
	}

	srv := grpc.NewServer(grpc.ForceServerCodec(jsonCodec{}))
	srv.RegisterService(&storageServiceDesc, &storageServerAdapter{manifest: manifest, impl: impl})
	if ext, ok := impl.(ExtendedAdapter); ok {
		srv.RegisterService(&extendedServiceDesc, &extendedServerAdapter{impl: ext})
	}
	if authImpl, ok := impl.(QRAuthAdapter); ok {
		srv.RegisterService(&authServiceDesc, &authServerAdapter{impl: authImpl})
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigCh
		srv.GracefulStop()
	}()

	return srv.Serve(lis)
}
