package style

import (
	"image"
	"image/color"
	"image/draw"
	"math"
	"strings"

	"github.com/wenfer/YiJie-plugins/sdk/pluginv2"
	"golang.org/x/image/font/opentype"
)

func registerBuiltinStyles(reg *Registry) {
	presets := []Style{
		posterCollageStyle{},
		glassBlurStyle{},
		filmStripStyle{},
		duotoneSplitStyle{},
		neonFrameStyle{},
		minimalGridStyle{},
	}
	for _, s := range presets {
		_ = reg.Register(s)
	}
}

type titleBlockParams struct {
	X             int
	CenterY       int
	MaxWidth      int
	TitleStartSz  float64
	TitleMinSz    float64
	SubStartSz    float64
	SubMinSz      float64
	BadgeFontSz   float64
	Align         TextAlign
	TitleColor    color.NRGBA
	SubtitleColor color.NRGBA
	ShadowColor   color.NRGBA
	BadgeBG       color.NRGBA
	BadgeBorder   color.NRGBA
	BadgeText     color.NRGBA
	AccentBar     bool
	AccentColor   color.NRGBA
}

// drawTitleBlock measures badge, main title, and subtitle at their actual fitted sizes,
// snaps spacing to the 4px grid, and centers the stacked block vertically on CenterY.
func drawTitleBlock(dst *image.NRGBA, titleF, subF *opentype.Font, in RenderInput, p titleBlockParams) error {
	h := dst.Bounds().Dy()
	hasBadge := strings.TrimSpace(in.Badge) != ""
	hasSub := strings.TrimSpace(in.Subtitle) != ""

	titleStart := p.TitleStartSz
	if titleStart <= 0 {
		titleStart = math.Max(40, float64(h)*0.12)
	}
	titleMin := p.TitleMinSz
	if titleMin <= 0 {
		titleMin = math.Max(24, titleStart*0.44)
	}
	subStart := p.SubStartSz
	if subStart <= 0 {
		subStart = math.Max(18, titleStart*0.34)
	}
	subMin := p.SubMinSz
	if subMin <= 0 {
		subMin = math.Max(14, subStart*0.60)
	}

	titleMT, err := measureFittedText(titleF, in.Title, p.MaxWidth, titleStart, titleMin)
	if err != nil {
		return err
	}
	defer titleMT.close()

	var subMT *measuredText
	if hasSub {
		subMT, err = measureFittedText(subF, in.Subtitle, p.MaxWidth, subStart, subMin)
		if err != nil {
			return err
		}
		defer subMT.close()
	}

	var badgeH int
	badgeFontSz := p.BadgeFontSz
	if badgeFontSz <= 0 {
		badgeFontSz = math.Max(12, float64(h)*0.025)
	}
	if hasBadge {
		bFace, trimmed, _, bh, _, _, _, err := measureBadgePill(subF, in.Badge, badgeFontSz)
		if err != nil {
			return err
		}
		if bFace != nil {
			_ = bFace.Close()
		}
		if trimmed != "" {
			badgeH = bh
		} else {
			hasBadge = false
		}
	}

	badgeGap := snap4(max(12, int(titleMT.usedSize*0.22)))
	subGap := snap4(max(8, int(titleMT.usedSize*0.18)))

	titleH := titleMT.ascent + titleMT.descent
	totalH := titleH
	if hasBadge {
		totalH += badgeH + badgeGap
	}
	var subH int
	if hasSub && subMT != nil && subMT.face != nil {
		subH = subMT.ascent + subMT.descent
		totalH += subGap + subH
	}

	topY := p.CenterY - totalH/2
	cursorY := topY

	if hasBadge {
		if _, _, err := DrawBadgePill(dst, subF, in.Badge, p.X, cursorY, badgeFontSz, p.Align, p.BadgeBG, p.BadgeBorder, p.BadgeText); err != nil {
			return err
		}
		cursorY += badgeH + badgeGap
	}

	titleBaseline := cursorY + titleMT.ascent
	drawMeasuredText(dst, titleMT, p.X, titleBaseline, p.TitleColor, p.ShadowColor, p.Align)
	cursorY += titleH

	if hasSub && subMT != nil && subMT.face != nil {
		subBaseline := cursorY + subGap + subMT.ascent
		subShadow := color.NRGBA{}
		if p.ShadowColor.A > 0 {
			subShadow = WithAlpha(p.ShadowColor, min(p.ShadowColor.A, 110))
		}
		drawMeasuredText(dst, subMT, p.X, subBaseline, p.SubtitleColor, subShadow, p.Align)
	}

	if p.AccentBar {
		barW := 4
		gap := snap4(max(16, int(float64(dst.Bounds().Dx())*0.016)))
		barX := max(12, p.X-barW-gap)
		FillRoundedRect(dst, image.Rect(barX, topY, barX+barW, topY+totalH), 2, p.AccentColor)
	}
	return nil
}

