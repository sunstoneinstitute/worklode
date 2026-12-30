package serverapp

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/indexer"
)

func TestRunRequiresDSN(t *testing.T) {
	err := Run(context.Background(), Options{})
	if err == nil || !strings.Contains(err.Error(), "no DSN") {
		t.Fatalf("Run without a DSN = %v, want no DSN error", err)
	}
}

// TestRunRefusesMalformedEventRetention: a malformed retention entry refuses
// server start before anything connects (WL-REQ-1895).
func TestRunRefusesMalformedEventRetention(t *testing.T) {
	err := Run(context.Background(), Options{DSN: "postgres://unused", EventRetention: "github:*"})
	if err == nil || !strings.Contains(err.Error(), "LODE_EVENT_RETENTION") {
		t.Fatalf("Run with a malformed retention = %v, want an LODE_EVENT_RETENTION error", err)
	}
}

// TestParseDocDepthLimit: the depth limit is an operator knob (WL-REQ-165), and
// a value below 1 would make every accept impossible, so it fails the boot.
func TestParseDocDepthLimit(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want int
		bad  bool
	}{
		{in: "", want: 3},
		{in: "1", want: 1},
		{in: "6", want: 6},
		{in: "0", bad: true},
		{in: "-1", bad: true},
		{in: "deep", bad: true},
	} {
		got, err := parseDocDepthLimit(tc.in)
		if tc.bad {
			if err == nil {
				t.Errorf("parseDocDepthLimit(%q) = %d, want an error", tc.in, got)
			} else if !strings.Contains(err.Error(), "LODE_DOC_DEPTH_LIMIT") {
				t.Errorf("parseDocDepthLimit(%q) error = %v, want it to name the variable", tc.in, err)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("parseDocDepthLimit(%q) = %d, %v; want %d", tc.in, got, err, tc.want)
		}
	}
}

// TestIndexIntervalFromEnv: the convergence interval is an operator knob, so
// a typo has to fail the boot rather than run five-minute passes on an
// instance configured for ten seconds.
func TestIndexIntervalFromEnv(t *testing.T) {
	for _, tc := range []struct {
		env  string
		want time.Duration
		bad  bool
	}{
		{env: "", want: indexer.DefaultInterval},
		{env: "30s", want: 30 * time.Second},
		{env: "2h", want: 2 * time.Hour},
		{env: "5", bad: true},    // no unit
		{env: "soon", bad: true}, // not a duration
		{env: "0s", bad: true},   // a zero interval is a busy loop
		{env: "-1m", bad: true},  // as is a negative one
	} {
		t.Setenv("LODE_INDEX_INTERVAL", tc.env)
		got, err := indexIntervalFromEnv()
		if tc.bad {
			if err == nil {
				t.Errorf("LODE_INDEX_INTERVAL=%q: want an error, got %v", tc.env, got)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("LODE_INDEX_INTERVAL=%q = %v err=%v, want %v", tc.env, got, err, tc.want)
		}
	}
}

// TestAutomationLLMTimeoutFromEnv: a mistyped bound on a model call fails the
// boot, and an unset one is 20s (WL-REQ-156).
func TestAutomationLLMTimeoutFromEnv(t *testing.T) {
	for _, tc := range []struct {
		env  string
		want time.Duration
	}{
		{env: "", want: 20 * time.Second},
		{env: "1500ms", want: 1500 * time.Millisecond},
		{env: "20"}, {env: "0s"}, {env: "-1s"}, {env: "long"},
	} {
		t.Setenv("LODE_AUTOMATION_LLM_TIMEOUT", tc.env)
		got, err := automationLLMTimeoutFromEnv()
		if tc.want == 0 {
			if err == nil || !strings.Contains(err.Error(), "LODE_AUTOMATION_LLM_TIMEOUT") {
				t.Errorf("%q = %v, %v; want an error naming the variable", tc.env, got, err)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("%q = %v, %v; want %v", tc.env, got, err, tc.want)
		}
	}
}
