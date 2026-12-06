package serve

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	_ "image/png"
	"io"
	"math"
	"os"
)

const (
	// Only transcode raster images larger than 300 KB; smaller files already
	// transfer in a single round trip on mobile networks.
	previewMinBytes = 300 * 1024
	// Refuse to decode files larger than 32 MB to bound server memory.
	previewMaxInputBytes = 32 * 1024 * 1024
	// Reject decompression bombs before allocating pixel buffers.
	previewMaxPixels = 64 * 1000 * 1000
	// Longest side cap for lightweight mobile previews.
	previewMaxDim      = 1600
	previewJPEGQuality = 82
	// Bound JPEG marker scanning when looking for the EXIF APP1 segment.
	maxEXIFScanBytes = 256 * 1024
)

// buildImagePreview downscales and JPEG-encodes a large static raster image
// (PNG or JPEG) for lightweight previewing. Returns (nil, false) when the
// image is ineligible, small, exceeds safety limits, has corrupt EXIF, fails
// to decode, or does not shrink — callers then fall back cleanly to the
// original bytes.
//
// Uses io.NewSectionReader so the caller's *os.File offset is never disturbed.
func buildImagePreview(file *os.File, size int64, mimeType string) ([]byte, bool) {
	if mimeType != "image/png" && mimeType != "image/jpeg" {
		return nil, false
	}
	if size <= previewMinBytes || size > previewMaxInputBytes {
		return nil, false
	}

	orient := 1
	if mimeType == "image/jpeg" {
		var ok bool
		orient, ok = readJPEGEXIFOrientation(io.NewSectionReader(file, 0, size))
		if !ok {
			return nil, false
		}
	}

	cfg, _, err := image.DecodeConfig(io.NewSectionReader(file, 0, size))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return nil, false
	}
	if int64(cfg.Width) > previewMaxPixels/int64(cfg.Height) {
		return nil, false
	}

	img, _, err := image.Decode(io.NewSectionReader(file, 0, size))
	if err != nil {
		return nil, false
	}
	b := img.Bounds()
	srcW, srcH := b.Dx(), b.Dy()
	if srcW <= 0 || srcH <= 0 {
		return nil, false
	}

	dstW, dstH := previewDimensions(srcW, srcH, previewMaxDim)
	out := resizeAndFlattenWhite(img, dstW, dstH)
	if orient != 1 {
		out = applyOrientation(out, orient)
	}

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, out, &jpeg.Options{Quality: previewJPEGQuality}); err != nil {
		return nil, false
	}
	if int64(buf.Len()) >= size {
		return nil, false
	}
	return buf.Bytes(), true
}

// readJPEGEXIFOrientation extracts the EXIF Orientation tag (1..8) from a JPEG
// APP1 ("Exif\x00\x00") segment. Returns (1, true) when no EXIF orientation is
// present, and (0, false) if an EXIF segment is malformed or out of range so
// callers can safely fall back to the original file.
func readJPEGEXIFOrientation(r io.Reader) (int, bool) {
	lr := io.LimitReader(r, maxEXIFScanBytes)
	var soi [2]byte
	if _, err := io.ReadFull(lr, soi[:]); err != nil || soi[0] != 0xFF || soi[1] != 0xD8 {
		return 0, false
	}
	var hdr [2]byte
	for {
		// Find next marker (0xFF followed by non-0xFF).
		b, err := readByte(lr)
		if err != nil {
			return 1, true
		}
		if b != 0xFF {
			continue
		}
		for b == 0xFF {
			b, err = readByte(lr)
			if err != nil {
				return 1, true
			}
		}
		// Start of Scan or End of Image: no more metadata segments follow.
		if b == 0xDA || b == 0xD9 {
			return 1, true
		}
		// Standalone markers without a length field.
		if b == 0x00 || b == 0x01 || (b >= 0xD0 && b <= 0xD8) {
			continue
		}
		if _, err := io.ReadFull(lr, hdr[:]); err != nil {
			return 1, true
		}
		segLen := int(binary.BigEndian.Uint16(hdr[:]))
		if segLen < 2 {
			return 0, false
		}
		payloadLen := segLen - 2
		if b == 0xE1 { // APP1
			payload := make([]byte, payloadLen)
			if _, err := io.ReadFull(lr, payload); err != nil {
				return 0, false
			}
			if bytes.HasPrefix(payload, []byte("Exif\x00\x00")) {
				return parseTIFFOrientation(payload[6:])
			}
			continue
		}
		if _, err := io.CopyN(io.Discard, lr, int64(payloadLen)); err != nil {
			return 1, true
		}
	}
}

func readByte(r io.Reader) (byte, error) {
	var b [1]byte
	_, err := io.ReadFull(r, b[:])
	return b[0], err
}

