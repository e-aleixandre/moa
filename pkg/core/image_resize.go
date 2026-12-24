package core

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
)

const ModelImageDimension = 2000

// Limit concurrent full-image decodes: the existing 8000-pixel side guard
// bounds one decode, but several large screenshots can arrive at once.
var imageResizeSlot = make(chan struct{}, 1)

// ModelImageVariant prepares a model-only image at ingress. A nil result means
// the original should be used (small, unsupported, oversized, or invalid).
// GIFs use their first frame, on the original logical canvas, encoded as PNG.
func ModelImageVariant(data []byte) ([]byte, string) {
	if base64.StdEncoding.EncodedLen(len(data)) > MaxImageBase64Bytes {
		return nil, ""
	}
	mime := ImageMimeFromBytes(data)
	if mime != "image/png" && mime != "image/jpeg" && mime != "image/gif" {
		return nil, ""
	}
	w, h := ImageDimensions(data)
	if w <= 0 || h <= 0 || w > MaxImageDimension || h > MaxImageDimension || (w <= ModelImageDimension && h <= ModelImageDimension) {
		return nil, ""
	}
	imageResizeSlot <- struct{}{}
	defer func() { <-imageResizeSlot }()
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, ""
	}
	// Verify the decoder's geometry before sampling it; GIF frame bounds may be
	// smaller than the logical screen, but never extend beyond it.
	if !src.Bounds().In(image.Rect(0, 0, w, h)) {
		return nil, ""
	}
	var nw, nh int
	if w >= h {
		nw = ModelImageDimension
		nh = max(1, h*ModelImageDimension/w)
	} else {
		nh = ModelImageDimension
		nw = max(1, w*ModelImageDimension/h)
	}
	dst := image.NewRGBA(image.Rect(0, 0, nw, nh))
	// Area averages retain more screenshot detail than point sampling while
	// keeping work bounded by the source pixel count.
	for y := 0; y < nh; y++ {
		y0, y1 := y*h/nh, (y+1)*h/nh
		for x := 0; x < nw; x++ {
			x0, x1 := x*w/nw, (x+1)*w/nw
			var r, g, b, a uint64
			for sy := y0; sy < y1; sy++ {
				for sx := x0; sx < x1; sx++ {
					var pr, pg, pb, pa uint32
					if image.Pt(sx, sy).In(src.Bounds()) {
						pr, pg, pb, pa = src.At(sx, sy).RGBA()
					}
					r += uint64(pr)
					g += uint64(pg)
					b += uint64(pb)
					a += uint64(pa)
				}
			}
			count := uint64((x1 - x0) * (y1 - y0))
			dst.SetRGBA(x, y, color.RGBA{uint8(r / count >> 8), uint8(g / count >> 8), uint8(b / count >> 8), uint8(a / count >> 8)})
		}
	}
	var out bytes.Buffer
	if mime == "image/jpeg" {
		err = jpeg.Encode(&out, dst, &jpeg.Options{Quality: 90})
	} else {
		mime = "image/png"
		err = png.Encode(&out, dst)
	}
	if err != nil {
		return nil, ""
	}
	if mime == "image/jpeg" {
		if orientation := jpegOrientation(data); orientation != 0 {
			encoded := out.Bytes()
			var withExif bytes.Buffer
			withExif.Write(encoded[:2])
			// Minimal EXIF IFD retains display orientation without copying stale
			// dimensions, thumbnails, or potentially large metadata segments.
			withExif.Write([]byte{0xff, 0xe1, 0, 34, 'E', 'x', 'i', 'f', 0, 0, 'I', 'I', 42, 0, 8, 0, 0, 0, 1, 0, 0x12, 1, 3, 0, 1, 0, 0, 0, orientation, 0, 0, 0, 0, 0, 0, 0})
			withExif.Write(encoded[2:])
			out = withExif
		}
	}
	if base64.StdEncoding.EncodedLen(out.Len()) > MaxImageBase64Bytes {
		// A resized true-colour PNG can exceed the provider's limit even when
		// the source used a compact palette. Quantize only in that case.
		colors := make(color.Palette, 0, 217)
		for r := 0; r < 6; r++ {
			for g := 0; g < 6; g++ {
				for b := 0; b < 6; b++ {
					colors = append(colors, color.RGBA{R: uint8(r * 51), G: uint8(g * 51), B: uint8(b * 51), A: 255})
				}
			}
		}
		colors = append(colors, color.Transparent)
		indexed := image.NewPaletted(dst.Bounds(), colors)
		for y := 0; y < nh; y++ {
			for x := 0; x < nw; x++ {
				p := dst.RGBAAt(x, y)
				if p.A < 128 {
					indexed.SetColorIndex(x, y, 216)
					continue
				}
				r := (int(p.R)*255/int(p.A)*5 + 127) / 255
				g := (int(p.G)*255/int(p.A)*5 + 127) / 255
				b := (int(p.B)*255/int(p.A)*5 + 127) / 255
				indexed.SetColorIndex(x, y, uint8(r*36+g*6+b))
			}
		}
		out.Reset()
		if err := png.Encode(&out, indexed); err != nil || base64.StdEncoding.EncodedLen(out.Len()) > MaxImageBase64Bytes {
			return nil, ""
		}
		mime = "image/png"
	}
	return out.Bytes(), mime
}

