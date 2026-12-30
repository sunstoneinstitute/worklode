package hookrun

import (
	"testing"
	"time"
)

func TestSessionEndRemovesMarker(t *testing.T) {
	_, c, _ := newRealServer(t)
	root := initGitRepo(t)
	_, wtDir, _ := setupLeasedWorktree(t, c, root, "End me")

	if err := writeSessionMarker(wtDir, "s-end", time.Now()); err != nil {
		t.Fatalf("write marker: %v", err)
	}
	if !sessionMarkerFresh(wtDir) {
		t.Fatalf("precondition: marker should be fresh")
	}

	runHook(t, "session-end", Payload{Cwd: wtDir})
	if sessionMarkerFresh(wtDir) {
		t.Fatalf("session marker still present after session-end")
	}
}

func TestSessionEndClosesSession(t *testing.T) {
	rec := newEndRecorder(t)
	root := initGitRepo(t)
	wtDir := addWorktree(t, root, "WL-2", "lifecycle-only")

	runHook(t, "session-end", Payload{Cwd: wtDir, SessionID: "sess-1"})
	if got := string(rec.only(t)["session_id"]); got != `"sess-1"` {
		t.Fatalf("closed session %s, want sess-1", got)
	}
}
