package cloudguard

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const sampleAliyunWAF405 = `<!doctypehtml><html lang="zh-cn"><meta charset="utf-8"><meta http-equiv="X-UA-Compatible"content="IE=edge,chrome=1"><meta name="data-spm"content="a3c0e"><title>405</title><style>a{color:#3b6ea3}</style><body><div class="header"><div class="message"><div id="block_message"></div></div></div><script>var en_tips={block_message:"Sorry, your request has been blocked as it may cause potential threats to the server's security."},cn_tips={block_message:"很抱歉，由于您访问的URL有可能对网站造成安全威胁，您的访问被阻断。"};for(e in"en"===n?en_tips:cn_tips){}</script></body></html>`

func TestGuardConcurrencySpacingAndCancel(t *testing.T) {
	var inFlight atomic.Int32
	var maxInFlight atomic.Int32
	var mu sync.Mutex
	var starts []time.Time

	g := New(Config{
		MinInterval: 40 * time.Millisecond,
		MaxJitter:   20 * time.Millisecond,
		RandFloat64: func() float64 { return 0.5 }, // fixed +10ms => 50ms gap
	})

	var wg sync.WaitGroup
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rel, err := g.Acquire(context.Background())
			if err != nil {
				t.Errorf("Acquire failed: %v", err)
				return
			}
			cur := inFlight.Add(1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			mu.Lock()
			starts = append(starts, time.Now())
			mu.Unlock()
			time.Sleep(15 * time.Millisecond)
			inFlight.Add(-1)
			rel()
		}()
	}
	wg.Wait()

	if maxInFlight.Load() != 1 {
		t.Fatalf("expected max concurrency 1, got %d", maxInFlight.Load())
	}
	if len(starts) != 3 {
		t.Fatalf("expected 3 starts, got %d", len(starts))
	}
	for i := 1; i < len(starts); i++ {
		gap := starts[i].Sub(starts[i-1])
		if gap < 55*time.Millisecond {
			t.Fatalf("expected spacing >= 55ms between req %d and %d, got %v", i-1, i, gap)
		}
	}

	// Verify ctx cancellation while waiting for pacing slot.
	rel, err := g.Acquire(context.Background())
	if err != nil {
		t.Fatalf("Acquire failed: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err = g.Acquire(ctx)
	rel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded, got %v", err)
	}
}

func TestGuardExponentialBackoffAndResetOnSuccess(t *testing.T) {
	now := time.Unix(1700000000, 0)
	g := New(Config{
		InitialCool:   5 * time.Minute,
		MaxCool:       15 * time.Minute,
		BackoffFactor: 2.0,
		NowFunc:       func() time.Time { return now },
	})

	r1 := g.TripRateLimit(0)
	if r1 != now.Add(5*time.Minute).Unix() {
		t.Fatalf("strike 1 reset = %d, want %d", r1, now.Add(5*time.Minute).Unix())
	}
	if err := g.CheckCooldown(); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("expected ErrRateLimited during cooldown, got %v", err)
	}

	// Retry-After larger than exponential backoff should win.
	r2 := g.TripRateLimit(12 * time.Minute)
	if r2 != now.Add(12*time.Minute).Unix() {
		t.Fatalf("strike 2 reset = %d, want %d", r2, now.Add(12*time.Minute).Unix())
	}

	// Strike 3 exponential is 20m, capped at MaxCool 15m.
	r3 := g.TripRateLimit(0)
	if r3 != now.Add(15*time.Minute).Unix() {
		t.Fatalf("strike 3 reset = %d, want %d", r3, now.Add(15*time.Minute).Unix())
	}

	// Advance past cooldown and record success -> strikes reset back to 1 => 5m.
	now = now.Add(16 * time.Minute)
	if err := g.CheckCooldown(); err != nil {
		t.Fatalf("expected cooldown expired, got %v", err)
	}
	g.RecordSuccess()
	r4 := g.TripRateLimit(0)
	if r4 != now.Add(5*time.Minute).Unix() {
		t.Fatalf("after success reset = %d, want %d", r4, now.Add(5*time.Minute).Unix())
	}

	g.Reset()
	if g.ResetUnix() != 0 {
		t.Fatalf("expected ResetUnix=0 after Reset, got %d", g.ResetUnix())
	}
}

