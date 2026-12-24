package cloudguard

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	defaultInitialCool = 5 * time.Minute
	defaultMaxCool     = 60 * time.Minute
	defaultBackoff     = 2.0
	maxPeekBytes       = 4096
	maxSanitizedRunes  = 512
	maxTitleRunes      = 64
)

// ErrRateLimited indicates an upstream cloud provider rate limit or WAF block.
var ErrRateLimited = errors.New("cloud provider rate limited or blocked by WAF")

// RateLimitError carries structured metadata for a rate limit or WAF block event.
type RateLimitError struct {
	StatusCode int
	ResetUnix  int64
	Reason     string
}

func (e *RateLimitError) Error() string {
	if e == nil {
		return ErrRateLimited.Error()
	}
	if e.Reason != "" {
		return fmt.Sprintf("%s: %s", ErrRateLimited.Error(), e.Reason)
	}
	if e.StatusCode > 0 {
		return fmt.Sprintf("%s: HTTP %d", ErrRateLimited.Error(), e.StatusCode)
	}
	return ErrRateLimited.Error()
}

func (e *RateLimitError) Unwrap() error {
	return ErrRateLimited
}

// Config configures a per-account Guard controlling concurrency, pacing, and cooldown backoff.
type Config struct {
	MinInterval   time.Duration
	MaxJitter     time.Duration
	InitialCool   time.Duration
	MaxCool       time.Duration
	BackoffFactor float64
	NowFunc       func() time.Time
	RandFloat64   func() float64
}

// Guard enforces max concurrency 1, minimum request spacing with jitter, and exponential cooldown backoff.
type Guard struct {
	minInterval   time.Duration
	maxJitter     time.Duration
	initialCool   time.Duration
	maxCool       time.Duration
	backoffFactor float64
	nowFunc       func() time.Time
	randFloat64   func() float64

	sem chan struct{}

	mu            sync.Mutex
	resetUnix     int64
	strikes       int
	nextAllowedAt time.Time
}

// New creates a Guard with normalized defaults.
func New(cfg Config) *Guard {
	initialCool := cfg.InitialCool
	if initialCool <= 0 {
		initialCool = defaultInitialCool
	}
	maxCool := cfg.MaxCool
	if maxCool < initialCool {
		if defaultMaxCool >= initialCool {
			maxCool = defaultMaxCool
		} else {
			maxCool = initialCool
		}
	}
	backoff := cfg.BackoffFactor
	if backoff < 1.0 {
		backoff = defaultBackoff
	}
	maxJitter := cfg.MaxJitter
	if maxJitter < 0 {
		maxJitter = 0
	}
	minInterval := cfg.MinInterval
	if minInterval < 0 {
		minInterval = 0
	}
	nowFunc := cfg.NowFunc
	if nowFunc == nil {
		nowFunc = time.Now
	}
	randFn := cfg.RandFloat64
	if randFn == nil {
		randFn = rand.Float64
	}
	return &Guard{
		minInterval:   minInterval,
		maxJitter:     maxJitter,
		initialCool:   initialCool,
		maxCool:       maxCool,
		backoffFactor: backoff,
		nowFunc:       nowFunc,
		randFloat64:   randFn,
		sem:           make(chan struct{}, 1),
	}
}

func (g *Guard) now() time.Time {
	if g == nil || g.nowFunc == nil {
		return time.Now()
	}
	return g.nowFunc()
}

// CheckCooldown returns a RateLimitError if the guard is currently in cooldown.
func (g *Guard) CheckCooldown() error {
	if g == nil {
		return nil
	}
	nowUnix := g.now().Unix()
	g.mu.Lock()
	resetUnix := g.resetUnix
	g.mu.Unlock()
	if nowUnix < resetUnix {
		return &RateLimitError{
			ResetUnix: resetUnix,
			Reason:    "cooldown",
		}
	}
	return nil
}

// ResetUnix returns the active cooldown expiry unix timestamp, or 0 if not cooling down.
func (g *Guard) ResetUnix() int64 {
	if g == nil {
		return 0
	}
	nowUnix := g.now().Unix()
	g.mu.Lock()
	resetUnix := g.resetUnix
	g.mu.Unlock()
	if resetUnix > nowUnix {
		return resetUnix
	}
	return 0
}

