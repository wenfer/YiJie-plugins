package style

import (
	"fmt"
	"hash/fnv"
	"image"
	"image/color"
	"image/draw"
	"math"
	"strconv"
	"strings"

	xdraw "golang.org/x/image/draw"
)

// ParseHexColor parses "#RGB", "#RRGGBB", or "#RRGGBBAA" (with or without leading '#').
func ParseHexColor(raw string) (color.NRGBA, error) {
	s := strings.TrimPrefix(strings.TrimSpace(raw), "#")
	switch len(s) {
	case 3:
		r, err1 := strconv.ParseUint(strings.Repeat(string(s[0]), 2), 16, 8)
		g, err2 := strconv.ParseUint(strings.Repeat(string(s[1]), 2), 16, 8)
		b, err3 := strconv.ParseUint(strings.Repeat(string(s[2]), 2), 16, 8)
		if err1 != nil || err2 != nil || err3 != nil {
			return color.NRGBA{}, fmt.Errorf("invalid hex color %q", raw)
		}
		return color.NRGBA{R: uint8(r), G: uint8(g), B: uint8(b), A: 255}, nil
	case 6:
		v, err := strconv.ParseUint(s, 16, 32)
		if err != nil {
			return color.NRGBA{}, fmt.Errorf("invalid hex color %q", raw)
		}
		return color.NRGBA{R: uint8(v >> 16), G: uint8(v >> 8), B: uint8(v), A: 255}, nil
	case 8:
		v, err := strconv.ParseUint(s, 16, 32)
		if err != nil {
			return color.NRGBA{}, fmt.Errorf("invalid hex color %q", raw)
		}
		return color.NRGBA{R: uint8(v >> 24), G: uint8(v >> 16), B: uint8(v >> 8), A: uint8(v)}, nil
	default:
		return color.NRGBA{}, fmt.Errorf("invalid hex color %q", raw)
	}
}

// FormatHexColor formats an NRGBA color as "#RRGGBB".
func FormatHexColor(c color.NRGBA) string {
	return fmt.Sprintf("#%02X%02X%02X", c.R, c.G, c.B)
}

// WithAlpha returns a copy of c with alpha a.
func WithAlpha(c color.NRGBA, a uint8) color.NRGBA {
	c.A = a
	return c
}

// BlendColor linearly interpolates between a and b by t in [0, 1].
func BlendColor(a, b color.NRGBA, t float64) color.NRGBA {
	t = clamp01(t)
	return color.NRGBA{
		R: uint8(math.Round(float64(a.R)*(1-t) + float64(b.R)*t)),
		G: uint8(math.Round(float64(a.G)*(1-t) + float64(b.G)*t)),
		B: uint8(math.Round(float64(a.B)*(1-t) + float64(b.B)*t)),
		A: uint8(math.Round(float64(a.A)*(1-t) + float64(b.A)*t)),
	}
}

// AdjustBrightness scales RGB brightness by factor while preserving hue and alpha.
func AdjustBrightness(c color.NRGBA, factor float64) color.NRGBA {
	return color.NRGBA{
		R: clampByte(float64(c.R) * factor),
		G: clampByte(float64(c.G) * factor),
		B: clampByte(float64(c.B) * factor),
		A: c.A,
	}
}

// HashAccentColor derives a restrained cinematic accent color deterministically from seed text.
func HashAccentColor(seed string) color.NRGBA {
	palette := []color.NRGBA{
		{R: 201, G: 151, B: 62, A: 255},  // 暖铜 #C9973E
		{R: 74, G: 127, B: 167, A: 255},  // 钢蓝 #4A7FA7
		{R: 184, G: 90, B: 74, A: 255},   // 砖红 #B85A4A
		{R: 78, G: 138, B: 114, A: 255},  // 鼠尾草绿 #4E8A72
		{R: 124, G: 106, B: 150, A: 255}, // 灰紫 #7C6A96
		{R: 184, G: 125, B: 75, A: 255},  // 焦糖 #B87D4B
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(strings.TrimSpace(seed)))
	return palette[int(h.Sum32())%len(palette)]
}

