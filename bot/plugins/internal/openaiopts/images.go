package openaiopts

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"

	"github.com/SEAN-7/bot/internal/proto"
)

// imageTypes are what a model listed with +images is sent. OpenAI also takes
// WebP, which Go cannot check without a module, and GIF, but not animated.
var imageTypes = []string{"image/jpeg", "image/png"}

// Detail is sent with every image. OpenAI's default for its newest models is
// full size, which costs a 12-megapixel photo about 14,000 tokens on every
// call; "high" fits it in at most 3,000.
const Detail = "high"

// Images calls text with each image's label, or the note that replaces an
// image that cannot be decoded, and picture with each image as a data URL. A
// request the server rejects would cost the whole run.
func Images(images []proto.Image, text, picture func(string)) {
	for _, img := range images {
		if _, _, err := image.DecodeConfig(bytes.NewReader(img.Data)); err != nil {
			text(fmt.Sprintf("[image not shown: could not decode it: %v. File: %s]", err, img.File))
			continue
		}
		text(img.File + ":")
		picture("data:" + img.MediaType + ";base64," + base64.StdEncoding.EncodeToString(img.Data))
	}
}
