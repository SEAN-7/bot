package seed

import (
	"strings"
	"testing"
)

// The seed README points to the shared repository, and names no
// file the harness no longer loads.
func TestSeedReadme(t *testing.T) {
	for _, want := range []string{"~/source", "bot/docs/", "This file is yours"} {
		if !strings.Contains(README, want) {
			t.Errorf("README lacks %q", want)
		}
	}
	if strings.Contains(README, "TASK.md") {
		t.Error("README names TASK.md")
	}
}