// ResolveAccent chooses explicit accent if provided, otherwise extracts a vivid dominant color from posters or hashes title.
func ResolveAccent(in RenderInput) color.NRGBA {
	if in.AccentColor != nil {
		c := *in.AccentColor
		c.A = 255
		return c
	}
	if len(in.Posters) > 0 && in.Posters[0] != nil {
		return ExtractDominantColor(in.Posters[0])
	}
	return HashAccentColor(in.Title)
}

// ExtractDominantColor samples the poster and selects the highest saturation-weighted color cluster.
func ExtractDominantColor(img image.Image) color.NRGBA {
	if img == nil {
		return color.NRGBA{R: 229, G: 169, B: 60, A: 255}
	}
	b := img.Bounds()
	w := b.Dx()
	h := b.Dy()
	if w <= 0 || h <= 0 {
		return color.NRGBA{R: 229, G: 169, B: 60, A: 255}
	}

	stepX := max(1, w/32)
	stepY := max(1, h/32)

	type bucket struct {
		weight float64
		r, g   float64
		b      float64
	}
	buckets := make([]bucket, 12)

	for y := b.Min.Y; y < b.Max.Y; y += stepY {
		for x := b.Min.X; x < b.Max.X; x += stepX {
			c := color.NRGBAModel.Convert(img.At(x, y)).(color.NRGBA)
			if c.A < 128 {
				continue
			}
			hue, sat, lig := rgbToHSL(c)
			// Favor mid-luminance saturated colors over near-black or washed-out highlights.
			ligWeight := 1.0 - math.Abs(lig-0.5)*1.4
			if ligWeight < 0.1 {
				ligWeight = 0.1
			}
			weight := (sat*sat*2.5 + 0.15) * ligWeight
			idx := int(hue/30.0) % 12
			buckets[idx].weight += weight
			buckets[idx].r += float64(c.R) * weight
			buckets[idx].g += float64(c.G) * weight
			buckets[idx].b += float64(c.B) * weight
		}
	}

	bestIdx := -1
	bestWeight := 0.0
	for i, bk := range buckets {
		if bk.weight > bestWeight {
			bestWeight = bk.weight
			bestIdx = i
		}
	}
	if bestIdx < 0 || bestWeight == 0 {
		return color.NRGBA{R: 229, G: 169, B: 60, A: 255}
	}
	bk := buckets[bestIdx]
	avg := color.NRGBA{
		R: clampByte(bk.r / bk.weight),
		G: clampByte(bk.g / bk.weight),
		B: clampByte(bk.b / bk.weight),
		A: 255,
	}
	// Ensure accent stays vibrant enough for highlights and bars.
	hue, sat, lig := rgbToHSL(avg)
	if sat < 0.42 {
		sat = 0.42
	}
	if lig < 0.42 {
		lig = 0.48
	} else if lig > 0.72 {
		lig = 0.65
	}
	return hslToRGB(hue, sat, lig, 255)
}

// NewCanvas allocates a solid NRGBA canvas of size w x h.
func NewCanvas(w, h int, fill color.NRGBA) *image.NRGBA {
	canvas := image.NewNRGBA(image.Rect(0, 0, w, h))
	draw.Draw(canvas, canvas.Bounds(), image.NewUniform(fill), image.Point{}, draw.Src)
	return canvas
}

// ToNRGBA converts any image.Image into a dense NRGBA copy with origin (0, 0).
func ToNRGBA(src image.Image) *image.NRGBA {
	if src == nil {
		return image.NewNRGBA(image.Rect(0, 0, 1, 1))
	}
	b := src.Bounds()
	dst := image.NewNRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(dst, dst.Bounds(), src, b.Min, draw.Src)
	return dst
}

