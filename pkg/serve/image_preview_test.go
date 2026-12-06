package serve

import (
	"bytes"
	"encoding/binary"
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

func makeEXIFOrientationPayload(orient uint16, bigEndian bool) []byte {
	var bo binary.ByteOrder = binary.LittleEndian
	order := "II"
	if bigEndian {
		bo = binary.BigEndian
		order = "MM"
	}
	buf := make([]byte, 6+8+2+12+4)
	copy(buf[0:6], "Exif\x00\x00")
	tiff := buf[6:]
	copy(tiff[0:2], order)
	bo.PutUint16(tiff[2:4], 42)
	bo.PutUint32(tiff[4:8], 8) // IFD0 offset
	bo.PutUint16(tiff[8:10], 1) // 1 entry
	bo.PutUint16(tiff[10:12], 0x0112) // Orientation tag
	bo.PutUint16(tiff[12:14], 3)      // SHORT
	bo.PutUint32(tiff[14:18], 1)      // count = 1
	bo.PutUint16(tiff[18:20], orient)
	return buf
}

func injectJPEGAPP1(jpegBytes, app1Payload []byte) []byte {
	segLen := len(app1Payload) + 2
	out := make([]byte, 0, len(jpegBytes)+4+len(app1Payload))
	out = append(out, jpegBytes[:2]...) // SOI (FF D8)
	out = append(out, 0xFF, 0xE1, byte(segLen>>8), byte(segLen))
	out = append(out, app1Payload...)
	out = append(out, jpegBytes[2:]...)
	return out
}

func makeLargeTestJPEG(t *testing.T, w, h, quality int, markTopLeftRed bool) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			off := y*img.Stride + x*4
			if markTopLeftRed && x < w/5 && y < h/5 {
				img.Pix[off] = 240
				img.Pix[off+1] = 20
				img.Pix[off+2] = 20
				img.Pix[off+3] = 255
				continue
			}
			// Deterministic high-frequency pattern so JPEG stays >300 KB.
			v := uint8(((x*53 + y*97) ^ (x * y)) & 0x7f)
			img.Pix[off] = 20 + (v >> 1)
			img.Pix[off+1] = 40 + (v >> 1)
			img.Pix[off+2] = 160 + (v >> 2)
			img.Pix[off+3] = 255
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	return buf.Bytes()
}

