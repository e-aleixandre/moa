package serve

import (
	"bytes"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// makeLargeTestPNG generates a deterministic w×h RGBA PNG with smooth gradients
// and subtle per-pixel variation so PNG compression stays large (multi-MB) while
// remaining representative of a real photo/screenshot that JPEG compresses well.
func makeLargeTestPNG(t *testing.T, w, h int, withAlpha bool) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			off := y*img.Stride + x*4
			// Mix smooth gradients with light deterministic noise so PNG
			// lossless filtering cannot collapse rows to a few KB.
			noise := uint8(((x*37 + y*17) ^ (x * y)) & 0x1f)
			r := uint8((x*255)/w) ^ noise
			g := uint8((y*255)/h) ^ (noise >> 1)
			b := uint8(((x+y)*127)/(w+h)) ^ (noise >> 2)
			a := uint8(255)
			if withAlpha && x < w/4 && y < h/4 {
				a = 0
				r, g, b = 0, 0, 0
			}
			img.Pix[off] = r
			img.Pix[off+1] = g
			img.Pix[off+2] = b
			img.Pix[off+3] = a
		}
	}
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func assertSecurityHeaders(t *testing.T, h http.Header) {
	t.Helper()
	if got := h.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
	}
	if got := h.Get("Cross-Origin-Resource-Policy"); got != "same-origin" {
		t.Errorf("Cross-Origin-Resource-Policy = %q, want same-origin", got)
	}
	if got := h.Get("Content-Security-Policy"); got != "sandbox" {
		t.Errorf("Content-Security-Policy = %q, want sandbox", got)
	}
}

func TestPreviewDimensions(t *testing.T) {
	cases := []struct {
		w, h, wantW, wantH int
	}{
		{800, 600, 800, 600},       // smaller than cap: never upscaled
		{1600, 1200, 1600, 1200},   // exact cap
		{3200, 2400, 1600, 1200},   // landscape 2x
		{2400, 3200, 1200, 1600},   // portrait 2x
		{4000, 10, 1600, 4},        // wide aspect
		{10000, 1, 1600, 1},        // extreme aspect clamped to >= 1
	}
	for _, tc := range cases {
		gotW, gotH := previewDimensions(tc.w, tc.h, previewMaxDim)
		if gotW != tc.wantW || gotH != tc.wantH {
			t.Errorf("previewDimensions(%d, %d) = (%d, %d), want (%d, %d)",
				tc.w, tc.h, gotW, gotH, tc.wantW, tc.wantH)
		}
	}
}

