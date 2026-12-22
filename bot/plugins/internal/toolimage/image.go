// Package toolimage checks command output for the image-capable plugins.
package toolimage

import (
	"bytes"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
)

// Type returns a MIME type or an explanation suitable for a tool result.
// Reject oversized dimensions before allocating a pixel buffer.
func Type(data []byte) (string, string) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return "", "[binary stdout is not a readable PNG, JPEG or GIF]"
	}
	if cfg.Width > 8000 || cfg.Height > 8000 || cfg.Width*cfg.Height > 24_000_000 {
		return "", "[image exceeds 8000 pixels per side or 24 megapixels; resize before viewing]"
	}
	if _, _, err := image.Decode(bytes.NewReader(data)); err != nil {
		return "", "[image could not be decoded]"
	}
	return "image/" + format, ""
}
