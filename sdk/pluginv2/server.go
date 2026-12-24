package pluginv2

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// -----------------------------------------------------------------------------
// gRPC Service Adapters
// -----------------------------------------------------------------------------

type coreServerAdapter struct {
	manifest Manifest
	impl     CorePlugin
	qrImpl   QRAuthPlugin
}

func (a *coreServerAdapter) Handshake(ctx context.Context, req *HandshakeRequest) (*HandshakeResponse, error) {
	if strings.TrimSpace(req.ContractVersion) != ContractVersion {
		return nil, status.Errorf(codes.FailedPrecondition, "contract version mismatch: core=%q plugin=%q", req.ContractVersion, a.manifest.ContractVersion)
	}
	if err := a.impl.Configure(ctx, req.Config); err != nil {
		return nil, err
	}
	return &HandshakeResponse{
		PluginID:        a.manifest.ID,
		PluginVersion:   a.manifest.Version,
		ContractVersion: a.manifest.ContractVersion,
		Capabilities:    append([]string(nil), a.manifest.Capabilities...),
	}, nil
}

func (a *coreServerAdapter) Health(ctx context.Context, _ *HealthRequest) (*HealthResponse, error) {
	resp, err := a.impl.Health(ctx)
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return &HealthResponse{Healthy: false, Message: "empty health response"}, nil
	}
	return resp, nil
}

func (a *coreServerAdapter) QRAuthStart(ctx context.Context, req *QRAuthStartRequest) (*QRAuthStartResponse, error) {
	if a.qrImpl == nil {
		return nil, status.Error(codes.Unimplemented, "auth.qrcode capability not declared")
	}
	return a.qrImpl.QRAuthStart(ctx, *req)
}

func (a *coreServerAdapter) QRAuthPoll(ctx context.Context, req *QRAuthPollRequest) (*QRAuthPollResponse, error) {
	if a.qrImpl == nil {
		return nil, status.Error(codes.Unimplemented, "auth.qrcode capability not declared")
	}
	return a.qrImpl.QRAuthPoll(ctx, *req)
}

var coreServiceDesc = grpc.ServiceDesc{
	ServiceName: CoreServiceName,
	HandlerType: (*any)(nil),
	Methods: []grpc.MethodDesc{
		{
			MethodName: "Handshake",
			Handler: func(srv any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
				in := new(HandshakeRequest)
				if err := dec(in); err != nil {
					return nil, err
				}
				return srv.(*coreServerAdapter).Handshake(ctx, in)
			},
		},
		{
			MethodName: "Health",
			Handler: func(srv any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
				in := new(HealthRequest)
				if err := dec(in); err != nil {
					return nil, err
				}
				return srv.(*coreServerAdapter).Health(ctx, in)
			},
		},
		{
			MethodName: "QRAuthStart",
			Handler: func(srv any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
				in := new(QRAuthStartRequest)
				if err := dec(in); err != nil {
					return nil, err
				}
				return srv.(*coreServerAdapter).QRAuthStart(ctx, in)
			},
		},
		{
			MethodName: "QRAuthPoll",
			Handler: func(srv any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
				in := new(QRAuthPollRequest)
				if err := dec(in); err != nil {
					return nil, err
				}
				return srv.(*coreServerAdapter).QRAuthPoll(ctx, in)
			},
		},
	},
}

type catalogServerAdapter struct {
	impl CatalogPlugin
}

func (a *catalogServerAdapter) SearchCatalog(ctx context.Context, req *SearchCatalogRequest) (*SearchCatalogResponse, error) {
	return a.impl.SearchCatalog(ctx, *req)
}

func (a *catalogServerAdapter) GetWorkDetail(ctx context.Context, req *GetWorkDetailRequest) (*GetWorkDetailResponse, error) {
	return a.impl.GetWorkDetail(ctx, *req)
}

func (a *catalogServerAdapter) ListFeed(ctx context.Context, req *ListFeedRequest) (*ListFeedResponse, error) {
	return a.impl.ListFeed(ctx, *req)
}

