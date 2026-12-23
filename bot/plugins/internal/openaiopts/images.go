package openaiopts

import (
	"encoding/base64"
	"fmt"

	"github.com/SEAN-7/bot/internal/proto"
	pictures "github.com/SEAN-7/bot/plugins/internal/images"
)

// imageTypes are what a model listed with +images is sent. OpenAI also takes
// GIF, but some of OpenRouter's hosts refuse it.
var imageTypes = []string{"image/jpeg", "image/png", "image/webp"}

// Detail is sent with every image. OpenAI's default for its newest models is
// full size, which costs a 12-megapixel photo about 14,000 tokens on every
// call; "high" fits it in at most 3,000.
const Detail = "high"

// Images calls text with each image's label, or the note that replaces an
// image that cannot be decoded, and picture with each image as a data URL. A
// request the server rejects would cost the whole run.
func Images(images []proto.Image, text, picture func(string)) {
	for _, img := range images {
		if _, _, err := pictures.Size(img); err != nil {
			text(fmt.Sprintf("[image not shown: could not decode it: %v. File: %s]", err, img.File))
			continue
		}
		text(img.File + ":")
		picture("data:" + img.MediaType + ";base64," + base64.StdEncoding.EncodeToString(img.Data))
	}
}
