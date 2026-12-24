package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wenfer/YiJie-plugins/plugins/artwork/covergen/style"
	"github.com/wenfer/YiJie-plugins/sdk/pluginv2"
	"golang.org/x/image/font/opentype"
	_ "golang.org/x/image/webp"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	minCanvasWidth  = 256
	maxCanvasWidth  = 3840
	minCanvasHeight = 144
	maxCanvasHeight = 2160
	maxPostersCount = 12
	maxPosterBytes  = 15 << 20
)

var pluginVersion = "26.50.1"

func buildManifest() pluginv2.Manifest {
	styleIDs := style.DefaultRegistry().IDs()
	return pluginv2.Manifest{
		ID:              "covergen-artwork",
		Name:            "媒体库封面生成",
		Version:         pluginVersion,
		ContractVersion: pluginv2.ContractVersion,
		Entrypoint:      "covergen-plugin",
		Description:     "根据影视海报和标题生成多种风格的媒体库封面",
		Capabilities:    []string{pluginv2.CapabilityArtwork},
		ConfigSchema: []pluginv2.ConfigField{
			{
				Key:         "default_style",
				Label:       "默认风格",
				Type:        "select",
				Default:     "poster-collage",
				Options:     styleIDs,
				Description: "未指定风格时使用的封面样式",
			},
			{
				Key:     "output_format",
				Label:   "图片格式",
				Type:    "select",
				Default: "png",
				Options: []string{"png", "jpeg"},
			},
			{
				Key:         "width",
				Label:       "默认宽度",
				Type:        "number",
				Default:     "1280",
				Description: "单位为像素",
			},
			{
				Key:         "height",
				Label:       "默认高度",
				Type:        "number",
				Default:     "720",
				Description: "单位为像素",
			},
			{
				Key:         "font_path",
				Label:       "中文字体路径",
				Type:        "string",
				Description: "本地 TTF 或 OTF 字体路径，留空使用内置中文字体",
			},
			{
				Key:         "subtitle_font_path",
				Label:       "英文字体路径",
				Type:        "string",
				Description: "副标题专用字体，留空与主字体一致",
			},
			{
				Key:         "jpeg_quality",
				Label:       "JPEG 质量",
				Type:        "number",
				Default:     "90",
				Description: "1 到 100，仅输出 JPEG 时生效",
			},
			{
				Key:         "poster_timeout_sec",
				Label:       "拉图超时（秒）",
				Type:        "number",
				Default:     "15",
				Description: "下载远程海报图片的最长等待时间",
			},
		},
		Permissions: pluginv2.Permissions{
			NetworkDomains: []string{"*"},
			ReadPaths:      []string{"/usr/share/fonts", "/usr/local/share/fonts"},
			ResourceLimits: &pluginv2.ResourceLimits{
				MaxMemoryMB:  384,
				MaxCPUMilli:  1000,
				MaxOpenFiles: 128,
				MaxPids:      64,
			},
		},
		Sandbox: &pluginv2.SandboxMeta{
			RequireOutboundProxy: true,
			AllowDegraded:        true,
		},
	}
}

type coverConfig struct {
	defaultStyle string
	outputFormat string
	width        int
	height       int
	jpegQuality  int
	posterTimout time.Duration
	titleFont    *opentype.Font
	subFont      *opentype.Font
}

type covergenPlugin struct {
	mu       sync.RWMutex
	registry *style.Registry
	perms    pluginv2.Permissions
	cfg      coverConfig
	httpCli  *http.Client
}

func newCovergenPlugin(perms pluginv2.Permissions) *covergenPlugin {
	return &covergenPlugin{
		registry: style.DefaultRegistry(),
		perms:    perms,
		cfg: coverConfig{
			defaultStyle: "poster-collage",
			outputFormat: "png",
			width:        1280,
			height:       720,
			jpegQuality:  90,
			posterTimout: 15 * time.Second,
		},
		httpCli: pluginv2.HTTPClientWithPermissions(perms, 15*time.Second),
	}
}