var catalogServiceDesc = grpc.ServiceDesc{
	ServiceName: CatalogServiceName,
	HandlerType: (*any)(nil),
	Methods: []grpc.MethodDesc{
		{
			MethodName: "SearchCatalog",
			Handler: func(srv any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
				in := new(SearchCatalogRequest)
				if err := dec(in); err != nil {
					return nil, err
				}
				return srv.(*catalogServerAdapter).SearchCatalog(ctx, in)
			},
		},
		{
			MethodName: "GetWorkDetail",
			Handler: func(srv any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
				in := new(GetWorkDetailRequest)
				if err := dec(in); err != nil {
					return nil, err
				}
				return srv.(*catalogServerAdapter).GetWorkDetail(ctx, in)
			},
		},
		{
			MethodName: "ListFeed",
			Handler: func(srv any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
				in := new(ListFeedRequest)
				if err := dec(in); err != nil {
					return nil, err
				}
				return srv.(*catalogServerAdapter).ListFeed(ctx, in)
			},
		},
	},
}

type storageServerAdapter struct {
	impl StoragePlugin
}

func (a *storageServerAdapter) ListDir(ctx context.Context, req *ListDirRequest) (*ListDirResponse, error) {
	return a.impl.ListDir(ctx, *req)
}

func (a *storageServerAdapter) WatchChanges(ctx context.Context, req *WatchChangesRequest) (*WatchChangesResponse, error) {
	return a.impl.WatchChanges(ctx, *req)
}

func (a *storageServerAdapter) ResolveStream(ctx context.Context, req *ResolveStreamRequest) (*ResolveStreamResponse, error) {
	resp, err := a.impl.ResolveStream(ctx, *req)
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return nil, status.Error(codes.Internal, "empty resolve stream response")
	}
	if resp.DeliveryMode == "" {
		resp.DeliveryMode = DeliveryModeRedirect
	}
	if resp.StreamKind == "" {
		resp.StreamKind = StreamKindOriginal
	}
	return resp, nil
}

var storageServiceDesc = grpc.ServiceDesc{
	ServiceName: StorageServiceName,
	HandlerType: (*any)(nil),
	Methods: []grpc.MethodDesc{
		{
			MethodName: "ListDir",
			Handler: func(srv any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
				in := new(ListDirRequest)
				if err := dec(in); err != nil {
					return nil, err
				}
				return srv.(*storageServerAdapter).ListDir(ctx, in)
			},
		},
		{
			MethodName: "WatchChanges",
			Handler: func(srv any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
				in := new(WatchChangesRequest)
				if err := dec(in); err != nil {
					return nil, err
				}
				return srv.(*storageServerAdapter).WatchChanges(ctx, in)
			},
		},
		{
			MethodName: "ResolveStream",
			Handler: func(srv any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
				in := new(ResolveStreamRequest)
				if err := dec(in); err != nil {
					return nil, err
				}
				return srv.(*storageServerAdapter).ResolveStream(ctx, in)
			},
		},
	},
}

type resolverServerAdapter struct {
	impl ResolverPlugin
}

func (a *resolverServerAdapter) ResolveCandidates(ctx context.Context, req *ResolveCandidatesRequest) (*ResolveCandidatesResponse, error) {
	return a.impl.ResolveCandidates(ctx, *req)
}

var resolverServiceDesc = grpc.ServiceDesc{
	ServiceName: ResolverServiceName,
	HandlerType: (*any)(nil),
	Methods: []grpc.MethodDesc{
		{
			MethodName: "ResolveCandidates",
			Handler: func(srv any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
				in := new(ResolveCandidatesRequest)
				if err := dec(in); err != nil {
					return nil, err
				}
				return srv.(*resolverServerAdapter).ResolveCandidates(ctx, in)
			},
		},
	},
}

type transferServerAdapter struct {
	impl TransferPlugin
}

func (a *transferServerAdapter) SubmitTransfer(ctx context.Context, req *SubmitTransferRequest) (*SubmitTransferResponse, error) {
	return a.impl.SubmitTransfer(ctx, *req)
}

