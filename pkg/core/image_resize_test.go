package core

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"testing"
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
		{"gif", "image/png", func(b *bytes.Buffer) error { return gif.Encode(b, img, nil) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var source bytes.Buffer
			if err := tc.encode(&source); err != nil {
				t.Fatal(err)
			}
			original := bytes.Clone(source.Bytes())
			got, mime := ModelImageVariant(original)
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
			again, _ := ModelImageVariant(original)
			if !bytes.Equal(got, again) {
				t.Fatal("not deterministic")
			}
			c := InlineImageContent(original, ImageMimeFromBytes(original))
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
		if got, _ := ModelImageVariant(b); got != nil {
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
	variant, mime := ModelImageVariant(original)
	if mime != "image/jpeg" || jpegOrientation(variant) != 6 {
		t.Fatalf("orientation lost: MIME %q, orientation %d", mime, jpegOrientation(variant))
	}
	if _, err := jpeg.Decode(bytes.NewReader(variant)); err != nil {
		t.Fatalf("invalid JPEG: %v", err)
	}
}

func TestModelVariantStaysWithinPayloadLimitForComplexPalette(t *testing.T) {
	colors := make(color.Palette, 256)
	for i := range colors {
		colors[i] = color.RGBA{R: uint8(i), G: uint8(i * 73), B: uint8(i * 131), A: 255}
	}
	img := image.NewPaletted(image.Rect(0, 0, 2001, 2001), colors)
	var state uint32 = 1
	for i := range img.Pix {
		state ^= state << 13
		state ^= state >> 17
		state ^= state << 5
		img.Pix[i] = byte(state)
	}
	var source bytes.Buffer
	if err := png.Encode(&source, img); err != nil {
		t.Fatal(err)
	}
	if base64.StdEncoding.EncodedLen(source.Len()) > MaxImageBase64Bytes {
		t.Fatal("fixture exceeds ingress limit")
	}
	got, mime := ModelImageVariant(source.Bytes())
	if len(got) == 0 || mime != "image/png" {
		t.Fatalf("missing bounded variant, mime %q bytes %d", mime, len(got))
	}
	if base64.StdEncoding.EncodedLen(len(got)) > MaxImageBase64Bytes {
		t.Fatal("variant exceeds payload limit")
	}
	if w, h := ImageDimensions(got); w != 2000 || h != 2000 {
		t.Fatalf("dimensions %dx%d", w, h)
	}
}

func TestModelVariantGIFUsesFirstFrameAndCanvas(t *testing.T) {
	pal := color.Palette{color.Transparent, color.RGBA{R: 255, A: 255}}
	frame := image.NewPaletted(image.Rect(1000, 10, 2000, 50), pal)
	for i := range frame.Pix {
		frame.Pix[i] = 1
	}
	var source bytes.Buffer
	if err := gif.EncodeAll(&source, &gif.GIF{Image: []*image.Paletted{frame}, Delay: []int{0}, Config: image.Config{ColorModel: pal, Width: 3000, Height: 60}}); err != nil {
		t.Fatal(err)
	}
	variant, mime := ModelImageVariant(source.Bytes())
	if mime != "image/png" {
		t.Fatalf("MIME %q", mime)
	}
	result, _, err := image.Decode(bytes.NewReader(variant))
	if err != nil {
		t.Fatal(err)
	}
	if result.Bounds() != image.Rect(0, 0, 2000, 40) {
		t.Fatalf("bounds %v", result.Bounds())
	}
	if _, _, _, a := result.At(10, 10).RGBA(); a != 0 {
		t.Fatal("outside frame must be transparent")
	}
	if r, _, _, a := result.At(800, 20).RGBA(); r == 0 || a == 0 {
		t.Fatal("first frame missing")
	}
}