// InlineImageContent keeps original bytes for presentation and a separate,
// persistent model copy when resizing is possible.
func InlineImageContent(data []byte, mime string) Content {
	c := ImageContent(base64.StdEncoding.EncodeToString(data), mime)
	if variant, variantMime := ModelImageVariant(data); variant != nil {
		c.ModelData = base64.StdEncoding.EncodeToString(variant)
		c.ModelMimeType = variantMime
	}
	return c
}

// ModelImageMessages substitutes inline variants on a copy immediately before
// inference. Legacy inline images without a variant pass through unchanged.
func ModelImageMessages(msgs []Message) []Message {
	var out []Message
	for i, msg := range msgs {
		copied := false
		for j, c := range msg.Content {
			if c.Type != "image" || c.ModelData == "" {
				continue
			}
			if out == nil {
				out = append([]Message(nil), msgs...)
			}
			if !copied {
				out[i].Content = CloneContent(msg.Content)
				copied = true
			}
			out[i].Content[j].Data, out[i].Content[j].MimeType = c.ModelData, c.ModelMimeType
			out[i].Content[j].ModelData, out[i].Content[j].ModelMimeType = "", ""
		}
	}
	if out == nil {
		return msgs
	}
	return out
}

// jpegOrientation reads only IFD0's SHORT orientation entry; malformed EXIF
// is ignored, just as a JPEG without EXIF is.
func jpegOrientation(data []byte) byte {
	if len(data) < 4 || data[0] != 0xff || data[1] != 0xd8 {
		return 0
	}
	for i := 2; i+4 <= len(data); {
		if data[i] != 0xff {
			return 0
		}
		marker := data[i+1]
		i += 2
		if marker == 0xff {
			i--
			continue
		}
		if marker == 0xd9 || marker == 0xda {
			return 0
		}
		if marker == 0x01 || (marker >= 0xd0 && marker <= 0xd8) {
			continue
		}
		if i+2 > len(data) {
			return 0
		}
		n := int(binary.BigEndian.Uint16(data[i : i+2]))
		if n < 2 || n > len(data)-i {
			return 0
		}
		seg := data[i+2 : i+n]
		i += n
		if marker != 0xe1 || len(seg) < 14 || string(seg[:6]) != "Exif\x00\x00" {
			continue
		}
		t := seg[6:]
		var order binary.ByteOrder
		switch string(t[:2]) {
		case "II":
			order = binary.LittleEndian
		case "MM":
			order = binary.BigEndian
		default:
			continue
		}
		if order.Uint16(t[2:4]) != 42 {
			continue
		}
		off := uint64(order.Uint32(t[4:8]))
		if off+2 > uint64(len(t)) {
			continue
		}
		count := uint64(order.Uint16(t[off : off+2]))
		start := off + 2
		if count > (uint64(len(t))-start)/12 {
			continue
		}
		for j := uint64(0); j < count; j++ {
			e := t[start+j*12 : start+(j+1)*12]
			if order.Uint16(e[:2]) == 0x112 && order.Uint16(e[2:4]) == 3 && order.Uint32(e[4:8]) == 1 {
				v := order.Uint16(e[8:10])
				if v >= 1 && v <= 8 {
					return byte(v)
				}
			}
		}
	}
	return 0
}