func (p *covergenPlugin) Configure(_ context.Context, raw map[string]string) error {
	next := coverConfig{
		defaultStyle: "poster-collage",
		outputFormat: "png",
		width:        1280,
		height:       720,
		jpegQuality:  90,
		posterTimout: 15 * time.Second,
	}

	if v := strings.TrimSpace(raw["default_style"]); v != "" {
		if _, ok := p.registry.Get(v); !ok {
			return fmt.Errorf("未知默认风格 %q", v)
		}
		next.defaultStyle = strings.ToLower(v)
	}

	if v := strings.TrimSpace(raw["output_format"]); v != "" {
		fmtNorm, err := normalizeImageFormat(v)
		if err != nil {
			return err
		}
		next.outputFormat = fmtNorm
	}

	if v := strings.TrimSpace(raw["width"]); v != "" {
		w, err := strconv.Atoi(v)
		if err != nil || w < minCanvasWidth || w > maxCanvasWidth {
			return fmt.Errorf("默认宽度必须在 %d 到 %d 之间", minCanvasWidth, maxCanvasWidth)
		}
		next.width = w
	}

	if v := strings.TrimSpace(raw["height"]); v != "" {
		h, err := strconv.Atoi(v)
		if err != nil || h < minCanvasHeight || h > maxCanvasHeight {
			return fmt.Errorf("默认高度必须在 %d 到 %d 之间", minCanvasHeight, maxCanvasHeight)
		}
		next.height = h
	}

	if v := strings.TrimSpace(raw["jpeg_quality"]); v != "" {
		q, err := strconv.Atoi(v)
		if err != nil || q < 1 || q > 100 {
			return errors.New("JPEG 质量必须在 1 到 100 之间")
		}
		next.jpegQuality = q
	}

	if v := strings.TrimSpace(raw["poster_timeout_sec"]); v != "" {
		sec, err := strconv.Atoi(v)
		if err != nil || sec < 1 || sec > 120 {
			return errors.New("拉图超时（秒）必须在 1 到 120 之间")
		}
		next.posterTimout = time.Duration(sec) * time.Second
	}

	titleFont, err := style.LoadFont(raw["font_path"])
	if err != nil {
		return fmt.Errorf("加载中文字体失败: %w", err)
	}
	next.titleFont = titleFont

	if subPath := strings.TrimSpace(raw["subtitle_font_path"]); subPath != "" {
		subFont, err := style.LoadFont(subPath)
		if err != nil {
			return fmt.Errorf("加载英文字体失败: %w", err)
		}
		next.subFont = subFont
	}

	p.mu.Lock()
	p.cfg = next
	p.httpCli = pluginv2.HTTPClientWithPermissions(p.perms, next.posterTimout)
	p.mu.Unlock()
	return nil
}

func (p *covergenPlugin) Health(_ context.Context) (*pluginv2.HealthResponse, error) {
	if _, err := style.DefaultFont(); err != nil {
		return &pluginv2.HealthResponse{
			Healthy: false,
			Message: fmt.Sprintf("内置字体加载异常: %v", err),
		}, nil
	}
	return &pluginv2.HealthResponse{
		Healthy: true,
		Message: fmt.Sprintf("已就绪，内置 %d 套封面风格", len(p.registry.List())),
	}, nil
}

func (p *covergenPlugin) ListCoverStyles(_ context.Context, _ pluginv2.ListCoverStylesRequest) (*pluginv2.ListCoverStylesResponse, error) {
	return &pluginv2.ListCoverStylesResponse{
		Styles: p.registry.List(),
	}, nil
}

func (p *covergenPlugin) GenerateCover(ctx context.Context, req pluginv2.GenerateCoverRequest) (*pluginv2.GenerateCoverResponse, error) {
	title := strings.TrimSpace(req.LibraryName)
	if title == "" {
		return nil, status.Error(codes.InvalidArgument, "library_name 不能为空")
	}

	p.mu.RLock()
	cfg := p.cfg
	cli := p.httpCli
	p.mu.RUnlock()

	styleID := strings.TrimSpace(req.StyleID)
	if styleID == "" {
		styleID = cfg.defaultStyle
	}
	preset, ok := p.registry.Get(styleID)
	if !ok {
		return nil, status.Errorf(codes.InvalidArgument, "未知封面风格 %q", styleID)
	}

	w := int(req.Width)
	if w == 0 {
		w = cfg.width
	}
	h := int(req.Height)
	if h == 0 {
		h = cfg.height
	}
	if w < minCanvasWidth || w > maxCanvasWidth || h < minCanvasHeight || h > maxCanvasHeight {
		return nil, status.Errorf(codes.InvalidArgument, "封面尺寸 %dx%d 超出允许范围 (%d-%d x %d-%d)", w, h, minCanvasWidth, maxCanvasWidth, minCanvasHeight, maxCanvasHeight)
	}

	outFmt := cfg.outputFormat
	if strings.TrimSpace(req.Format) != "" {
		var err error
		outFmt, err = normalizeImageFormat(req.Format)
		if err != nil {
			return nil, status.Error(codes.InvalidArgument, err.Error())
		}
	}

	var accentPtr *color.NRGBA
	if strings.TrimSpace(req.AccentColor) != "" {
		c, err := style.ParseHexColor(req.AccentColor)
		if err != nil {
			return nil, status.Errorf(codes.InvalidArgument, "强调色格式无效: %v", err)
		}
		accentPtr = &c
	}

	posters, warnings := p.loadPosters(ctx, cli, req.Posters)

	res, err := preset.Render(style.RenderInput{
		Title:        title,
		Subtitle:     strings.TrimSpace(req.Subtitle),
		Badge:        strings.TrimSpace(req.Badge),
		Posters:      posters,
		Width:        w,
		Height:       h,
		AccentColor:  accentPtr,
		TitleFont:    cfg.titleFont,
		SubtitleFont: cfg.subFont,
		Options:      req.Options,
	})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "渲染封面失败: %v", err)
	}

	encoded, contentType, err := encodeCoverImage(res.Image, outFmt, cfg.jpegQuality)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "编码图片失败: %v", err)
	}

	meta := map[string]string{
		"posters_loaded": strconv.Itoa(len(posters)),
	}
	if len(warnings) > 0 {
		meta["poster_warnings"] = strings.Join(warnings, "; ")
	}

	return &pluginv2.GenerateCoverResponse{
		ImageBase64: base64.StdEncoding.EncodeToString(encoded),
		ContentType: contentType,
		Width:       int32(res.Image.Bounds().Dx()),
		Height:      int32(res.Image.Bounds().Dy()),
		StyleID:     res.StyleID,
		AccentColor: res.AccentHex,
		Metadata:    meta,
	}, nil
}