func normalizeCanvasDims(in RenderInput, defW, defH int) (int, int) {
	w, h := in.Width, in.Height
	if w <= 0 {
		w = defW
	}
	if h <= 0 {
		h = defH
	}
	return w, h
}

// -----------------------------------------------------------------------------
// 1. poster-collage: 影院拼贴
// -----------------------------------------------------------------------------

type posterCollageStyle struct{}

func (posterCollageStyle) Meta() pluginv2.CoverStyle {
	return pluginv2.CoverStyle{
		ID:                 "poster-collage",
		Name:               "影院拼贴",
		Description:        "主图模糊暗化铺底，右侧多张圆角海报扇形叠放，搭配左侧标题",
		RecommendedPosters: 4,
		DefaultWidth:       1280,
		DefaultHeight:      720,
	}
}

func (s posterCollageStyle) Render(in RenderInput) (*RenderResult, error) {
	titleF, subF, err := resolveFonts(in)
	if err != nil {
		return nil, err
	}
	w, h := normalizeCanvasDims(in, 1280, 720)
	accent := ResolveAccent(in)
	posters := ensurePosters(in, accent, 4, w/3, int(float64(h)*0.75))

	// Warm cinema charcoal wash over blurred hero backdrop.
	canvas := BlurImage(ResizeCover(posters[0], w, h), max(16, w/45))
	FillLinearGradient(canvas, canvas.Bounds(), true,
		color.NRGBA{R: 18, G: 17, B: 16, A: 240},
		color.NRGBA{R: 18, G: 17, B: 16, A: 140},
	)

	cardH := snap4(int(float64(h) * 0.56))
	cardW := snap4(int(float64(cardH) * 0.68))
	rad := 8
	slots := []struct {
		idx   int
		cx    float64
		cy    float64
		angle float64
		scale float64
	}{
		{3, 0.87, 0.44, 10.5, 0.86},
		{2, 0.56, 0.54, -9.0, 0.88},
		{1, 0.77, 0.54, 4.5, 0.95},
		{0, 0.65, 0.49, -2.5, 1.04},
	}
	for _, sl := range slots {
		cw := snap4(int(float64(cardW) * sl.scale))
		ch := snap4(int(float64(cardH) * sl.scale))
		cx := int(float64(w) * sl.cx)
		cy := int(float64(h) * sl.cy)
		box := image.Rect(cx-cw/2, cy-ch/2, cx+cw/2, cy+ch/2)
		BlendPosterCard(canvas, posters[sl.idx], box, rad, sl.angle, true)
	}

	ApplyVignette(canvas, 0.36)

	padLeft := snap4(int(float64(w) * 0.075))
	if err := drawTitleBlock(canvas, titleF, subF, in, titleBlockParams{
		X:             padLeft,
		CenterY:       h / 2,
		MaxWidth:      snap4(int(float64(w) * 0.39)),
		Align:         AlignLeft,
		TitleColor:    color.NRGBA{R: 245, G: 243, B: 239, A: 255},
		SubtitleColor: color.NRGBA{R: 185, G: 180, B: 172, A: 235},
		ShadowColor:   color.NRGBA{R: 0, G: 0, B: 0, A: 150},
		BadgeBG:       color.NRGBA{R: 34, G: 32, B: 30, A: 235},
		BadgeText:     color.NRGBA{R: 245, G: 243, B: 239, A: 255},
	}); err != nil {
		return nil, err
	}

	return &RenderResult{Image: canvas, AccentHex: FormatHexColor(accent), StyleID: s.Meta().ID}, nil
}

