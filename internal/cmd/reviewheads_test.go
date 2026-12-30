package cmd

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/gitexec"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// gatedPR is a server where alice may decide the review of acme/widgets#7, a pull
// request with no task in a project that enforces the review gate.
type gatedPR struct {
	t  *testing.T
	st *store.Store
	c  *cli.Client
	n  int
}

func newGatedPR(t *testing.T, sha string) (*gatedPR, model.Review) {
	t.Helper()
	st, c := lifecycleTestServer(t)
	setupProject(t, c)
	ctx := t.Context()
	t.Setenv("HOME", t.TempDir()) // what the CLI remembers
	if err := st.EnsureServiceActor(ctx, store.GateActorID, "Worklode"); err != nil {
		t.Fatal(err)
	}
	if err := st.AddRepo(ctx, "proj", "acme/widgets"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetProjectSettings(ctx, "proj", map[string]json.RawMessage{"review_gate": json.RawMessage(`"enforce"`)}); err != nil {
		t.Fatal(err)
	}
	g := &gatedPR{t: t, st: st, c: c}
	g.push(sha)
	work, err := st.GateReviewWork(ctx)
	if err != nil || len(work) != 1 || work[0].Open == nil {
		t.Fatalf("review work = %+v (%v), want one review to open", work, err)
	}
	g.record(func(tx *sql.Tx, id int64) error { return store.OpenGateReview(tx, time.Now(), work[0].Open, id) })
	rs, _, err := c.ListReviews(ctx, model.ReviewListParams{Open: true})
	if err != nil || len(rs) != 1 {
		t.Fatalf("reviews = %+v (%v), want one", rs, err)
	}
	return g, rs[0]
}

func (g *gatedPR) record(apply func(*sql.Tx, int64) error) {
	g.t.Helper()
	g.n++
	if _, _, err := g.st.RecordEvent(g.t.Context(), "github", fmt.Sprintf("test-%d", g.n), "test", nil, apply); err != nil {
		g.t.Fatal(err)
	}
}

// push stores the pull request at sha.
func (g *gatedPR) push(sha string) {
	g.t.Helper()
	now := time.Now()
	g.record(func(tx *sql.Tx, _ int64) error {
		_, _, err := store.UpsertPR(tx, store.PullRequest{Repo: "acme/widgets", Number: 7, Title: "Faster widgets", State: "open",
			HeadRef: "side", HeadSHA: sha, BaseRef: "main", Author: "someone", OpenedAt: now, UpdatedAt: now}, "")
		return err
	})
}

func (g *gatedPR) rounds(id int64) []model.ReviewRound {
	g.t.Helper()
	r, _, err := g.c.GetReview(g.t.Context(), id)
	if err != nil {
		g.t.Fatal(err)
	}
	return r.Rounds
}

func widgetsHead(sha string) []model.ReviewHead {
	return []model.ReviewHead{{Repo: "acme/widgets", Number: 7, HeadSHA: sha, BaseRef: "main"}}
}

// TestReviewVerdictCoversWhatWasShown: a verdict from the command line names the
// commits `lode review show` showed. It is refused when they changed since, and
// says which it covers when nothing was shown (WL-REQ-1777).
func TestReviewVerdictCoversWhatWasShown(t *testing.T) {
	a, b, c := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	g, rev := newGatedPR(t, a)
	id := strconv.FormatInt(rev.ID, 10)
	lode := func(want string, args ...string) string {
		t.Helper()
		out, err := runLode(t, args...)
		if err != nil {
			t.Fatalf("lode %v: %v\n%s", args, err, out)
		}
		if !strings.Contains(out, want) {
			t.Fatalf("lode %v = %q, want %q in it", args, out, want)
		}
		return out
	}

	lode("acme/widgets#7", "review", "list", "--open")
	lode("acme/widgets#7  aaaaaaa into main  Faster widgets", "review", "show", id)
	lode("In a checkout of acme/widgets run: git diff", "review", "show", id)

	g.push(b)
	for _, args := range [][]string{{"review", "approve", id}, {"review", "set", "verdict", "changes_requested", id}} {
		_, err := runLode(t, args...)
		if want := "acme/widgets#7 was at aaaaaaa into main and is now at bbbbbbb into main"; err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("lode %v after a push: err = %v, want %q", args, err, want)
		}
	}
	if got := g.rounds(rev.ID); len(got) != 0 {
		t.Fatalf("rounds = %+v, want none: the commit was never shown", got)
	}

	lode(b, "review", "show", id, "--json")
	out := lode("the verdict covers acme/widgets#7 at bbbbbbb into main", "review", "set", "verdict", "changes_requested", id)
	if strings.Contains(out, "was not read here first") {
		t.Errorf("verdict on a review that was shown = %q", out)
	}
	if got := g.rounds(rev.ID); len(got) != 1 || !reflect.DeepEqual(got[0].Heads, widgetsHead(b)) {
		t.Fatalf("rounds = %+v, want one on the commit shown", got)
	}

	// On a machine that never showed the review, and for a caller with no machine.
	g.push(c)
	home := os.Getenv("HOME")
	t.Setenv("HOME", t.TempDir())
	lode("review "+id+" was not read here first, so these are the commits Worklode has now", "review", "approve", id)
	t.Setenv("HOME", home)
	var stdout, stderr bytes.Buffer
	if _, _, err := RunRemote(t.Context(), g.c, "proj", "WL", []string{"review", "approve", id}, nil, &stdout, &stderr); err != nil {
		t.Fatalf("remote approve: %v\n%s", err, stderr.String())
	}
	if !strings.Contains(stderr.String(), "the verdict covers acme/widgets#7 at ccccccc into main") {
		t.Errorf("remote approve said %q, want the commit it covers", stderr.String())
	}
	if got := g.rounds(rev.ID); len(got) != 3 || !reflect.DeepEqual(got[1].Heads, widgetsHead(c)) || !reflect.DeepEqual(got[2].Heads, widgetsHead(c)) {
		t.Fatalf("rounds = %+v, want two more on the newest commit", got)
	}
}