func (p *covergenPlugin) loadPosters(ctx context.Context, cli *http.Client, inputs []pluginv2.CoverPosterInput) ([]image.Image, []string) {
	limit := min(len(inputs), maxPostersCount)
	posters := make([]image.Image, 0, limit)
	var warnings []string

	for i := 0; i < limit; i++ {
		item := inputs[i]
		var (
			img image.Image
			err error
		)
		if b64 := strings.TrimSpace(item.ImageBase64); b64 != "" {
			img, err = decodeBase64Image(b64)
		} else if rawURL := strings.TrimSpace(item.URL); rawURL != "" {
			img, err = fetchRemoteImage(ctx, cli, rawURL, item.Headers)
		} else {
			continue
		}
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("poster[%d]: %v", i, err))
			continue
		}
		posters = append(posters, img)
	}
	if len(inputs) > maxPostersCount {
		warnings = append(warnings, fmt.Sprintf("posters truncated to %d", maxPostersCount))
	}
	return posters, warnings
}

func normalizeImageFormat(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "png":
		return "png", nil
	case "jpeg", "jpg":
		return "jpeg", nil
	default:
		return "", fmt.Errorf("不支持的图片格式 %q（仅支持 png 或 jpeg）", raw)
	}
}

func decodeBase64Image(raw string) (image.Image, error) {
	payload := strings.TrimSpace(raw)
	if strings.HasPrefix(strings.ToLower(payload), "data:") {
		if idx := strings.Index(payload, ","); idx >= 0 {
			payload = payload[idx+1:]
		}
	}
	decoded, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		decoded, err = base64.RawStdEncoding.DecodeString(payload)
		if err != nil {
			return nil, fmt.Errorf("base64 解码失败: %w", err)
		}
	}
	if len(decoded) > maxPosterBytes {
		return nil, errors.New("海报图片体积超过限制")
	}
	img, _, err := image.Decode(bytes.NewReader(decoded))
	if err != nil {
		return nil, fmt.Errorf("解码图片失败: %w", err)
	}
	return img, nil
}

func fetchRemoteImage(ctx context.Context, cli *http.Client, targetURL string, headers map[string]string) (image.Image, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "YiJie-CoverGen/2.0")
	for k, v := range headers {
		if strings.TrimSpace(k) != "" {
			req.Header.Set(k, v)
		}
	}
	resp, err := cli.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxPosterBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxPosterBytes {
		return nil, errors.New("远程图片超过 15MB 限制")
	}
	img, _, err := image.Decode(bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("解码远程图片失败: %w", err)
	}
	return img, nil
}

func encodeCoverImage(img image.Image, format string, jpegQuality int) ([]byte, string, error) {
	var buf bytes.Buffer
	switch format {
	case "jpeg":
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: jpegQuality}); err != nil {
			return nil, "", err
		}
		return buf.Bytes(), "image/jpeg", nil
	default:
		if err := png.Encode(&buf, img); err != nil {
			return nil, "", err
		}
		return buf.Bytes(), "image/png", nil
	}
}

func main() {
	manifest := buildManifest()
	if err := pluginv2.Serve(manifest, newCovergenPlugin(manifest.Permissions)); err != nil {
		log.Fatalf("covergen-artwork exited: %v", err)
	}
}