// -----------------------------------------------------------------------------
// 2. glass-blur: 流光玻璃（上下构图：上方宽幅海报主体 + 底部通栏磨砂标题条）
// -----------------------------------------------------------------------------

type glassBlurStyle struct{}

func (glassBlurStyle) Meta() pluginv2.CoverStyle {
	return pluginv2.CoverStyle{
		ID:                 "glass-blur",
		Name:               "流光玻璃",
		Description:        "主图模糊铺底，上方海报展示搭配底部通栏磨砂标题条",
		RecommendedPosters: 3,
		DefaultWidth:       1280,
		DefaultHeight:      720,
	}
}

func (s glassBlurStyle) Render(in RenderInput) (*RenderResult, error) {
	titleF, subF, err := resolveFonts(in)
	if err != nil {
		return nil, err
	}
	w, h := normalizeCanvasDims(in, 1280, 720)
	accent := ResolveAccent(in)
	posters := ensurePosters(in, accent, 3, w/3, int(float64(h)*0.65))

	canvas := BlurImage(ResizeCover(posters[0], w, h), max(20, w/36))
	FillLinearGradient(canvas, canvas.Bounds(), false,
		color.NRGBA{R: 15, G: 17, B: 22, A: 145},
		color.NRGBA{R: 15, G: 17, B: 22, A: 215},
	)

	barH := snap4(int(float64(h) * 0.25))
	barTop := h - barH
	topAreaH := barTop

	// Top band: three unframed poster cards directly on the blurred stage (no outer box clipping).
	cardH := snap4(int(float64(topAreaH) * 0.78))
	cardW := snap4(int(float64(cardH) * 0.67))
	gap := snap4(max(20, w/44))
	totalW := cardW*3 + gap*2
	startX := (w - totalW) / 2
	cardY := (topAreaH - cardH) / 2

	for i := 0; i < 3; i++ {
		cx := startX + i*(cardW+gap)
		box := image.Rect(cx, cardY, cx+cardW, cardY+cardH)
		BlendPosterCard(canvas, posters[i], box, 8, 0, true)
	}

	// Bottom full-bleed frosted bar with a single 1px top hairline.
	barRect := image.Rect(0, barTop, w, h)
	barCrop := image.NewNRGBA(image.Rect(0, 0, w, barH))
	draw.Draw(barCrop, barCrop.Bounds(), canvas, barRect.Min, draw.Src)
	frostedBar := BlurImage(barCrop, max(12, w/64))
	draw.Draw(canvas, barRect, frostedBar, image.Point{}, draw.Over)
	FillRoundedRect(canvas, barRect, 0, color.NRGBA{R: 16, G: 18, B: 23, A: 195})
	FillRoundedRect(canvas, image.Rect(0, barTop, w, barTop+1), 0, color.NRGBA{R: 255, G: 255, B: 255, A: 26})

	padX := snap4(int(float64(w) * 0.06))
	if err := drawTitleBlock(canvas, titleF, subF, in, titleBlockParams{
		X:             padX,
		CenterY:       barTop + barH/2,
		MaxWidth:      w - padX*2,
		TitleStartSz:  math.Max(32, float64(barH)*0.34),
		TitleMinSz:    20,
		SubStartSz:    math.Max(16, float64(barH)*0.15),
		SubMinSz:      13,
		BadgeFontSz:   math.Max(12, float64(barH)*0.10),
		Align:         AlignLeft,
		TitleColor:    color.NRGBA{R: 248, G: 250, B: 252, A: 255},
		SubtitleColor: color.NRGBA{R: 186, G: 194, B: 206, A: 235},
		BadgeBG:       color.NRGBA{R: 32, G: 36, B: 46, A: 235},
		BadgeText:     color.NRGBA{R: 248, G: 250, B: 252, A: 255},
	}); err != nil {
		return nil, err
	}

	return &RenderResult{Image: canvas, AccentHex: FormatHexColor(accent), StyleID: s.Meta().ID}, nil
}

// -----------------------------------------------------------------------------
// 3. film-strip: 胶片复古
// -----------------------------------------------------------------------------

type filmStripStyle struct{}

