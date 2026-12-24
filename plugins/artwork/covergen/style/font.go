package style

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"fmt"
	"image"
	"image/color"
	"io"
	"os"
	"strings"
	"sync"

	xfont "golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

//go:embed assets/ZCOOLQingKeHuangYou-Regular.ttf.gz
var embeddedChineseFontGZ []byte

var (
	defaultFontOnce sync.Once
	defaultFontInst *opentype.Font
	defaultFontErr  error
)

// TextAlign controls horizontal alignment relative to the anchor X coordinate.
type TextAlign int

const (
	AlignLeft TextAlign = iota
	AlignCenter
	AlignRight
)

// DefaultFont parses and caches the built-in open-source Chinese font (SIL OFL-1.1).
func DefaultFont() (*opentype.Font, error) {
	defaultFontOnce.Do(func() {
		gz, err := gzip.NewReader(bytes.NewReader(embeddedChineseFontGZ))
		if err != nil {
			defaultFontErr = fmt.Errorf("open embedded font gzip: %w", err)
			return
		}
		defer gz.Close()

		raw, err := io.ReadAll(gz)
		if err != nil {
			defaultFontErr = fmt.Errorf("decompress embedded font: %w", err)
			return
		}
		f, err := opentype.Parse(raw)
		if err != nil {
			defaultFontErr = fmt.Errorf("parse embedded font: %w", err)
			return
		}
		defaultFontInst = f
	})
	return defaultFontInst, defaultFontErr
}

// LoadFont loads a TTF/OTF font from customPath, or falls back to the built-in Chinese font when empty.
func LoadFont(customPath string) (*opentype.Font, error) {
	p := strings.TrimSpace(customPath)
	if p == "" {
		return DefaultFont()
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil, fmt.Errorf("read font file %q: %w", p, err)
	}
	f, err := opentype.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("parse font file %q: %w", p, err)
	}
	return f, nil
}

func resolveFonts(in RenderInput) (titleFont, subFont *opentype.Font, err error) {
	titleFont = in.TitleFont
	if titleFont == nil {
		titleFont, err = DefaultFont()
		if err != nil {
			return nil, nil, err
		}
	}
	subFont = in.SubtitleFont
	if subFont == nil {
		subFont = titleFont
	}
	return titleFont, subFont, nil
}

func newFace(f *opentype.Font, size float64) (xfont.Face, error) {
	return opentype.NewFace(f, &opentype.FaceOptions{
		Size:    size,
		DPI:     72,
		Hinting: xfont.HintingFull,
	})
}

func snap4(v int) int {
	if v <= 0 {
		return 0
	}
	return max(4, ((v+2)/4)*4)
}

type measuredText struct {
	face     xfont.Face
	text     string
	width    int
	ascent   int
	descent  int
	usedSize float64
}

func (m *measuredText) close() {
	if m != nil && m.face != nil {
		_ = m.face.Close()
		m.face = nil
	}
}

// measureFittedText selects the largest font size in [minSize, startSize] whose width fits maxWidth.
// If even minSize overflows maxWidth, text is truncated with an ellipsis.
func measureFittedText(f *opentype.Font, text string, maxWidth int, startSize, minSize float64) (*measuredText, error) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return &measuredText{}, nil
	}
	if minSize <= 0 {
		minSize = 14
	}
	if startSize < minSize {
		startSize = minSize
	}

	step := (startSize - minSize) / 14
	if step < 1.5 {
		step = 1.5
	}

	buildResult := func(face xfont.Face, s string, w int, sz float64) *measuredText {
		metrics := face.Metrics()
		return &measuredText{
			face:     face,
			text:     s,
			width:    w,
			ascent:   metrics.Ascent.Ceil(),
			descent:  metrics.Descent.Ceil(),
			usedSize: sz,
		}
	}

	var bestFace xfont.Face
	var bestWidth int
	var bestSize float64

	for sz := startSize; sz >= minSize; sz -= step {
		face, err := newFace(f, sz)
		if err != nil {
			if bestFace != nil {
				_ = bestFace.Close()
			}
			return nil, err
		}
		w := xfont.MeasureString(face, trimmed).Ceil()
		if maxWidth <= 0 || w <= maxWidth {
			if bestFace != nil {
				_ = bestFace.Close()
			}
			return buildResult(face, trimmed, w, sz), nil
		}
		if bestFace != nil {
			_ = bestFace.Close()
		}
		bestFace = face
		bestWidth = w
		bestSize = sz
	}

	if bestFace == nil {
		face, err := newFace(f, minSize)
		if err != nil {
			return nil, err
		}
		bestFace = face
		bestSize = minSize
		bestWidth = xfont.MeasureString(face, trimmed).Ceil()
	}

	// Truncate with ellipsis so text never overflows canvas bounds.
	runes := []rune(trimmed)
	for len(runes) > 1 && maxWidth > 0 && bestWidth > maxWidth {
		runes = runes[:len(runes)-1]
		cand := string(runes) + "…"
		w := xfont.MeasureString(bestFace, cand).Ceil()
		if w <= maxWidth {
			return buildResult(bestFace, cand, w, bestSize), nil
		}
		bestWidth = w
	}
	if len(runes) > 1 && maxWidth > 0 && xfont.MeasureString(bestFace, trimmed).Ceil() > maxWidth {
		trimmed = string(runes) + "…"
		bestWidth = xfont.MeasureString(bestFace, trimmed).Ceil()
	}
	return buildResult(bestFace, trimmed, bestWidth, bestSize), nil
}

