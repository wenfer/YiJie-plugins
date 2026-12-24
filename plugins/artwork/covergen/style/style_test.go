package style

import (
	"image"
	"image/color"
	"testing"

	"golang.org/x/image/font/sfnt"
)

func makeSamplePoster(c1, c2 color.NRGBA) image.Image {
	img := NewCanvas(240, 360, c1)
	FillLinearGradient(img, img.Bounds(), false, c1, c2)
	FillRoundedRect(img, image.Rect(24, 48, 216, 180), 8, color.NRGBA{R: 255, G: 255, B: 255, A: 48})
	return img
}

func countDistinctSamples(img *image.NRGBA) int {
	seen := make(map[color.NRGBA]bool)
	b := img.Bounds()
	stepX := max(1, b.Dx()/24)
	stepY := max(1, b.Dy()/24)
	for y := b.Min.Y; y < b.Max.Y; y += stepY {
		for x := b.Min.X; x < b.Max.X; x += stepX {
			seen[img.NRGBAAt(x, y)] = true
		}
	}
	return len(seen)
}

func TestEmbeddedChineseFontGlyphs(t *testing.T) {
	f, err := DefaultFont()
	if err != nil {
		t.Fatalf("DefaultFont failed: %v", err)
	}

	var buf sfnt.Buffer
	samples := []rune("电影剧集动漫纪录片华语精选MOVIES0123")
	for _, r := range samples {
		idx, err := f.GlyphIndex(&buf, r)
		if err != nil {
			t.Fatalf("GlyphIndex(%q) error: %v", r, err)
		}
		if idx == 0 {
			t.Fatalf("embedded font missing glyph for %q (U+%04X)", r, r)
		}
	}

	canvas := NewCanvas(400, 120, color.NRGBA{R: 0, G: 0, B: 0, A: 255})
	w, sz, err := DrawTextWithShadow(
		canvas, f, "精选电影 · MOVIES",
		24, 72, 350, 48, 20,
		color.NRGBA{R: 255, G: 255, B: 255, A: 255},
		color.NRGBA{R: 80, G: 80, B: 80, A: 255},
		AlignLeft,
	)
	if err != nil || w <= 0 || sz <= 0 {
		t.Fatalf("DrawTextWithShadow failed: w=%d sz=%v err=%v", w, sz, err)
	}
	if countDistinctSamples(canvas) < 3 {
		t.Fatalf("expected visible rendered text pixels on canvas")
	}
}