func TestDownloadFile_PreviewLargePNG_DownscalesAndCompresses(t *testing.T) {
	srv, mgr, cancel := newTestServer(t)
	defer cancel()
	tmp := t.TempDir()

	origBytes := makeLargeTestPNG(t, 2400, 1800, true)
	if len(origBytes) < 1024*1024 {
		t.Fatalf("test fixture PNG too small: %d bytes", len(origBytes))
	}
	filePath := filepath.Join(tmp, "photo.png")
	if err := os.WriteFile(filePath, origBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	sess := newSendFileTestSession(t, mgr, tmp)
	data := lastLineJSON(t, resultText(execSendFile(t, sendFileTool(t, sess), map[string]any{"path": filePath})))
	baseURL := srv.URL + data["url"].(string)

	// 1. Preview request with version: downscaled JPEG + private cache + security headers.
	resp, err := http.Get(baseURL + "?preview=1&v=2026-12-06T00:00:00Z.0")
	if err != nil {
		t.Fatal(err)
	}
	previewBytes, _ := io.ReadAll(resp.Body)
	resp.Body.Close() //nolint:errcheck

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("preview GET status = %d, want 200", resp.StatusCode)
	}
	if got := resp.Header.Get("Content-Type"); got != "image/jpeg" {
		t.Fatalf("preview Content-Type = %q, want image/jpeg", got)
	}
	if got := resp.Header.Get("Content-Disposition"); !strings.HasPrefix(got, "inline;") {
		t.Fatalf("preview Content-Disposition = %q, want inline", got)
	}
	if got := resp.Header.Get("Cache-Control"); got != "private, max-age=3600" {
		t.Errorf("preview Cache-Control with ?v= = %q, want private, max-age=3600", got)
	}
	assertSecurityHeaders(t, resp.Header)

	cfg, format, err := image.DecodeConfig(bytes.NewReader(previewBytes))
	if err != nil {
		t.Fatalf("decode preview config: %v", err)
	}
	if format != "jpeg" {
		t.Fatalf("preview decoded format = %q, want jpeg", format)
	}
	if cfg.Width > previewMaxDim || cfg.Height > previewMaxDim {
		t.Fatalf("preview dimensions = %dx%d, want <= %d", cfg.Width, cfg.Height, previewMaxDim)
	}
	if cfg.Width != 1600 || cfg.Height != 1200 {
		t.Errorf("preview dimensions = %dx%d, want 1600x1200", cfg.Width, cfg.Height)
	}

	ratio := float64(len(origBytes)) / float64(len(previewBytes))
	t.Logf("PNG preview size reduction: original=%d bytes, preview=%d bytes (%.1fx smaller)",
		len(origBytes), len(previewBytes), ratio)
	if ratio < 10.0 {
		t.Fatalf("expected >= 10x reduction, got %.1fx (orig=%d, preview=%d)", ratio, len(origBytes), len(previewBytes))
	}

	// Verify transparent top-left corner was composited over white, not black.
	decoded, err := jpeg.Decode(bytes.NewReader(previewBytes))
	if err != nil {
		t.Fatalf("decode preview jpeg: %v", err)
	}
	r, g, b, _ := decoded.At(10, 10).RGBA()
	if r>>8 < 240 || g>>8 < 240 || b>>8 < 240 {
		t.Errorf("transparent corner pixel = (%d,%d,%d), want near-white", r>>8, g>>8, b>>8)
	}

	// 2. Download without ?preview=1 returns exact original bytes and no-store cache.
	dlResp, err := http.Get(baseURL)
	if err != nil {
		t.Fatal(err)
	}
	dlBytes, _ := io.ReadAll(dlResp.Body)
	dlResp.Body.Close() //nolint:errcheck

	if dlResp.StatusCode != http.StatusOK {
		t.Fatalf("download GET status = %d, want 200", dlResp.StatusCode)
	}
	if got := dlResp.Header.Get("Content-Type"); got != "image/png" {
		t.Errorf("download Content-Type = %q, want image/png", got)
	}
	if got := dlResp.Header.Get("Cache-Control"); got != "private, no-store" {
		t.Errorf("download Cache-Control without ?v= = %q, want private, no-store", got)
	}
	assertSecurityHeaders(t, dlResp.Header)
	if !bytes.Equal(dlBytes, origBytes) {
		t.Fatalf("download bytes differ from original (got %d bytes, want %d)", len(dlBytes), len(origBytes))
	}
}

