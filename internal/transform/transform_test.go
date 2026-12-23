package transform_test

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"testing"

	"github.com/pcmehrdad/neo-cdn/internal/config"
	"github.com/pcmehrdad/neo-cdn/internal/transform"
)

func TestParseQuery(t *testing.T) {
	cfg := config.TransformsConfig{
		MaxWidth: 4096, MaxHeight: 4096,
		QualityMin: 40, QualityMax: 90,
		AllowedFit: []string{"cover", "contain", "inside"},
	}
	p, err := transform.ParseQuery(map[string][]string{"w": {"300"}, "h": {"300"}}, cfg)
	if err != nil || !p.Raw || p.W != 300 || p.Fit != transform.FitContain {
		t.Fatalf("got %+v err=%v", p, err)
	}
	_, err = transform.ParseQuery(map[string][]string{"w": {"99999"}}, cfg)
	if !errors.Is(err, transform.ErrInvalidParams) {
		t.Fatalf("expected invalid, got %v", err)
	}
	p2, err := transform.ParseQuery(map[string][]string{"foo": {"1"}}, cfg)
	if err != nil || p2.Raw {
		t.Fatalf("unknown-only should be empty: %+v %v", p2, err)
	}
}

func TestApplyResize(t *testing.T) {
	cfg := config.TransformsConfig{
		MaxWidth: 4096, MaxHeight: 4096, MaxPixels: 20_000_000,
		QualityMin: 40, QualityMax: 90, AllowUpscale: false,
		AllowedFit:         []string{"cover", "contain"},
		AllowedSourceTypes: []string{"image/jpeg"},
	}
	img := image.NewRGBA(image.Rect(0, 0, 400, 200))
	for y := 0; y < 200; y++ {
		for x := 0; x < 400; x++ {
			img.Set(x, y, color.RGBA{R: 200, G: 100, B: 50, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	p := transform.Params{W: 100, H: 100, Fit: transform.FitContain, Quality: 80, Raw: true}
	res, err := transform.Apply(bytes.NewReader(buf.Bytes()), "image/jpeg", p, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if res.ContentType != "image/jpeg" || len(res.Body) == 0 {
		t.Fatalf("bad result %#v", res)
	}
	out, _, err := image.Decode(bytes.NewReader(res.Body))
	if err != nil {
		t.Fatal(err)
	}
	b := out.Bounds()
	if b.Dx() != 100 || b.Dy() != 100 {
		t.Fatalf("size %dx%d", b.Dx(), b.Dy())
	}
}
