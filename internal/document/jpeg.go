package document

import (
	"bytes"
	"encoding/binary"
	"image"
)

// jpegInfo is what image/jpeg does not tell about a picture.
type jpegInfo struct {
	pixelBytes  int // Most memory the decoder needs for each pixel.
	orientation int // EXIF orientation, from 1 to 8.
}

func readJPEG(raw []byte) jpegInfo {
	const (
		worstBytes   = 20
		marker       = 0xff
		application1 = 0xe1
		scan         = 0xda
		firstBare    = 0xd0
		lastBare     = 0xd9
		segmentStart = 4
		markerSize   = 2
	)

	info := jpegInfo{pixelBytes: worstBytes, orientation: 1}

	for at := markerSize; at+segmentStart <= len(raw); {
		kind := raw[at+1]
		if raw[at] != marker || kind == marker {
			at++

			continue
		}

		if kind == 0 || (kind >= firstBare && kind <= lastBare) {
			at += markerSize

			continue
		}

		end := at + markerSize + int(binary.BigEndian.Uint16(raw[at+markerSize:]))
		if kind == scan || end > len(raw) || end < at+segmentStart {
			break
		}

		segment := raw[at+segmentStart : end]

		switch {
		case kind == application1:
			info.orientation = exifOrientation(segment, info.orientation)
		case frameHeader(kind):
			info.pixelBytes = framePixelBytes(segment, kind, worstBytes)
		}

		at = end
	}

	return info
}

func frameHeader(kind byte) bool {
	return kind >= 0xc0 && kind <= 0xcf && kind != 0xc4 && kind != 0xc8 && kind != 0xcc
}

// framePixelBytes counts the samples of all components for each pixel. The decoder keeps a
// byte for each, and for a progressive picture also a coefficient of 32 bits.
func framePixelBytes(segment []byte, kind byte, unknown int) int {
	const (
		headerSize       = 6
		componentSize    = 3
		lowBits          = 0x0f
		highBits         = 4
		lastBaseline     = 0xc1
		coefficientBytes = 4
		cmyk             = 4
	)

	if len(segment) < headerSize {
		return unknown
	}

	count := int(segment[headerSize-1])
	if count == 0 || len(segment) < headerSize+count*componentSize {
		return unknown
	}

	samples, wide, high := 0, 1, 1

	for i := range count {
		factors := segment[headerSize+i*componentSize+1]
		across, down := int(factors>>highBits), int(factors&lowBits)
		samples += across * down
		wide, high = max(wide, across), max(high, down)
	}

	each := 1
	if kind > lastBaseline {
		each += coefficientBytes
	}

	size := (samples*each + wide*high - 1) / (wide * high)
	if count == cmyk {
		size += cmyk // Converted into a picture of its own.
	}

	return max(1, size)
}

func exifOrientation(segment []byte, unknown int) int {
	const (
		headerSize     = 8
		entrySize      = 12
		valueOffset    = 8
		orientationTag = 0x0112
		most           = 8
	)

	tiff, found := bytes.CutPrefix(segment, []byte("Exif\x00\x00"))
	if !found || len(tiff) < headerSize {
		return unknown
	}

	var order binary.ByteOrder = binary.BigEndian
	if tiff[0] == 'I' {
		order = binary.LittleEndian
	}

	start := int64(order.Uint32(tiff[4:]))
	if start+2 > int64(len(tiff)) {
		return unknown
	}

	entries := tiff[start+2:]
	for range order.Uint16(tiff[start:]) {
		if len(entries) < entrySize {
			break
		}

		if order.Uint16(entries) == orientationTag {
			value := int(order.Uint16(entries[valueOffset:]))
			if value >= 1 && value <= most {
				return value
			}
		}

		entries = entries[entrySize:]
	}

	return unknown
}

// turn applies an EXIF orientation. Values from 5 also swap width and height.
func turn(source *image.RGBA, orientation int) *image.RGBA {
	const firstSwapped = 5

	if orientation <= 1 {
		return source
	}

	width, height := source.Rect.Dx(), source.Rect.Dy()

	size := image.Rect(0, 0, width, height)
	if orientation >= firstSwapped {
		size = image.Rect(0, 0, height, width)
	}

	result := image.NewRGBA(size)

	for row := range height {
		for column := range width {
			target := turned(column, row, width-1-column, height-1-row, orientation)
			result.SetRGBA(target.X, target.Y, source.RGBAAt(column, row))
		}
	}

	return result
}

// turned returns where a pixel belongs, given its distance from each side.
//
//nolint:mnd // The cases are the values EXIF defines.
func turned(left, top, right, bottom, orientation int) image.Point {
	switch orientation {
	case 2:
		return image.Pt(right, top)
	case 3:
		return image.Pt(right, bottom)
	case 4:
		return image.Pt(left, bottom)
	case 5:
		return image.Pt(top, left)
	case 6:
		return image.Pt(bottom, left)
	case 7:
		return image.Pt(bottom, right)
	default:
		return image.Pt(top, right)
	}
}