// TestReviewDeskOnAPullRequest: crit on a pull request with no task reads a
// checkout at its commit, and its finish covers the commits of when the desk
// opened (WL-REQ-1776, WL-REQ-1777).
func TestReviewDeskOnAPullRequest(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		out, err := gitexec.Text(dir, append([]string{"-c", "user.email=t@example.com", "-c", "user.name=t"}, args...)...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	git("init", "-q", "-b", "main")
	git("commit", "-q", "--allow-empty", "-m", "base")
	git("checkout", "-q", "-b", "side")
	os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n\nimport \"fmt\"\n\nfunc main() {\n\tfmt.Println(\"hello\")\n\tfmt.Println(\"world\")\n}\n"), 0o644)
	git("add", "-A")
	git("commit", "-q", "-m", "feature")
	head := git("rev-parse", "HEAD")

	g, rev := newGatedPR(t, head)
	id := strconv.FormatInt(rev.ID, 10)
	lode := buildLodeBinary(t)
	t.Setenv("PATH", filepath.Join(packageDir, "testdata", "fake-crit")+string(os.PathListSeparator)+
		filepath.Dir(lode)+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TMPDIR", t.TempDir())
	finish := filepath.Join(packageDir, "..", "review", "critjson", "testdata", "v0.23.2", "finish_unresolved.json")
	t.Setenv("FAKE_CRIT_FINISH", finish)
	t.Chdir(dir)

	if out, err := runLode(t, "review", "comment", id, "--anchor", "widgets:main.go:additions:6", "--intent", "note", "--body", "why print?"); err != nil {
		t.Fatalf("comment on a pull request: %v\n%s", err, out)
	}

	git("checkout", "-q", "main")
	if _, err := runLode(t, "review", "exec", id); err == nil || !strings.Contains(err.Error(), "acme/widgets#7 is at "+head) {
		t.Fatalf("exec on another commit: err = %v, want it refused", err)
	}
	git("checkout", "-q", "side")
	out, err := runLode(t, "review", "exec", id)
	if err != nil || !strings.Contains(out, "round 1 (changes_requested) landed from crit") {
		t.Fatalf("exec = %q (%v), want a round to land", out, err)
	}
	if got := g.rounds(rev.ID); len(got) != 1 || got[0].Client != "crit" || !reflect.DeepEqual(got[0].Heads, widgetsHead(head)) {
		t.Fatalf("rounds = %+v, want crit's on the commit it read", got)
	}

	// The pull request was retargeted while crit was open.
	desk := filepath.Join(t.TempDir(), "heads.json")
	was := widgetsHead(head)
	was[0].BaseRef = "release"
	b, _ := json.Marshal(was)
	os.WriteFile(desk, b, 0o600)
	payload, err := os.ReadFile(finish)
	if err != nil {
		t.Fatal(err)
	}
	_, err = runLodeIn(t, bytes.NewReader(payload), "review", "import", "--review", id, "--heads", desk)
	if err == nil || !strings.Contains(err.Error(), "changed since you read it") {
		t.Fatalf("import of a finish on another base: err = %v, want it refused", err)
	}
	// By hand, the commits of the last `review show` or desk count.
	if out, err := runLodeIn(t, bytes.NewReader(payload), "review", "import", "--review", id); err != nil || !strings.Contains(out, "the verdict covers acme/widgets#7") {
		t.Fatalf("import by hand = %q (%v), want a round", out, err)
	}
	if _, err := g.st.GetReview(context.Background(), rev.ID); err != nil {
		t.Fatal(err)
	}
}
