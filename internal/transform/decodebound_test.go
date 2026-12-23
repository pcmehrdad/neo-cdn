package transform_test

import (
	"bytes"
	"image"
	"image/png"
	"runtime"
	"testing"

	"github.com/pcmehrdad/neo-cdn/internal/config"
	"github.com/pcmehrdad/neo-cdn/internal/transform"
)

// max_pixels must be enforced from the image header, before the bitmap is
// materialized. A few KB of compressed pixels expands into hundreds of MB, so
// checking after the decode still pays the full memory cost of every oversized
// request that arrives.
func TestOversizedSourceRejectedWithoutDecoding(t *testing.T) {
	const dim = 8000 // 64 megapixels, over the 20M limit below
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, dim, dim))); err != nil {
		t.Fatal(err)
	}

	cfg := config.TransformsConfig{
		Enabled: true, MaxWidth: 4096, MaxHeight: 4096, MaxPixels: 20_000_000,
		QualityMin: 40, QualityMax: 90,
		AllowedFit: []string{"cover", "contain"}, AllowedSourceTypes: []string{"image/png"},
	}
	p := transform.Params{W: 10, H: 10, Fit: "contain", Quality: 80, Raw: true}

	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	_, err := transform.Apply(bytes.NewReader(buf.Bytes()), "image/png", p, cfg)
	runtime.ReadMemStats(&after)

	if err == nil {
		t.Fatal("oversized source was not rejected")
	}
	allocMB := (after.TotalAlloc - before.TotalAlloc) / (1024 * 1024)
	if allocMB > 20 {
		t.Errorf("rejecting a %d KB payload allocated %d MB; the decode is not bounded",
			buf.Len()/1024, allocMB)
	}
}

// Images within the limit must still transform normally.
func TestInBoundsSourceStillTransforms(t *testing.T) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 400, 300))); err != nil {
		t.Fatal(err)
	}
	cfg := config.TransformsConfig{
		Enabled: true, MaxWidth: 4096, MaxHeight: 4096, MaxPixels: 20_000_000,
		QualityMin: 40, QualityMax: 90,
		AllowedFit: []string{"cover", "contain"}, AllowedSourceTypes: []string{"image/png"},
	}
	p := transform.Params{W: 100, Fit: "contain", Quality: 80, Raw: true}
	res, err := transform.Apply(bytes.NewReader(buf.Bytes()), "image/png", p, cfg)
	if err != nil {
		t.Fatalf("in-bounds transform failed: %v", err)
	}
	if len(res.Body) == 0 {
		t.Error("transform produced no output")
	}
}
