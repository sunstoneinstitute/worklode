package model_test

import (
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

func TestParseSetup(t *testing.T) {
	for in, want := range map[string]model.Setup{
		"claude-code/m/high":   {Agent: "claude-code", Model: "m", Effort: "high"},
		"claude-code/m":        {Agent: "claude-code", Model: "m"},
		"other/vendor/m/low":   {Agent: "other", Model: "vendor/m", Effort: "low"},
		" codex/m-1/medium \n": {Agent: "codex", Model: "m-1", Effort: "medium"},
	} {
		got, err := model.ParseSetup(in)
		if err != nil || got != want {
			t.Errorf("ParseSetup(%q) = %+v, %v; want %+v", in, got, err, want)
			continue
		}
		if back, err := model.ParseSetup(got.String()); err != nil || back != want {
			t.Errorf("%q does not read back: %+v, %v", got.String(), back, err)
		}
	}
	for _, in := range []string{"", "opus", "claude-code/", "claude-code/m/", "nobody/m/high", "/m/high"} {
		if got, err := model.ParseSetup(in); err == nil {
			t.Errorf("ParseSetup(%q) = %+v, want an error", in, got)
		}
	}
}
