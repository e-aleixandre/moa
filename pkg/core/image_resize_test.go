package core

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"
	"time"
)

func TestModelImageVariantFormatsAndGuards(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 3000, 120))
	for y := 0; y < 120; y++ {
		for x := 0; x < 3000; x++ {
			img.SetRGBA(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: 23, A: 255})
		}
	}
	for _, tc := range []struct {
		name, mime string
		encode     func(*bytes.Buffer) error
	}{
		{"png", "image/png", func(b *bytes.Buffer) error { return png.Encode(b, img) }},
		{"jpeg", "image/jpeg", func(b *bytes.Buffer) error { return jpeg.Encode(b, img, nil) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var source bytes.Buffer
			if err := tc.encode(&source); err != nil {
				t.Fatal(err)
			}
			original := bytes.Clone(source.Bytes())
			got, mime := ModelImageVariant(t.Context(), original)
			if mime != tc.mime || len(got) == 0 {
				t.Fatalf("variant MIME=%q bytes=%d", mime, len(got))
			}
			w, h := ImageDimensions(got)
			if w != 2000 || h != 80 {
				t.Fatalf("dimensions %dx%d", w, h)
			}
			if !bytes.Equal(original, source.Bytes()) {
				t.Fatal("source modified")
			}
			again, _ := ModelImageVariant(t.Context(), original)
			if !bytes.Equal(got, again) {
				t.Fatal("not deterministic")
			}
			c := InlineImageContent(t.Context(), original, ImageMimeFromBytes(original))
			persisted, err := json.Marshal(c)
			if err != nil {
				t.Fatal(err)
			}
			var restored Content
			if err = json.Unmarshal(persisted, &restored); err != nil {
				t.Fatal(err)
			}
			if restored.Data != base64.StdEncoding.EncodeToString(original) || restored.ModelData != base64.StdEncoding.EncodeToString(got) {
				t.Fatal("original or variant lost on restart")
			}
			msgs := []Message{{Content: []Content{restored}}}
			out := ModelImageMessages(msgs)
			if out[0].Content[0].Data != restored.ModelData || out[0].Content[0].MimeType != mime || msgs[0].Content[0].Data != restored.Data {
				t.Fatal("wrong model copy or input mutation")
			}
		})
	}
	var small bytes.Buffer
	if err := png.Encode(&small, image.NewGray(image.Rect(0, 0, 2000, 1))); err != nil {
		t.Fatal(err)
	}
	for _, b := range [][]byte{small.Bytes(), []byte("invalid"), buildWebP("VP8 ", 3000, 50), jpegOfSize(t, MaxImageDimension+1, 2)} {
		if got, _ := ModelImageVariant(t.Context(), b); got != nil {
			t.Fatal("unexpected variant for guarded input")
		}
	}
}

func TestModelVariantKeepsJPEGOrientation(t *testing.T) {
	original := jpegOfSize(t, 3000, 60)
	exif := []byte{0xff, 0xe1, 0, 34, 'E', 'x', 'i', 'f', 0, 0, 'I', 'I', 42, 0, 8, 0, 0, 0, 1, 0, 0x12, 1, 3, 0, 1, 0, 0, 0, 6, 0, 0, 0, 0, 0, 0, 0}
	original = append(append(append([]byte{}, original[:2]...), exif...), original[2:]...)
	if jpegOrientation(original) != 6 {
		t.Fatal("fixture has no EXIF orientation")
	}
	variant, mime := ModelImageVariant(t.Context(), original)
	if mime != "image/jpeg" || jpegOrientation(variant) != 6 {
		t.Fatalf("orientation lost: MIME %q, orientation %d", mime, jpegOrientation(variant))
	}
	if _, err := jpeg.Decode(bytes.NewReader(variant)); err != nil {
		t.Fatalf("invalid JPEG: %v", err)
	}
}

func TestModelVariantResizeAdmission(t *testing.T) {
	// Keep the worker occupied. The pixel guard must reject a large image
	// before it queues; an eligible image must stop waiting on cancellation.
	imageResizeSlot <- struct{}{}
	defer func() { <-imageResizeSlot }()
	big := jpegOfSize(t, 5001, 2)
	// Change the frame height without allocating a 25 MP test image.
	i := bytes.Index(big, []byte{0xff, 0xc0})
	if i < 0 {
		t.Fatal("missing JPEG frame")
	}
	big[i+5], big[i+6] = 0x13, 0x88
	if w, h := ImageDimensions(big); w != 5001 || h != 5000 {
		t.Fatalf("bad fixture %dx%d", w, h)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if got, _ := ModelImageVariant(ctx, big); got != nil || ctx.Err() != nil {
		t.Fatal("over-budget image waited for a decoder")
	}
	small := jpegOfSize(t, 2400, 10)
	done := make(chan struct{})
	go func() { defer close(done); ModelImageVariant(ctx, small) }()
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("cancelled resize still queued")
	}
}