// Acquire serializes access to the upstream account, checks cooldown, and enforces minimum spacing.
func (g *Guard) Acquire(ctx context.Context) (func(), error) {
	if g == nil {
		return func() {}, nil
	}
	if err := g.CheckCooldown(); err != nil {
		return nil, err
	}
	select {
	case g.sem <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	if err := g.CheckCooldown(); err != nil {
		<-g.sem
		return nil, err
	}

	if g.minInterval > 0 {
		g.mu.Lock()
		wait := g.nextAllowedAt.Sub(g.now())
		g.mu.Unlock()
		if wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				<-g.sem
				return nil, ctx.Err()
			case <-timer.C:
			}
		}
	}

	var once sync.Once
	release := func() {
		once.Do(func() {
			if g.minInterval > 0 {
				delay := g.minInterval
				if g.maxJitter > 0 {
					f := g.randFloat64()
					if f < 0 {
						f = 0
					} else if f > 1 {
						f = 1
					}
					delay += time.Duration(f * float64(g.maxJitter))
				}
				g.mu.Lock()
				g.nextAllowedAt = g.now().Add(delay)
				g.mu.Unlock()
			}
			<-g.sem
		})
	}
	return release, nil
}

// TripRateLimit increments the strike count and extends cooldown with exponential backoff.
func (g *Guard) TripRateLimit(retryAfter time.Duration) int64 {
	if g == nil {
		return 0
	}
	nowUnix := g.now().Unix()
	g.mu.Lock()
	defer g.mu.Unlock()

	g.strikes++
	cool := g.initialCool
	for i := 1; i < g.strikes && cool < g.maxCool; i++ {
		nextCool := time.Duration(float64(cool) * g.backoffFactor)
		if nextCool <= cool || nextCool > g.maxCool {
			cool = g.maxCool
			break
		}
		cool = nextCool
	}
	if cool > g.maxCool {
		cool = g.maxCool
	}

	retryCap := g.maxCool
	if retryCap < 24*time.Hour {
		retryCap = 24 * time.Hour
	}
	if retryAfter > cool {
		cool = retryAfter
		if cool > retryCap {
			cool = retryCap
		}
	}

	next := nowUnix + int64(math.Ceil(cool.Seconds()))
	if next > g.resetUnix {
		g.resetUnix = next
	}
	return g.resetUnix
}

// RecordSuccess clears accumulated strikes once the cooldown period has elapsed.
func (g *Guard) RecordSuccess() {
	if g == nil {
		return
	}
	nowUnix := g.now().Unix()
	g.mu.Lock()
	if nowUnix >= g.resetUnix {
		g.strikes = 0
	}
	g.mu.Unlock()
}

// Reset clears cooldown, strike count, and pacing state (e.g., after credential change).
func (g *Guard) Reset() {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.resetUnix = 0
	g.strikes = 0
	g.nextAllowedAt = time.Time{}
	g.mu.Unlock()
}

// TransportOptions configures WrapTransport.
type TransportOptions struct {
	Guard          *Guard
	DefaultHeaders map[string]string
	HeaderHosts    []string
	CheckHTMLWAF   bool
}

type guardTransport struct {
	base           http.RoundTripper
	guard          *Guard
	defaultHeaders map[string]string
	headerHosts    []string
	checkHTMLWAF   bool
}

// WrapTransport wraps base with Guard pacing/cooldown, default headers, and WAF/HTML interception.
func WrapTransport(base http.RoundTripper, opts TransportOptions) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	var hdrs map[string]string
	if len(opts.DefaultHeaders) > 0 {
		hdrs = make(map[string]string, len(opts.DefaultHeaders))
		for k, v := range opts.DefaultHeaders {
			hdrs[k] = v
		}
	}
	var hosts []string
	for _, h := range opts.HeaderHosts {
		trimmed := strings.ToLower(strings.TrimSpace(h))
		if trimmed != "" {
			hosts = append(hosts, trimmed)
		}
	}
	return &guardTransport{
		base:           base,
		guard:          opts.Guard,
		defaultHeaders: hdrs,
		headerHosts:    hosts,
		checkHTMLWAF:   opts.CheckHTMLWAF,
	}
}

