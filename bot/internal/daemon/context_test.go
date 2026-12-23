package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The harness does not watch context size: a run near the model's limit
// keeps going, and its commands run, until the provider reports an overflow.
func TestNoHarnessContextLimit(t *testing.T) {
	h := newHarness(t, step("true", 800), step("touch ran", 990), done())
	h.start()
	h.drop(h.mainHome, "go.md", "go")
	if end := lastEnd(h.waitEnds(h.mainID, 1)); end != "done" {
		t.Fatalf("end %s", end)
	}
	if _, err := os.Stat(filepath.Join(h.mainHome, "ran")); err != nil {
		t.Fatal("command issued near the context limit was not run")
	}
	for _, req := range h.requests() {
		for _, m := range req.Messages {
			if m.Role == "user" && strings.Contains(m.Content, "Context is") {
				t.Fatalf("harness added a context message: %q", m.Content)
			}
		}
	}
	if names := inboxNames(h.mainHome); len(names) != 0 || len(h.runs(h.mainID)) != 1 {
		t.Fatalf("reset without an overflow: %v", names)
	}
}

func TestFirstCallGuard(t *testing.T) {
	h := newHarness(t, overflow)
	h.start()
	h.drop(h.mainHome, "go.md", "go")
	records := h.waitEnds(h.mainID, 1)
	checkProviderErrors(t, records, 1, "context_overflow", "prompt is too long")
	if end := lastEnd(records); end != "context-guard" {
		t.Fatalf("end %s", end)
	}
	errorFile := filepath.Join(h.mainCtrl, "ERROR")
	if !fileContains(errorFile, "over the model's limit") {
		t.Fatal("ERROR not written")
	}
	time.Sleep(300 * time.Millisecond)
	if n := len(h.requests()); n != 1 {
		t.Fatalf("guard looped: %d requests", n)
	}
	for _, name := range inboxNames(h.mainHome) {
		t.Fatalf("unexpected inbox file %s", name)
	}
	h.drop(h.mainHome, "smaller.md", "go") // exhausted script: replies without a command
	h.waitEnds(h.mainID, 2)
	if _, err := os.Stat(errorFile); !os.IsNotExist(err) {
		t.Fatal("guard ERROR not cleared after a normal run")
	}
}

func TestProviderRetry(t *testing.T) {
	h := newHarness(t, `{"error":"rate limited"}`, `{"error":"rate limited"}`, `{"error":"rate limited"}`, step("echo ok", 10), done())
	h.start()
	h.drop(h.mainHome, "go.md", "go")
	records := h.waitEnds(h.mainID, 1)
	checkProviderErrors(t, records, 3, "retryable", "rate limited")
	if end := lastEnd(records); end != "done" {
		t.Fatalf("end %s", end)
	}
	if !strings.Contains(h.logs.String(), "Provider failing since") || !strings.Contains(h.logs.String(), "rate limited") {
		t.Fatalf("logs:\n%s", h.logs)
	}
	if _, err := os.Stat(filepath.Join(h.mainCtrl, "ERROR")); !os.IsNotExist(err) {
		t.Fatal("provider ERROR not cleared")
	}
	reqs := h.requests()
	if tool := reqs[len(reqs)-1].Messages[2].Content; tool != "exit status 0\nok\n" {
		t.Fatalf("tool %q", tool)
	}
	processed, _ := os.ReadDir(filepath.Join(h.mainHome, "inbox", "processed"))
	if len(processed) != 1 {
		t.Fatalf("provider errors produced inbox files: %v", processed)
	}
}

func TestProviderErrorFileWritten(t *testing.T) {
	h := newHarness(t, `{"error":"bad key"}`, `{"error":"bad key"}`, `{"error":"bad key"}`, `{"error":"bad key"}`, `{"error":"bad key"}`)
	h.cfg.RetryBase, h.cfg.RetryMax = 20*time.Millisecond, 200*time.Millisecond
	h.start()
	h.drop(h.mainHome, "go.md", "go")
	waitFor(t, "ERROR file", func() bool { return fileContains(filepath.Join(h.mainCtrl, "ERROR"), "Provider failing since") })
	if !fileContains(filepath.Join(h.mainCtrl, "ERROR"), "bad key") {
		t.Fatal("ERROR lacks provider message")
	}
}

const overflow = `{"error":"prompt is too long","error_kind":"context_overflow"}`

func TestOverflowMidRunResets(t *testing.T) {
	h := newHarness(t, step("true", 100), overflow, done())
	h.start()
	h.drop(h.mainHome, "go.md", "go")
	records := h.waitEnds(h.mainID, 1)
	checkProviderErrors(t, records, 1, "context_overflow", "prompt is too long")
	if end := lastEnd(records); end != "context" {
		t.Fatalf("end %s", end)
	}
	found := false
	for _, r := range h.waitEnds(h.mainID, 2) {
		if r["type"] == "inbox" && strings.Contains(r["content"].(string), "Context reset. Previous journal:") {
			found = true
		}
	}
	if !found {
		t.Fatal("no reset note in the next run")
	}
}

func TestStaleProviderErrorCleared(t *testing.T) {
	h := newHarness(t, done())
	errorFile := filepath.Join(h.mainCtrl, "ERROR")
	os.WriteFile(errorFile, []byte("Provider failing since 2026-10-11T00:00:00Z: 429\n"), 0o644)
	h.start()
	h.drop(h.mainHome, "go.md", "go")
	h.waitEnds(h.mainID, 1)
	if _, err := os.Stat(errorFile); !os.IsNotExist(err) {
		t.Fatal("provider ERROR from before a restart survived a successful call")
	}
}