func TestDownloadFile_PreviewFallbacks(t *testing.T) {
	srv, mgr, cancel := newTestServer(t)
	defer cancel()
	tmp := t.TempDir()
	sess := newSendFileTestSession(t, mgr, tmp)
	tool := sendFileTool(t, sess)

	// 1. Small PNG (<300 KB): returned as original PNG.
	smallPNG := sendFilePNG(t)
	smallPath := filepath.Join(tmp, "small.png")
	if err := os.WriteFile(smallPath, smallPNG, 0o644); err != nil {
		t.Fatal(err)
	}
	smallURL := srv.URL + lastLineJSON(t, resultText(execSendFile(t, tool, map[string]any{"path": smallPath})))["url"].(string)
	resp, err := http.Get(smallURL + "?preview=1&v=1")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close() //nolint:errcheck
	if resp.Header.Get("Content-Type") != "image/png" || !bytes.Equal(body, smallPNG) {
		t.Errorf("small PNG was unexpectedly modified: ct=%q len=%d", resp.Header.Get("Content-Type"), len(body))
	}
	if got := resp.Header.Get("Cache-Control"); got != "private, max-age=3600" {
		t.Errorf("small PNG Cache-Control with ?v= = %q, want private, max-age=3600", got)
	}
	assertSecurityHeaders(t, resp.Header)

	// 2. Large GIF (>300 KB): never re-encoded (may be animated).
	var gifBuf bytes.Buffer
	pal := color.Palette{color.Black, color.White, color.RGBA{255, 0, 0, 255}, color.RGBA{0, 255, 0, 255}}
	gImg := image.NewPaletted(image.Rect(0, 0, 1200, 1200), pal)
	for i := range gImg.Pix {
		gImg.Pix[i] = uint8((i*7 + i/13) & 3)
	}
	if err := gif.Encode(&gifBuf, gImg, nil); err != nil {
		t.Fatal(err)
	}
	gifBytes := gifBuf.Bytes()
	if len(gifBytes) <= previewMinBytes {
		// Pad trailing comment/bytes isn't needed if already >300KB, but ensure >300KB.
		gifBytes = append(gifBytes, bytes.Repeat([]byte{0x00}, previewMinBytes-len(gifBytes)+1024)...)
	}
	gifPath := filepath.Join(tmp, "anim.gif")
	if err := os.WriteFile(gifPath, gifBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	gifURL := srv.URL + lastLineJSON(t, resultText(execSendFile(t, tool, map[string]any{"path": gifPath})))["url"].(string)
	resp, err = http.Get(gifURL + "?preview=1")
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close() //nolint:errcheck
	if resp.Header.Get("Content-Type") != "image/gif" || !bytes.Equal(body, gifBytes) {
		t.Errorf("GIF was unexpectedly re-encoded: ct=%q len=%d want=%d", resp.Header.Get("Content-Type"), len(body), len(gifBytes))
	}
	if got := resp.Header.Get("Cache-Control"); got != "private, no-store" {
		t.Errorf("GIF Cache-Control without ?v= = %q, want private, no-store", got)
	}

	// 3. Large SVG (>300 KB): never re-encoded, stays attachment.
	svgBytes := []byte(`<svg xmlns="http://www.w3.org/2000/svg">` + strings.Repeat("<!-- pad -->", 30000) + `</svg>`)
	svgPath := filepath.Join(tmp, "diagram.svg")
	if err := os.WriteFile(svgPath, svgBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	svgURL := srv.URL + lastLineJSON(t, resultText(execSendFile(t, tool, map[string]any{"path": svgPath})))["url"].(string)
	resp, err = http.Get(svgURL + "?preview=1")
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close() //nolint:errcheck
	if !bytes.Equal(body, svgBytes) {
		t.Errorf("SVG was unexpectedly modified: len=%d want=%d", len(body), len(svgBytes))
	}
	if !strings.HasPrefix(resp.Header.Get("Content-Disposition"), "attachment;") {
		t.Errorf("SVG Content-Disposition = %q, want attachment", resp.Header.Get("Content-Disposition"))
	}

	// 4. Corrupt PNG (>300 KB with valid PNG magic): falls back cleanly to original.
	corruptPNG := append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 13}, bytes.Repeat([]byte{0xFF}, previewMinBytes+1024)...)
	corruptPath := filepath.Join(tmp, "corrupt.png")
	if err := os.WriteFile(corruptPath, corruptPNG, 0o644); err != nil {
		t.Fatal(err)
	}
	corruptURL := srv.URL + lastLineJSON(t, resultText(execSendFile(t, tool, map[string]any{"path": corruptPath})))["url"].(string)
	resp, err = http.Get(corruptURL + "?preview=1")
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close() //nolint:errcheck
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("corrupt PNG preview status = %d, want 200 fallback", resp.StatusCode)
	}
	if resp.Header.Get("Content-Type") != "image/png" || !bytes.Equal(body, corruptPNG) {
		t.Errorf("corrupt PNG fallback mismatch: ct=%q len=%d want=%d", resp.Header.Get("Content-Type"), len(body), len(corruptPNG))
	}
	assertSecurityHeaders(t, resp.Header)
}