func TestWrapTransportWAFAndHTMLHandling(t *testing.T) {
	t.Run("405 aliyun WAF HTML triggers cooldown without leaking HTML", func(t *testing.T) {
		now := time.Unix(1700000000, 0)
		g := New(Config{
			InitialCool: 5 * time.Minute,
			MaxCool:     30 * time.Minute,
			NowFunc:     func() time.Time { return now },
		})
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			if r.Header.Get("Referer") != "https://115.com/" {
				t.Errorf("expected default Referer, got %q", r.Header.Get("Referer"))
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusMethodNotAllowed)
			_, _ = io.WriteString(w, sampleAliyunWAF405)
		}))
		defer srv.Close()

		cli := &http.Client{
			Transport: WrapTransport(srv.Client().Transport, TransportOptions{
				Guard:          g,
				DefaultHeaders: map[string]string{"Referer": "https://115.com/"},
				CheckHTMLWAF:   true,
			}),
		}

		_, err := cli.Get(srv.URL + "/files")
		var rlErr *RateLimitError
		if !errors.As(err, &rlErr) || !errors.Is(err, ErrRateLimited) {
			t.Fatalf("expected RateLimitError, got %v", err)
		}
		if rlErr.StatusCode != http.StatusMethodNotAllowed || rlErr.ResetUnix != now.Add(5*time.Minute).Unix() {
			t.Fatalf("unexpected RateLimitError: %+v", rlErr)
		}
		if strings.Contains(strings.ToLower(err.Error()), "doctype") {
			t.Fatalf("error leaked HTML: %s", err.Error())
		}

		// Subsequent request during cooldown must short-circuit without hitting server.
		_, err2 := cli.Get(srv.URL + "/files")
		if !errors.Is(err2, ErrRateLimited) || hits.Load() != 1 {
			t.Fatalf("expected short-circuit during cooldown with 1 hit, got hits=%d err=%v", hits.Load(), err2)
		}
	})

	t.Run("429 respects Retry-After", func(t *testing.T) {
		now := time.Unix(1700000000, 0)
		g := New(Config{
			InitialCool: 1 * time.Minute,
			MaxCool:     30 * time.Minute,
			NowFunc:     func() time.Time { return now },
		})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "600")
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		defer srv.Close()

		cli := &http.Client{
			Transport: WrapTransport(srv.Client().Transport, TransportOptions{
				Guard:        g,
				CheckHTMLWAF: true,
			}),
		}
		_, err := cli.Get(srv.URL)
		var rlErr *RateLimitError
		if !errors.As(err, &rlErr) || rlErr.ResetUnix != now.Add(600*time.Second).Unix() {
			t.Fatalf("expected Retry-After=600s, got %+v err=%v", rlErr, err)
		}
	})

	t.Run("403 HTML WAF triggers cooldown", func(t *testing.T) {
		g := New(Config{InitialCool: 2 * time.Minute})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, "<html><body>Forbidden</body></html>")
		}))
		defer srv.Close()

		cli := &http.Client{
			Transport: WrapTransport(srv.Client().Transport, TransportOptions{
				Guard:        g,
				CheckHTMLWAF: true,
			}),
		}
		_, err := cli.Get(srv.URL)
		if !errors.Is(err, ErrRateLimited) || g.ResetUnix() == 0 {
			t.Fatalf("expected ErrRateLimited and cooldown for 403 HTML, got err=%v reset=%d", err, g.ResetUnix())
		}
	})

	t.Run("200 acw_sc__v2 JS challenge triggers cooldown", func(t *testing.T) {
		g := New(Config{InitialCool: 2 * time.Minute})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, "<html><script>document.cookie='acw_sc__v2=1234';</script></html>")
		}))
		defer srv.Close()

		cli := &http.Client{
			Transport: WrapTransport(srv.Client().Transport, TransportOptions{
				Guard:        g,
				CheckHTMLWAF: true,
			}),
		}
		_, err := cli.Get(srv.URL)
		if !errors.Is(err, ErrRateLimited) || g.ResetUnix() == 0 {
			t.Fatalf("expected ErrRateLimited for acw_sc__v2 challenge, got err=%v reset=%d", err, g.ResetUnix())
		}
	})

	t.Run("502 plain HTML returns clean error without tripping cooldown", func(t *testing.T) {
		g := New(Config{InitialCool: 2 * time.Minute})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, "<!doctype html><html><title>502 Bad Gateway</title><body>oops</body></html>")
		}))
		defer srv.Close()

		cli := &http.Client{
			Transport: WrapTransport(srv.Client().Transport, TransportOptions{
				Guard:        g,
				CheckHTMLWAF: true,
			}),
		}
		_, err := cli.Get(srv.URL)
		if err == nil {
			t.Fatal("expected error for 502 HTML")
		}
		if errors.Is(err, ErrRateLimited) || g.ResetUnix() != 0 {
			t.Fatalf("502 plain HTML must not trip cooldown, got err=%v reset=%d", err, g.ResetUnix())
		}
		if strings.Contains(strings.ToLower(err.Error()), "html") || strings.Contains(err.Error(), "oops") {
			t.Fatalf("502 error leaked HTML: %s", err.Error())
		}
	})

	t.Run("normal JSON response passes through intact", func(t *testing.T) {
		g := New(Config{InitialCool: 2 * time.Minute})
		wantBody := `{"state":true,"data":[{"n":"Movie.mkv"}]}`
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, wantBody)
		}))
		defer srv.Close()

		cli := &http.Client{
			Transport: WrapTransport(srv.Client().Transport, TransportOptions{
				Guard:        g,
				CheckHTMLWAF: true,
			}),
		}
		resp, err := cli.Get(srv.URL)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		defer resp.Body.Close()
		got, _ := io.ReadAll(resp.Body)
		if string(got) != wantBody {
			t.Fatalf("got body %q, want %q", string(got), wantBody)
		}
	})
}

