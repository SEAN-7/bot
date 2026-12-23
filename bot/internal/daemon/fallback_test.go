package daemon

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/SEAN-7/bot/internal/plugin"
)

// provider is a fake Chat Completions server behind the real
// openai-compatible plugin, so that what the plugin does with a tier counts.
type provider struct {
	*harness
	mu     sync.Mutex
	answer func(body map[string]any) (int, string)
	bodies []map[string]any
}

const rejection = `{"error":{"message":"not supported with key sk-secret"}}`

func answered(tier, command string) (int, string) {
	message := map[string]any{"role": "assistant", "content": "done"}
	if command != "" {
		args, _ := json.Marshal(map[string]string{"command": command})
		message["tool_calls"] = []any{map[string]any{"id": "c", "type": "function", "function": map[string]any{"name": "sh", "arguments": string(args)}}}
	}
	body, _ := json.Marshal(map[string]any{"service_tier": tier, "choices": []any{map[string]any{"message": message}}, "usage": map[string]any{"completion_tokens": 1}})
	return 200, string(body)
}

// compat builds the plugin once for all tests that use it.
var compat = sync.OnceValues(func() ([]byte, error) {
	bin := replayBin + "-compat"
	if out, err := exec.Command("go", "build", "-o", bin, "github.com/SEAN-7/bot/plugins/openai-compatible").CombinedOutput(); err != nil {
		return nil, fmt.Errorf("%v: %s", err, out)
	}
	return os.ReadFile(bin)
})

func newProvider(t *testing.T, settings map[string]string) *provider {
	t.Helper()
	p := &provider{harness: newHarness(t), answer: func(map[string]any) (int, string) { return answered("", "") }}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		var body map[string]any
		json.Unmarshal(data, &body)
		p.mu.Lock()
		p.bodies = append(p.bodies, body)
		answer := p.answer
		p.mu.Unlock()
		status, text := answer(body)
		w.WriteHeader(status)
		io.WriteString(w, text)
	}))
	t.Cleanup(srv.Close)
	bin, err := compat()
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(p.cfg.Plugins(), "compat"), bin, 0o755)
	env := map[string]string{"OPENAI_BASE_URL": srv.URL, "OPENAI_API_KEY": "sk-secret"}
	for k, v := range settings {
		env[k] = v
	}
	os.WriteFile(filepath.Join(p.cfg.Credentials(), "compat.env"), plugin.FormatEnv(env), 0o600)
	os.WriteFile(p.cfg.ProvidersCache(), []byte(`{"providers":{"compat":{"models":[{"id":"m1"},{"id":"m2"}]}}}`), 0o644)
	os.WriteFile(filepath.Join(p.mainCtrl, "config.json"), []byte(working), 0o644)
	return p
}

const working = `{"provider":"compat","model":"m1","options":{"reasoning_effort":"low"}}`

// configure is the agent changing its config.json.
func (p *provider) configure(config string) {
	p.t.Helper()
	if err := os.WriteFile(filepath.Join(p.mainHome, "config.json"), []byte(config), 0o644); err != nil {
		p.t.Fatal(err)
	}
}

func (p *provider) answers(f func(body map[string]any) (int, string)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.answer = f
}

func (p *provider) calls() []map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]map[string]any(nil), p.bodies...)
}

func records(all []map[string]any, typ string) (out []map[string]any) {
	for _, r := range all {
		if r["type"] == typ {
			out = append(out, r)
		}
	}
	return out
}

func lastContent(body map[string]any) string {
	messages := body["messages"].([]any)
	s, _ := messages[len(messages)-1].(map[string]any)["content"].(string)
	return s
}

