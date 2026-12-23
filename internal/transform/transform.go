// Package transform parses and applies whitelisted image resize parameters.
package transform

import (
	"bytes"
	"fmt"
	"image"
	_ "image/gif" // register gif decoder (first frame)
	"image/jpeg"
	"image/png"
	"io"
	"strconv"
	"strings"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp" // register webp decoder

	"github.com/pcmehrdad/neo-cdn/internal/config"
)

// Fit modes.
const (
	FitCover   = "cover"
	FitContain = "contain"
	FitInside  = "inside" // treated as contain
)

// Params are validated transform query parameters.
type Params struct {
	W       int
	H       int
	Fit     string
	Quality int
	Raw     bool // true if any transform param was present
}

// ErrInvalidParams is returned for out-of-whitelist values (HTTP 400).
var ErrInvalidParams = fmt.Errorf("invalid transform params")

// ParseQuery extracts w/h/fit/q from URL query. Unknown keys are ignored.
func ParseQuery(q map[string][]string, cfg config.TransformsConfig) (Params, error) {
	var p Params
	has := false

	if v, ok := first(q, "w"); ok {
		has = true
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			return p, fmt.Errorf("%w: bad w", ErrInvalidParams)
		}
		if cfg.MaxWidth > 0 && n > cfg.MaxWidth {
			return p, fmt.Errorf("%w: w exceeds max", ErrInvalidParams)
		}
		p.W = n
	}
	if v, ok := first(q, "h"); ok {
		has = true
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			return p, fmt.Errorf("%w: bad h", ErrInvalidParams)
		}
		if cfg.MaxHeight > 0 && n > cfg.MaxHeight {
			return p, fmt.Errorf("%w: h exceeds max", ErrInvalidParams)
		}
		p.H = n
	}
	if v, ok := first(q, "fit"); ok {
		has = true
		v = normalizeFit(v)
		if !isAllowedFit(v, cfg.AllowedFit) {
			return p, fmt.Errorf("%w: fit", ErrInvalidParams)
		}
		p.Fit = v
	}
	if v, ok := first(q, "q"); ok {
		has = true
		n, err := strconv.Atoi(v)
		if err != nil {
			return p, fmt.Errorf("%w: bad q", ErrInvalidParams)
		}
		if n < cfg.QualityMin || n > cfg.QualityMax {
			return p, fmt.Errorf("%w: q out of range", ErrInvalidParams)
		}
		p.Quality = n
	}

	p.Raw = has
	if !has {
		return p, nil
	}
	if p.W == 0 && p.H == 0 {
		return p, fmt.Errorf("%w: need w or h", ErrInvalidParams)
	}
	if p.Fit == "" {
		p.Fit = FitContain
	}
	if p.Quality == 0 {
		p.Quality = defaultQuality(cfg)
	}
	return p, nil
}

func first(q map[string][]string, k string) (string, bool) {
	vals, ok := q[k]
	if !ok || len(vals) == 0 || vals[0] == "" {
		return "", false
	}
	return vals[0], true
}

func normalizeFit(v string) string {
	v = strings.ToLower(strings.TrimSpace(v))
	if v == FitInside {
		return FitContain
	}
	return v
}

func isAllowedFit(v string, allowed []string) bool {
	v = normalizeFit(v)
	if len(allowed) == 0 {
		return v == FitCover || v == FitContain
	}
	for _, a := range allowed {
		if normalizeFit(a) == v {
			return true
		}
	}
	return false
}

func defaultQuality(cfg config.TransformsConfig) int {
	if cfg.QualityMin > 0 && cfg.QualityMax >= cfg.QualityMin {
		return (cfg.QualityMin + cfg.QualityMax) / 2
	}
	return 80
}

// IsTransformableContentType reports whether the type may be resized.
func IsTransformableContentType(ct string, allowed []string) bool {
	ct = strings.ToLower(strings.TrimSpace(strings.Split(ct, ";")[0]))
	for _, a := range allowed {
		if strings.EqualFold(strings.TrimSpace(a), ct) {
			return true
		}
	}
	return false
}

// Result is an encoded derivative.
type Result struct {
	Body        []byte
	ContentType string
	Ext         string
}

