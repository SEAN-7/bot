// Package images checks images, so that a damaged one does not cost a run.
package images

import (
	"bytes"
	"errors"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"

	"github.com/SEAN-7/bot/internal/proto"
)

var errDamaged = errors.New("the file is damaged or incomplete")

// Size returns an image's width and height, or why it cannot be decoded. They
// are 0 for WebP, which Go cannot read without a module.
func Size(img proto.Image) (width, height int, err error) {
	if len(img.Data) == 0 {
		return 0, 0, errDamaged
	}
	if img.MediaType == "image/webp" {
		return 0, 0, nil
	}
	c, _, err := image.DecodeConfig(bytes.NewReader(img.Data))
	return c.Width, c.Height, err
}

// Retry makes a call again without its damaged images, if it has any and the
// provider rejected it. An image damaged after its header looks sound until it
// is decoded in full, which takes too long to do to every image on every call.
// WebP counts as damaged here, because it cannot be checked.
func Retry(req proto.CompleteRequest, call func(proto.CompleteRequest) proto.CompleteResponse) proto.CompleteResponse {
	resp := call(req)
	if resp.Error == nil || resp.Error.Kind != proto.ErrInvalidRequest {
		return resp
	}
	damaged := false
	for _, m := range req.Messages {
		for i, img := range m.Images {
			if _, _, err := image.Decode(bytes.NewReader(img.Data)); err != nil {
				m.Images[i].Data, damaged = nil, true
			}
		}
	}
	if damaged {
		return call(req)
	}
	return resp
}
