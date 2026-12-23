package openaiopts

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/png"
	"reflect"
	"strings"
	"testing"

	"github.com/SEAN-7/bot/internal/proto"
)

// Only a model listed with +images takes images.
func TestModelsImages(t *testing.T) {
	got, err := Models("a/b:free=8000+images, c+images ,d=9000,e", nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []proto.Model{{ID: "a/b:free", ContextTokens: 8000, ImageTypes: imageTypes}, {ID: "c", ImageTypes: imageTypes}, {ID: "d", ContextTokens: 9000}, {ID: "e"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
	for _, bad := range []string{"+images", "a=+images", "a+images=8000"} {
		if m, err := Models(bad, nil); err == nil && m[0].ImageTypes != nil {
			t.Errorf("%q: %+v", bad, m)
		}
	}
}

func TestImages(t *testing.T) {
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewGray(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	var got []string
	add := func(s string) { got = append(got, s) }
	Images([]proto.Image{{File: "inbox/bad.jpg", MediaType: "image/jpeg", Data: []byte{1}}, {File: "inbox/ok.png", MediaType: "image/png", Data: b.Bytes()}}, add, add)
	if len(got) != 3 || !strings.HasPrefix(got[0], "[image not shown: could not decode it: ") || !strings.HasSuffix(got[0], "File: inbox/bad.jpg]") ||
		got[1] != "inbox/ok.png:" || got[2] != "data:image/png;base64,"+base64.StdEncoding.EncodeToString(b.Bytes()) {
		t.Fatalf("got %q", got)
	}
}