// ResizeCover scales src proportionally to completely cover dstW x dstH and center-crops.
func ResizeCover(src image.Image, dstW, dstH int) *image.NRGBA {
	if src == nil || dstW <= 0 || dstH <= 0 {
		return NewCanvas(max(1, dstW), max(1, dstH), color.NRGBA{R: 24, G: 28, B: 36, A: 255})
	}
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	if sw <= 0 || sh <= 0 {
		return NewCanvas(dstW, dstH, color.NRGBA{R: 24, G: 28, B: 36, A: 255})
	}

	scaleX := float64(dstW) / float64(sw)
	scaleY := float64(dstH) / float64(sh)
	scale := math.Max(scaleX, scaleY)

	scaledW := max(dstW, int(math.Ceil(float64(sw)*scale)))
	scaledH := max(dstH, int(math.Ceil(float64(sh)*scale)))

	scaled := image.NewNRGBA(image.Rect(0, 0, scaledW, scaledH))
	xdraw.BiLinear.Scale(scaled, scaled.Bounds(), src, sb, xdraw.Src, nil)

	offX := (scaledW - dstW) / 2
	offY := (scaledH - dstH) / 2
	out := image.NewNRGBA(image.Rect(0, 0, dstW, dstH))
	draw.Draw(out, out.Bounds(), scaled, image.Pt(offX, offY), draw.Src)
	return out
}

// BlurImage approximates a Gaussian blur using 3 separable box-blur passes.
// For large radii, it downsamples by 4x first so backdrop blurs stay fast on high-res covers.
func BlurImage(src *image.NRGBA, radius int) *image.NRGBA {
	if src == nil || radius <= 0 {
		return ToNRGBA(src)
	}
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	if w <= 1 || h <= 1 {
		return ToNRGBA(src)
	}

	if radius >= 8 && w >= 120 && h >= 120 {
		sw, sh := max(16, w/4), max(16, h/4)
		small := image.NewNRGBA(image.Rect(0, 0, sw, sh))
		xdraw.ApproxBiLinear.Scale(small, small.Bounds(), src, src.Bounds(), xdraw.Src, nil)
		rSmall := max(1, radius/4)
		blurredSmall := boxBlur3Pass(small, rSmall)
		out := image.NewNRGBA(image.Rect(0, 0, w, h))
		xdraw.BiLinear.Scale(out, out.Bounds(), blurredSmall, blurredSmall.Bounds(), xdraw.Src, nil)
		return out
	}

	return boxBlur3Pass(ToNRGBA(src), radius)
}

func boxBlur3Pass(img *image.NRGBA, radius int) *image.NRGBA {
	cur := ToNRGBA(img)
	w, h := cur.Bounds().Dx(), cur.Bounds().Dy()
	tmp := image.NewNRGBA(image.Rect(0, 0, w, h))
	for pass := 0; pass < 3; pass++ {
		boxBlurH(cur, tmp, w, h, radius)
		boxBlurV(tmp, cur, w, h, radius)
	}
	return cur
}

func boxBlurH(src, dst *image.NRGBA, w, h, r int) {
	span := float64(2*r + 1)
	for y := 0; y < h; y++ {
		rowOff := y * src.Stride
		var sumR, sumG, sumB, sumA int
		for i := -r; i <= r; i++ {
			cx := clampInt(i, 0, w-1)
			off := rowOff + cx*4
			sumR += int(src.Pix[off])
			sumG += int(src.Pix[off+1])
			sumB += int(src.Pix[off+2])
			sumA += int(src.Pix[off+3])
		}
		for x := 0; x < w; x++ {
			dOff := y*dst.Stride + x*4
			dst.Pix[dOff] = uint8(float64(sumR) / span)
			dst.Pix[dOff+1] = uint8(float64(sumG) / span)
			dst.Pix[dOff+2] = uint8(float64(sumB) / span)
			dst.Pix[dOff+3] = uint8(float64(sumA) / span)

			outX := clampInt(x-r, 0, w-1)
			inX := clampInt(x+r+1, 0, w-1)
			outOff := rowOff + outX*4
			inOff := rowOff + inX*4
			sumR += int(src.Pix[inOff]) - int(src.Pix[outOff])
			sumG += int(src.Pix[inOff+1]) - int(src.Pix[outOff+1])
			sumB += int(src.Pix[inOff+2]) - int(src.Pix[outOff+2])
			sumA += int(src.Pix[inOff+3]) - int(src.Pix[outOff+3])
		}
	}
}

