package main

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

func TestSession(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	s := server{issuer: "https://clerk.example", origin: "https://bot.example", key: &key.PublicKey}
	now := time.Now().Unix()
	for field, value := range map[string]any{"": nil, "exp": now, "nbf": now + 120, "azp": "other", "iss": "other", "sub": "../other", "sts": "pending", "sid": ""} {
		claims := map[string]any{"sub": "user_123", "sid": "sess_123", "iss": s.issuer, "azp": s.origin, "exp": now + 120, "nbf": now - 1}
		claims[field] = value
		body, _ := json.Marshal(claims)
		enc := base64.RawURLEncoding.EncodeToString
		token := enc([]byte(`{"alg":"RS256"}`)) + "." + enc(body)
		hash := sha256.Sum256([]byte(token))
		signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, hash[:])
		if err != nil {
			t.Fatal(err)
		}
		token += "." + enc(signature)
		want := ""
		if field == "" {
			want = "user_123"
		}
		if s.authenticate(token) != want || s.authenticate(token+"a") != "" {
			t.Errorf("session check failed for %q", field)
		}
	}
}

type billingStub struct{ status string }

func (b *billingStub) RoundTrip(r *http.Request) (*http.Response, error) {
	if !strings.HasPrefix(r.URL.Path, "/v1/users/user_") || r.Header.Get("Authorization") != "Bearer test" {
		return nil, fmt.Errorf("bad request")
	}
	data := fmt.Sprintf(`{"subscription_items":[{"plan_id":"hosting","status":%q,"period_end":%d}]}`, b.status, time.Now().Add(time.Hour).UnixMilli())
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(data))}, nil
}
func TestSubscriptionAndVM(t *testing.T) {
	orig := http.DefaultTransport
	defer func() { http.DefaultTransport = orig }()
	stub := &billingStub{"past_due"}
	http.DefaultTransport = stub
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("LOG", dir+"/events")
	for name, script := range map[string]string{
		"aws": `echo "$@" >> "$LOG"
case "$2" in
run-instances) case "$*" in *user_A*) echo i-12345678;; *) echo i-87654321;; esac;;
describe-instances) echo running;;
esac`,
		"ssh": `echo "$@" >> "$LOG"
read -r input
echo '{"Status":"ready"}'`,
	} {
		if err := os.WriteFile(dir+"/"+name, []byte("#!/bin/sh\n"+script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	s := server{dir: dir, secret: "test", plan: "hosting", template: "lt-abc"}
	check := func(user string, q *request, want string) {
		t.Helper()
		got, err := s.handle(context.Background(), user, q)
		if err != nil || got.Status != want {
			t.Fatalf("got %v %v", got, err)
		}
	}
	check("user_A", &request{}, "subscribe")
	if _, err := os.Stat(dir + "/events"); !os.IsNotExist(err) {
		t.Fatal("unpaid launch")
	}
	stub.status = "active"
	check("user_A", &request{Provider: "openai", Key: "sk-private123456"}, "ready")
	stub.status = "canceled"
	check("user_A", &request{}, "ready")
	check("user_B", &request{}, "ready")
	stub.status = "expired"
	check("user_A", nil, "subscribe")
	data, _ := os.ReadFile(dir + "/events")
	events := string(data)
	if strings.Contains(events, "sk-private") || strings.Count(events, "run-instances") != 2 || strings.Count(events, "root@i-12345678") != 2 || !strings.Contains(events, "root@i-87654321") || !strings.Contains(events, "stop-instances --output text --no-cli-pager --instance-ids i-12345678") {
		t.Fatal(events)
	}
}

func TestWorkerBoundary(t *testing.T) {
	for _, q := range []request{{Provider: "other", Key: "sk-123456789012"}, {Provider: "openai", Key: "sk-123456789012\nOTHER=secret"}, {Message: " "}, {Key: "sk-123456789012", Message: "hello"}} {
		if q.valid() {
			t.Error("invalid request accepted")
		}
	}
	for name := range models {
		if !(request{Provider: name, Key: "sk-123456789012"}).valid() {
			t.Error(name)
		}
	}
	var result state
	err := readRun(strings.NewReader(`{"type":"start"}
{"type":"inbox","from":"owner","content":"hello"}
{"type":"inbox","from":"data","content":"private"}
{"type":"assistant","text":"private","command":"echo secret"}
{"type":"provider_error","message":"secret"}
{"type":"assistant","text":"hi"}
{"type":"end","reason":"done"}
{"type":"incom`), &result)
	if err != nil || result.Status != "ready" || fmt.Sprint(result.Messages) != "[{you hello} {bot hi}]" {
		t.Fatal(result, err)
	}
}
