package desktop

import (
	"bytes"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
)

const maxEncodedFrame = 8 << 20

// Encode converts RGBA pixels to JPEG/PNG, downscaling so the long edge does
// not exceed MaxEdge. It never truncates the encoded bytes; if the result is
// still above 8 MiB it retries with a smaller edge/quality.
func Encode(pixels []byte, width, height int, opts CaptureOptions) (data []byte, outW, outH int, mime string, err error) {
	if width <= 0 || height <= 0 || len(pixels) < width*height*4 {
		return nil, 0, 0, "", fmt.Errorf("desktop: invalid RGBA buffer")
	}
	format := opts.Format
	if format == "" {
		format = "jpeg"
	}
	if format != "jpeg" && format != "png" {
		return nil, 0, 0, "", fmt.Errorf("desktop: unsupported frame format %q", format)
	}
	quality := opts.Quality
	if quality <= 0 || quality > 100 {
		quality = 80
	}
	maxEdge := opts.MaxEdge
	if maxEdge < 0 {
		maxEdge = 1920
	}

	scaledPixels, scaledW, scaledH := pixels, width, height
	if maxEdge > 0 {
		scaledPixels, scaledW, scaledH = fit(pixels, width, height, maxEdge)
	}
	encode := func(p []byte, w, h, q int) ([]byte, error) {
		img := &image.RGBA{Pix: p, Stride: w * 4, Rect: image.Rect(0, 0, w, h)}
		var buffer bytes.Buffer
		if format == "png" {
			if err := png.Encode(&buffer, img); err != nil {
				return nil, err
			}
		} else if err := jpeg.Encode(&buffer, img, &jpeg.Options{Quality: q}); err != nil {
			return nil, err
		}
		return buffer.Bytes(), nil
	}

	data, err = encode(scaledPixels, scaledW, scaledH, quality)
	if err != nil {
		return nil, 0, 0, "", err
	}
	for len(data) > maxEncodedFrame && scaledW > 320 && scaledH > 320 {
		if format == "png" {
			scaledPixels, scaledW, scaledH = fit(scaledPixels, scaledW, scaledH, maxInt(scaledW, scaledH)/2)
		} else {
			quality = quality * 3 / 4
			if quality < 40 {
				quality = 40
			}
			scaledPixels, scaledW, scaledH = fit(scaledPixels, scaledW, scaledH, maxInt(scaledW, scaledH)*3/4)
		}
		data, err = encode(scaledPixels, scaledW, scaledH, quality)
		if err != nil {
			return nil, 0, 0, "", err
		}
	}
	if len(data) > maxEncodedFrame {
		return nil, 0, 0, "", ErrFrameTooLarge
	}
	if format == "png" {
		mime = "image/png"
	} else {
		mime = "image/jpeg"
	}
	return data, scaledW, scaledH, mime, nil
}

// fit downsamples so max(width,height) <= maxEdge.
func fit(pixels []byte, width, height, maxEdge int) ([]byte, int, int) {
	if maxEdge <= 0 || (width <= maxEdge && height <= maxEdge) {
		return pixels, width, height
	}
	scale := float64(maxEdge) / float64(maxInt(width, height))
	outW := int(float64(width) * scale)
	outH := int(float64(height) * scale)
	if outW < 1 {
		outW = 1
	}
	if outH < 1 {
		outH = 1
	}
	out := make([]byte, outW*outH*4)
	for y := 0; y < outH; y++ {
		srcY := y * height / outH
		for x := 0; x < outW; x++ {
			srcX := x * width / outW
			src := (srcY*width + srcX) * 4
			dst := (y*outW + x) * 4
			copy(out[dst:dst+4], pixels[src:src+4])
		}
	}
	return out, outW, outH
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
