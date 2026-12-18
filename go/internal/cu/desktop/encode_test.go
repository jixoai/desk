package desktop

import (
	"bytes"
	"image/jpeg"
	"image/png"
	"testing"
)

func testPixels(width, height int) []byte {
	pixels := make([]byte, width*height*4)
	for index := 0; index < len(pixels); index += 4 {
		pixels[index] = 200
		pixels[index+1] = 100
		pixels[index+2] = 50
		pixels[index+3] = 255
	}
	return pixels
}

func TestEncodeResizesJPEGAndPNG(t *testing.T) {
	pixels := testPixels(64, 32)
	data, width, height, mime, err := Encode(pixels, 64, 32, CaptureOptions{Format: "jpeg", Quality: 80, MaxEdge: 16})
	if err != nil {
		t.Fatal(err)
	}
	if width != 16 || height != 8 || mime != "image/jpeg" || len(data) == 0 {
		t.Fatalf("jpeg = %dx%d %s %d bytes", width, height, mime, len(data))
	}
	if _, err := jpeg.Decode(bytes.NewReader(data)); err != nil {
		t.Fatalf("jpeg decode: %v", err)
	}
	data, width, height, mime, err = Encode(pixels, 64, 32, CaptureOptions{Format: "png", MaxEdge: 0})
	if err != nil {
		t.Fatal(err)
	}
	if width != 64 || height != 32 || mime != "image/png" {
		t.Fatalf("png = %dx%d %s", width, height, mime)
	}
	decoded, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	red, green, blue, _ := decoded.At(0, 0).RGBA()
	if red>>8 != 200 || green>>8 != 100 || blue>>8 != 50 {
		t.Fatalf("pixel = %d,%d,%d", red>>8, green>>8, blue>>8)
	}
}

func TestEncodeRejectsInvalidBuffersAndFormats(t *testing.T) {
	if _, _, _, _, err := Encode(nil, 4, 4, CaptureOptions{Format: "jpeg"}); err == nil {
		t.Fatal("expected invalid buffer error")
	}
	pixels := testPixels(4, 4)
	if _, _, _, _, err := Encode(pixels, 4, 4, CaptureOptions{Format: "webp"}); err == nil {
		t.Fatal("expected unsupported format error")
	}
}