func drawMeasuredText(dst *image.NRGBA, mt *measuredText, x, baselineY int, fg, shadow color.NRGBA, align TextAlign) {
	if mt == nil || mt.face == nil || mt.text == "" {
		return
	}
	drawX := x
	switch align {
	case AlignCenter:
		drawX = x - mt.width/2
	case AlignRight:
		drawX = x - mt.width
	}

	if shadow.A > 0 {
		off := max(2, int(mt.usedSize*0.04))
		dShadow := &xfont.Drawer{
			Dst:  dst,
			Src:  image.NewUniform(shadow),
			Face: mt.face,
			Dot:  fixed.P(drawX+off, baselineY+off),
		}
		dShadow.DrawString(mt.text)
	}

	d := &xfont.Drawer{
		Dst:  dst,
		Src:  image.NewUniform(fg),
		Face: mt.face,
		Dot:  fixed.P(drawX, baselineY),
	}
	d.DrawString(mt.text)
}

// DrawTextWithShadow renders crisp anti-aliased text with an optional offset drop shadow.
func DrawTextWithShadow(dst *image.NRGBA, f *opentype.Font, text string, x, baselineY, maxWidth int, startSize, minSize float64, fg, shadow color.NRGBA, align TextAlign) (int, float64, error) {
	mt, err := measureFittedText(f, text, maxWidth, startSize, minSize)
	if err != nil {
		return 0, 0, err
	}
	defer mt.close()
	drawMeasuredText(dst, mt, x, baselineY, fg, shadow, align)
	return mt.width, mt.usedSize, nil
}

func measureBadgePill(f *opentype.Font, label string, fontSize float64) (face xfont.Face, trimmed string, pillW, pillH, padX, padY, ascent int, err error) {
	trimmed = strings.TrimSpace(label)
	if trimmed == "" {
		return nil, "", 0, 0, 0, 0, 0, nil
	}
	face, err = newFace(f, fontSize)
	if err != nil {
		return nil, "", 0, 0, 0, 0, 0, err
	}
	textW := xfont.MeasureString(face, trimmed).Ceil()
	metrics := face.Metrics()
	ascent = metrics.Ascent.Ceil()
	descent := metrics.Descent.Ceil()
	padX = snap4(max(12, int(fontSize*0.75)))
	padY = snap4(max(4, int(fontSize*0.30)))
	pillW = textW + padX*2
	pillH = ascent + descent + padY*2
	return face, trimmed, pillW, pillH, padX, padY, ascent, nil
}

// DrawBadgePill renders a small-radius badge aligned horizontally around x with top at y.
func DrawBadgePill(dst *image.NRGBA, f *opentype.Font, label string, x, y int, fontSize float64, align TextAlign, bg, border, fg color.NRGBA) (int, int, error) {
	face, trimmed, pillW, pillH, padX, padY, ascent, err := measureBadgePill(f, label, fontSize)
	if err != nil || trimmed == "" {
		return 0, 0, err
	}
	defer face.Close()

	drawX := x
	switch align {
	case AlignCenter:
		drawX = x - pillW/2
	case AlignRight:
		drawX = x - pillW
	}

	rect := image.Rect(drawX, y, drawX+pillW, y+pillH)
	radius := 4

	FillRoundedRect(dst, rect, radius, bg)
	if border.A > 0 {
		StrokeRoundedRect(dst, rect, radius, 1, border)
	}

	d := &xfont.Drawer{
		Dst:  dst,
		Src:  image.NewUniform(fg),
		Face: face,
		Dot:  fixed.P(drawX+padX, y+padY+ascent),
	}
	d.DrawString(trimmed)
	return pillW, pillH, nil
}