// Apply decodes src, resizes per params, encodes back.
//
// src must be seekable: dimensions are read from the header first so an
// oversized image is rejected before it is decoded. Checking after the decode
// would mean allocating the full bitmap anyway — a few KB of compressed pixels
// can expand into hundreds of MB, which is a cheap way to exhaust the process.
func Apply(src io.ReadSeeker, contentType string, p Params, cfg config.TransformsConfig) (Result, error) {
	var zero Result
	hdr, _, err := image.DecodeConfig(src)
	if err != nil {
		return zero, fmt.Errorf("decode config: %w", err)
	}
	if hdr.Width <= 0 || hdr.Height <= 0 {
		return zero, fmt.Errorf("empty image")
	}
	if cfg.MaxPixels > 0 && hdr.Width*hdr.Height > cfg.MaxPixels {
		return zero, fmt.Errorf("source exceeds max_pixels")
	}
	if _, err := src.Seek(0, io.SeekStart); err != nil {
		return zero, fmt.Errorf("rewind source: %w", err)
	}

	img, format, err := image.Decode(src)
	if err != nil {
		return zero, fmt.Errorf("decode: %w", err)
	}
	bounds := img.Bounds()
	sw, sh := bounds.Dx(), bounds.Dy()
	if sw <= 0 || sh <= 0 {
		return zero, fmt.Errorf("empty image")
	}
	if cfg.MaxPixels > 0 && sw*sh > cfg.MaxPixels {
		return zero, fmt.Errorf("source exceeds max_pixels")
	}

	tw, th := targetSize(sw, sh, p, cfg.AllowUpscale)
	if cfg.MaxPixels > 0 && tw*th > cfg.MaxPixels {
		return zero, fmt.Errorf("%w: result exceeds max_pixels", ErrInvalidParams)
	}

	out := resize(img, tw, th, p.Fit)
	buf, ct, ext, err := encode(out, format, contentType, p.Quality)
	if err != nil {
		return zero, err
	}
	return Result{Body: buf, ContentType: ct, Ext: ext}, nil
}

func targetSize(sw, sh int, p Params, allowUpscale bool) (int, int) {
	w, h := p.W, p.H
	if w == 0 {
		w = max(1, int(float64(sw)*float64(h)/float64(sh)))
	}
	if h == 0 {
		h = max(1, int(float64(sh)*float64(w)/float64(sw)))
	}
	if !allowUpscale {
		if w > sw {
			w = sw
		}
		if h > sh {
			h = sh
		}
	}
	return max(1, w), max(1, h)
}

func resize(src image.Image, tw, th int, fit string) image.Image {
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, tw, th))

	switch fit {
	case FitCover:
		scale := maxFloat(float64(tw)/float64(sw), float64(th)/float64(sh))
		rw := max(1, int(float64(sw)*scale+0.5))
		rh := max(1, int(float64(sh)*scale+0.5))
		tmp := image.NewRGBA(image.Rect(0, 0, rw, rh))
		draw.CatmullRom.Scale(tmp, tmp.Bounds(), src, sb, draw.Over, nil)
		ox := (rw - tw) / 2
		oy := (rh - th) / 2
		draw.Draw(dst, dst.Bounds(), tmp, image.Pt(ox, oy), draw.Src)
	default:
		scale := minFloat(float64(tw)/float64(sw), float64(th)/float64(sh))
		rw := max(1, int(float64(sw)*scale+0.5))
		rh := max(1, int(float64(sh)*scale+0.5))
		tmp := image.NewRGBA(image.Rect(0, 0, rw, rh))
		draw.CatmullRom.Scale(tmp, tmp.Bounds(), src, sb, draw.Over, nil)
		ox := (tw - rw) / 2
		oy := (th - rh) / 2
		draw.Draw(dst, image.Rect(ox, oy, ox+rw, oy+rh), tmp, image.Point{}, draw.Src)
	}
	return dst
}

func encode(img image.Image, detectedFormat, contentType string, quality int) ([]byte, string, string, error) {
	format := strings.ToLower(detectedFormat)
	ct := strings.ToLower(strings.TrimSpace(strings.Split(contentType, ";")[0]))
	if format == "" {
		switch ct {
		case "image/jpeg", "image/jpg":
			format = "jpeg"
		case "image/png":
			format = "png"
		case "image/gif":
			format = "gif"
		case "image/webp":
			format = "webp"
		default:
			format = "jpeg"
		}
	}

	var buf bytes.Buffer
	switch format {
	case "png":
		if err := png.Encode(&buf, img); err != nil {
			return nil, "", "", err
		}
		return buf.Bytes(), "image/png", "png", nil
	case "gif":
		if err := png.Encode(&buf, img); err != nil {
			return nil, "", "", err
		}
		return buf.Bytes(), "image/png", "png", nil
	case "webp":
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
			return nil, "", "", err
		}
		return buf.Bytes(), "image/jpeg", "jpg", nil
	default:
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
			return nil, "", "", err
		}
		return buf.Bytes(), "image/jpeg", "jpg", nil
	}
}

// CacheKeyString is a stable string for hashing cache entries.
func (p Params) CacheKeyString() string {
	return fmt.Sprintf("w=%d&h=%d&fit=%s&q=%d", p.W, p.H, p.Fit, p.Quality)
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func maxFloat(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}

func minFloat(a, b float64) float64 {
	if a < b {
		return a
	}
	return b
}