func TestDownloadFile_PreviewLargeJPEG_AndEXIFOrientation(t *testing.T) {
	srv, mgr, cancel := newTestServer(t)
	defer cancel()
	tmp := t.TempDir()
	sess := newSendFileTestSession(t, mgr, tmp)
	tool := sendFileTool(t, sess)

	baseJPEG := makeLargeTestJPEG(t, 2400, 1800, 95, true)
	if len(baseJPEG) <= previewMinBytes {
		t.Fatalf("test fixture JPEG too small: %d bytes", len(baseJPEG))
	}

	// 1. Plain large JPEG without EXIF: downscaled to 1600x1200 and shrunk.
	plainPath := filepath.Join(tmp, "landscape.jpg")
	if err := os.WriteFile(plainPath, baseJPEG, 0o644); err != nil {
		t.Fatal(err)
	}
	plainURL := srv.URL + lastLineJSON(t, resultText(execSendFile(t, tool, map[string]any{"path": plainPath})))["url"].(string)
	resp, err := http.Get(plainURL + "?preview=1&v=1")
	if err != nil {
		t.Fatal(err)
	}
	previewBytes, _ := io.ReadAll(resp.Body)
	resp.Body.Close() //nolint:errcheck
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "image/jpeg" {
		t.Fatalf("plain JPEG preview: status=%d ct=%q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(previewBytes))
	if err != nil {
		t.Fatalf("decode plain JPEG preview: %v", err)
	}
	if cfg.Width != 1600 || cfg.Height != 1200 {
		t.Errorf("plain JPEG preview dims = %dx%d, want 1600x1200", cfg.Width, cfg.Height)
	}
	if len(previewBytes) >= len(baseJPEG) {
		t.Errorf("plain JPEG preview did not shrink: %d >= %d", len(previewBytes), len(baseJPEG))
	}

	// 2. JPEG with EXIF Orientation=6 (90° CW): landscape-stored 2400x1800
	// becomes portrait 1200x1600 and the red top-left marker moves to top-right.
	orientedJPEG := injectJPEGAPP1(baseJPEG, makeEXIFOrientationPayload(6, false))
	orientPath := filepath.Join(tmp, "iphone-portrait.jpg")
	if err := os.WriteFile(orientPath, orientedJPEG, 0o644); err != nil {
		t.Fatal(err)
	}
	orientURL := srv.URL + lastLineJSON(t, resultText(execSendFile(t, tool, map[string]any{"path": orientPath})))["url"].(string)
	resp, err = http.Get(orientURL + "?preview=1&v=1")
	if err != nil {
		t.Fatal(err)
	}
	rotBytes, _ := io.ReadAll(resp.Body)
	resp.Body.Close() //nolint:errcheck
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "image/jpeg" {
		t.Fatalf("oriented JPEG preview: status=%d ct=%q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	decoded, err := jpeg.Decode(bytes.NewReader(rotBytes))
	if err != nil {
		t.Fatalf("decode oriented preview: %v", err)
	}
	b := decoded.Bounds()
	if b.Dx() != 1200 || b.Dy() != 1600 {
		t.Fatalf("oriented preview dims = %dx%d, want 1200x1600 (portrait)", b.Dx(), b.Dy())
	}
	// Top-right corner should be red (rotated 90° CW from top-left).
	trR, trG, trB, _ := decoded.At(b.Dx()-50, 50).RGBA()
	if trR>>8 < 180 || trG>>8 > 80 || trB>>8 > 80 {
		t.Errorf("top-right pixel after 90° CW = (%d,%d,%d), want red", trR>>8, trG>>8, trB>>8)
	}
	// Top-left corner should be bluish (not red).
	tlR, _, tlB, _ := decoded.At(50, 50).RGBA()
	if tlB>>8 <= tlR>>8 {
		t.Errorf("top-left pixel after 90° CW = (R=%d,B=%d), want blue", tlR>>8, tlB>>8)
	}

	// 3. JPEG with corrupt EXIF APP1 segment: falls back cleanly to original bytes.
	corruptEXIF := injectJPEGAPP1(baseJPEG, []byte("Exif\x00\x00BAD_TIFF"))
	corruptPath := filepath.Join(tmp, "bad-exif.jpg")
	if err := os.WriteFile(corruptPath, corruptEXIF, 0o644); err != nil {
		t.Fatal(err)
	}
	corruptURL := srv.URL + lastLineJSON(t, resultText(execSendFile(t, tool, map[string]any{"path": corruptPath})))["url"].(string)
	resp, err = http.Get(corruptURL + "?preview=1&v=1")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close() //nolint:errcheck
	if resp.StatusCode != http.StatusOK || !bytes.Equal(body, corruptEXIF) {
		t.Errorf("corrupt EXIF did not fall back to original: status=%d len=%d want=%d", resp.StatusCode, len(body), len(corruptEXIF))
	}
}

func TestDownloadFile_PreviewEdgeCases(t *testing.T) {
	srv, mgr, cancel := newTestServer(t)
	defer cancel()
	tmp := t.TempDir()
	sess := newSendFileTestSession(t, mgr, tmp)
	tool := sendFileTool(t, sess)

	// 1. HEAD with ?preview=1 does not transcode and returns original Content-Type.
	largePNG := makeLargeTestPNG(t, 1800, 1200, false)
	pngPath := filepath.Join(tmp, "head-check.png")
	if err := os.WriteFile(pngPath, largePNG, 0o644); err != nil {
		t.Fatal(err)
	}
	pngURL := srv.URL + lastLineJSON(t, resultText(execSendFile(t, tool, map[string]any{"path": pngPath})))["url"].(string)
	headResp, err := http.Head(pngURL + "?preview=1&v=1")
	if err != nil {
		t.Fatal(err)
	}
	headBody, _ := io.ReadAll(headResp.Body)
	headResp.Body.Close() //nolint:errcheck
	if headResp.StatusCode != http.StatusOK {
		t.Fatalf("HEAD ?preview=1 status = %d, want 200", headResp.StatusCode)
	}
	if got := headResp.Header.Get("Content-Type"); got != "image/png" {
		t.Errorf("HEAD ?preview=1 Content-Type = %q, want image/png", got)
	}
	if len(headBody) != 0 {
		t.Errorf("HEAD ?preview=1 body len = %d, want 0", len(headBody))
	}
	assertSecurityHeaders(t, headResp.Header)

	// 2. Spoofed .png containing HTML (>300 KB) with ?preview=1 stays attachment.
	spoofHTML := []byte("<!doctype html><html><body>" + strings.Repeat("<script>alert(1)</script>", 15000) + "</body></html>")
	spoofPath := filepath.Join(tmp, "spoof.png")
	if err := os.WriteFile(spoofPath, spoofHTML, 0o644); err != nil {
		t.Fatal(err)
	}
	spoofURL := srv.URL + lastLineJSON(t, resultText(execSendFile(t, tool, map[string]any{"path": spoofPath})))["url"].(string)
	resp, err := http.Get(spoofURL + "?preview=1&v=1")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close() //nolint:errcheck
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("spoofed PNG status = %d, want 200", resp.StatusCode)
	}
	if !strings.HasPrefix(resp.Header.Get("Content-Disposition"), "attachment;") {
		t.Errorf("spoofed PNG Content-Disposition = %q, want attachment", resp.Header.Get("Content-Disposition"))
	}
	if !bytes.Equal(body, spoofHTML) {
		t.Errorf("spoofed PNG bytes modified: got %d, want %d", len(body), len(spoofHTML))
	}
	assertSecurityHeaders(t, resp.Header)

	// 3. Fallback when re-encoded preview is >= original size:
	// A 1600x1600 high-entropy JPEG already compressed at low quality (quality 30)
	// expands when re-encoded at quality 82, so the server must return the
	// exact original bytes instead of sending a larger preview.
	noisy := image.NewRGBA(image.Rect(0, 0, 1600, 1600))
	var seed uint32 = 0x12345678
	for i := 0; i < len(noisy.Pix); i += 4 {
		seed = seed*1664525 + 1013904223
		noisy.Pix[i] = uint8(seed >> 24)
		noisy.Pix[i+1] = uint8(seed >> 16)
		noisy.Pix[i+2] = uint8(seed >> 8)
		noisy.Pix[i+3] = 255
	}
	var lowQBuf bytes.Buffer
	if err := jpeg.Encode(&lowQBuf, noisy, &jpeg.Options{Quality: 30}); err != nil {
		t.Fatal(err)
	}
	lowQJPEG := lowQBuf.Bytes()
	if len(lowQJPEG) <= previewMinBytes {
		t.Fatalf("low-quality JPEG fixture too small: %d bytes (need > %d)", len(lowQJPEG), previewMinBytes)
	}
	lowQPath := filepath.Join(tmp, "already-compressed.jpg")
	if err := os.WriteFile(lowQPath, lowQJPEG, 0o644); err != nil {
		t.Fatal(err)
	}
	lowQURL := srv.URL + lastLineJSON(t, resultText(execSendFile(t, tool, map[string]any{"path": lowQPath})))["url"].(string)
	resp, err = http.Get(lowQURL + "?preview=1&v=1")
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close() //nolint:errcheck
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("low-Q JPEG preview status = %d, want 200", resp.StatusCode)
	}
	if !bytes.Equal(body, lowQJPEG) {
		t.Errorf("expected fallback to original when preview >= original: got %d bytes, want %d", len(body), len(lowQJPEG))
	}
}