// Settings the provider rejects give way to the last ones that worked, for
// that run, in which the agent can mend its config.json.
func TestRejectedSettingsFallBack(t *testing.T) {
	for name, bad := range map[string]string{
		"tier":         `{"provider":"compat","model":"m1","options":{"reasoning_effort":"low","service_tier":"flex"}}`,
		"unknown tier": `{"provider":"compat","model":"m1","options":{"reasoning_effort":"low","service_tier":"cheap"}}`,
		"effort":       `{"provider":"compat","model":"m1","options":{"reasoning_effort":"huge"}}`,
		"model":        `{"provider":"compat","model":"m2","options":{"reasoning_effort":"low"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			p := newProvider(t, nil)
			p.start()
			p.drop(p.mainHome, "1.md", "one")
			p.waitEnds(p.mainID, 1)

			fix := `cp config.json rejected.json; printf '%s' '` + working + `' > config.json`
			p.answers(func(body map[string]any) (int, string) {
				if body["model"] != "m1" {
					return 400, `{"error":{"message":"no such \"model\""}}`
				}
				if body["reasoning_effort"] != "low" || body["service_tier"] != nil {
					return 400, rejection
				}
				if strings.Contains(lastContent(body), "exit status") {
					return answered("", "")
				}
				return answered("", fix)
			})
			p.configure(bad)
			before := len(p.calls())
			p.drop(p.mainHome, "2.md", "two")
			run := p.waitEnds(p.mainID, 2)
			if end := lastEnd(run); end != "done" {
				t.Fatalf("ended %q", end)
			}
			// The rejected file was still there when the recovered run read it.
			if got := fileText(t, filepath.Join(p.mainHome, "rejected.json")); got != bad {
				t.Errorf("config.json was %s", got)
			}
			fell := records(run, "fallback")
			if len(fell) != 1 {
				t.Fatalf("%d fallback records", len(fell))
			}
			var want map[string]any
			json.Unmarshal([]byte(working), &want)
			if !reflect.DeepEqual(fell[0]["config"], want) {
				t.Errorf("fell back to %v", fell[0]["config"])
			}
			text := fell[0]["text"].(string)
			calls := p.calls()[before:]
			told := lastContent(calls[len(calls)-2])
			if !strings.HasSuffix(told, text) || !strings.Contains(told, `"content":"two\n"`) && !strings.Contains(told, `"content":"two"`) {
				t.Errorf("told %s", told)
			}
			if said := map[string]string{"model": `no such \"model\"`, "unknown tier": "must be one of", "tier": "[redacted]", "effort": "[redacted]"}[name]; !strings.Contains(text, said) {
				t.Errorf("notice %s", text)
			}
			if !strings.Contains(text, bad) || !strings.Contains(text, working) || strings.Contains(text, "sk-secret") {
				t.Errorf("notice %s", text)
			}
			if _, err := os.Stat(filepath.Join(p.mainCtrl, "ERROR")); !os.IsNotExist(err) {
				t.Error("ERROR left after recovering")
			}

			before = len(p.calls())
			p.drop(p.mainHome, "3.md", "three")
			run = p.waitEnds(p.mainID, 3)
			if len(records(run, "fallback"))+len(records(run, "provider_error")) != 0 || lastEnd(run) != "done" {
				t.Errorf("run after the fix: %v", run)
			}
		})
	}
}

// A second rejected run finds the settings the first recovered with.
func TestFallBackAgain(t *testing.T) {
	p := newProvider(t, nil)
	p.start()
	p.drop(p.mainHome, "1.md", "one")
	p.waitEnds(p.mainID, 1)
	p.answers(func(body map[string]any) (int, string) {
		if body["model"] != "m1" {
			return 400, rejection
		}
		return answered("", "")
	})
	p.configure(`{"provider":"compat","model":"m2"}`)
	for n := 2; n <= 3; n++ {
		p.drop(p.mainHome, "n.md", "next")
		if run := p.waitEnds(p.mainID, n); lastEnd(run) != "done" || len(records(run, "fallback")) != 1 {
			t.Fatalf("run %d: %v", n, run)
		}
	}
}

