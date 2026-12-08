//go:build linux

package plugin

import (
	"context"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const EnvOutboundProxySock = "YIJIE_OUTBOUND_PROXY_SOCK"

// HTTPClient returns an *http.Client routed through the core's Unix-socket outbound proxy
// when running inside the Linux netns sandbox (YIJIE_OUTBOUND_PROXY_SOCK), or a bounded direct client otherwise.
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
