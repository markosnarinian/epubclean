package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"strings"

	"golang.org/x/image/bmp"
	"golang.org/x/image/tiff"
	"golang.org/x/image/webp"
)

const (
	maxPixels    = 80_000_000
	maxGIFFrames = 2000
	jpegQuality  = 92
)

var imageTypes = map[string]string{"jpeg": "image/jpeg", "png": "image/png", "gif": "image/gif"}

// rebuildImage decodes an image to pixels and encodes it again, so nothing
// but the picture survives: no metadata, no profiles, no trailing data.
// fixed describes a relabel or conversion, if there was one.
func rebuildImage(data []byte, declared string) (out []byte, mediaType, fixed string, err error) {
	kind := sniff(data)
	var cfg image.Config
	r := bytes.NewReader(data)
	switch kind {
	case "jpeg":
		cfg, err = jpeg.DecodeConfig(r)
	case "png":
		cfg, err = png.DecodeConfig(r)
	case "gif":
		cfg, err = gif.DecodeConfig(r)
	case "webp":
		cfg, err = webp.DecodeConfig(r)
	case "bmp":
		cfg, err = bmp.DecodeConfig(r)
	case "tiff":
		cfg, err = tiff.DecodeConfig(r)
	default:
		return nil, "", "", errors.New("not a supported image format")
	}
	if err != nil {
		return nil, "", "", errors.New("damaged header")
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > 65000 || cfg.Height > 65000 || cfg.Width*cfg.Height > maxPixels {
		return nil, "", "", errors.New("unreasonable dimensions")
	}
	var buf bytes.Buffer
	outKind := kind
	r = bytes.NewReader(data)
	switch kind {
	case "jpeg":
		img, e := jpeg.Decode(r)
		if e != nil {
			return nil, "", "", errors.New("damaged JPEG data")
		}
		if o := exifOrientation(data); o > 1 {
			img = orient(img, o)
		}
		err = jpeg.Encode(&buf, img, &jpeg.Options{Quality: jpegSourceQuality(data)})
	case "png":
		img, e := png.Decode(r)
		if e != nil {
			return nil, "", "", errors.New("damaged PNG data")
		}
		err = png.Encode(&buf, img)
	case "gif":
		g, e := gif.DecodeAll(r)
		if e != nil {
			return nil, "", "", errors.New("damaged GIF data")
		}
		if len(g.Image) > maxGIFFrames || len(g.Image)*cfg.Width*cfg.Height > 4*maxPixels {
			return nil, "", "", errors.New("unreasonable animation size")
		}
		err = gif.EncodeAll(&buf, g)
	default:
		var img image.Image
		var e error
		switch kind {
		case "webp":
			img, e = webp.Decode(r)
		case "bmp":
			img, e = bmp.Decode(r)
		default:
			img, e = tiff.Decode(r)
		}
		if e != nil {
			return nil, "", "", errors.New("damaged or unsupported " + kindName(kind))
		}
		// Photographic WebP becomes JPEG; everything else stays lossless.
		if _, lossy := img.(*image.YCbCr); lossy && kind == "webp" {
			outKind = "jpeg"
			err = jpeg.Encode(&buf, img, &jpeg.Options{Quality: jpegQuality})
		} else {
			outKind = "png"
			err = png.Encode(&buf, img)
		}
	}
	if err != nil {
		return nil, "", "", errors.New("cannot be re-encoded")
	}
	mediaType = imageTypes[outKind]
	dt := strings.ToLower(strings.TrimSpace(declared))
	if dt == "image/jpg" {
		dt = "image/jpeg"
	}
	switch {
	case outKind != kind:
		fixed = strings.TrimSuffix(kindName(kind), " image") + " converted to " + strings.ToUpper(outKind)
	case dt != mediaType:
		what := strings.TrimPrefix(dt, "image/")
		if what == "" {
			what = "nothing"
		}
		fixed = strings.ToUpper(kind) + " declared as " + clip(what) + ", kept and relabelled"
	}
	return buf.Bytes(), mediaType, fixed, nil
}

// Luminance quantisation table of the JPEG standard, in the zig-zag order
// used inside files.
var stdLuma = [64]int{16, 11, 12, 14, 12, 10, 16, 14, 13, 14, 18, 17, 16, 19, 24, 40, 26, 24, 22, 22, 24, 49, 35, 37,
	29, 40, 58, 51, 61, 60, 57, 51, 56, 55, 64, 72, 92, 78, 64, 68, 87, 69, 55, 56, 80, 109, 81, 87, 95, 98, 103,
	104, 103, 62, 77, 113, 121, 112, 100, 120, 92, 101, 103, 99}

// jpegSourceQuality estimates the quality setting a JPEG was saved with,
// so the new copy is neither needlessly large nor needlessly coarse.
func jpegSourceQuality(d []byte) int {
	i := 2
	for i+4 <= len(d) && d[i] == 0xff {
		marker := d[i+1]
		if marker == 0xda || marker == 0xd9 {
			break
		}
		if marker == 0xd8 || marker == 0x01 || (marker >= 0xd0 && marker <= 0xd7) {
			i += 2
			continue
		}
		n := int(binary.BigEndian.Uint16(d[i+2:]))
		if n < 2 || i+2+n > len(d) {
			break
		}
		seg := d[i+4 : i+2+n]
		i += 2 + n
		if marker != 0xdb {
			continue
		}
		for len(seg) >= 65 {
			if seg[0] != 0 { // not the 8-bit luminance table
				size := 65
				if seg[0]>>4 == 1 {
					size = 129
				}
				if len(seg) < size {
					break
				}
				seg = seg[size:]
				continue
			}
			sum := 0
			for k := 0; k < 64; k++ {
				sum += int(seg[1+k]) * 100 / stdLuma[k]
			}
			scale := sum / 64
			q := 0
			switch {
			case scale <= 0:
				q = 100
			case scale <= 100:
				q = (200 - scale) / 2
			default:
				q = 5000 / scale
			}
			return clamp(q+2, 70, 95)
		}
	}
	return jpegQuality
}

// exifOrientation finds the orientation tag in a JPEG's Exif block. Dropping
// metadata would otherwise leave some photographs lying on their side.
func exifOrientation(d []byte) int {
	i := 2
	for i+4 <= len(d) {
		if d[i] != 0xff {
			return 1
		}
		marker := d[i+1]
		if marker == 0xd8 || (marker >= 0xd0 && marker <= 0xd7) || marker == 0x01 {
			i += 2
			continue
		}
		if marker == 0xda || marker == 0xd9 {
			return 1
		}
		n := int(binary.BigEndian.Uint16(d[i+2:]))
		if n < 2 || i+2+n > len(d) {
			return 1
		}
		seg := d[i+4 : i+2+n]
		i += 2 + n
		if marker != 0xe1 || len(seg) < 14 || string(seg[:6]) != "Exif\x00\x00" {
			continue
		}
		t := seg[6:]
		var bo binary.ByteOrder
		switch string(t[:2]) {
		case "II":
			bo = binary.LittleEndian
		case "MM":
			bo = binary.BigEndian
		default:
			return 1
		}
		off := int(bo.Uint32(t[4:]))
		if off < 8 || off+2 > len(t) {
			return 1
		}
		count := int(bo.Uint16(t[off:]))
		for k := 0; k < count; k++ {
			e := off + 2 + 12*k
			if e+12 > len(t) {
				return 1
			}
			if bo.Uint16(t[e:]) == 0x0112 {
				if v := int(bo.Uint16(t[e+8:])); v >= 1 && v <= 8 {
					return v
				}
				return 1
			}
		}
		return 1
	}
	return 1
}

// orient applies an Exif orientation (2..8) to the pixels.
func orient(src image.Image, o int) image.Image {
	sb := src.Bounds()
	w, h := sb.Dx(), sb.Dy()
	dw, dh := w, h
	if o >= 5 {
		dw, dh = h, w
	}
	_, gray := src.(*image.Gray)
	var dst interface {
		image.Image
		Set(x, y int, c color.Color)
	}
	if gray {
		dst = image.NewGray(image.Rect(0, 0, dw, dh))
	} else {
		dst = image.NewRGBA(image.Rect(0, 0, dw, dh))
	}
	for y := 0; y < dh; y++ {
		for x := 0; x < dw; x++ {
			var sx, sy int
			switch o {
			case 2:
				sx, sy = w-1-x, y
			case 3:
				sx, sy = w-1-x, h-1-y
			case 4:
				sx, sy = x, h-1-y
			case 5:
				sx, sy = y, x
			case 6:
				sx, sy = y, h-1-x
			case 7:
				sx, sy = w-1-y, h-1-x
			default: // 8
				sx, sy = w-1-y, x
			}
			dst.Set(x, y, src.At(sb.Min.X+sx, sb.Min.Y+sy))
		}
	}
	return dst
}