func (t *guardTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.guard != nil {
		release, err := t.guard.Acquire(req.Context())
		if err != nil {
			return nil, err
		}
		defer release()
	}

	if len(t.defaultHeaders) > 0 && req.URL != nil && hostMatches(req.URL.Hostname(), t.headerHosts) {
		var cloned *http.Request
		for k, v := range t.defaultHeaders {
			if req.Header.Get(k) == "" {
				if cloned == nil {
					cloned = req.Clone(req.Context())
				}
				cloned.Header.Set(k, v)
			}
		}
		if cloned != nil {
			req = cloned
		}
	}

	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}

	retryAfter := parseRetryAfter(resp.Header.Get("Retry-After"), t.guard.now())

	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusMethodNotAllowed {
		if resp.Body != nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxPeekBytes))
			_ = resp.Body.Close()
		}
		var resetUnix int64
		if t.guard != nil {
			resetUnix = t.guard.TripRateLimit(retryAfter)
		}
		return nil, &RateLimitError{
			StatusCode: resp.StatusCode,
			ResetUnix:  resetUnix,
			Reason:     fmt.Sprintf("HTTP %d", resp.StatusCode),
		}
	}

	if t.checkHTMLWAF && resp.Body != nil {
		ct := strings.ToLower(resp.Header.Get("Content-Type"))
		isHTMLType := strings.Contains(ct, "text/html") || strings.Contains(ct, "application/xhtml")
		if resp.StatusCode == http.StatusForbidden || isHTMLType {
			peek, readErr := io.ReadAll(io.LimitReader(resp.Body, maxPeekBytes))
			if readErr == nil || len(peek) > 0 {
				if HasWAFSignature(peek) || (resp.StatusCode == http.StatusForbidden && IsHTMLBytes(peek)) {
					_ = resp.Body.Close()
					var resetUnix int64
					if t.guard != nil {
						resetUnix = t.guard.TripRateLimit(retryAfter)
					}
					return nil, &RateLimitError{
						StatusCode: resp.StatusCode,
						ResetUnix:  resetUnix,
						Reason:     fmt.Sprintf("HTTP %d WAF", resp.StatusCode),
					}
				}
				if resp.StatusCode >= 400 && IsHTMLBytes(peek) {
					_ = resp.Body.Close()
					return nil, fmt.Errorf("上游服务异常 (HTTP %d)", resp.StatusCode)
				}
			}
			resp.Body = &replayReadCloser{
				Reader: io.MultiReader(bytes.NewReader(peek), resp.Body),
				closer: resp.Body,
			}
		}
	}

	if resp.StatusCode >= 200 && resp.StatusCode < 400 && t.guard != nil {
		t.guard.RecordSuccess()
	}
	return resp, nil
}

type replayReadCloser struct {
	io.Reader
	closer io.Closer
}

func (r *replayReadCloser) Close() error {
	return r.closer.Close()
}

func hostMatches(host string, patterns []string) bool {
	if len(patterns) == 0 {
		return true
	}
	h := strings.ToLower(strings.TrimSpace(host))
	for _, p := range patterns {
		if strings.HasPrefix(p, ".") {
			if strings.HasSuffix(h, p) || h == strings.TrimPrefix(p, ".") {
				return true
			}
		} else if h == p {
			return true
		}
	}
	return false
}

func parseRetryAfter(raw string, now time.Time) time.Duration {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0
	}
	if secs, err := strconv.Atoi(s); err == nil {
		if secs <= 0 {
			return 0
		}
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(s); err == nil {
		if d := t.Sub(now); d > 0 {
			return d
		}
	}
	return 0
}

var htmlMarkers = []string{
	"<!doctype",
	"<html",
	"<head>",
	"<body>",
}

// IsHTMLBytes reports whether b appears to contain an HTML document.
func IsHTMLBytes(b []byte) bool {
	return LooksLikeHTML(string(b))
}

// LooksLikeHTML reports whether s appears to contain an HTML document.
func LooksLikeHTML(s string) bool {
	lower := strings.ToLower(s)
	for _, m := range htmlMarkers {
		if strings.Contains(lower, m) {
			return true
		}
	}
	return false
}

var wafSignatures = []string{
	"errors.aliyun.com",
	"block_message",
	"您的访问被阻断",
	"request has been blocked",
	"acw_sc__v2",
	"<title>405</title>",
	"<title>403",
	"<title>429",
	"安全验证",
	"滑动验证",
	"人机验证",
	"captcha",
	"waf",
}

