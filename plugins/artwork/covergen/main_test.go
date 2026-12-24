package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/wenfer/YiJie-plugins/sdk/pluginv2"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func encodeTestPosterPNG(t *testing.T, c color.NRGBA) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 120, 180))
	for y := 0; y < 180; y++ {
		for x := 0; x < 120; x++ {
			img.SetNRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func TestCovergenPluginGRPCRoundTrip(t *testing.T) {
	manifest := buildManifest()
	if err := pluginv2.ValidateManifest(manifest); err != nil {
		t.Fatalf("ValidateManifest failed: %v", err)
	}

	posterBytes := encodeTestPosterPNG(t, color.NRGBA{R: 230, G: 95, B: 60, A: 255})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/poster1.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(posterBytes)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cli := pluginv2.StartTestPlugin(t, manifest, newCovergenPlugin(manifest.Permissions))
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	hs, err := cli.Handshake(ctx, pluginv2.HandshakeRequest{
		CoreVersion:     "2.0.0",
		ContractVersion: pluginv2.ContractVersion,
		Config: map[string]string{
			"default_style":      "glass-blur",
			"output_format":      "png",
			"width":              "800",
			"height":             "450",
			"jpeg_quality":       "88",
			"poster_timeout_sec": "10",
		},
	})
	if err != nil {
		t.Fatalf("Handshake failed: %v", err)
	}
	if hs.PluginID != "covergen-artwork" {
		t.Fatalf("unexpected plugin id %q", hs.PluginID)
	}

	hl, err := cli.Health(ctx)
	if err != nil || !hl.Healthy {
		t.Fatalf("Health failed: %+v err=%v", hl, err)
	}

	stylesResp, err := cli.ListCoverStyles(ctx, pluginv2.ListCoverStylesRequest{})
	if err != nil || len(stylesResp.Styles) != 6 {
		t.Fatalf("ListCoverStyles failed: count=%d err=%v", len(stylesResp.Styles), err)
	}

	// Render with mix of HTTP poster, Base64 data URI poster, and one failing poster URL.
	b64Poster := "data:image/png;base64," + base64.StdEncoding.EncodeToString(encodeTestPosterPNG(t, color.NRGBA{R: 50, G: 160, B: 230, A: 255}))
	genPNG, err := cli.GenerateCover(ctx, pluginv2.GenerateCoverRequest{
		LibraryName: "动作精选",
		Subtitle:    "ACTION MOVIES",
		Badge:       "4K",
		Posters: []pluginv2.CoverPosterInput{
			{URL: srv.URL + "/poster1.png"},
			{ImageBase64: b64Poster},
			{URL: srv.URL + "/missing.png"},
		},
	})
	if err != nil {
		t.Fatalf("GenerateCover PNG failed: %v", err)
	}
	if genPNG.ContentType != "image/png" || genPNG.StyleID != "glass-blur" || genPNG.Width != 800 || genPNG.Height != 450 {
		t.Fatalf("unexpected PNG metadata: contentType=%s style=%s %dx%d", genPNG.ContentType, genPNG.StyleID, genPNG.Width, genPNG.Height)
	}
	if genPNG.Metadata["posters_loaded"] != "2" || genPNG.Metadata["poster_warnings"] == "" {
		t.Fatalf("expected 2 posters loaded and warning for missing URL, got %+v", genPNG.Metadata)
	}
	rawPNG, err := base64.StdEncoding.DecodeString(genPNG.ImageBase64)
	if err != nil {
		t.Fatalf("decode returned PNG base64: %v", err)
	}
	decodedPNG, err := png.Decode(bytes.NewReader(rawPNG))
	if err != nil || decodedPNG.Bounds().Dx() != 800 || decodedPNG.Bounds().Dy() != 450 {
		t.Fatalf("decoded PNG invalid: err=%v bounds=%v", err, decodedPNG.Bounds())
	}

	// Render explicit style & JPEG output format with custom accent color.
	genJPEG, err := cli.GenerateCover(ctx, pluginv2.GenerateCoverRequest{
		LibraryName: "午夜剧场",
		StyleID:     "neon-frame",
		Width:       640,
		Height:      360,
		AccentColor: "#38BDF8",
		Format:      "jpeg",
	})
	if err != nil {
		t.Fatalf("GenerateCover JPEG failed: %v", err)
	}
	if genJPEG.ContentType != "image/jpeg" || genJPEG.StyleID != "neon-frame" || genJPEG.AccentColor != "#38BDF8" {
		t.Fatalf("unexpected JPEG response metadata: %+v", genJPEG)
	}
	rawJPEG, err := base64.StdEncoding.DecodeString(genJPEG.ImageBase64)
	if err != nil {
		t.Fatalf("decode returned JPEG base64: %v", err)
	}
	if _, err := jpeg.Decode(bytes.NewReader(rawJPEG)); err != nil {
		t.Fatalf("decoded JPEG invalid: %v", err)
	}

	// Invalid inputs must return InvalidArgument.
	if _, err := cli.GenerateCover(ctx, pluginv2.GenerateCoverRequest{LibraryName: ""}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("expected InvalidArgument for empty library_name, got %v", err)
	}
	if _, err := cli.GenerateCover(ctx, pluginv2.GenerateCoverRequest{LibraryName: "电影", StyleID: "unknown-style"}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("expected InvalidArgument for unknown style, got %v", err)
	}
	if _, err := cli.GenerateCover(ctx, pluginv2.GenerateCoverRequest{LibraryName: "电影", Width: 5000}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("expected InvalidArgument for oversized width, got %v", err)
	}
}