func boxBlurV(src, dst *image.NRGBA, w, h, r int) {
	span := float64(2*r + 1)
	for x := 0; x < w; x++ {
		colOff := x * 4
		var sumR, sumG, sumB, sumA int
		for i := -r; i <= r; i++ {
			cy := clampInt(i, 0, h-1)
			off := cy*src.Stride + colOff
			sumR += int(src.Pix[off])
			sumG += int(src.Pix[off+1])
			sumB += int(src.Pix[off+2])
			sumA += int(src.Pix[off+3])
		}
		for y := 0; y < h; y++ {
			dOff := y*dst.Stride + colOff
			dst.Pix[dOff] = uint8(float64(sumR) / span)
			dst.Pix[dOff+1] = uint8(float64(sumG) / span)
			dst.Pix[dOff+2] = uint8(float64(sumB) / span)
			dst.Pix[dOff+3] = uint8(float64(sumA) / span)

			outY := clampInt(y-r, 0, h-1)
			inY := clampInt(y+r+1, 0, h-1)
			outOff := outY*src.Stride + colOff
			inOff := inY*src.Stride + colOff
			sumR += int(src.Pix[inOff]) - int(src.Pix[outOff])
			sumG += int(src.Pix[inOff+1]) - int(src.Pix[outOff+1])
			sumB += int(src.Pix[inOff+2]) - int(src.Pix[outOff+2])
			sumA += int(src.Pix[inOff+3]) - int(src.Pix[outOff+3])
		}
	}
}

// roundedRectAlpha returns anti-aliased coverage [0, 1] at (x, y) within width w x h.
func roundedRectAlpha(x, y, w, h, radius int) float64 {
	if radius <= 0 {
		if x >= 0 && x < w && y >= 0 && y < h {
			return 1
		}
		return 0
	}
	r := float64(min(radius, min(w, h)/2))
	px := float64(x) + 0.5
	py := float64(y) + 0.5

	var dx, dy float64
	if px < r {
		dx = r - px
	} else if px > float64(w)-r {
		dx = px - (float64(w) - r)
	}
	if py < r {
		dy = r - py
	} else if py > float64(h)-r {
		dy = py - (float64(h) - r)
	}
	if dx == 0 && dy == 0 {
		return 1
	}
	dist := math.Hypot(dx, dy)
	return clamp01(r + 0.5 - dist)
}

// RoundCorners clips src into a rounded-corner NRGBA copy with anti-aliased edges.
func RoundCorners(src *image.NRGBA, radius int) *image.NRGBA {
	out := ToNRGBA(src)
	if radius <= 0 {
		return out
	}
	w, h := out.Bounds().Dx(), out.Bounds().Dy()
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			cov := roundedRectAlpha(x, y, w, h, radius)
			if cov >= 1 {
				continue
			}
			off := y*out.Stride + x*4
			out.Pix[off+3] = uint8(math.Round(float64(out.Pix[off+3]) * cov))
		}
	}
	return out
}

// FillRoundedRect alpha-blends a solid rounded rectangle onto dst.
func FillRoundedRect(dst *image.NRGBA, rect image.Rectangle, radius int, c color.NRGBA) {
	if c.A == 0 || rect.Empty() {
		return
	}
	w, h := rect.Dx(), rect.Dy()
	bounds := rect.Intersect(dst.Bounds())
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		ly := y - rect.Min.Y
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			lx := x - rect.Min.X
			cov := roundedRectAlpha(lx, ly, w, h, radius)
			if cov <= 0 {
				continue
			}
			blendPixel(dst, x, y, color.NRGBA{R: c.R, G: c.G, B: c.B, A: uint8(math.Round(float64(c.A) * cov))})
		}
	}
}

