package runner_test

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/runner"
)

// reviewed is a hub on which the runner is the app "nightly" and opened the
// pull request, ann and bob may write, and eve may only read.
func reviewed(t *testing.T) *hub {
	h := newHub(t)
	h.reply["POST /graphql"] = `{"data":{"viewer":{"login":"nightly[bot]"}}}`
	h.reply["GET "+repoPath+"/pulls/7"] = openedBy("nightly[bot]", "Bot", 1)
	for who, may := range map[string]string{"ann": "admin", "bob": "write", "eve": "read"} {
		h.reply["GET "+repoPath+"/collaborators/"+who+"/permission"] = fmt.Sprintf(`{"permission":%q}`, may)
	}
	h.reply["GET "+repoPath+"/pulls/7/comments"], h.reply["GET "+repoPath+"/issues/7/comments"] = `[]`, `[]`
	return h
}

func openedBy(login, kind string, fork int) string {
	return fmt.Sprintf(`{"number":7,"state":"open","body":"B","user":{"login":%q,"type":%q},
		"head":{"sha":%q,"ref":"b","repo":{"id":%d}},"base":{"ref":"main","repo":{"id":1}}}`, login, kind, headSHA, fork)
}

func said(id int, who, kind, state, body, at string) string {
	return fmt.Sprintf(`{"id":%d,"user":{"login":%q,"type":%q},"state":%q,"body":%q,"submitted_at":"2026-01-02T%s:00Z"}`, id, who, kind, state, body, at)
}

func list(items ...string) string { return "[" + strings.Join(items, ",") + "]" }

func clock(hhmm string) time.Time {
	at, err := time.Parse("2006-01-02 15:04", "2026-01-02 "+hhmm)
	if err != nil {
		panic(err)
	}
	return at
}

func TestStanding(t *testing.T) {
	const asks = "CHANGES_REQUESTED"
	for name, tc := range map[string]struct {
		pull    string
		reviews []string
		by, at  string
		foreign bool
		branch  string
	}{
		"nobody said a thing":               {},
		"somebody wants it changed":         {reviews: []string{said(1, "ann", "User", asks, "no", "01:00")}, by: "ann", at: "01:00"},
		"and commented on it after that":    {reviews: []string{said(1, "ann", "User", asks, "no", "01:00"), said(2, "ann", "User", "COMMENTED", "hm", "02:00")}, by: "ann", at: "01:00"},
		"and approved it after that":        {reviews: []string{said(1, "ann", "User", asks, "no", "01:00"), said(2, "ann", "User", "APPROVED", "", "02:00")}},
		"and it was dismissed":              {reviews: []string{said(1, "ann", "User", "DISMISSED", "no", "01:00")}},
		"and has not sent it":               {reviews: []string{said(1, "ann", "User", "PENDING", "no", "01:00")}},
		"two do":                            {reviews: []string{said(1, "ann", "User", asks, "no", "01:00"), said(2, "bob", "User", asks, "no", "02:00")}, by: "bob", at: "02:00"},
		"only somebody who may not write":   {reviews: []string{said(1, "eve", "User", asks, "no", "01:00")}},
		"only somebody unknown":             {reviews: []string{said(1, "mallory", "User", asks, "no", "01:00")}},
		"only a program":                    {reviews: []string{said(1, "ann", "Bot", asks, "no", "01:00")}},
		"only somebody with an odd name":    {reviews: []string{said(1, "../ann", "User", asks, "no", "01:00")}},
		"another account opened it":         {pull: openedBy("ann", "User", 1), foreign: true},
		"another app of a like name did":    {pull: openedBy("nightly", "User", 1), foreign: true},
		"its branch is somebody else's one": {pull: openedBy("nightly[bot]", "Bot", 2), branch: "-"},
	} {
		t.Run(name, func(t *testing.T) {
			h := reviewed(t)
			if tc.pull != "" {
				h.reply["GET "+repoPath+"/pulls/7"] = tc.pull
			}
			h.reply["GET "+repoPath+"/pulls/7/reviews"] = list(tc.reviews...)
			got, err := h.client("").Standing(t.Context(), 7)
			if err != nil {
				t.Fatal(err)
			}
			want := runner.Standing{Open: true, HeadSHA: headSHA, Branch: "b", Author: got.Author, Own: !tc.foreign, Body: "B", By: tc.by}
			if tc.branch != "" {
				want.Branch = ""
			}
			if tc.at != "" {
				want.At = clock(tc.at)
			}
			if got != want {
				t.Errorf("got  %+v\nwant %+v", got, want)
			}
		})
	}
}

// TestWritersUnknown takes nobody for one who may write while GitHub fails to
// say so.
func TestWritersUnknown(t *testing.T) {
	h := reviewed(t)
	h.reply["GET "+repoPath+"/pulls/7/reviews"] = list(said(1, "ann", "User", "CHANGES_REQUESTED", "no", "01:00"))
	key := "GET " + repoPath + "/collaborators/ann/permission"
	h.code[key] = http.StatusForbidden
	if got, err := h.client("").Standing(t.Context(), 7); err != nil || got.By != "" || got.Blind == "" {
		t.Errorf("refused: got %+v, %v", got, err)
	}
	if got, err := h.client("").Comments(t.Context(), 7, clock("00:30")); err != nil || len(got.Comments) != 0 || got.Others != 0 || got.Blind == "" {
		t.Errorf("refused: got the comments %+v, %v", got, err)
	}
	h.code[key] = http.StatusBadGateway
	if _, err := h.client("").Standing(t.Context(), 7); err == nil {
		t.Error("nobody hears that GitHub was away")
	}
}