func TestIsRateLimitErrorAndSanitizeError(t *testing.T) {
	if IsRateLimitError(errors.New("file 140599 not found")) {
		t.Fatal("file ID containing 405 must not be classified as rate limit")
	}
	for _, msg := range []string{
		sampleAliyunWAF405,
		"HTTP 405",
		"429 too many requests",
		`{"state":false,"errno":911}`,
		"触发滑动验证",
	} {
		if !IsRateLimitError(errors.New(msg)) {
			t.Fatalf("expected rate limit match for %q", msg)
		}
	}

	sanHTML := SanitizeError(errors.New(sampleAliyunWAF405))
	if strings.Contains(strings.ToLower(sanHTML), "doctype") || !strings.Contains(sanHTML, "WAF") || !strings.Contains(sanHTML, "405") {
		t.Fatalf("unexpected sanitized WAF HTML: %q", sanHTML)
	}

	sanURL := SanitizeError(errors.New(`failed https://example.com/path?token=secret&a=1; UID=12345; SEID=abc; mykey=xyz`), "mykey")
	if strings.Contains(sanURL, "secret") || strings.Contains(sanURL, "12345") || strings.Contains(sanURL, "abc") || strings.Contains(sanURL, "xyz") {
		t.Fatalf("secret leaked in sanitized error: %q", sanURL)
	}
	if !strings.Contains(sanURL, "https://example.com/path?[redacted]") {
		t.Fatalf("expected redacted query string, got %q", sanURL)
	}

	// Plain '?' outside URLs must not be truncated.
	plainQ := SanitizeError(errors.New(`expr "en"===n?a:b`))
	if plainQ != `expr "en"===n?a:b` {
		t.Fatalf("plain '?' was unexpectedly mangled: %q", plainQ)
	}

	cdMsg := FormatCooldownMessage("115", 1700000300, time.Unix(1700000000, 0))
	if !strings.Contains(cdMsg, "风控") || !strings.Contains(cdMsg, "5 分钟") {
		t.Fatalf("unexpected cooldown message: %q", cdMsg)
	}
}