// StrokeRoundedRect draws an anti-aliased rounded border inside rect.
func StrokeRoundedRect(dst *image.NRGBA, rect image.Rectangle, radius, thickness int, c color.NRGBA) {
	if c.A == 0 || thickness <= 0 || rect.Empty() {
		return
	}
	w, h := rect.Dx(), rect.Dy()
	innerRect := rect.Inset(thickness)
	innerR := max(0, radius-thickness)
	bounds := rect.Intersect(dst.Bounds())

	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		ly := y - rect.Min.Y
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			lx := x - rect.Min.X
			outerCov := roundedRectAlpha(lx, ly, w, h, radius)
			if outerCov <= 0 {
				continue
			}
			var innerCov float64
			if !innerRect.Empty() {
				ix := x - innerRect.Min.X
				iy := y - innerRect.Min.Y
				if ix >= 0 && ix < innerRect.Dx() && iy >= 0 && iy < innerRect.Dy() {
					innerCov = roundedRectAlpha(ix, iy, innerRect.Dx(), innerRect.Dy(), innerR)
				}
			}
			cov := clamp01(outerCov - innerCov)
			if cov <= 0 {
				continue
			}
			blendPixel(dst, x, y, color.NRGBA{R: c.R, G: c.G, B: c.B, A: uint8(math.Round(float64(c.A) * cov))})
		}
	}
}

// DrawDropShadow renders a blurred rounded-rectangle drop shadow underneath a target region.
func DrawDropShadow(dst *image.NRGBA, rect image.Rectangle, radius, blurRadius, offsetX, offsetY int, c color.NRGBA) {
	if rect.Empty() || c.A == 0 {
		return
	}
	pad := max(4, blurRadius*2)
	sw := rect.Dx() + pad*2
	sh := rect.Dy() + pad*2
	shadowCanvas := image.NewNRGBA(image.Rect(0, 0, sw, sh))
	FillRoundedRect(shadowCanvas, image.Rect(pad, pad, pad+rect.Dx(), pad+rect.Dy()), radius, c)
	blurred := BlurImage(shadowCanvas, blurRadius)

	destRect := image.Rect(rect.Min.X-pad+offsetX, rect.Min.Y-pad+offsetY, rect.Max.X+pad+offsetX, rect.Max.Y+pad+offsetY)
	draw.Draw(dst, destRect, blurred, image.Point{}, draw.Over)
}

// DrawRotated draws src onto dst centered at (cx, cy) rotated by angleDeg using inverse bilinear sampling.
func DrawRotated(dst, src *image.NRGBA, cx, cy int, angleDeg float64) {
	if src == nil || src.Bounds().Empty() {
		return
	}
	if math.Abs(angleDeg) < 0.05 {
		r := image.Rect(cx-src.Bounds().Dx()/2, cy-src.Bounds().Dy()/2, cx+src.Bounds().Dx()/2, cy+src.Bounds().Dy()/2)
		draw.Draw(dst, r, src, src.Bounds().Min, draw.Over)
		return
	}

	rad := angleDeg * math.Pi / 180.0
	cosA := math.Cos(rad)
	sinA := math.Sin(rad)

	sw := src.Bounds().Dx()
	sh := src.Bounds().Dy()
	halfW := float64(sw) / 2.0
	halfH := float64(sh) / 2.0

	boundW := int(math.Ceil(math.Abs(float64(sw)*cosA) + math.Abs(float64(sh)*sinA)))
	boundH := int(math.Ceil(math.Abs(float64(sw)*sinA) + math.Abs(float64(sh)*cosA)))

	minX := max(dst.Bounds().Min.X, cx-boundW/2-2)
	maxX := min(dst.Bounds().Max.X, cx+boundW/2+2)
	minY := max(dst.Bounds().Min.Y, cy-boundH/2-2)
	maxY := min(dst.Bounds().Max.Y, cy+boundH/2+2)

	for dy := minY; dy < maxY; dy++ {
		ry := float64(dy) - float64(cy)
		for dx := minX; dx < maxX; dx++ {
			rx := float64(dx) - float64(cx)
			sx := rx*cosA + ry*sinA + halfW
			sy := -rx*sinA + ry*cosA + halfH
			if sx < -0.5 || sx > float64(sw)-0.5 || sy < -0.5 || sy > float64(sh)-0.5 {
				continue
			}
			sample, ok := sampleBilinear(src, sx, sy)
			if !ok || sample.A == 0 {
				continue
			}
			blendPixel(dst, dx, dy, sample)
		}
	}
}