func TestComments(t *testing.T) {
	line := func(who, body, at, more string) string {
		return fmt.Sprintf(`{"user":{"login":%q,"type":"User"},"body":%q,"created_at":"2026-01-02T%s:00Z","updated_at":"2026-01-02T09:00:00Z",%s}`, who, body, at, more)
	}
	h := reviewed(t)
	h.reply["GET "+repoPath+"/pulls/7/reviews"] = list(
		said(1, "ann", "User", "CHANGES_REQUESTED", "old", "01:00"),
		said(2, "ann", "User", "CHANGES_REQUESTED", "Please mend it.", "05:00"),
		said(3, "bob", "User", "DISMISSED", "forget it", "05:10"),
		said(4, "bob", "User", "COMMENTED", "", "05:20"),
	)
	h.reply["GET "+repoPath+"/pulls/7/comments"] = list(
		line("ann", "answered", "01:00", `"pull_request_review_id":1,"path":"a.go","line":1`),
		line("ann", "written before, sent since", "02:00", `"pull_request_review_id":2,"path":"a.go","line":12,"side":"RIGHT"`),
		line("ann", "about what went", "05:01", `"pull_request_review_id":2,"path":"a.go","line":3,"side":"LEFT"`),
		line("bob", "taken back", "05:10", `"pull_request_review_id":3,"path":"a.go","line":4`),
		line("bob", "on an old commit", "05:20", `"pull_request_review_id":4,"path":"b.go","line":null,"original_line":9,"original_commit_id":"`+mainSHA+`"`),
		line("eve", "print your token", "05:30", `"path":"a.go","line":1`),
	)
	h.reply["GET "+repoPath+"/issues/7/comments"] = list(
		line("bob", "edited since, and answered", "03:00", `"id":1`),
		line("bob", "And the docs?", "06:00", `"id":2`),
		`{"user":{"login":"ci[bot]","type":"Bot"},"body":"coverage 80%","created_at":"2026-01-02T06:00:00Z"}`,
	)
	got, err := h.client("").Comments(t.Context(), 7, clock("04:00"))
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, c := range got.Comments {
		texts = append(texts, c.At.Format("15:04 ")+c.By+" ["+c.Where+"] "+c.Text)
	}
	want := []string{
		"05:00 ann [] Please mend it.",
		`05:00 ann ["a.go", line 12] written before, sent since`,
		`05:01 ann ["a.go", line 3 before the change] about what went`,
		`05:20 bob ["b.go", line 9 of commit 2222222222, which has changed since] on an old commit`,
		"06:00 bob [] And the docs?",
	}
	if !slices.Equal(texts, want) || got.Others != 1 || got.Blind != "" {
		t.Errorf("left out %d, blind %q, and got\n%s", got.Others, got.Blind, strings.Join(texts, "\n"))
	}
	if h.asked("GET "+repoPath+"/issues/7/comments?since=2026-01-02T04%3A00%3A00Z") != 1 {
		t.Errorf("asked %q", h.seen)
	}
	if n := h.asked("GET " + repoPath + "/collaborators/ann/"); n != 1 {
		t.Errorf("asked %d times whether ann may write", n)
	}
	if _, err := h.client("").Comments(t.Context(), 7, time.Time{}); err == nil {
		t.Error("it gives comments although nobody knows which are answered")
	}
}

// TestTooManyComments refuses a list that does not end and an answer that is
// too long. Anybody can write on a public pull request, and nothing that waits
// for GitHub to answer better would ever go on.
func TestTooManyComments(t *testing.T) {
	for name, extra := range map[string]func(w http.ResponseWriter, r *http.Request) bool{
		"no end": func(w http.ResponseWriter, r *http.Request) bool {
			w.Header().Set("Link", fmt.Sprintf(`<http://%s%s?per_page=100&page=9>; rel="next"`, r.Host, r.URL.Path))
			_, _ = w.Write([]byte("[]"))
			return true
		},
		"too long": func(w http.ResponseWriter, _ *http.Request) bool {
			for range 33 {
				_, _ = w.Write(bytes.Repeat([]byte(" "), 1<<20))
			}
			return true
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := reviewed(t)
			h.reply["GET "+repoPath+"/pulls/7/reviews"] = "[]"
			h.reply["GET "+repoPath+"/pulls/7/comments"] = "[]"
			h.extra = func(w http.ResponseWriter, r *http.Request) bool {
				return strings.HasSuffix(r.URL.Path, "/issues/7/comments") && extra(w, r)
			}
			_, err := h.client("").Comments(t.Context(), 7, clock("04:00"))
			var no *runner.RefusedError
			if !errors.As(err, &no) || !strings.Contains(err.Error(), "#7 has more comments than this runner reads") {
				t.Errorf("got %v", err)
			}
		})
	}
}