func (filmStripStyle) Meta() pluginv2.CoverStyle {
	return pluginv2.CoverStyle{
		ID:                 "film-strip",
		Name:               "胶片复古",
		Description:        "上下 35mm 电影胶片齿孔边框，搭配暖色暗角与微颗粒质感",
		RecommendedPosters: 3,
		DefaultWidth:       1280,
		DefaultHeight:      720,
	}
}

func (s filmStripStyle) Render(in RenderInput) (*RenderResult, error) {
	titleF, subF, err := resolveFonts(in)
	if err != nil {
		return nil, err
	}
	w, h := normalizeCanvasDims(in, 1280, 720)
	accent := ResolveAccent(in)
	posters := ensurePosters(in, accent, 3, w/3, h/2)

	canvas := NewCanvas(w, h, color.NRGBA{R: 21, G: 19, B: 17, A: 255})

	stripH := snap4(max(44, int(float64(h)*0.11)))
	gap := snap4(max(12, w/80))
	frameTop := stripH + gap
	frameBot := h - stripH - gap
	frameH := frameBot - frameTop

	count := 3
	usableW := w - gap*(count+1)
	cellW := usableW / count
	for i := 0; i < count; i++ {
		x0 := gap + i*(cellW+gap)
		cellRect := image.Rect(x0, frameTop, x0+cellW, frameBot)
		cellImg := ResizeCover(posters[i], cellRect.Dx(), cellRect.Dy())
		FillLinearGradient(cellImg, cellImg.Bounds(), false,
			color.NRGBA{R: 48, G: 34, B: 18, A: 48},
			color.NRGBA{R: 18, G: 14, B: 12, A: 85},
		)
		cellImg = RoundCorners(cellImg, 4)
		draw.Draw(canvas, cellRect, cellImg, image.Point{}, draw.Over)
	}

	drawFilmSprockets(canvas, 0, stripH, w)
	drawFilmSprockets(canvas, h-stripH, h, w)

	scrimRect := image.Rect(0, frameTop+frameH/3, w, frameBot+gap)
	FillLinearGradient(canvas, scrimRect, false,
		color.NRGBA{R: 15, G: 13, B: 11, A: 0},
		color.NRGBA{R: 15, G: 13, B: 11, A: 225},
	)

	ApplyVignette(canvas, 0.38)
	ApplyFilmGrain(canvas, 0.38)

	if err := drawTitleBlock(canvas, titleF, subF, in, titleBlockParams{
		X:             snap4(int(float64(w) * 0.065)),
		CenterY:       frameBot - snap4(int(float64(frameH)*0.22)),
		MaxWidth:      snap4(int(float64(w) * 0.72)),
		TitleStartSz:  math.Max(36, float64(h)*0.105),
		Align:         AlignLeft,
		TitleColor:    color.NRGBA{R: 248, G: 242, B: 230, A: 255},
		SubtitleColor: color.NRGBA{R: 214, G: 196, B: 170, A: 230},
		ShadowColor:   color.NRGBA{R: 0, G: 0, B: 0, A: 190},
		BadgeBG:       color.NRGBA{R: 38, G: 32, B: 26, A: 240},
		BadgeText:     color.NRGBA{R: 248, G: 240, B: 222, A: 255},
	}); err != nil {
		return nil, err
	}

	return &RenderResult{Image: canvas, AccentHex: FormatHexColor(accent), StyleID: s.Meta().ID}, nil
}

func drawFilmSprockets(dst *image.NRGBA, y0, y1, w int) {
	trackH := y1 - y0
	holeH := snap4(max(12, int(float64(trackH)*0.45)))
	holeW := snap4(max(16, int(float64(holeH)*1.25)))
	holeY := y0 + (trackH-holeH)/2
	step := holeW * 2

	lineY := y1 - 1
	if y0 > 0 {
		lineY = y0
	}
	FillRoundedRect(dst, image.Rect(0, lineY, w, lineY+1), 0, color.NRGBA{R: 110, G: 92, B: 72, A: 75})

	// Low-contrast darkroom sprocket cutouts keep attention on the film frames.
	for x := holeW / 2; x < w-holeW/2; x += step {
		rect := image.Rect(x, holeY, x+holeW, holeY+holeH)
		FillRoundedRect(dst, rect, 4, color.NRGBA{R: 42, G: 38, B: 34, A: 255})
		StrokeRoundedRect(dst, rect, 4, 1, color.NRGBA{R: 72, G: 64, B: 56, A: 160})
	}
}