func sampleBilinear(src *image.NRGBA, x, y float64) (color.NRGBA, bool) {
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	x0 := int(math.Floor(x))
	y0 := int(math.Floor(y))
	fx := x - float64(x0)
	fy := y - float64(y0)

	var r, g, b, a float64
	weights := [4]float64{(1 - fx) * (1 - fy), fx * (1 - fy), (1 - fx) * fy, fx * fy}
	coords := [4][2]int{{x0, y0}, {x0 + 1, y0}, {x0, y0 + 1}, {x0 + 1, y0 + 1}}

	for i, pt := range coords {
		wt := weights[i]
		if wt <= 0 {
			continue
		}
		px, py := pt[0], pt[1]
		if px < 0 || px >= w || py < 0 || py >= h {
			continue // transparent outside source rect gives natural anti-aliased border
		}
		off := py*src.Stride + px*4
		pa := float64(src.Pix[off+3]) / 255.0
		r += float64(src.Pix[off]) * pa * wt
		g += float64(src.Pix[off+1]) * pa * wt
		b += float64(src.Pix[off+2]) * pa * wt
		a += float64(src.Pix[off+3]) * wt
	}
	if a <= 0.5 {
		return color.NRGBA{}, false
	}
	norm := a / 255.0
	return color.NRGBA{
		R: clampByte(r / norm),
		G: clampByte(g / norm),
		B: clampByte(b / norm),
		A: clampByte(a),
	}, true
}

// BlendPosterCard scales, rounds, shadows, and optionally tilts a poster card onto dst centered within box.
func BlendPosterCard(dst *image.NRGBA, poster image.Image, box image.Rectangle, radius int, angleDeg float64, withShadow bool) {
	if poster == nil || box.Empty() {
		return
	}
	card := ResizeCover(poster, box.Dx(), box.Dy())
	if radius > 0 {
		card = RoundCorners(card, radius)
	}

	cx := (box.Min.X + box.Max.X) / 2
	cy := (box.Min.Y + box.Max.Y) / 2

	if withShadow {
		if math.Abs(angleDeg) < 0.05 {
			DrawDropShadow(dst, box, radius, max(4, box.Dx()/32), 0, max(3, box.Dy()/42), color.NRGBA{R: 0, G: 0, B: 0, A: 90})
		} else {
			shadowCard := NewCanvas(box.Dx(), box.Dy(), color.NRGBA{R: 0, G: 0, B: 0, A: 85})
			shadowCard = RoundCorners(shadowCard, radius)
			DrawRotated(dst, shadowCard, cx+4, cy+5, angleDeg)
		}
	}
	DrawRotated(dst, card, cx, cy, angleDeg)
}

// FillLinearGradient blends a directional linear gradient across rect.
func FillLinearGradient(dst *image.NRGBA, rect image.Rectangle, horizontal bool, c1, c2 color.NRGBA) {
	bounds := rect.Intersect(dst.Bounds())
	if bounds.Empty() {
		return
	}
	spanX := max(1, rect.Dx()-1)
	spanY := max(1, rect.Dy()-1)
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		ty := float64(y-rect.Min.Y) / float64(spanY)
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			t := ty
			if horizontal {
				t = float64(x-rect.Min.X) / float64(spanX)
			}
			blendPixel(dst, x, y, BlendColor(c1, c2, t))
		}
	}
}