func parseTIFFOrientation(tiff []byte) (int, bool) {
	if len(tiff) < 8 {
		return 0, false
	}
	var bo binary.ByteOrder
	switch string(tiff[0:2]) {
	case "II":
		bo = binary.LittleEndian
	case "MM":
		bo = binary.BigEndian
	default:
		return 0, false
	}
	if bo.Uint16(tiff[2:4]) != 42 {
		return 0, false
	}
	ifdOff := bo.Uint32(tiff[4:8])
	if ifdOff < 8 || uint64(ifdOff)+2 > uint64(len(tiff)) {
		return 0, false
	}
	entries := int(bo.Uint16(tiff[ifdOff : ifdOff+2]))
	for i := 0; i < entries; i++ {
		e := int(ifdOff) + 2 + i*12
		if e+12 > len(tiff) {
			return 0, false
		}
		tag := bo.Uint16(tiff[e : e+2])
		if tag != 0x0112 {
			continue
		}
		typ := bo.Uint16(tiff[e+2 : e+4])
		count := bo.Uint32(tiff[e+4 : e+8])
		if typ != 3 || count != 1 {
			return 0, false
		}
		orient := int(bo.Uint16(tiff[e+8 : e+10]))
		if orient < 1 || orient > 8 {
			return 0, false
		}
		return orient, true
	}
	return 1, true
}

// applyOrientation transforms src according to EXIF orientation 2..8 so the
// encoded JPEG displays upright without relying on EXIF metadata.
func applyOrientation(src image.Image, orient int) image.Image {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	dstW, dstH := w, h
	if orient >= 5 && orient <= 8 {
		dstW, dstH = h, w
	}
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	srcRGBA, isRGBA := src.(*image.RGBA)
	minX, minY := b.Min.X, b.Min.Y

	for dy := 0; dy < dstH; dy++ {
		for dx := 0; dx < dstW; dx++ {
			var sx, sy int
			switch orient {
			case 2: // flip horizontal
				sx, sy = w-1-dx, dy
			case 3: // rotate 180
				sx, sy = w-1-dx, h-1-dy
			case 4: // flip vertical
				sx, sy = dx, h-1-dy
			case 5: // transpose
				sx, sy = dy, dx
			case 6: // rotate 90 CW
				sx, sy = dy, h-1-dx
			case 7: // transverse
				sx, sy = w-1-dy, h-1-dx
			case 8: // rotate 270 CW (90 CCW)
				sx, sy = w-1-dy, dx
			default:
				sx, sy = dx, dy
			}
			doff := dy*dst.Stride + dx*4
			if isRGBA {
				soff := sy*srcRGBA.Stride + sx*4
				dst.Pix[doff] = srcRGBA.Pix[soff]
				dst.Pix[doff+1] = srcRGBA.Pix[soff+1]
				dst.Pix[doff+2] = srcRGBA.Pix[soff+2]
				dst.Pix[doff+3] = srcRGBA.Pix[soff+3]
			} else {
				r, g, bl, _ := src.At(minX+sx, minY+sy).RGBA()
				dst.Pix[doff] = uint8(r >> 8)
				dst.Pix[doff+1] = uint8(g >> 8)
				dst.Pix[doff+2] = uint8(bl >> 8)
				dst.Pix[doff+3] = 255
			}
		}
	}
	return dst
}

// previewDimensions scales (w, h) proportionally so the longest side is at
// most maxDim, never upscaling smaller images.
func previewDimensions(w, h, maxDim int) (int, int) {
	if w <= maxDim && h <= maxDim {
		return w, h
	}
	if w >= h {
		dstH := int(math.Round(float64(h) * float64(maxDim) / float64(w)))
		if dstH < 1 {
			dstH = 1
		}
		return maxDim, dstH
	}
	dstW := int(math.Round(float64(w) * float64(maxDim) / float64(h)))
	if dstW < 1 {
		dstW = 1
	}
	return dstW, maxDim
}

