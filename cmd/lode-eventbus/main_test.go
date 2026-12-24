package main

import (
	"bytes"
	"testing"
)

func TestRunRejectsArgumentsAndBadWindow(t *testing.T) {
	if code := run([]string{"unexpected"}, &bytes.Buffer{}); code != 2 {
		t.Fatalf("run(args) = %d, want 2", code)
	}
	t.Setenv("LODE_EVENTBUS_WINDOW", "soon")
	if code := run(nil, &bytes.Buffer{}); code != 2 {
		t.Fatalf("run with a bad window = %d, want 2", code)
	}
}
