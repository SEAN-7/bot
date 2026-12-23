// Package web is how the plugins call a provider, which may be any address that
// a person typed.
package web

import (
	"errors"
	"fmt"
	"net/http"
)

const maxAnswer = 32 << 20 // far more than a model writes

// Client takes the key and the conversation to no host but the one it was given,
// and never from https to http. It reads no answer without an end.
var Client = &http.Client{
	Transport: capped{},
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		from, to := via[0].URL, req.URL
		if to.Host != from.Host || to.Scheme != from.Scheme {
			return fmt.Errorf("the server redirects to %s://%s, which is not followed", to.Scheme, to.Host)
		}
		if len(via) > 5 {
			return errors.New("too many redirects")
		}
		return nil
	},
}

type capped struct{}

func (capped) RoundTrip(req *http.Request) (*http.Response, error) {
	res, err := http.DefaultTransport.RoundTrip(req)
	if err == nil {
		res.Body = http.MaxBytesReader(nil, res.Body, maxAnswer)
	}
	return res, err
}
