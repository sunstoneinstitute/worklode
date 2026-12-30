package sandbox

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/harness"
)

// An event that `lode install` binds for an agent has to be one that the worker
// image's lode-hook puts a limit on. Any other lets a hook that hangs stop the
// agent for ten minutes, or one that fails make it work on.
func TestImageLimitsEveryBoundHook(t *testing.T) {
	script, err := os.ReadFile(filepath.Join("..", "..", "..", "docker", "worker", "lode-hook.sh"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^(session-start .*)\)$`).FindSubmatch(script)
	if m == nil {
		t.Fatal("no list of events in lode-hook.sh")
	}
	limited := strings.Split(string(m[1]), " | ")
	for _, id := range harness.IDs() {
		h, _ := harness.Get(id)
		for event := range h.Events() {
			if !slices.Contains(limited, string(event)) {
				t.Errorf("%s binds %s, and lode-hook.sh does not limit it", id, event)
			}
		}
	}
}