// HasWAFSignature reports whether b contains known WAF or anti-bot challenge markers.
func HasWAFSignature(b []byte) bool {
	lower := strings.ToLower(string(b))
	for _, sig := range wafSignatures {
		if strings.Contains(lower, sig) {
			return true
		}
	}
	return false
}

var rateLimitNeedles = []string{
	"429",
	"too many",
	"rate limit",
	"rate_limit",
	"ratelimit",
	"<title>405</title>",
	"http 405",
	"http=405",
	"status 405",
	"405 method not allowed",
	"errors.aliyun.com",
	"block_message",
	"您的访问被阻断",
	"request has been blocked",
	"acw_sc__v2",
	"waf",
	"限流",
	"风控",
	"频繁",
	"异常操作",
	"滑动验证",
	"安全验证",
	"人机验证",
	"账号异常",
	"captcha",
	"访问受限",
	`"errno":911`,
	`"errno": 911`,
	`"code":911`,
	`"code": 911`,
}

// IsRateLimitError reports whether err represents a rate limit, risk control, or WAF block.
func IsRateLimitError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrRateLimited) {
		return true
	}
	msg := strings.ToLower(err.Error())
	for _, needle := range rateLimitNeedles {
		if strings.Contains(msg, needle) {
			return true
		}
	}
	return false
}

var (
	urlQueryRe = regexp.MustCompile(`(https?://[^\s"'<>?]+)\?[^\s"'<>]*`)
	htmlTitle  = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	baseKeys   = []string{"UID", "CID", "SEID", "KID"}
)

func extractHTMLTitle(s string) string {
	m := htmlTitle.FindStringSubmatch(s)
	if len(m) != 2 {
		return ""
	}
	t := strings.Join(strings.Fields(strings.TrimSpace(m[1])), " ")
	return truncateRunes(t, maxTitleRunes)
}

func truncateRunes(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	return string(r[:max]) + "..."
}

// SanitizeError strips HTML bodies, redacts URL query strings and secret key/value pairs, and bounds length.
func SanitizeError(err error, extraSecretKeys ...string) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	if LooksLikeHTML(msg) {
		title := extractHTMLTitle(msg)
		prefix := "上游返回非预期 HTML 响应"
		if HasWAFSignature([]byte(msg)) {
			prefix = "上游返回风控/WAF 拦截页面"
		}
		if title != "" {
			return fmt.Sprintf("%s (%s)", prefix, title)
		}
		return prefix
	}

	msg = urlQueryRe.ReplaceAllString(msg, `$1?[redacted]`)

	seen := make(map[string]struct{}, len(baseKeys)+len(extraSecretKeys))
	keys := make([]string, 0, len(baseKeys)+len(extraSecretKeys))
	for _, k := range append(append([]string(nil), baseKeys...), extraSecretKeys...) {
		tk := strings.TrimSpace(k)
		if tk == "" {
			continue
		}
		lk := strings.ToLower(tk)
		if _, ok := seen[lk]; ok {
			continue
		}
		seen[lk] = struct{}{}
		keys = append(keys, regexp.QuoteMeta(tk))
	}
	if len(keys) > 0 {
		secretRe := regexp.MustCompile(`(?i)\b(` + strings.Join(keys, "|") + `)=[^&\s;"'<>]+`)
		msg = secretRe.ReplaceAllString(msg, `$1=[redacted]`)
	}

	return truncateRunes(msg, maxSanitizedRunes)
}

// FormatCooldownMessage formats a user-facing cooldown message containing risk-control keywords.
func FormatCooldownMessage(providerName string, resetUnix int64, now time.Time) string {
	name := strings.TrimSpace(providerName)
	if name == "" {
		name = "云盘"
	}
	remain := time.Duration(resetUnix-now.Unix()) * time.Second
	if remain <= 0 {
		return fmt.Sprintf("%s 触发风控/WAF 限流，已暂停请求，请稍后重试", name)
	}
	if remain >= time.Minute {
		mins := int(math.Ceil(remain.Minutes()))
		return fmt.Sprintf("%s 触发风控/WAF 限流，已暂停请求（预计 %d 分钟后重试）", name, mins)
	}
	secs := int(math.Ceil(remain.Seconds()))
	return fmt.Sprintf("%s 触发风控/WAF 限流，已暂停请求（预计 %d 秒后重试）", name, secs)
}