// -----------------------------------------------------------------------------
// 4. duotone-split: 斜切双色
// -----------------------------------------------------------------------------

type duotoneSplitStyle struct{}

func (duotoneSplitStyle) Meta() pluginv2.CoverStyle {
	return pluginv2.CoverStyle{
		ID:                 "duotone-split",
		Name:               "斜切双色",
		Description:        "左侧标题色块与右侧双色调海报斜切分割",
		RecommendedPosters: 1,
		DefaultWidth:       1280,
		DefaultHeight:      720,
	}
}

func (s duotoneSplitStyle) Render(in RenderInput) (*RenderResult, error) {
	titleF, subF, err := resolveFonts(in)
	if err != nil {
		return nil, err
	}
	w, h := normalizeCanvasDims(in, 1280, 720)
	accent := ResolveAccent(in)
	posters := ensurePosters(in, accent, 1, int(float64(w)*0.65), h)

	darkTone := AdjustBrightness(accent, 0.16)
	darkTone.A = 255
	lightTone := BlendColor(accent, color.NRGBA{R: 255, G: 255, B: 255, A: 255}, 0.35)
	duoPoster := ApplyDuotone(ResizeCover(posters[0], w, h), darkTone, lightTone)

	canvas := NewCanvas(w, h, color.NRGBA{R: 15, G: 18, B: 24, A: 255})
	leftTopColor := AdjustBrightness(accent, 0.22)
	leftTopColor.A = 255
	leftBotColor := color.NRGBA{R: 14, G: 16, B: 22, A: 255}

	topSplit := float64(w) * 0.52
	botSplit := float64(w) * 0.38
	slashHalfW := math.Max(3.0, float64(w)*0.003)

	for y := 0; y < h; y++ {
		ty := float64(y) / float64(max(1, h-1))
		splitX := topSplit + (botSplit-topSplit)*ty
		leftPanelC := BlendColor(leftTopColor, leftBotColor, ty)

		for x := 0; x < w; x++ {
			fx := float64(x)
			dist := fx - splitX
			dOff := y*canvas.Stride + x*4
			sOff := y*duoPoster.Stride + x*4

			if dist < -slashHalfW-1 {
				canvas.Pix[dOff] = leftPanelC.R
				canvas.Pix[dOff+1] = leftPanelC.G
				canvas.Pix[dOff+2] = leftPanelC.B
				canvas.Pix[dOff+3] = 255
			} else if dist > slashHalfW+1 {
				canvas.Pix[dOff] = duoPoster.Pix[sOff]
				canvas.Pix[dOff+1] = duoPoster.Pix[sOff+1]
				canvas.Pix[dOff+2] = duoPoster.Pix[sOff+2]
				canvas.Pix[dOff+3] = 255
			} else {
				c := accent
				if math.Abs(dist) > slashHalfW {
					edgeT := clamp01(1.0 - (math.Abs(dist) - slashHalfW))
					bg := leftPanelC
					if dist > 0 {
						bg = color.NRGBA{R: duoPoster.Pix[sOff], G: duoPoster.Pix[sOff+1], B: duoPoster.Pix[sOff+2], A: 255}
					}
					c = BlendColor(bg, accent, edgeT)
				}
				canvas.Pix[dOff] = c.R
				canvas.Pix[dOff+1] = c.G
				canvas.Pix[dOff+2] = c.B
				canvas.Pix[dOff+3] = 255
			}
		}
	}

	ApplyVignette(canvas, 0.18)

	if err := drawTitleBlock(canvas, titleF, subF, in, titleBlockParams{
		X:             snap4(int(float64(w) * 0.065)),
		CenterY:       h / 2,
		MaxWidth:      snap4(int(float64(w) * 0.34)),
		Align:         AlignLeft,
		TitleColor:    color.NRGBA{R: 248, G: 250, B: 252, A: 255},
		SubtitleColor: BlendColor(accent, color.NRGBA{R: 248, G: 250, B: 252, A: 255}, 0.72),
		ShadowColor:   color.NRGBA{R: 0, G: 0, B: 0, A: 120},
		BadgeBG:       color.NRGBA{R: 24, G: 27, B: 34, A: 230},
		BadgeText:     color.NRGBA{R: 248, G: 250, B: 252, A: 255},
	}); err != nil {
		return nil, err
	}

	return &RenderResult{Image: canvas, AccentHex: FormatHexColor(accent), StyleID: s.Meta().ID}, nil
}