// resizeAndFlattenWhite downscales src to (dstW, dstH) using area averaging
// (box filter) and composites any alpha channel over opaque white so JPEG
// encoding produces clean edges without black halos.
func resizeAndFlattenWhite(src image.Image, dstW, dstH int) image.Image {
	b := src.Bounds()
	srcW, srcH := b.Dx(), b.Dy()

	if dstW == srcW && dstH == srcH {
		// Opaque YCbCr (JPEG) needs no compositing or copy.
		if _, ok := src.(*image.YCbCr); ok {
			return src
		}
		dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
		draw.Draw(dst, dst.Bounds(), image.White, image.Point{}, draw.Src)
		draw.Draw(dst, dst.Bounds(), src, b.Min, draw.Over)
		return dst
	}

	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	minX, minY := b.Min.X, b.Min.Y

	switch s := src.(type) {
	case *image.NRGBA:
		for dy := 0; dy < dstH; dy++ {
			y0 := int(int64(dy) * int64(srcH) / int64(dstH))
			y1 := int(int64(dy+1) * int64(srcH) / int64(dstH))
			if y1 <= y0 {
				y1 = y0 + 1
			}
			for dx := 0; dx < dstW; dx++ {
				x0 := int(int64(dx) * int64(srcW) / int64(dstW))
				x1 := int(int64(dx+1) * int64(srcW) / int64(dstW))
				if x1 <= x0 {
					x1 = x0 + 1
				}
				var sr, sg, sb, count uint64
				for sy := y0; sy < y1; sy++ {
					row := sy * s.Stride
					for sx := x0; sx < x1; sx++ {
						off := row + sx*4
						r := uint64(s.Pix[off])
						g := uint64(s.Pix[off+1])
						bl := uint64(s.Pix[off+2])
						a := uint64(s.Pix[off+3])
						if a == 255 {
							sr += r
							sg += g
							sb += bl
						} else {
							inv := 255 - a
							sr += (r*a + 255*inv + 127) / 255
							sg += (g*a + 255*inv + 127) / 255
							sb += (bl*a + 255*inv + 127) / 255
						}
						count++
					}
				}
				doff := dy*dst.Stride + dx*4
				dst.Pix[doff] = uint8((sr + count/2) / count)
				dst.Pix[doff+1] = uint8((sg + count/2) / count)
				dst.Pix[doff+2] = uint8((sb + count/2) / count)
				dst.Pix[doff+3] = 255
			}
		}
	case *image.RGBA:
		for dy := 0; dy < dstH; dy++ {
			y0 := int(int64(dy) * int64(srcH) / int64(dstH))
			y1 := int(int64(dy+1) * int64(srcH) / int64(dstH))
			if y1 <= y0 {
				y1 = y0 + 1
			}
			for dx := 0; dx < dstW; dx++ {
				x0 := int(int64(dx) * int64(srcW) / int64(dstW))
				x1 := int(int64(dx+1) * int64(srcW) / int64(dstW))
				if x1 <= x0 {
					x1 = x0 + 1
				}
				var sr, sg, sb, count uint64
				for sy := y0; sy < y1; sy++ {
					row := sy * s.Stride
					for sx := x0; sx < x1; sx++ {
						off := row + sx*4
						r := uint64(s.Pix[off])
						g := uint64(s.Pix[off+1])
						bl := uint64(s.Pix[off+2])
						inv := 255 - uint64(s.Pix[off+3])
						sr += min(255, r+inv)
						sg += min(255, g+inv)
						sb += min(255, bl+inv)
						count++
					}
				}
				doff := dy*dst.Stride + dx*4
				dst.Pix[doff] = uint8((sr + count/2) / count)
				dst.Pix[doff+1] = uint8((sg + count/2) / count)
				dst.Pix[doff+2] = uint8((sb + count/2) / count)
				dst.Pix[doff+3] = 255
			}
		}
	case *image.YCbCr:
		for dy := 0; dy < dstH; dy++ {
			y0 := int(int64(dy) * int64(srcH) / int64(dstH))
			y1 := int(int64(dy+1) * int64(srcH) / int64(dstH))
			if y1 <= y0 {
				y1 = y0 + 1
			}
			for dx := 0; dx < dstW; dx++ {
				x0 := int(int64(dx) * int64(srcW) / int64(dstW))
				x1 := int(int64(dx+1) * int64(srcW) / int64(dstW))
				if x1 <= x0 {
					x1 = x0 + 1
				}
				var sr, sg, sb, count uint64
				for sy := y0; sy < y1; sy++ {
					for sx := x0; sx < x1; sx++ {
						yi := s.YOffset(minX+sx, minY+sy)
						ci := s.COffset(minX+sx, minY+sy)
						r, g, bl := color.YCbCrToRGB(s.Y[yi], s.Cb[ci], s.Cr[ci])
						sr += uint64(r)
						sg += uint64(g)
						sb += uint64(bl)
						count++
					}
				}
				doff := dy*dst.Stride + dx*4
				dst.Pix[doff] = uint8((sr + count/2) / count)
				dst.Pix[doff+1] = uint8((sg + count/2) / count)
				dst.Pix[doff+2] = uint8((sb + count/2) / count)
				dst.Pix[doff+3] = 255
			}
		}
	default:
		for dy := 0; dy < dstH; dy++ {
			y0 := int(int64(dy) * int64(srcH) / int64(dstH))
			y1 := int(int64(dy+1) * int64(srcH) / int64(dstH))
			if y1 <= y0 {
				y1 = y0 + 1
			}
			for dx := 0; dx < dstW; dx++ {
				x0 := int(int64(dx) * int64(srcW) / int64(dstW))
				x1 := int(int64(dx+1) * int64(srcW) / int64(dstW))
				if x1 <= x0 {
					x1 = x0 + 1
				}
				var sr, sg, sb, count uint64
				for sy := y0; sy < y1; sy++ {
					for sx := x0; sx < x1; sx++ {
						r, g, bl, a := src.At(minX+sx, minY+sy).RGBA()
						inv := uint32(0xffff) - a
						sr += uint64(min(255, (r+inv)>>8))
						sg += uint64(min(255, (g+inv)>>8))
						sb += uint64(min(255, (bl+inv)>>8))
						count++
					}
				}
				doff := dy*dst.Stride + dx*4
				dst.Pix[doff] = uint8((sr + count/2) / count)
				dst.Pix[doff+1] = uint8((sg + count/2) / count)
				dst.Pix[doff+2] = uint8((sb + count/2) / count)
				dst.Pix[doff+3] = 255
			}
		}
	}
	return dst
}