func TestAllBuiltinStylesRender(t *testing.T) {
	reg := DefaultRegistry()
	styles := reg.List()
	if len(styles) != 6 {
		t.Fatalf("expected 6 built-in styles, got %d", len(styles))
	}

	posters := []image.Image{
		makeSamplePoster(color.NRGBA{R: 220, G: 70, B: 60, A: 255}, color.NRGBA{R: 35, G: 25, B: 45, A: 255}),
		makeSamplePoster(color.NRGBA{R: 40, G: 150, B: 230, A: 255}, color.NRGBA{R: 15, G: 30, B: 60, A: 255}),
		makeSamplePoster(color.NRGBA{R: 230, G: 180, B: 50, A: 255}, color.NRGBA{R: 50, G: 30, B: 20, A: 255}),
		makeSamplePoster(color.NRGBA{R: 60, G: 200, B: 140, A: 255}, color.NRGBA{R: 15, G: 45, B: 35, A: 255}),
	}

	for _, meta := range styles {
		s, ok := reg.Get(meta.ID)
		if !ok {
			t.Fatalf("style %q missing from registry", meta.ID)
		}

		t.Run(meta.ID+"/with_posters", func(t *testing.T) {
			res, err := s.Render(RenderInput{
				Title:    "华语精选电影",
				Subtitle: "CHINESE CINEMA COLLECTION",
				Badge:    "4K HDR",
				Posters:  posters,
				Width:    960,
				Height:   540,
			})
			if err != nil {
				t.Fatalf("render failed: %v", err)
			}
			if res.Image.Bounds().Dx() != 960 || res.Image.Bounds().Dy() != 540 {
				t.Fatalf("unexpected dimensions: %v", res.Image.Bounds())
			}
			if res.AccentHex == "" || res.StyleID != meta.ID {
				t.Fatalf("unexpected result metadata: %+v", res)
			}
			if n := countDistinctSamples(res.Image); n < 15 {
				t.Fatalf("rendered image looks flat (only %d distinct samples)", n)
			}
		})

		t.Run(meta.ID+"/fallback_no_posters", func(t *testing.T) {
			accent := color.NRGBA{R: 56, G: 189, B: 248, A: 255}
			res, err := s.Render(RenderInput{
				Title:       "经典动漫剧场",
				Subtitle:    "ANIME MOVIES",
				Width:       640,
				Height:      360,
				AccentColor: &accent,
			})
			if err != nil {
				t.Fatalf("fallback render failed: %v", err)
			}
			if res.Image.Bounds().Dx() != 640 || res.Image.Bounds().Dy() != 360 {
				t.Fatalf("unexpected dimensions: %v", res.Image.Bounds())
			}
			if res.AccentHex != "#38BDF8" {
				t.Fatalf("expected custom accent #38BDF8, got %s", res.AccentHex)
			}
		})
		t.Run(meta.ID+"/long_title", func(t *testing.T) {
			res, err := s.Render(RenderInput{
				Title:    "超长华语经典影视合集标题测试不溢出边界",
				Subtitle: "LONG COLLECTION SUBTITLE OVERFLOW CHECK",
				Badge:    "HDR",
				Posters:  posters,
				Width:    960,
				Height:   540,
			})
			if err != nil {
				t.Fatalf("long title render failed: %v", err)
			}
			if res.Image.Bounds().Dx() != 960 || res.Image.Bounds().Dy() != 540 {
				t.Fatalf("unexpected dimensions: %v", res.Image.Bounds())
			}
		})
	}

	// minimal-grid uses warm archival paper background (#F3F1EC).
	mg, _ := reg.Get("minimal-grid")
	mgRes, err := mg.Render(RenderInput{Title: "电影画册", Width: 640, Height: 360})
	if err != nil {
		t.Fatalf("minimal-grid render failed: %v", err)
	}
	corner := mgRes.Image.NRGBAAt(12, 12)
	if corner.R < 235 || corner.G < 235 || corner.B < 230 {
		t.Fatalf("expected warm paper background on minimal-grid corner, got %+v", corner)
	}
}

func TestColorAndEffectsHelpers(t *testing.T) {
	if c, err := ParseHexColor("#e5a93c"); err != nil || FormatHexColor(c) != "#E5A93C" {
		t.Fatalf("ParseHexColor/FormatHexColor mismatch: %+v err=%v", c, err)
	}
	if c, err := ParseHexColor("abc"); err != nil || FormatHexColor(c) != "#AABBCC" {
		t.Fatalf("short hex failed: %+v err=%v", c, err)
	}
	if _, err := ParseHexColor("zzzzzz"); err == nil {
		t.Fatalf("expected error on invalid hex")
	}

	poster := makeSamplePoster(color.NRGBA{R: 20, G: 210, B: 170, A: 255}, color.NRGBA{R: 15, G: 90, B: 85, A: 255})
	dom := ExtractDominantColor(poster)
	if dom.A != 255 || dom.G <= dom.R {
		t.Fatalf("expected green/teal dominant color, got %+v", dom)
	}

	duo := ApplyDuotone(ToNRGBA(poster), color.NRGBA{R: 10, G: 10, B: 20, A: 255}, color.NRGBA{R: 240, G: 200, B: 80, A: 255})
	if duo.Bounds().Dx() != 240 || duo.Bounds().Dy() != 360 {
		t.Fatalf("unexpected duotone bounds: %v", duo.Bounds())
	}

	if _, err := LoadFont("/nonexistent/path/to/font.ttf"); err == nil {
		t.Fatalf("expected error for missing custom font path")
	}
}