// ApplyVignette darkens canvas corners for cinematic depth.
func ApplyVignette(dst *image.NRGBA, strength float64) {
	strength = clamp01(strength)
	if strength == 0 {
		return
	}
	w, h := dst.Bounds().Dx(), dst.Bounds().Dy()
	cx, cy := float64(w)/2.0, float64(h)/2.0
	maxDist := math.Hypot(cx, cy)

	for y := 0; y < h; y++ {
		dy := (float64(y) - cy) / maxDist
		for x := 0; x < w; x++ {
			dx := (float64(x) - cx) / maxDist
			d := math.Hypot(dx, dy) * 1.45
			if d <= 0.45 {
				continue
			}
			factor := clamp01((d - 0.45) / 0.85)
			darken := 1.0 - factor*factor*strength
			off := y*dst.Stride + x*4
			dst.Pix[off] = clampByte(float64(dst.Pix[off]) * darken)
			dst.Pix[off+1] = clampByte(float64(dst.Pix[off+1]) * darken)
			dst.Pix[off+2] = clampByte(float64(dst.Pix[off+2]) * darken)
		}
	}
}

// ApplyDuotone maps image luminance smoothly between dark and light colors.
func ApplyDuotone(src *image.NRGBA, dark, light color.NRGBA) *image.NRGBA {
	out := ToNRGBA(src)
	w, h := out.Bounds().Dx(), out.Bounds().Dy()
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			off := y*out.Stride + x*4
			lum := (0.299*float64(out.Pix[off]) + 0.587*float64(out.Pix[off+1]) + 0.114*float64(out.Pix[off+2])) / 255.0
			// Boost contrast slightly so duotone imagery pops cleanly.
			lum = clamp01((lum-0.5)*1.25 + 0.5)
			mapped := BlendColor(dark, light, lum)
			out.Pix[off] = mapped.R
			out.Pix[off+1] = mapped.G
			out.Pix[off+2] = mapped.B
		}
	}
	return out
}

// ApplyFilmGrain adds deterministic monochromatic film grain without random flakiness in tests.
func ApplyFilmGrain(dst *image.NRGBA, intensity float64) {
	if intensity <= 0 {
		return
	}
	w, h := dst.Bounds().Dx(), dst.Bounds().Dy()
	amp := intensity * 28.0
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			n := uint32(x*374761393 + y*668265263)
			n = (n ^ (n >> 13)) * 1274126177
			n ^= n >> 16
			delta := (float64(n&0xff)/255.0 - 0.5) * amp
			off := y*dst.Stride + x*4
			dst.Pix[off] = clampByte(float64(dst.Pix[off]) + delta)
			dst.Pix[off+1] = clampByte(float64(dst.Pix[off+1]) + delta)
			dst.Pix[off+2] = clampByte(float64(dst.Pix[off+2]) + delta)
		}
	}
}

// GenerateFallbackPoster synthesizes a clean monochrome gradient card when callers pass no posters.
func GenerateFallbackPoster(title string, accent color.NRGBA, w, h, idx int) *image.NRGBA {
	topTone := AdjustBrightness(accent, 0.30)
	botTone := AdjustBrightness(accent, 0.12)
	if idx%2 == 1 {
		topTone = AdjustBrightness(accent, 0.24)
		botTone = AdjustBrightness(accent, 0.10)
	}
	topTone.A = 255
	botTone.A = 255

	canvas := NewCanvas(w, h, botTone)
	FillLinearGradient(canvas, canvas.Bounds(), false, topTone, botTone)

	// Fine horizontal geometric rule.
	stripeH := max(2, h/90)
	barW := w / 3
	barX := w / 8
	barY := h - h/5
	FillRoundedRect(canvas, image.Rect(barX, barY, barX+barW, barY+stripeH), 0, WithAlpha(accent, 180))
	_ = title
	return canvas
}