func (a *transferServerAdapter) GetTransferStatus(ctx context.Context, req *GetTransferStatusRequest) (*GetTransferStatusResponse, error) {
	return a.impl.GetTransferStatus(ctx, *req)
}

func (a *transferServerAdapter) CancelTransfer(ctx context.Context, req *CancelTransferRequest) (*CancelTransferResponse, error) {
	return a.impl.CancelTransfer(ctx, *req)
}

var transferServiceDesc = grpc.ServiceDesc{
	ServiceName: TransferServiceName,
	HandlerType: (*any)(nil),
	Methods: []grpc.MethodDesc{
		{
			MethodName: "SubmitTransfer",
			Handler: func(srv any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
				in := new(SubmitTransferRequest)
				if err := dec(in); err != nil {
					return nil, err
				}
				return srv.(*transferServerAdapter).SubmitTransfer(ctx, in)
			},
		},
		{
			MethodName: "GetTransferStatus",
			Handler: func(srv any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
				in := new(GetTransferStatusRequest)
				if err := dec(in); err != nil {
					return nil, err
				}
				return srv.(*transferServerAdapter).GetTransferStatus(ctx, in)
			},
		},
		{
			MethodName: "CancelTransfer",
			Handler: func(srv any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
				in := new(CancelTransferRequest)
				if err := dec(in); err != nil {
					return nil, err
				}
				return srv.(*transferServerAdapter).CancelTransfer(ctx, in)
			},
		},
	},
}

type artworkServerAdapter struct {
	impl ArtworkPlugin
}

func (a *artworkServerAdapter) ListCoverStyles(ctx context.Context, req *ListCoverStylesRequest) (*ListCoverStylesResponse, error) {
	return a.impl.ListCoverStyles(ctx, *req)
}

func (a *artworkServerAdapter) GenerateCover(ctx context.Context, req *GenerateCoverRequest) (*GenerateCoverResponse, error) {
	return a.impl.GenerateCover(ctx, *req)
}

var artworkServiceDesc = grpc.ServiceDesc{
	ServiceName: ArtworkServiceName,
	HandlerType: (*any)(nil),
	Methods: []grpc.MethodDesc{
		{
			MethodName: "ListCoverStyles",
			Handler: func(srv any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
				in := new(ListCoverStylesRequest)
				if err := dec(in); err != nil {
					return nil, err
				}
				return srv.(*artworkServerAdapter).ListCoverStyles(ctx, in)
			},
		},
		{
			MethodName: "GenerateCover",
			Handler: func(srv any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
				in := new(GenerateCoverRequest)
				if err := dec(in); err != nil {
					return nil, err
				}
				return srv.(*artworkServerAdapter).GenerateCover(ctx, in)
			},
		},
	},
}

// -----------------------------------------------------------------------------
// Server Construction & Runner
// -----------------------------------------------------------------------------

