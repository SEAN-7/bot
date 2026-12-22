// Command cloud serves the built website, or runs as a forced SSH command on a bot VM.
package main

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
)

type server struct {
	origin, issuer, secret, plan, dir, template string
	key                                         *rsa.PublicKey
	locks                                       sync.Map
}

func required(name string) string {
	v := os.Getenv(name)
	if v == "" {
		log.Fatal("missing ", name)
	}
	return v
}

func main() {
	if len(os.Args) == 2 && os.Args[1] == "worker" {
		if err := worker(os.Stdin, os.Stdout); err != nil {
			os.Exit(1)
		}
		return
	}
	block, _ := pem.Decode([]byte(required("CLERK_JWT_KEY")))
	if block == nil {
		log.Fatal("invalid Clerk public key")
	}
	pub, err := x509.ParsePKIXPublicKey(block.Bytes)
	key, ok := pub.(*rsa.PublicKey)
	if err != nil || !ok {
		log.Fatal("expected RSA public key")
	}
	pk := required("CLERK_PUBLISHABLE_KEY")
	domain, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(pk[strings.LastIndex(pk, "_")+1:], "="))
	if err != nil || !regexp.MustCompile(`^[a-zA-Z0-9.-]+\$$`).Match(domain) {
		log.Fatal("invalid publishable key")
	}
	s := &server{origin: required("ORIGIN"), issuer: "https://" + strings.TrimSuffix(string(domain), "$"), secret: required("CLERK_SECRET_KEY"), plan: required("CLERK_PLAN_ID"), dir: required("STATE_DIR"), template: required("LAUNCH_TEMPLATE_ID"), key: key}
	if err := os.MkdirAll(s.dir, 0700); err != nil {
		log.Fatal(err)
	}
	site := required("SITE_DIR")
	home, err := os.ReadFile(site + "/index.html")
	if err != nil {
		log.Fatal(err)
	}
	cfg, _ := json.Marshal(map[string]string{"key": pk, "issuer": s.issuer})
	page := strings.Replace(string(home), "</body>", `<script id="cloud" type="application/json">`+string(cfg)+`</script><script src="/chat.js"></script></body>`, 1)
	mux := http.NewServeMux()
	mux.Handle("GET /", http.FileServer(http.Dir(site)))
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, page)
	})
	mux.HandleFunc("POST /api/bot", s.api)
	go s.reconcile()
	log.Fatal((&http.Server{Addr: "127.0.0.1:8080", Handler: mux, ReadTimeout: 10 * time.Second, WriteTimeout: 50 * time.Second, IdleTimeout: 60 * time.Second}).ListenAndServe())
}

var userID = regexp.MustCompile(`^user_[a-zA-Z0-9]+$`)

func (s *server) authenticate(token string) string {
	p := strings.Split(token, ".")
	if len(p) != 3 {
		return ""
	}
	decode := base64.RawURLEncoding.DecodeString
	header, _ := decode(p[0])
	body, _ := decode(p[1])
	sig, err := decode(p[2])
	var h struct{ Alg string }
	var c struct {
		Iss, Azp, Sub, Sid, Sts string
		Exp, Nbf                int64
	}
	hash := sha256.Sum256([]byte(p[0] + "." + p[1]))
	now := time.Now().Unix()
	if err != nil || json.Unmarshal(header, &h) != nil || h.Alg != "RS256" || rsa.VerifyPKCS1v15(s.key, crypto.SHA256, hash[:], sig) != nil ||
		json.Unmarshal(body, &c) != nil || c.Iss != s.issuer || c.Azp != s.origin || c.Exp <= now || c.Nbf > now || c.Sts == "pending" || c.Sid == "" || !userID.MatchString(c.Sub) {
		return ""
	}
	return c.Sub
}

type subscription struct {
	Items []struct {
		Plan   string `json:"plan_id"`
		Status string
		End    int64 `json:"period_end"`
	} `json:"subscription_items"`
}

func (b subscription) paid(plan string) bool {
	for _, item := range b.Items {
		if item.Plan == plan && (item.Status == "active" || item.Status == "canceled") && item.End > time.Now().UnixMilli() {
			return true
		}
	}
	return false
}

func (s *server) paid(ctx context.Context, user string) (bool, error) {
	req, _ := http.NewRequestWithContext(ctx, "GET", "https://api.clerk.com/v1/users/"+user+"/billing/subscription", nil)
	req.Header.Set("Authorization", "Bearer "+s.secret)
	req.Header.Set("Clerk-API-Version", "2025-11-10")
	res, err := (&http.Client{Timeout: 8 * time.Second}).Do(req)
	if err != nil {
		return false, err
	}
	defer res.Body.Close()
	if res.StatusCode == 404 {
		return false, nil
	}
	if res.StatusCode != 200 {
		return false, errors.New(res.Status)
	}
	var b subscription
	err = json.NewDecoder(res.Body).Decode(&b)
	return b.paid(s.plan), err
}

type request struct{ Provider, Key, Message string }
type message struct{ Role, Text string }
type state struct {
	Status, Provider string
	Messages         []message
}

func (s *server) api(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	user := s.authenticate(token)
	if !ok || user == "" || r.Header.Get("Origin") != s.origin {
		w.WriteHeader(401)
		return
	}
	var q request
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 32768)).Decode(&q) != nil || !q.valid() {
		w.WriteHeader(400)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
	defer cancel()
	result, err := s.handle(ctx, user, &q)
	if err != nil {
		log.Print(err)
		w.WriteHeader(503)
		return
	}
	json.NewEncoder(w).Encode(result)
}