func TestNoFallBack(t *testing.T) {
	const bad = `{"provider":"compat","model":"m2"}`
	reject := func(map[string]any) (int, string) { return 400, rejection }
	check := func(p *provider, n, calls int, want string) {
		p.t.Helper()
		run := p.waitEnds(p.mainID, n)
		if got := len(records(run, "provider_error")); lastEnd(run) != "invalid" || got != calls {
			p.t.Fatalf("%d rejected calls, ended %q", got, lastEnd(run))
		}
		if got := fileText(p.t, filepath.Join(p.mainCtrl, "ERROR")); !strings.Contains(got, want) || strings.Contains(got, "sk-secret") {
			p.t.Fatalf("ERROR %q", got)
		}
	}
	t.Run("nothing worked before", func(t *testing.T) {
		p := newProvider(t, nil)
		p.answers(reject)
		p.start()
		p.drop(p.mainHome, "1.md", "one")
		check(p, 1, 1, "Provider rejected the request")
		p.configure(bad)
		p.drop(p.mainHome, "2.md", "two")
		check(p, 2, 1, "Provider rejected the request")
	})
	t.Run("rejected too", func(t *testing.T) {
		p := newProvider(t, nil)
		p.start()
		p.drop(p.mainHome, "1.md", "one")
		p.waitEnds(p.mainID, 1)
		p.answers(reject)
		p.configure(bad)
		for n := 2; n <= 3; n++ {
			p.drop(p.mainHome, "n.md", "next")
			check(p, n, 2, "last working settings")
		}
	})
	t.Run("same settings", func(t *testing.T) {
		p := newProvider(t, nil)
		p.start()
		p.drop(p.mainHome, "1.md", "one")
		p.waitEnds(p.mainID, 1)
		p.answers(reject)
		p.drop(p.mainHome, "2.md", "two")
		check(p, 2, 1, "Provider rejected the request")
	})
	t.Run("model no longer offered", func(t *testing.T) {
		p := newProvider(t, nil)
		p.start()
		p.drop(p.mainHome, "1.md", "one")
		p.waitEnds(p.mainID, 1)
		p.answers(reject)
		p.configure(bad)
		os.WriteFile(p.cfg.ProvidersCache(), []byte(`{"providers":{"compat":{"models":[{"id":"m2"}]}}}`), 0o644)
		p.drop(p.mainHome, "2.md", "two")
		check(p, 2, 1, "Provider rejected the request")
	})
}

// Another provider's settings would charge an account, and send messages to a
// provider, that the agent was moved away from. Older settings of its own
// provider are not looked for either.
func TestNoFallBackToAnotherProvider(t *testing.T) {
	p := newProvider(t, nil)
	for from, to := range map[string]string{p.cfg.Plugins() + "/compat": p.cfg.Plugins() + "/other", p.cfg.Credentials() + "/compat.env": p.cfg.Credentials() + "/other.env"} {
		data, err := os.ReadFile(from)
		if err != nil {
			t.Fatal(err)
		}
		os.WriteFile(to, data, 0o755)
	}
	os.WriteFile(p.cfg.ProvidersCache(), []byte(`{"providers":{"compat":{"models":[{"id":"m1"}]},"other":{"models":[{"id":"m1"},{"id":"m2"}]}}}`), 0o644)
	os.WriteFile(filepath.Join(p.mainCtrl, "config.json"), []byte(`{"provider":"other","model":"m1"}`), 0o644)
	p.start()
	p.drop(p.mainHome, "1.md", "one")
	p.waitEnds(p.mainID, 1)
	p.configure(working)
	p.drop(p.mainHome, "2.md", "two")
	p.waitEnds(p.mainID, 2)
	p.answers(func(body map[string]any) (int, string) {
		if body["model"] == "m2" {
			return 400, rejection
		}
		return answered("", "")
	})
	p.configure(`{"provider":"other","model":"m2"}`)
	p.drop(p.mainHome, "3.md", "three")
	run := p.waitEnds(p.mainID, 3)
	if len(p.calls()) != 3 || lastEnd(run) != "invalid" || len(records(run, "fallback")) != 0 {
		t.Fatalf("%d calls: %v", len(p.calls()), run)
	}
	if got := fileText(t, filepath.Join(p.mainCtrl, "ERROR")); !strings.HasPrefix(got, "Provider rejected the request") {
		t.Fatalf("ERROR %q", got)
	}
}

// The operator's limit is the plugin's, so it covers the fallback.
func TestFallBackStaysLocked(t *testing.T) {
	p := newProvider(t, map[string]string{"SERVICE_TIERS": "flex"})
	p.answers(func(body map[string]any) (int, string) {
		if body["reasoning_effort"] == "huge" {
			return 400, rejection
		}
		return answered("flex", "")
	})
	os.WriteFile(filepath.Join(p.mainCtrl, "config.json"), []byte(`{"provider":"compat","model":"m1","options":{"service_tier":"priority"}}`), 0o644)
	p.start()
	p.drop(p.mainHome, "1.md", "one")
	p.waitEnds(p.mainID, 1)
	p.configure(`{"provider":"compat","model":"m1","options":{"reasoning_effort":"huge"}}`)
	p.drop(p.mainHome, "2.md", "two")
	if run := p.waitEnds(p.mainID, 2); lastEnd(run) != "done" || len(records(run, "fallback")) != 1 {
		t.Fatalf("%v", run)
	}
	if calls := p.calls(); len(calls) != 3 {
		t.Fatalf("%d calls", len(calls))
	}
	for i, body := range p.calls() {
		if body["service_tier"] != "flex" {
			t.Errorf("call %d sent %v", i, body["service_tier"])
		}
	}
}

