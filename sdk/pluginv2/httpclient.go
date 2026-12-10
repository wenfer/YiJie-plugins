package pluginv2

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// EnvOutboundProxySock is set by the core OS sandbox to the Unix domain socket of the outbound allowlist proxy.
const EnvOutboundProxySock = "YIJIE_OUTBOUND_PROXY_SOCK"

// HTTPClient returns an *http.Client routed through the core's Unix-socket outbound proxy
// when YIJIE_OUTBOUND_PROXY_SOCK is set, or a bounded direct client otherwise.
func HTTPClient(timeout ...time.Duration) *http.Client {
	to := 30 * time.Second
	if len(timeout) > 0 && timeout[0] > 0 {
		to = timeout[0]
	}
	sock := strings.TrimSpace(os.Getenv(EnvOutboundProxySock))
	if sock == "" {
		return &http.Client{Timeout: to}
	}
	proxyURL, _ := url.Parse("http://yijie-sandbox-proxy")
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	tr := &http.Transport{
		Proxy: http.ProxyURL(proxyURL),
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", sock)
		},
		ForceAttemptHTTP2:   false,
		MaxIdleConns:        16,
		IdleConnTimeout:     30 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
	}
	return &http.Client{
		Timeout:   to,
		Transport: tr,
	}
}

type permRoundTripper struct {
	base  http.RoundTripper
	perms Permissions
}

func (p *permRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if req == nil || req.URL == nil {
		return nil, fmt.Errorf("request url required")
	}
	if err := CheckNetworkPermission(p.perms, req.URL.String()); err != nil {
		return nil, err
	}
	return p.base.RoundTrip(req)
}

// HTTPClientWithPermissions returns an HTTPClient that additionally enforces manifest network_domains
// on both initial requests and HTTP redirects.
func HTTPClientWithPermissions(perms Permissions, timeout ...time.Duration) *http.Client {
	cli := HTTPClient(timeout...)
	base := cli.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	cli.Transport = &permRoundTripper{
		base:  base,
		perms: perms,
	}
	cli.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return fmt.Errorf("stopped after 5 redirects")
		}
		return CheckNetworkPermission(perms, req.URL.String())
	}
	return cli
}