// ensurePosters guarantees at least needCount poster images by cycling provided posters or synthesizing fallbacks.
func ensurePosters(in RenderInput, accent color.NRGBA, needCount, pw, ph int) []image.Image {
	var valid []image.Image
	for _, p := range in.Posters {
		if p != nil && !p.Bounds().Empty() {
			valid = append(valid, p)
		}
	}
	out := make([]image.Image, 0, needCount)
	if len(valid) == 0 {
		for i := 0; i < needCount; i++ {
			out = append(out, GenerateFallbackPoster(in.Title, accent, pw, ph, i))
		}
		return out
	}
	for i := 0; i < needCount; i++ {
		out = append(out, valid[i%len(valid)])
	}
	return out
}

func blendPixel(dst *image.NRGBA, x, y int, src color.NRGBA) {
	if !image.Pt(x, y).In(dst.Bounds()) || src.A == 0 {
		return
	}
	off := (y-dst.Bounds().Min.Y)*dst.Stride + (x-dst.Bounds().Min.X)*4
	if src.A == 255 {
		dst.Pix[off] = src.R
		dst.Pix[off+1] = src.G
		dst.Pix[off+2] = src.B
		dst.Pix[off+3] = 255
		return
	}

	sa := float64(src.A) / 255.0
	da := float64(dst.Pix[off+3]) / 255.0
	outA := sa + da*(1.0-sa)
	if outA <= 0 {
		return
	}
	dst.Pix[off] = clampByte((float64(src.R)*sa + float64(dst.Pix[off])*da*(1.0-sa)) / outA)
	dst.Pix[off+1] = clampByte((float64(src.G)*sa + float64(dst.Pix[off+1])*da*(1.0-sa)) / outA)
	dst.Pix[off+2] = clampByte((float64(src.B)*sa + float64(dst.Pix[off+2])*da*(1.0-sa)) / outA)
	dst.Pix[off+3] = clampByte(outA * 255.0)
}

func rgbToHSL(c color.NRGBA) (h, s, l float64) {
	r := float64(c.R) / 255.0
	g := float64(c.G) / 255.0
	b := float64(c.B) / 255.0

	maxC := math.Max(r, math.Max(g, b))
	minC := math.Min(r, math.Min(g, b))
	l = (maxC + minC) / 2.0

	if maxC == minC {
		return 0, 0, l
	}
	d := maxC - minC
	if l > 0.5 {
		s = d / (2.0 - maxC - minC)
	} else {
		s = d / (maxC + minC)
	}
	switch maxC {
	case r:
		h = (g - b) / d
		if g < b {
			h += 6
		}
	case g:
		h = (b-r)/d + 2
	case b:
		h = (r-g)/d + 4
	}
	h *= 60
	return h, s, l
}

func hslToRGB(h, s, l float64, a uint8) color.NRGBA {
	if s == 0 {
		v := clampByte(l * 255.0)
		return color.NRGBA{R: v, G: v, B: v, A: a}
	}
	hue2rgb := func(p, q, t float64) float64 {
		if t < 0 {
			t++
		}
		if t > 1 {
			t--
		}
		if t < 1.0/6.0 {
			return p + (q-p)*6*t
		}
		if t < 0.5 {
			return q
		}
		if t < 2.0/3.0 {
			return p + (q-p)*(2.0/3.0-t)*6
		}
		return p
	}
	var q float64
	if l < 0.5 {
		q = l * (1 + s)
	} else {
		q = l + s - l*s
	}
	p := 2*l - q
	hk := math.Mod(h, 360.0) / 360.0
	return color.NRGBA{
		R: clampByte(hue2rgb(p, q, hk+1.0/3.0) * 255.0),
		G: clampByte(hue2rgb(p, q, hk) * 255.0),
		B: clampByte(hue2rgb(p, q, hk-1.0/3.0) * 255.0),
		A: a,
	}
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func clampByte(v float64) uint8 {
	if v <= 0 {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return uint8(math.Round(v))
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
