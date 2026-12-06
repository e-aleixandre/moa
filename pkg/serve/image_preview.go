package serve

import (
	"bytes"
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
)

// buildImagePreview downscales and JPEG-encodes a large static raster image
// (PNG or JPEG) for lightweight previewing. Returns (nil, false) when the
// image is ineligible, small, exceeds safety limits, fails to decode, or does
// not shrink — callers then fall back cleanly to the original bytes.
//
// Uses io.NewSectionReader so the caller's *os.File offset is never disturbed.
func buildImagePreview(file *os.File, size int64, mimeType string) ([]byte, bool) {
	if mimeType != "image/png" && mimeType != "image/jpeg" {
		return nil, false
	}
	if size <= previewMinBytes || size > previewMaxInputBytes {
		return nil, false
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

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, out, &jpeg.Options{Quality: previewJPEGQuality}); err != nil {
		return nil, false
	}
	if int64(buf.Len()) >= size {
		return nil, false
	}
	return buf.Bytes(), true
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
			y0 := dy * srcH / dstH
			y1 := (dy + 1) * srcH / dstH
			if y1 <= y0 {
				y1 = y0 + 1
			}
			for dx := 0; dx < dstW; dx++ {
				x0 := dx * srcW / dstW
				x1 := (dx + 1) * srcW / dstW
				if x1 <= x0 {
					x1 = x0 + 1
				}
				var sr, sg, sb, count uint64
				for sy := y0; sy < y1; sy++ {
					row := (sy) * s.Stride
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
			y0 := dy * srcH / dstH
			y1 := (dy + 1) * srcH / dstH
			if y1 <= y0 {
				y1 = y0 + 1
			}
			for dx := 0; dx < dstW; dx++ {
				x0 := dx * srcW / dstW
				x1 := (dx + 1) * srcW / dstW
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
			y0 := dy * srcH / dstH
			y1 := (dy + 1) * srcH / dstH
			if y1 <= y0 {
				y1 = y0 + 1
			}
			for dx := 0; dx < dstW; dx++ {
				x0 := dx * srcW / dstW
				x1 := (dx + 1) * srcW / dstW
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
			y0 := dy * srcH / dstH
			y1 := (dy + 1) * srcH / dstH
			if y1 <= y0 {
				y1 = y0 + 1
			}
			for dx := 0; dx < dstW; dx++ {
				x0 := dx * srcW / dstW
				x1 := (dx + 1) * srcW / dstW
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
