// Package document reads PDFs and pictures from mail within fixed limits.
package document

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"

	"golang.org/x/image/webp"
)

const (
	maxPictureSide   = 1568
	maxPictureBytes  = 1 << 20
	maxPicturePixels = 40_000_000
	maxDecodedBytes  = 200 << 20
	maxChannel       = 0xffff
	colorChannels    = 3
)

var (
	ErrPicture     = errors.New("the picture is damaged")
	ErrPictureSize = errors.New("the picture has too many pixels to read")
)

// decoders lists the supported pictures by the name image.DecodeConfig gives them. Its
// imports also register them there.
var decoders = map[string]func(io.Reader) (image.Image, error){
	"gif": gif.Decode, "jpeg": jpeg.Decode, "png": png.Decode, "webp": webp.Decode,
}

// Picture is a JPEG of at most 1568 pixels a side and 1 MB.
type Picture struct {
	Data   []byte
	Width  int
	Height int
}

// IsPicture reports whether the content is a picture that ReadPicture supports.
func IsPicture(raw []byte) bool {
	_, _, err := image.DecodeConfig(bytes.NewReader(raw))

	return err == nil
}

// ReadPicture always writes a new picture, so nothing of a crafted file is passed on.
func ReadPicture(raw []byte) (Picture, error) {
	config, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil || decoders[format] == nil || config.Width <= 0 || config.Height <= 0 {
		return Picture{}, ErrPicture
	}

	if config.Width > maxPicturePixels/config.Height ||
		config.Width*config.Height*decodedPixelBytes(raw, &config, format) > maxDecodedBytes {
		return Picture{}, ErrPictureSize
	}

	source, err := decoders[format](bytes.NewReader(raw))
	if err != nil || source.Bounds().Empty() {
		return Picture{}, ErrPicture
	}

	orientation := 1
	if format == "jpeg" {
		orientation = readJPEG(raw).orientation
	}

	return encode(source, orientation)
}

// decodedPixelBytes returns the most memory the decoder needs for each pixel.
func decodedPixelBytes(raw []byte, config *image.Config, format string) int {
	const (
		palette       = 1
		trueColor     = 4
		webpPicture   = 10 // Color and alpha are decoded apart, and transformed.
		deepColor     = 8
		interlacedPNG = 28 // Offset of the interlace method in the header.
	)

	switch format {
	case "gif":
		return palette
	case "webp":
		return webpPicture
	case "jpeg":
		return readJPEG(raw).pixelBytes
	default:
		size := trueColor
		if config.ColorModel == color.NRGBA64Model || config.ColorModel == color.RGBA64Model {
			size = deepColor
		}

		if len(raw) > interlacedPNG && raw[interlacedPNG] != 0 {
			size += size / 2 //nolint:mnd // The last pass holds half of the pixels again.
		}

		return size
	}
}

// encode writes a JPEG within the limits. Orientation is the EXIF value of the source.
func encode(source image.Image, orientation int) (Picture, error) {
	width, height := fit(source.Bounds().Dx(), source.Bounds().Dy(), maxPictureSide)
	scaled := turn(scale(source, width, height), orientation)
	width, height = scaled.Rect.Dx(), scaled.Rect.Dy()

	for {
		for _, quality := range []int{90, 75, 50, 25} {
			var data bytes.Buffer

			err := jpeg.Encode(&data, scaled, &jpeg.Options{Quality: quality})
			if err != nil {
				return Picture{}, ErrPicture
			}

			if data.Len() <= maxPictureBytes {
				return Picture{Data: data.Bytes(), Width: width, Height: height}, nil
			}
		}

		width, height = fit(width, height, max(width, height)/2) //nolint:mnd // Half the size.
		scaled = scale(scaled, width, height)
	}
}

// fit returns the size that keeps the proportions within the longest side.
func fit(width, height, side int) (int, int) {
	longest := max(width, height)
	if longest <= side {
		return width, height
	}

	return max(1, width*side/longest), max(1, height*side/longest)
}

// scale averages the area behind each pixel, on white. It needs memory for two rows only,
// while the scalers of x/image need up to 32 bytes for each source row and pixel.
func scale(source image.Image, width, height int) *image.RGBA {
	var (
		bounds = source.Bounds()
		result = image.NewRGBA(image.Rect(0, 0, width, height))
		line   = make([]float32, width*colorChannels)
		sum    = make([]float32, width*colorChannels)
		row    = 0
	)

	for y := range bounds.Dy() {
		readLine(source, bounds.Min.Y+y, line, width)

		// A source row covers the height from y to y+1, in units of result rows.
		end := (y + 1) * height
		edge := (row + 1) * bounds.Dy()

		if end < edge {
			addLine(sum, line, float32(height)/float32(bounds.Dy()))

			continue
		}

		rest := float32(end-edge) / float32(bounds.Dy())
		addLine(sum, line, float32(height)/float32(bounds.Dy())-rest)
		writeLine(result, row, sum)
		clear(sum)
		addLine(sum, line, rest)

		row++
	}

	return result
}

func readLine(source image.Image, sourceRow int, line []float32, width int) {
	bounds := source.Bounds()
	at := func(column int) color.RGBA64 {
		red, green, blue, alpha := source.At(column, sourceRow).RGBA()

		//nolint:gosec // The values have 16 bits.
		return color.RGBA64{R: uint16(red), G: uint16(green), B: uint16(blue), A: uint16(alpha)}
	}

	if fast, ok := source.(image.RGBA64Image); ok {
		at = func(column int) color.RGBA64 { return fast.RGBA64At(column, sourceRow) }
	}

	clear(line)

	share := float32(width) / float32(bounds.Dx())
	target := 0

	for column := range bounds.Dx() {
		pixel := at(bounds.Min.X + column)
		white := float32(maxChannel - pixel.A)
		values := [colorChannels]float32{
			float32(pixel.R) + white, float32(pixel.G) + white, float32(pixel.B) + white,
		}

		rest := float32(0)
		full := (column+1)*width >= (target+1)*bounds.Dx()

		if full {
			rest = float32((column+1)*width-(target+1)*bounds.Dx()) / float32(bounds.Dx())
		}

		for channel, value := range values {
			line[target*colorChannels+channel] += value * (share - rest)
			if rest > 0 {
				line[(target+1)*colorChannels+channel] += value * rest
			}
		}

		if full {
			target++
		}
	}
}

func addLine(sum, line []float32, share float32) {
	for i, value := range line {
		sum[i] += value * share
	}
}

func writeLine(result *image.RGBA, row int, sum []float32) {
	const (
		pixelBytes = 4
		half       = 0.5
		perByte    = 257
		opaque     = 0xff
	)

	pixels := result.Pix[row*result.Stride:]
	for column := range result.Rect.Dx() {
		for channel := range colorChannels {
			pixels[column*pixelBytes+channel] = uint8(
				min(opaque, sum[column*colorChannels+channel]/perByte+half),
			)
		}

		pixels[column*pixelBytes+colorChannels] = opaque
	}
}