// A call served at another tier may have been charged for: no second one.
func TestWrongTierDoesNotFallBack(t *testing.T) {
	p := newProvider(t, map[string]string{"SERVICE_TIERS": "flex"})
	p.answers(func(map[string]any) (int, string) { return answered("flex", "") })
	p.start()
	p.drop(p.mainHome, "1.md", "one")
	p.waitEnds(p.mainID, 1)
	p.answers(func(map[string]any) (int, string) { return answered("default", "") })
	p.configure(`{"provider":"compat","model":"m2"}`)
	p.drop(p.mainHome, "2.md", "two")
	run := p.waitEnds(p.mainID, 2)
	if len(p.calls()) != 2 || lastEnd(run) != "invalid" || len(records(run, "fallback")) != 0 {
		t.Fatalf("%d calls: %v", len(p.calls()), run)
	}
	if got := fileText(t, filepath.Join(p.mainCtrl, "ERROR")); !strings.HasPrefix(got, "SERVICE_TIERS allows only flex") {
		t.Fatalf("ERROR %q", got)
	}
}

// A lack of flex capacity is waited out at flex.
func TestFlexUnavailableDoesNotFallBack(t *testing.T) {
	p := newProvider(t, nil)
	p.start()
	p.drop(p.mainHome, "1.md", "one")
	p.waitEnds(p.mainID, 1)
	left := 2
	p.answers(func(map[string]any) (int, string) {
		if left--; left >= 0 {
			return 429, `{"error":{"code":"flex_unavailable","message":"busy"}}`
		}
		return answered("flex", "")
	})
	p.configure(`{"provider":"compat","model":"m1","options":{"service_tier":"flex"}}`)
	p.drop(p.mainHome, "2.md", "two")
	run := p.waitEnds(p.mainID, 2)
	if lastEnd(run) != "done" || len(records(run, "fallback")) != 0 || len(records(run, "provider_error")) != 2 {
		t.Fatalf("%v", run)
	}
	for _, body := range p.calls()[1:] {
		if body["service_tier"] != "flex" {
			t.Errorf("sent %v", body["service_tier"])
		}
	}
}

// The last working model may not take the images the rejected one was to see.
func TestFallBackWithoutImages(t *testing.T) {
	h := newHarness(t, done(), `{"error":"no","error_kind":"invalid_request"}`, done())
	os.WriteFile(filepath.Join(h.mainCtrl, "config.json"), []byte(`{"provider":"replay","model":"replay-noimg"}`), 0o644)
	h.start()
	h.drop(h.mainHome, "1.md", "one")
	h.waitEnds(h.mainID, 1)
	os.WriteFile(filepath.Join(h.mainHome, "config.json"), []byte(testConfig), 0o644)
	h.drop(h.mainHome, "a.png", "\x89PNG\r\n\x1a\n")
	run := h.waitEnds(h.mainID, 2)
	reqs := h.requests()
	if len(reqs) != 3 || len(reqs[1].Messages[0].Images) != 1 || len(reqs[2].Messages[0].Images) != 0 || reqs[2].Model != "replay-noimg" {
		t.Fatalf("requests %+v", reqs)
	}
	if fell := records(run, "fallback"); len(fell) != 1 || !strings.Contains(fell[0]["text"].(string), "images") {
		t.Fatalf("%v", fell)
	}
}

// A new agent under a removed one's name does not get its settings, though
// the journals are still there.
func TestNoFallBackToRemovedAgent(t *testing.T) {
	h := newHarness(t, done(), `{"error":"no","error_kind":"invalid_request"}`)
	h.start()
	ctrl := topLevel(t, h, "other")
	h.drop(h.childHome(ctrl), "1.md", "one")
	h.waitEnds("other", 1)
	if err := os.RemoveAll(ctrl); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "reclaim", func() bool { return strings.Contains(h.logs.String(), "reclaimed") })
	ctrl = topLevel(t, h, "other")
	home := h.childHome(ctrl)
	os.WriteFile(filepath.Join(home, "config.json"), []byte(`{"provider":"replay","model":"replay-noimg"}`), 0o644)
	h.drop(home, "2.md", "two")
	if run := h.waitEnds("other", 2); lastEnd(run) != "invalid" || len(records(run, "fallback")) != 0 {
		t.Fatalf("%v", run)
	}
}
