package pluginv2

import (
	"context"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

// Client invokes a running yijie.plugin.v2 plugin over UDS (or loopback TCP) gRPC using the JSON codec.
type Client struct {
	conn *grpc.ClientConn
}

// Dial connects to a yijie.plugin.v2 plugin target (e.g. "unix:///path/to/plugin.sock" or "/path/to/plugin.sock").
func Dial(target string, extraOpts ...grpc.DialOption) (*Client, error) {
	t := strings.TrimSpace(target)
	if strings.HasPrefix(t, "/") {
		t = "unix://" + t
	}
	const defaultMaxMsgSize = 16 << 20
	opts := []grpc.DialOption{
		grpc.WithDefaultCallOptions(
			grpc.CallContentSubtype("json"),
			grpc.MaxCallRecvMsgSize(defaultMaxMsgSize),
			grpc.MaxCallSendMsgSize(defaultMaxMsgSize),
		),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	}
	opts = append(opts, extraOpts...)
	conn, err := grpc.NewClient(t, opts...)
	if err != nil {
		return nil, err
	}
	return &Client{conn: conn}, nil
}

// Close closes the underlying gRPC connection.
func (c *Client) Close() error {
	if c != nil && c.conn != nil {
		return c.conn.Close()
	}
	return nil
}

// -----------------------------------------------------------------------------
// PluginCore
// -----------------------------------------------------------------------------

func (c *Client) Handshake(ctx context.Context, req HandshakeRequest) (*HandshakeResponse, error) {
	out := new(HandshakeResponse)
	err := c.conn.Invoke(ctx, "/"+CoreServiceName+"/Handshake", &req, out, grpc.CallContentSubtype("json"))
	return out, err
}

func (c *Client) Health(ctx context.Context) (*HealthResponse, error) {
	out := new(HealthResponse)
	err := c.conn.Invoke(ctx, "/"+CoreServiceName+"/Health", &HealthRequest{}, out, grpc.CallContentSubtype("json"))
	return out, err
}

func (c *Client) QRAuthStart(ctx context.Context, req QRAuthStartRequest) (*QRAuthStartResponse, error) {
	out := new(QRAuthStartResponse)
	err := c.conn.Invoke(ctx, "/"+CoreServiceName+"/QRAuthStart", &req, out, grpc.CallContentSubtype("json"))
	return out, err
}

func (c *Client) QRAuthPoll(ctx context.Context, req QRAuthPollRequest) (*QRAuthPollResponse, error) {
	out := new(QRAuthPollResponse)
	err := c.conn.Invoke(ctx, "/"+CoreServiceName+"/QRAuthPoll", &req, out, grpc.CallContentSubtype("json"))
	return out, err
}

// -----------------------------------------------------------------------------
// CatalogPlugin
// -----------------------------------------------------------------------------

func (c *Client) SearchCatalog(ctx context.Context, req SearchCatalogRequest) (*SearchCatalogResponse, error) {
	out := new(SearchCatalogResponse)
	err := c.conn.Invoke(ctx, "/"+CatalogServiceName+"/SearchCatalog", &req, out, grpc.CallContentSubtype("json"))
	return out, err
}

func (c *Client) GetWorkDetail(ctx context.Context, req GetWorkDetailRequest) (*GetWorkDetailResponse, error) {
	out := new(GetWorkDetailResponse)
	err := c.conn.Invoke(ctx, "/"+CatalogServiceName+"/GetWorkDetail", &req, out, grpc.CallContentSubtype("json"))
	return out, err
}

func (c *Client) ListFeed(ctx context.Context, req ListFeedRequest) (*ListFeedResponse, error) {
	out := new(ListFeedResponse)
	err := c.conn.Invoke(ctx, "/"+CatalogServiceName+"/ListFeed", &req, out, grpc.CallContentSubtype("json"))
	return out, err
}

// -----------------------------------------------------------------------------
// StoragePlugin
// -----------------------------------------------------------------------------

func (c *Client) ListDir(ctx context.Context, req ListDirRequest) (*ListDirResponse, error) {
	out := new(ListDirResponse)
	err := c.conn.Invoke(ctx, "/"+StorageServiceName+"/ListDir", &req, out, grpc.CallContentSubtype("json"))
	return out, err
}

func (c *Client) WatchChanges(ctx context.Context, req WatchChangesRequest) (*WatchChangesResponse, error) {
	out := new(WatchChangesResponse)
	err := c.conn.Invoke(ctx, "/"+StorageServiceName+"/WatchChanges", &req, out, grpc.CallContentSubtype("json"))
	return out, err
}

func (c *Client) ResolveStream(ctx context.Context, req ResolveStreamRequest) (*ResolveStreamResponse, error) {
	out := new(ResolveStreamResponse)
	err := c.conn.Invoke(ctx, "/"+StorageServiceName+"/ResolveStream", &req, out, grpc.CallContentSubtype("json"))
	return out, err
}

// -----------------------------------------------------------------------------
// ResolverPlugin
// -----------------------------------------------------------------------------

func (c *Client) ResolveCandidates(ctx context.Context, req ResolveCandidatesRequest) (*ResolveCandidatesResponse, error) {
	out := new(ResolveCandidatesResponse)
	err := c.conn.Invoke(ctx, "/"+ResolverServiceName+"/ResolveCandidates", &req, out, grpc.CallContentSubtype("json"))
	return out, err
}

// -----------------------------------------------------------------------------
// TransferPlugin
// -----------------------------------------------------------------------------

func (c *Client) SubmitTransfer(ctx context.Context, req SubmitTransferRequest) (*SubmitTransferResponse, error) {
	out := new(SubmitTransferResponse)
	err := c.conn.Invoke(ctx, "/"+TransferServiceName+"/SubmitTransfer", &req, out, grpc.CallContentSubtype("json"))
	return out, err
}

func (c *Client) GetTransferStatus(ctx context.Context, req GetTransferStatusRequest) (*GetTransferStatusResponse, error) {
	out := new(GetTransferStatusResponse)
	err := c.conn.Invoke(ctx, "/"+TransferServiceName+"/GetTransferStatus", &req, out, grpc.CallContentSubtype("json"))
	return out, err
}

func (c *Client) CancelTransfer(ctx context.Context, req CancelTransferRequest) (*CancelTransferResponse, error) {
	out := new(CancelTransferResponse)
	err := c.conn.Invoke(ctx, "/"+TransferServiceName+"/CancelTransfer", &req, out, grpc.CallContentSubtype("json"))
	return out, err
}

// -----------------------------------------------------------------------------
// ArtworkPlugin
// -----------------------------------------------------------------------------

func (c *Client) ListCoverStyles(ctx context.Context, req ListCoverStylesRequest) (*ListCoverStylesResponse, error) {
	out := new(ListCoverStylesResponse)
	err := c.conn.Invoke(ctx, "/"+ArtworkServiceName+"/ListCoverStyles", &req, out, grpc.CallContentSubtype("json"))
	return out, err
}

func (c *Client) GenerateCover(ctx context.Context, req GenerateCoverRequest) (*GenerateCoverResponse, error) {
	out := new(GenerateCoverResponse)
	err := c.conn.Invoke(ctx, "/"+ArtworkServiceName+"/GenerateCover", &req, out, grpc.CallContentSubtype("json"))
	return out, err
}