// A request the provider rejects as invalid ends the run, is not retried,
// and is reported in ERROR until a call succeeds.
func TestInvalidRequestEndsRun(t *testing.T) {
	h := newHarness(t, `{"error":"bad option","error_kind":"invalid_request"}`, done())
	h.start()
	h.drop(h.mainHome, "go.md", "go")
	records := h.waitEnds(h.mainID, 1)
	checkProviderErrors(t, records, 1, "invalid_request", "bad option")
	if end := lastEnd(records); end != "invalid" {
		t.Fatalf("run ended %q", end)
	}
	errorFile := filepath.Join(h.mainCtrl, "ERROR")
	if got := fileText(t, errorFile); got != "Provider rejected the request: bad option\n" {
		t.Fatalf("ERROR %q", got)
	}
	if n := len(h.requests()); n != 1 {
		t.Fatalf("%d requests for a rejected one", n)
	}
	h.drop(h.mainHome, "again.md", "again")
	if end := lastEnd(h.waitEnds(h.mainID, 2)); end != "done" {
		t.Fatalf("second run ended %q", end)
	}
	if _, err := os.Stat(errorFile); !os.IsNotExist(err) {
		t.Fatal("ERROR kept after a successful call")
	}
}

// The gate checks config.json against providers.json alone: a run starts
// without the plugin being run, or present.
func TestGateDoesNotRunPlugin(t *testing.T) {
	h := newHarness(t, done())
	h.start()
	if err := os.Remove(filepath.Join(h.cfg.Plugins(), "replay")); err != nil {
		t.Fatal(err)
	}
	h.drop(h.mainHome, "go.md", "go")
	waitFor(t, "a run to start", func() bool {
		runs := h.runs(h.mainID)
		return len(runs) > 0 && len(readRecords(runs[0])) > 0 && readRecords(runs[0])[0]["type"] == "start"
	})
	path := h.runs(h.mainID)[0]
	waitFor(t, "plugin failure", func() bool { return fileContains(path, "provider_error") })
	checkProviderErrors(t, readRecords(path)[:3], 1, "plugin_error", "Provider plugin call failed")
	if fileContains(filepath.Join(h.mainCtrl, "ERROR"), MsgConfigPrefix) {
		t.Fatal("a missing plugin binary was reported as a config error")
	}
}

func textStep(text string, tokens int) string {
	return `{"text":"` + text + `","usage":{"input_tokens":` + itoa(tokens) + `}}`
}

func itoa(n int) string {
	s := ""
	for {
		s = string(rune('0'+n%10)) + s
		if n /= 10; n == 0 {
			return s
		}
	}
}

// An agent starts fresh by having a note arrive after its run's last inbox
// check: a file staged outside the inbox and moved in later, then a stop.
func TestDelayedNoteStartsNextRun(t *testing.T) {
	rename := `echo fresh > .fresh-start; (sleep 1; mv .fresh-start inbox/fresh-start.md) >/dev/null 2>&1 &`
	h := newHarness(t, step(rename, 100), done())
	h.start()
	h.drop(h.mainHome, "go.md", "go")
	first := h.waitEnds(h.mainID, 1)
	for _, r := range first {
		if r["type"] == "inbox" && strings.Contains(r["file"].(string), "fresh-start") {
			t.Fatal("the delayed note was read by the run that wrote it")
		}
	}
	found := false
	for _, r := range h.waitEnds(h.mainID, 2) {
		if r["type"] == "inbox" && strings.HasSuffix(r["file"].(string), "fresh-start.md") && r["content"] == "fresh\n" {
			found = true
		}
	}
	if !found {
		t.Fatal("the delayed note did not start a new run")
	}
}

func checkProviderErrors(t *testing.T, records []map[string]any, want int, kind, message string) {
	t.Helper()
	count := 0
	for _, r := range records {
		if r["type"] != "provider_error" {
			continue
		}
		count++
		if r["kind"] != kind || r["message"] != message || r["t"] == nil {
			t.Fatalf("unexpected provider error: %v", r)
		}
	}
	if count != want {
		t.Fatalf("got %d provider errors, want %d", count, want)
	}
}

// The provider's own wait is kept when it is longer than the backoff, and a
// failed call that was charged for has its usage journaled.
func TestProviderWaitAndUsage(t *testing.T) {
	h := newHarness(t, `{"error":"busy","retry_after_ms":400}`, `{"error":"served at default","error_kind":"invalid_request","usage":{"output_tokens":9,"tier":"default"}}`,
		`{"text":"done","usage":{"input_tokens":10,"tier":"flex"}}`)
	h.start()
	began := time.Now()
	h.drop(h.mainHome, "go.md", "go")
	records := h.waitEnds(h.mainID, 1)
	if took := time.Since(began); took < 400*time.Millisecond {
		t.Errorf("retried after %s", took)
	}
	var usage []any
	for _, r := range records {
		if r["type"] == "provider_error" {
			usage = append(usage, r["usage"])
		}
	}
	if len(usage) != 2 || usage[0] != nil || usage[1] == nil || usage[1].(map[string]any)["tier"] != "default" {
		t.Errorf("usage %v", usage)
	}
	h.drop(h.mainHome, "again.md", "again")
	for _, r := range h.waitEnds(h.mainID, 2) {
		if r["type"] == "assistant" && r["usage"].(map[string]any)["tier"] != "flex" {
			t.Errorf("usage %v", r["usage"])
		}
	}
}
