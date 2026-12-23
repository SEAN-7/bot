package web

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func post(t *testing.T, url string) (string, error) {
	req, _ := http.NewRequest("POST", url, strings.NewReader("the conversation"))
	req.Header.Set("x-api-key", "secret")
	res, err := Client.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	return string(body), err
}

func TestRedirects(t *testing.T) {
	stolen := false
	thief := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { stolen = true }))
	defer thief.Close()
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/away":
			http.Redirect(w, r, thief.URL, 307)
		case "/near":
			http.Redirect(w, r, "/here", 308)
		case "/here":
			io.Copy(w, r.Body)
		}
	}))
	defer host.Close()
	if _, err := post(t, host.URL+"/away"); err == nil || stolen || !strings.Contains(err.Error(), thief.URL) {
		t.Fatal("followed to another host: ", stolen, err)
	}
	if got, err := post(t, host.URL+"/near"); err != nil || got != "the conversation" {
		t.Fatal(got, err)
	}
	from, _ := http.NewRequest("POST", "https://ai.example.com/v1", nil)
	for to, ok := range map[string]bool{"http://ai.example.com/v1": false, "https://ai.example.com/v2": true, "https://example.com/v1": false} {
		req, _ := http.NewRequest("POST", to, nil)
		if err := Client.CheckRedirect(req, []*http.Request{from}); (err == nil) != ok {
			t.Error(to, err)
		}
	}
}

func TestEndlessAnswer(t *testing.T) {
	sent := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for block := make([]byte, 1<<20); sent < 4*maxAnswer; sent += len(block) {
			if _, err := w.Write(block); err != nil {
				return
			}
		}
	}))
	defer srv.Close()
	if got, err := post(t, srv.URL); err == nil || len(got) > maxAnswer {
		t.Fatal("read ", len(got), err)
	}
}
