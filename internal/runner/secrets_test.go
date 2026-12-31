package runner_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/runner"
	"github.com/sunstoneinstitute/worklode/internal/runner/runnertest"
)

// Made here, so that no file of this repository has the format of one.
var (
	aToken  = "wl_" + strings.Repeat("0a1b2", 8)
	another = "wl_" + strings.Repeat("9f8e7", 8)
	pemLine = strings.Repeat("MIIEpAIB", 8)
)

func TestNoSecretIsPushed(t *testing.T) {
	const machines = "the-key-of-this-machine-0815"
	key := "-----BEGIN RSA PRIVATE" + " KEY-----"
	for name, tc := range map[string]struct {
		work func(t *testing.T, ws string)
		want string // in the error; empty when it may go
		only bool   // the branch may go, and only the copy may not
	}{
		"in a file": {want: `"b.txt" holds a Worklode token`, work: func(t *testing.T, ws string) {
			write(t, ws, "b.txt", "token = "+aToken+"\n")
			commit(t, ws, "Add b")
		}},
		"far into a large one": {want: `"b.bin" holds a Worklode token`, work: func(t *testing.T, ws string) {
			// Git hands large files over in parts, and one end is in the token.
			write(t, ws, "b.bin", strings.Repeat(strings.Repeat("\x00x", 4000)+aToken, 60))
			commit(t, ws, "Add b")
		}},
		"in a commit that a later one takes back": {want: "Worklode token", work: func(t *testing.T, ws string) {
			write(t, ws, "b.txt", aToken)
			commit(t, ws, "Add b")
			write(t, ws, "b.txt", "b\n")
			commit(t, ws, "Oh no")
		}},
		"beside a change of a workflow": {want: `"b.txt" holds a Worklode token`, work: func(t *testing.T, ws string) {
			write(t, ws, ".github/workflows/ci.yml", "on: push\n")
			write(t, ws, "b.txt", aToken)
			commit(t, ws, "Add b, and change CI")
		}},
		"in a commit's text": {want: "the text of a commit holds a Worklode token", work: func(t *testing.T, ws string) {
			write(t, ws, "b.txt", "b\n")
			commit(t, ws, "Add b with "+aToken)
		}},
		"in a name": {want: "Worklode token", work: func(t *testing.T, ws string) {
			write(t, ws, "logs/"+aToken+".txt", "b\n")
			commit(t, ws, "Add b")
		}},
		"in a file that is not committed": {want: "Worklode token", only: true, work: func(t *testing.T, ws string) {
			write(t, ws, "b.txt", "b\n")
			commit(t, ws, "Add b")
			write(t, ws, ".env", "LODE_TOKEN="+aToken)
		}},
		"GitHub's":              {want: "a GitHub token", work: file("x ghs_" + strings.Repeat("aB3", 12))},
		"GitHub's of a person":  {want: "a GitHub token", work: file("github_pat_" + strings.Repeat("aB3_", 20))},
		"the provider's":        {want: "a model provider's key", work: file("sk-ant-" + "api03-" + strings.Repeat("aB3-", 20))},
		"the meter's":           {want: "an agent's key", work: file("wlmeter-" + strings.Repeat("0a", 32))},
		"a private key":         {want: "a private key", work: file(key + "\n" + pemLine + "\n" + pemLine + "\n-----END")},
		"a key on one line":     {want: "a private key", work: file(`"` + key + `\n` + pemLine + `\n"`)},
		"this machine's own":    {want: "a credential of this machine", work: file("password: " + machines)},
		"a person's address":    {want: `"b.txt" holds the address of the account`, work: file("by ann@made-up.example\n")},
		"the default branch's":  {work: file("again " + another)},
		"only like a token":     {work: file("wl_ wl_123 ghs_short sk-ant-x wlmeter- " + key + "\n...\n")},
		"a digest, and a crawl": {work: file("sha1:" + strings.Repeat("0a1b2", 8) + " crawl_" + strings.Repeat("xyz", 14))},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			o := newOrigin(t)
			o.push("main", map[string]string{"code/a_test.go": "package a // " + another + "\n"})
			secrets := runner.NewSecrets("short", machines, "")
			r, err := runner.NewRepo(runner.RepoConfig{Dir: o.bareDir(t), URL: o.url, AuthorName: "Agent", AuthorEmail: "agent@example.com", Secrets: secrets})
			if err != nil {
				t.Fatal(err)
			}
			secrets.Hide("ann@made-up.example", "the address of the account")
			ws, base := o.workspace(r)
			tc.work(t, ws)
			save(t, r, export(t, ws, base))
			check := func(what string, err error, want string) {
				t.Helper()
				var s *runner.SecretError
				if want == "" && err == nil {
					return
				}
				if !errors.As(err, &s) || want == "" || !strings.Contains(err.Error(), want) {
					t.Errorf("%s: %v, want %q", what, err, want)
				} else if strings.Contains(err.Error(), aToken) || strings.Contains(err.Error(), machines) {
					t.Errorf("%s: the error shows it: %v", what, err)
				}
			}
			_, err = r.PushSaved(t.Context(), task)
			check("PushSaved", err, tc.want)
			kept := filepath.Join(t.TempDir(), "kept")
			check("Pack", r.Pack(t.Context(), task, kept), tc.want)
			for _, end := range []string{".bundle", ".patch"} {
				if _, err := os.Stat(kept + end); err != nil {
					t.Errorf("it is not kept as files: %v", err)
				}
			}
			if tc.only {
				tc.want = ""
			}
			_, err = r.Push(t.Context(), task)
			check("Push", err, tc.want)
			if got := sh(t, o.url, "for-each-ref", "--format=%(refname:short)"); tc.want != "" && got != "main" {
				t.Errorf("GitHub has\n%s", got)
			}
		})
	}
}

