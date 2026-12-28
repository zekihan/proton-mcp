package document

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/zekihan/proton-mcp/internal/document/documenttest"
)

func encodePNG(t *testing.T, source image.Image) []byte {
	t.Helper()
	var data bytes.Buffer
	err := png.Encode(&data, source)
	if err != nil {
		t.Fatal(err)
	}

	return data.Bytes()
}

func readBack(t *testing.T, picture Picture) image.Image {
	t.Helper()
	decoded, format, err := image.Decode(bytes.NewReader(picture.Data))
	if err != nil || format != "jpeg" || len(picture.Data) > maxPictureBytes ||
		decoded.Bounds().Dx() != picture.Width || decoded.Bounds().Dy() != picture.Height ||
		max(picture.Width, picture.Height) > maxPictureSide {
		t.Fatalf("unexpected picture %dx%d of %d bytes, error %v",
			picture.Width, picture.Height, len(picture.Data), err)
	}

	return decoded
}

func near(got color.Color, want color.RGBA) bool {
	const tolerance = 0x0800
	red, green, blue, _ := got.RGBA()
	wantRed, wantGreen, wantBlue, _ := want.RGBA()

	return max(red, wantRed)-min(red, wantRed) < tolerance &&
		max(green, wantGreen)-min(green, wantGreen) < tolerance &&
		max(blue, wantBlue)-min(blue, wantBlue) < tolerance
}

func TestReadPictureShrinks(t *testing.T) {
	const width, height = 2001, 1003
	source := image.NewNRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			if x < width/2 {
				source.SetNRGBA(x, y, color.NRGBA{R: 200, G: 40, B: 90, A: 255})
			}
		}
	}

	picture, err := ReadPicture(encodePNG(t, source))
	if err != nil {
		t.Fatal(err)
	}

	decoded := readBack(t, picture)
	if picture.Width != maxPictureSide || picture.Height != 785 ||
		!near(decoded.At(100, 780), color.RGBA{R: 200, G: 40, B: 90, A: 255}) ||
		!near(decoded.At(1500, 100), color.RGBA{R: 255, G: 255, B: 255, A: 255}) {
		t.Fatalf("the picture %dx%d lost its colors", picture.Width, picture.Height)
	}
}

func TestReadPictureLimitsBytes(t *testing.T) {
	noise := image.NewRGBA(image.Rect(0, 0, maxPictureSide, maxPictureSide))
	random := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // Test noise.
	for i := range noise.Pix {
		noise.Pix[i] = byte(random.Uint32() | uint32(i%4/3*255)) //nolint:gosec // Test noise.
	}

	picture, err := ReadPicture(encodePNG(t, noise))
	if err != nil {
		t.Fatal(err)
	}
	readBack(t, picture)
}

func TestReadPictureKeepsSmallAndNarrow(t *testing.T) {
	var small bytes.Buffer
	err := gif.Encode(&small, image.NewPaletted(
		image.Rect(0, 0, 30, 20), color.Palette{color.White}), nil)
	if err != nil {
		t.Fatal(err)
	}

	picture, err := ReadPicture(small.Bytes())
	if err != nil || picture.Width != 30 || picture.Height != 20 {
		t.Fatalf("got %dx%d, error %v", picture.Width, picture.Height, err)
	}

	picture, err = ReadPicture(documenttest.PNG(1, 100_000, 8, 0, 0, 8))
	if err != nil || picture.Width != 1 || picture.Height != maxPictureSide {
		t.Fatalf("got %dx%d, error %v", picture.Width, picture.Height, err)
	}
}

func TestReadPictureRefuses(t *testing.T) {
	const progressiveHeader = "\xff\xd8\xff\xc2\x00\x11\x08\x13\x88\x13\x88\x03" +
		"\x01\x11\x00\x02\x11\x01\x03\x11\x01" +
		"\xff\xda\x00\x0c\x03\x01\x00\x02\x00\x03\x00\x00\x00\x00"

	for name, tt := range map[string]struct {
		want error
		raw  []byte
	}{
		"pixels":           {raw: documenttest.PNGHeader(8001, 5000, 1, 0, 0), want: ErrPictureSize},
		"deep colors":      {raw: documenttest.PNGHeader(7000, 5000, 16, 6, 0), want: ErrPictureSize},
		"progressive JPEG": {raw: []byte(progressiveHeader), want: ErrPictureSize},
		"damaged":          {raw: documenttest.PNG(100, 100, 8, 6, 0, 32)[:60], want: ErrPicture},
		"other file":       {raw: []byte("PK\x03\x04"), want: ErrPicture},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ReadPicture(tt.raw)
			if !errors.Is(err, tt.want) {
				t.Fatalf("error = %v, want %v", err, tt.want)
			}
		})
	}
}

// The upper left corner of the source is red. Each orientation says where it belongs.
func TestReadPictureTurnsPhotos(t *testing.T) {
	const width, height = 64, 32
	source := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			source.SetRGBA(x, y, color.RGBA{B: 255, A: 255})
			if x < 16 && y < 16 {
				source.SetRGBA(x, y, color.RGBA{R: 255, A: 255})
			}
		}
	}

	var data bytes.Buffer
	err := jpeg.Encode(&data, source, nil)
	if err != nil {
		t.Fatal(err)
	}

	for orientation, corner := range map[byte]image.Point{
		1: {X: 4, Y: 4}, 2: {X: 60, Y: 4}, 3: {X: 60, Y: 28}, 4: {X: 4, Y: 28},
		5: {X: 4, Y: 4}, 6: {X: 28, Y: 4}, 7: {X: 28, Y: 60}, 8: {X: 4, Y: 60},
	} {
		exif := "\xff\xe1\x00\x22Exif\x00\x00MM\x00\x2a\x00\x00\x00\x08\x00\x01" +
			"\x01\x12\x00\x03\x00\x00\x00\x01\x00" + string(orientation) + "\x00\x00\x00\x00\x00\x00"
		photo := slices.Concat(data.Bytes()[:2], []byte(exif), data.Bytes()[2:])

		picture, err := ReadPicture(photo)
		if err != nil {
			t.Fatal(err)
		}

		swapped := picture.Width == height && picture.Height == width
		if swapped != (orientation >= 5) ||
			!near(readBack(t, picture).At(corner.X, corner.Y), color.RGBA{R: 254, A: 255}) {
			t.Errorf("orientation %d was not applied", orientation)
		}
	}
}

func TestReadJPEGCountsMemory(t *testing.T) {
	for name, tt := range map[string]struct {
		frame string
		want  int
	}{
		"baseline 4:2:0":    {"\xc0\x00\x11\x08\x10\x00\x10\x00\x03\x01\x22\x00\x02\x11\x01\x03\x11\x01", 2},
		"progressive 4:2:0": {"\xc2\x00\x11\x08\x10\x00\x10\x00\x03\x01\x22\x00\x02\x11\x01\x03\x11\x01", 8},
		"progressive 4:4:4": {"\xc2\x00\x11\x08\x10\x00\x10\x00\x03\x01\x11\x00\x02\x11\x01\x03\x11\x01", 15},
		"unknown":           {"\xc2\x00\x04\x08\x10", 20},
	} {
		if got := readJPEG([]byte("\xff\xd8\xff" + tt.frame)).pixelBytes; got != tt.want {
			t.Errorf("%s: %d bytes for each pixel, want %d", name, got, tt.want)
		}
	}
}
