package images

import (
	"bytes"
	"image"
	"image/png"
	"testing"

	"github.com/SEAN-7/bot/internal/proto"
)

func TestRetry(t *testing.T) {
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewGray(image.Rect(0, 0, 99, 99))); err != nil {
		t.Fatal(err)
	}
	whole, cut := b.Bytes(), b.Bytes()[:b.Len()-20]
	for _, tc := range []struct {
		name  string
		data  []byte
		kind  string // of the first call's error
		calls int
	}{
		{"damaged", cut, proto.ErrInvalidRequest, 2},
		{"sound", whole, proto.ErrInvalidRequest, 1},
		{"other error", cut, "", 1},
	} {
		req := proto.CompleteRequest{Messages: []proto.Message{{Role: "user", Images: []proto.Image{{Data: whole}, {Data: tc.data}}}}}
		calls := 0
		resp := Retry(req, func(r proto.CompleteRequest) proto.CompleteResponse {
			calls++
			if imgs := r.Messages[0].Images; calls == 2 && imgs[0].Data != nil && imgs[1].Data == nil {
				return proto.CompleteResponse{Text: "ok"}
			}
			return proto.CompleteResponse{Error: &proto.Error{Kind: tc.kind}}
		})
		if calls != tc.calls || (resp.Text == "ok") != (tc.calls == 2) {
			t.Errorf("%s: %d calls, %+v", tc.name, calls, resp)
		}
	}
}