// TestWhatGitHubHasIsNoNews has the owner of the hidden address commit to a
// task's branch. The run's own work on top of that may go, also when the
// owner's commit was made anew on a newer default branch. The same address
// anywhere else may not.
func TestWhatGitHubHasIsNoNews(t *testing.T) {
	o := newOrigin(t)
	secrets := runner.NewSecrets()
	r, err := runner.NewRepo(runner.RepoConfig{Dir: o.bareDir(t), URL: o.url, AuthorName: "Agent", AuthorEmail: "agent@example.com", Secrets: secrets})
	if err != nil {
		t.Fatal(err)
	}
	work := func(name, text, msg string) {
		t.Helper()
		if err := r.Begin(t.Context(), task); err != nil {
			t.Fatal(err)
		}
		ws, base := o.workspace(r)
		write(t, ws, name, text)
		commit(t, ws, msg)
		save(t, r, export(t, ws, base))
	}
	goes := func(when string) {
		t.Helper()
		if _, err := r.PushSaved(t.Context(), task); err != nil {
			t.Errorf("PushSaved %s: %v", when, err)
		}
		if err := r.Pack(t.Context(), task, filepath.Join(t.TempDir(), "kept")); err != nil {
			t.Errorf("Pack %s: %v", when, err)
		}
		if _, err := r.Push(t.Context(), task); err != nil {
			t.Errorf("Push %s: %v", when, err)
		}
	}
	work("b.txt", "b\n", "Add b")
	goes("before anybody else")
	o.push(task, map[string]string{"owner.txt": "mine\n"}) // by somebody@example.com
	secrets.Hide("somebody@example.com", "the address of the account")
	work("c.txt", "c\n", "Add c")
	goes("on top of the owner's commit")
	o.push("main", map[string]string{"d.txt": "d\n"})
	if _, err := r.Rebase(t.Context(), task); err != nil {
		t.Fatal(err)
	}
	goes("after a rebase")

	before := sh(t, o.url, "rev-parse", task)
	for name, c := range map[string]struct{ text, msg, want string }{
		"in a file":          {"by somebody@example.com\n", "Add e", `the file "e.txt" holds the address`},
		"in a message":       {"e\n", "Add e\n\nReviewed by somebody@example.com", "the text of a commit holds the address"},
		"a key in a message": {"e\n", "Add e\n\n-----BEGIN RSA PRIVATE KEY-----\n" + strings.Repeat("MIIEow", 9) + "\n" + strings.Repeat("IBAAKC", 9), "the text of a commit holds a private key"},
	} {
		if err := r.TakeUp(t.Context(), task, before); err != nil {
			t.Fatal(err)
		}
		work("e.txt", c.text, c.msg)
		if _, err := r.Push(t.Context(), task); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestNobodyIsToldToPushASecret has a change that no machine may push for two
// reasons, or for one while the other is only in what was not committed.
func TestNobodyIsToldToPushASecret(t *testing.T) {
	const flow = ".github/workflows/ci.yml"
	token := "the file b.txt holds a Worklode token, so no machine may push it. Revoke that if it is real, "
	address := "the file b.txt holds the e-mail address of an account, so no machine may push it. To push it yourself, " // which nobody revokes
	for name, c := range map[string]struct {
		last func(dir string)
		note string
	}{
		"both in the change": {func(dir string) {
			runnertest.Write(dir, flow, "on: push")
			runnertest.Write(dir, "b.txt", aToken)
			runnertest.CommitAll(dir, "Change CI")
		}, token},
		"one not committed": {func(dir string) {
			runnertest.Write(dir, flow, "on: push")
			runnertest.CommitAll(dir, "Change CI")
			runnertest.Write(dir, "b.txt", aToken)
		}, token},
		"an address": {func(dir string) {
			runnertest.Write(dir, "b.txt", "by "+runnertest.HiddenAddress)
			runnertest.CommitAll(dir, "Say who")
		}, address},
	} {
		t.Run(name, func(t *testing.T) {
			n := one(t, nil, func(spec runner.Spec) runnertest.Script {
				s := good(spec)
				s.Last = c.last
				return s
			})
			n.play()
			a := n.attempt("WL-1")
			if a.ParkReason != model.ParkReview || !strings.HasPrefix(a.Note, c.note+"git fetch ") || strings.Contains(a.Note, "is good") {
				t.Errorf("it came to\n%s\nnote: %s", n.story(), a.Note)
			}
			if len(n.remote.Pushes()) != 0 || len(n.files("kept")) != 2 {
				t.Errorf("pushed %v, kept %v", n.remote.Pushes(), n.files("kept"))
			}
			report := &bytes.Buffer{}
			cli.RunReportRender(report, model.RunReport{Run: n.server.Record(), NeedsYou: []model.RunReportItem{
				{Task: a.Task, State: a.State, Repo: a.Repo, Branch: a.Branch, Reason: a.ParkReason, Note: a.Note, SavedAt: a.SavedAt},
			}})
			said := strings.Join(strings.Fields(report.String()), " ")
			if strings.Contains(said, "git push") || !strings.Contains(said, strings.ReplaceAll(c.note, "To push it yourself, ", "Take it out of every commit before you push.")) {
				t.Errorf("the report:\n%s", report)
			}
		})
	}
}

// TestSecretInWhatGitHubDidNotTake has GitHub stay away until the work is only
// kept here: nobody has looked through it then.
func TestSecretInWhatGitHubDidNotTake(t *testing.T) {
	n := one(t, nil, func(spec runner.Spec) runnertest.Script {
		s := good(spec)
		s.Last = func(dir string) { runnertest.Write(dir, "b.txt", aToken) }
		s.Result = &runner.Result{Outcome: model.AgentBlocked, Note: "No."}
		return s
	})
	n.calls.Fault = func(_ int, name string) runnertest.Fault {
		if name == "repo.PushSaved" {
			return runnertest.Fail
		}
		return runnertest.None
	}
	n.play()
	a := n.attempt("WL-1")
	if len(n.files("kept")) != 2 || !strings.Contains(a.Note, "the file b.txt holds a Worklode token, so no machine may push it. Revoke that if it is real") || !strings.Contains(a.Note, "No.") {
		t.Errorf("it came to\n%s\nnote: %s", n.story(), a.Note)
	}
}

// TestAddressInWhatGitHubDidNotTake is the same with what nobody can revoke.
func TestAddressInWhatGitHubDidNotTake(t *testing.T) {
	n := one(t, nil, func(spec runner.Spec) runnertest.Script {
		s := good(spec)
		s.Last = func(dir string) { runnertest.Write(dir, "b.txt", runnertest.HiddenAddress) }
		s.Result = &runner.Result{Outcome: model.AgentBlocked, Note: "No."}
		return s
	})
	n.calls.Fault = func(_ int, name string) runnertest.Fault {
		if name == "repo.PushSaved" {
			return runnertest.Fail
		}
		return runnertest.None
	}
	n.play()
	if a := n.attempt("WL-1"); !strings.Contains(a.Note, "holds the e-mail address of an account, so no machine may push it. Take it out of every commit before you push.") {
		t.Errorf("note: %s", a.Note)
	}
}

func file(text string) func(*testing.T, string) {
	return func(t *testing.T, ws string) {
		write(t, ws, "b.txt", text)
		commit(t, ws, "Add b")
	}
}

func TestBlank(t *testing.T) {
	s := runner.NewSecrets("the-key-of-this-machine")
	in := "a " + aToken + " b the-key-of-this-machine c" + aToken + aToken
	if got := s.Blank(in); got != "a *** b *** c******" {
		t.Errorf("got %q", got)
	}
	if got := (*runner.Secrets)(nil).Blank(in); got != "a *** b the-key-of-this-machine c******" {
		t.Errorf("got %q", got)
	}
}

// TestAgentCommitsItsToken leaves the change to a person, as files, and shows
// the token nowhere.
func TestAgentCommitsItsToken(t *testing.T) {
	n := one(t, nil, func(runner.Spec) runnertest.Script {
		return runnertest.Script{Takes: 30 * time.Minute, Spends: 1_000_000, Result: done("Do it"), First: func(dir string) {
			runnertest.Write(dir, "notes.txt", "I used "+aToken)
			runnertest.CommitAll(dir, "Do it")
		}}
	})
	n.play()
	a := n.attempt("WL-1")
	if a.State != model.AttemptParked || a.ParkReason != model.ParkReview || !strings.Contains(a.Note, "notes.txt holds a Worklode token") {
		t.Errorf("%s (%s): %q", a.State, a.ParkReason, a.Note)
	}
	if !strings.Contains(a.SavedAt, ".bundle") || len(n.remote.Pushes()) != 0 {
		t.Errorf("kept in %q, and pushed %v", a.SavedAt, n.remote.Pushes())
	}
	if strings.Contains(n.story()+a.Note, aToken) {
		t.Error("the token is shown")
	}
}

// TestAgentSaysItsToken puts it into the text of a pull request.
func TestAgentSaysItsToken(t *testing.T) {
	n := one(t, nil, func(spec runner.Spec) runnertest.Script {
		s := good(spec)
		s.Result = &runner.Result{Outcome: model.AgentDone, Title: "Use " + aToken, Body: "It works with " + aToken}
		return s
	})
	var title, body string
	n.cfg.PRText = func(_ model.RunAttempt, r runner.Result) (string, string) {
		title, body = r.Title, r.Body
		return title, body
	}
	n.play()
	if title != "Use ***" || body != "It works with ***" || n.attempt("WL-1").State != model.AttemptLanded {
		t.Errorf("title %q, body %q\n%s", title, body, n.story())
	}
}

// TestCopyWaitsForTheEndOfTheToken saves a dead agent's work on GitHub only
// once the server has ended the agent, and its token with it.
func TestCopyWaitsForTheEndOfTheToken(t *testing.T) {
	n := one(t, nil, func(runner.Spec) runnertest.Script {
		return runnertest.Script{Takes: 3 * time.Minute, Spends: 1_000_000, First: func(dir string) {
			runnertest.Write(dir, "early.txt", "early")
			runnertest.CommitAll(dir, "Begin")
		}}
	})
	var early bool
	n.cfg.Repo = &oddRepo{Repo: n.repo, copy: func(context.Context) error {
		a := n.attempt("WL-1")
		early = early || a.Agents[len(a.Agents)-1].Outcome == ""
		return nil
	}}
	n.play()
	if early || len(n.remote.Pushes()) == 0 {
		t.Errorf("early %t, pushed %v\n%s", early, n.remote.Pushes(), n.story())
	}
}