// -----------------------------------------------------------------------------
// 5. neon-frame: 霓虹暗夜（居中放映室画幅：极细画框 + 上方三联海报 + 居中片头排印）
// -----------------------------------------------------------------------------

type neonFrameStyle struct{}

func (neonFrameStyle) Meta() pluginv2.CoverStyle {
	return pluginv2.CoverStyle{
		ID:                 "neon-frame",
		Name:               "霓虹暗夜",
		Description:        "深色放映室底板搭配极细画框、上方三联海报与底部居中标题",
		RecommendedPosters: 3,
		DefaultWidth:       1280,
		DefaultHeight:      720,
	}
}

func (s neonFrameStyle) Render(in RenderInput) (*RenderResult, error) {
	titleF, subF, err := resolveFonts(in)
	if err != nil {
		return nil, err
	}
	w, h := normalizeCanvasDims(in, 1280, 720)
	accent := ResolveAccent(in)
	posters := ensurePosters(in, accent, 3, w/4, int(float64(h)*0.55))

	canvas := NewCanvas(w, h, color.NRGBA{R: 15, G: 17, B: 21, A: 255})

	margin := snap4(max(20, int(float64(h)*0.045)))
	frameRect := image.Rect(margin, margin, w-margin, h-margin)
	// Outer hairline radius (12) exceeds inner poster radius (8) for concentric nesting.
	StrokeRoundedRect(canvas, frameRect, 12, 1, color.NRGBA{R: 255, G: 255, B: 255, A: 22})

	// Upper stage: three upright posters with raised center highlight.
	sideH := snap4(int(float64(h) * 0.40))
	sideW := snap4(int(float64(sideH) * 0.67))
	centerH := snap4(int(float64(h) * 0.46))
	centerW := snap4(int(float64(centerH) * 0.67))
	gap := snap4(max(24, w/40))

	centerX := w / 2
	stageTop := margin + snap4(max(28, int(float64(h)*0.06)))
	sideY := stageTop + (centerH-sideH)/2

	leftBox := image.Rect(centerX-centerW/2-gap-sideW, sideY, centerX-centerW/2-gap, sideY+sideH)
	rightBox := image.Rect(centerX+centerW/2+gap, sideY, centerX+centerW/2+gap+sideW, sideY+sideH)
	centerBox := image.Rect(centerX-centerW/2, stageTop, centerX+centerW/2, stageTop+centerH)

	BlendPosterCard(canvas, posters[1], leftBox, 8, 0, true)
	BlendPosterCard(canvas, posters[2], rightBox, 8, 0, true)
	BlendPosterCard(canvas, posters[0], centerBox, 8, 0, true)

	// Centered accent rule separating poster stage and typography.
	ruleY := stageTop + centerH + snap4(max(20, int(float64(h)*0.035)))
	ruleW := snap4(max(44, w/24))
	FillRoundedRect(canvas, image.Rect(centerX-ruleW/2, ruleY, centerX+ruleW/2, ruleY+2), 1, accent)

	titleCenterY := (ruleY + 2 + frameRect.Max.Y) / 2
	if err := drawTitleBlock(canvas, titleF, subF, in, titleBlockParams{
		X:             centerX,
		CenterY:       titleCenterY,
		MaxWidth:      frameRect.Dx() - snap4(64),
		TitleStartSz:  math.Max(32, float64(h)*0.088),
		TitleMinSz:    20,
		SubStartSz:    math.Max(15, float64(h)*0.032),
		SubMinSz:      13,
		BadgeFontSz:   math.Max(12, float64(h)*0.022),
		Align:         AlignCenter,
		TitleColor:    color.NRGBA{R: 246, G: 247, B: 249, A: 255},
		SubtitleColor: color.NRGBA{R: 162, G: 169, B: 180, A: 240},
		ShadowColor:   color.NRGBA{R: 0, G: 0, B: 0, A: 140},
		BadgeBG:       color.NRGBA{R: 28, G: 32, B: 40, A: 240},
		BadgeText:     color.NRGBA{R: 246, G: 247, B: 249, A: 255},
	}); err != nil {
		return nil, err
	}

	return &RenderResult{Image: canvas, AccentHex: FormatHexColor(accent), StyleID: s.Meta().ID}, nil
}