// NewServer validates manifest and builds a gRPC server registering PluginCore plus
// only the orthogonal capability slots declared in manifest.Capabilities.
func NewServer(manifest Manifest, impl CorePlugin, opts ...grpc.ServerOption) (*grpc.Server, error) {
	if impl == nil {
		return nil, errors.New("plugin implementation must not be nil")
	}
	if err := ValidateManifest(manifest); err != nil {
		return nil, fmt.Errorf("invalid manifest: %w", err)
	}

	var qrImpl QRAuthPlugin
	if HasCapability(manifest.Capabilities, CapabilityQRAuth) {
		q, ok := impl.(QRAuthPlugin)
		if !ok {
			return nil, fmt.Errorf("manifest declares capability %q but plugin does not implement QRAuthPlugin", CapabilityQRAuth)
		}
		qrImpl = q
	}

	var catImpl CatalogPlugin
	if HasCapability(manifest.Capabilities, CapabilityCatalog) {
		c, ok := impl.(CatalogPlugin)
		if !ok {
			return nil, fmt.Errorf("manifest declares capability %q but plugin does not implement CatalogPlugin", CapabilityCatalog)
		}
		catImpl = c
	}

	var stImpl StoragePlugin
	if HasCapability(manifest.Capabilities, CapabilityStorage) {
		s, ok := impl.(StoragePlugin)
		if !ok {
			return nil, fmt.Errorf("manifest declares capability %q but plugin does not implement StoragePlugin", CapabilityStorage)
		}
		stImpl = s
	}

	var resImpl ResolverPlugin
	if HasCapability(manifest.Capabilities, CapabilityResolver) {
		r, ok := impl.(ResolverPlugin)
		if !ok {
			return nil, fmt.Errorf("manifest declares capability %q but plugin does not implement ResolverPlugin", CapabilityResolver)
		}
		resImpl = r
	}

	var trImpl TransferPlugin
	if HasCapability(manifest.Capabilities, CapabilityTransfer) {
		tr, ok := impl.(TransferPlugin)
		if !ok {
			return nil, fmt.Errorf("manifest declares capability %q but plugin does not implement TransferPlugin", CapabilityTransfer)
		}
		trImpl = tr
	}

	var artImpl ArtworkPlugin
	if HasCapability(manifest.Capabilities, CapabilityArtwork) {
		art, ok := impl.(ArtworkPlugin)
		if !ok {
			return nil, fmt.Errorf("manifest declares capability %q but plugin does not implement ArtworkPlugin", CapabilityArtwork)
		}
		artImpl = art
	}

	const defaultMaxMsgSize = 16 << 20
	serverOpts := []grpc.ServerOption{
		grpc.ForceServerCodec(jsonCodec{}),
		grpc.MaxRecvMsgSize(defaultMaxMsgSize),
		grpc.MaxSendMsgSize(defaultMaxMsgSize),
	}
	serverOpts = append(serverOpts, opts...)
	srv := grpc.NewServer(serverOpts...)
	srv.RegisterService(&coreServiceDesc, &coreServerAdapter{
		manifest: manifest,
		impl:     impl,
		qrImpl:   qrImpl,
	})
	if catImpl != nil {
		srv.RegisterService(&catalogServiceDesc, &catalogServerAdapter{impl: catImpl})
	}
	if stImpl != nil {
		srv.RegisterService(&storageServiceDesc, &storageServerAdapter{impl: stImpl})
	}
	if resImpl != nil {
		srv.RegisterService(&resolverServiceDesc, &resolverServerAdapter{impl: resImpl})
	}
	if trImpl != nil {
		srv.RegisterService(&transferServiceDesc, &transferServerAdapter{impl: trImpl})
	}
	if artImpl != nil {
		srv.RegisterService(&artworkServiceDesc, &artworkServerAdapter{impl: artImpl})
	}
	return srv, nil
}

// Serve runs the plugin gRPC server using os.Args and os.Stdout.
// Supports --print-manifest and --socket / YIJIE_PLUGIN_SOCKET.
func Serve(manifest Manifest, impl CorePlugin) error {
	return ServeArgs(manifest, impl, os.Args[1:], os.Stdout)
}

// ServeArgs runs the plugin gRPC server with explicit CLI args and stdout writer.
func ServeArgs(manifest Manifest, impl CorePlugin, args []string, stdout io.Writer) error {
	if err := ValidateManifest(manifest); err != nil {
		return fmt.Errorf("invalid manifest: %w", err)
	}
	fs := flag.NewFlagSet("yijie-plugin-v2", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sockFlag := fs.String("socket", os.Getenv("YIJIE_PLUGIN_SOCKET"), "unix socket path or tcp listen address")
	printManifest := fs.Bool("print-manifest", false, "print plugin manifest json and exit")
	if err := fs.Parse(args); err != nil {
		return err
	}

	if *printManifest {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(manifest)
	}

	addr := strings.TrimSpace(*sockFlag)
	if addr == "" {
		return errors.New("--socket or YIJIE_PLUGIN_SOCKET required")
	}

	srv, err := NewServer(manifest, impl)
	if err != nil {
		return err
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

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigCh)
	go func() {
		<-sigCh
		srv.GracefulStop()
	}()

	return srv.Serve(lis)
}