// -----------------------------------------------------------------------------
// 6. minimal-grid: 极简杂志（暖纸白印刷画册底 + 墨黑排印 + 严格 2:3 海报画廊）
// -----------------------------------------------------------------------------

type minimalGridStyle struct{}

func (minimalGridStyle) Meta() pluginv2.CoverStyle {
	return pluginv2.CoverStyle{
		ID:                 "minimal-grid",
		Name:               "极简杂志",
		Description:        "暖纸白画册底板搭配左侧色条与 2:3 比例多图海报墙",
		RecommendedPosters: 6,
		DefaultWidth:       1280,
		DefaultHeight:      720,
	}
}

func (s minimalGridStyle) Render(in RenderInput) (*RenderResult, error) {
	titleF, subF, err := resolveFonts(in)
	if err != nil {
		return nil, err
	}
	w, h := normalizeCanvasDims(in, 1280, 720)
	accent := ResolveAccent(in)
	posters := ensurePosters(in, accent, 6, w/6, int(float64(h)*0.4))

	// Warm archival paper stock with ink-black typography.
	canvas := NewCanvas(w, h, color.NRGBA{R: 243, G: 241, B: 236, A: 255})

	cols, rows := 3, 2
	gridLeft := snap4(int(float64(w) * 0.455))
	gridRight := snap4(int(float64(w) * 0.94))
	gridTop := snap4(int(float64(h) * 0.12))
	gridBot := snap4(int(float64(h) * 0.88))
	gap := snap4(max(12, min(w, h)/48))

	availW := gridRight - gridLeft - gap*(cols-1)
	availH := gridBot - gridTop - gap*(rows-1)

	// Maintain true 2:3 poster aspect ratio inside the gallery grid.
	cellH := availH / rows
	cellW := (cellH * 2) / 3
	if cellW*cols > availW {
		cellW = availW / cols
		cellH = (cellW * 3) / 2
	}
	cellW = snap4(cellW)
	cellH = snap4(cellH)

	gridTotalW := cellW*cols + gap*(cols-1)
	gridTotalH := cellH*rows + gap*(rows-1)
	originX := gridLeft + (gridRight-gridLeft-gridTotalW)/2
	originY := gridTop + (gridBot-gridTop-gridTotalH)/2

	for r := 0; r < rows; r++ {
		for c := 0; c < cols; c++ {
			idx := r*cols + c
			x0 := originX + c*(cellW+gap)
			y0 := originY + r*(cellH+gap)
			box := image.Rect(x0, y0, x0+cellW, y0+cellH)
			BlendPosterCard(canvas, posters[idx], box, 4, 0, true)
		}
	}

	// Quiet 10% ink vertical divider matching the gallery height.
	divX := snap4(int(float64(w) * 0.415))
	for y := originY; y < originY+gridTotalH; y++ {
		blendPixel(canvas, divX, y, color.NRGBA{R: 24, G: 24, B: 27, A: 26})
	}

	if err := drawTitleBlock(canvas, titleF, subF, in, titleBlockParams{
		X:             snap4(int(float64(w) * 0.07)),
		CenterY:       h / 2,
		MaxWidth:      snap4(int(float64(w) * 0.30)),
		Align:         AlignLeft,
		TitleColor:    color.NRGBA{R: 24, G: 24, B: 27, A: 255},
		SubtitleColor: color.NRGBA{R: 98, G: 96, B: 91, A: 255},
		BadgeBG:       color.NRGBA{R: 229, G: 226, B: 219, A: 255},
		BadgeText:     color.NRGBA{R: 24, G: 24, B: 27, A: 255},
		AccentBar:     true,
		AccentColor:   accent,
	}); err != nil {
		return nil, err
	}

	return &RenderResult{Image: canvas, AccentHex: FormatHexColor(accent), StyleID: s.Meta().ID}, nil
}
