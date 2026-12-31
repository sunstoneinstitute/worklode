package run

import (
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// landing is a change without a merge queue, and what landed since it left the
// default branch.
func landing(files ...string) edit {
	return set(func(a *Attempt) { a.PR.Behind, a.PR.Since = true, append([]string{}, files...) })
}

// updated remembers that WL-1 was moved for what landed, from the first time to
// the last.
func updated(first, last float64) edit {
	return forRun(func(f *Facts) {
		f.Outages["update of WL-1"] = Outage{Since: ago(first), LastRetry: ago(last), Tasks: []string{"WL-1"}}
	})
}

func TestDecideBehindMain(t *testing.T) {
	changes := func(files ...string) edit {
		return set(func(a *Attempt) { a.Change.Diff = diffOf(files...) })
	}
	asked := set(func(a *Attempt) { a.State, a.UpdatedAt = model.AttemptMerging, ago(1) })
	queue := set(func(a *Attempt) { a.PR.Behind, a.PR.Queue = true, true })
	outdated := set(func(a *Attempt) { a.PR.Behind, a.PR.Outdated, a.PR.Since = true, true, []string{} })
	code := changes("internal/orders/orders.go")
	docs := changes("docs/orders.md", "README.md")
	const merges, again, moves, movesBack = "state merging, merge", "state waiting, state merging, merge", "rebase", "rebase, state waiting"
	for _, tt := range []struct {
		name  string
		facts []edit
		want  string
	}{
		// A merge queue tests a change on top of what landed.
		{"a queue", []edit{code, queue}, merges},
		{"a queue, and GitHub did not take it", []edit{code, queue, asked}, again},
		{"a queue, and GitHub does not take it for 30 minutes", []edit{code, queue, asked, forRun(func(f *Facts) {
			f.Outages["merge of WL-1"] = Outage{Since: ago(30), LastRetry: ago(1), Tasks: []string{"WL-1"}}
		})}, "park review"},

		// Without one, the checks have to see both.
		{"nothing landed", []edit{code, set(func(a *Attempt) { a.PR.Since = []string{} })}, merges},
		{"nothing landed, and GitHub did not take it", []edit{code, asked}, again},
		{"behind, and nothing changed", []edit{code, landing()}, merges},
		{"GitHub wants it up to date", []edit{docs, outdated}, moves},
		{"nobody can say what landed", []edit{code, behind}, moves},
		{"nobody can say what landed, for documents", []edit{docs, behind}, moves},
		{"nobody can say what the change touches", []edit{changes(), landing("docs/x.md")}, moves},
		{"the same file", []edit{code, landing("internal/a/a.go", "internal/orders/orders.go")}, moves},
		{"the same document", []edit{docs, landing("internal/a/a.go", "docs/orders.md")}, moves},
		{"a file that the change renames", []edit{set(func(a *Attempt) {
			a.Change.Diff = Diff{Files: []DiffFile{{Path: "docs/b.md", OldPath: "docs/a.md", Status: "R"}}}
		}), landing("docs/a.md")}, moves},
		{"other code", []edit{code, landing("internal/a/a.go")}, moves},
		{"other code, and GitHub did not take it", []edit{code, landing("internal/a/a.go"), asked}, movesBack},

		// Documents that only people read change no check.
		{"only documents landed", []edit{code, landing("docs/x.md", "README.md")}, merges},
		{"only documents landed, and GitHub did not take it", []edit{code, landing("docs/x.md"), asked}, again},
		{"code and documents landed", []edit{code, landing("docs/x.md", "internal/a/a.go")}, moves},
		{"it is only documents", []edit{docs, landing("internal/a/a.go")}, merges},
		{"a document beside code landed", []edit{code, landing("internal/a/prompt.md")}, moves},
		{"what agents are told landed", []edit{code, landing("CLAUDE.md")}, moves},
		{"what agents are sent to landed", []edit{code, landing("docs/agent-surfaces.md")}, moves},
		{"a list of dependencies landed", []edit{code, landing("requirements.txt")}, moves},
		{"a text file that a build reads landed", []edit{code, landing("CMakeLists.txt")}, moves},
		{"the limits of a package installer landed", []edit{code, landing("constraints.txt")}, moves},
		{"the version of the language landed", []edit{code, landing("runtime.txt")}, moves},
		{"the version of the program landed", []edit{code, landing("version.txt")}, moves},
		{"a text file among the documents landed", []edit{code, landing("docs/names.txt")}, moves},
		{"it is only a text file", []edit{changes("version.txt"), landing("internal/a/a.go")}, moves},
		{"text files that people read landed", []edit{code, landing("LICENSE.txt", "readme.txt", "docs/NOTICE.txt", "LICENSE", "README", "a.rst", "docs/a.adoc")}, merges},

		// It is moved only when it could merge.
		{"it needs a review", []edit{code, landing("internal/a/a.go"), set(func(a *Attempt) { a.Change.Review = "x" })}, "park review"},
		{"the time is up", []edit{code, landing("internal/a/a.go"), expired(1)}, "park stopped"},

		// Others land again and again.
		{"it was moved a moment ago", []edit{code, landing("internal/a/a.go"), updated(1, 1)}, ""},
		{"it was moved, and more landed", []edit{code, landing("internal/a/a.go"), updated(80, 10)}, moves},
		{"for 90 minutes", []edit{code, landing("internal/a/a.go"), updated(90, 10)}, "park review"},
		{"for 90 minutes, and nothing is in the way now", []edit{code, updated(90, 10)}, merges},
		{"for 90 minutes, 10 of them without GitHub", []edit{code, landing("internal/a/a.go"), updated(90, 10), back(ServiceGitHub, 80)}, moves},
		{"for 90 minutes, and it was this run that landed", []edit{code, landing("internal/a/a.go"), updated(90, 10), forRun(func(f *Facts) {
			f.Run.Attempts = append(f.Run.Attempts, model.RunAttempt{ID: 9, Repo: "acme/shop", State: model.AttemptLanded, UpdatedAt: ago(12)})
		})}, moves},
		{"for 90 minutes, and this run landed elsewhere", []edit{code, landing("internal/a/a.go"), updated(90, 10), forRun(func(f *Facts) {
			f.Run.Attempts = append(f.Run.Attempts, model.RunAttempt{ID: 9, Repo: "acme/api", State: model.AttemptLanded, UpdatedAt: ago(12)})
		})}, "park review"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := shorts(Decide(facts(append([]edit{pushed}, tt.facts...)...))); got != tt.want {
				t.Errorf("Decide = %q, want %q", got, tt.want)
			}
		})
	}
}

// Checks that pass in between do not end a row of updates, and a conflict in
// between has a row of its own.
func TestRememberUpdates(t *testing.T) {
	f := facts(pushed, set(func(a *Attempt) { a.Change.Diff = diffOf("internal/orders/orders.go") }), landing("internal/a/a.go"))
	first := f.Now
	for i := range 4 {
		acts := Decide(f)
		if got := shorts(acts); got != "rebase" {
			t.Fatalf("%d: Decide = %s", i, got)
		}
		f.Outages = Remember(f, acts)
		f.Now = f.Now.Add(20 * time.Minute)
		f.LastNextAt, f.RunAt = f.Now, f.Now
		for j := range f.Attempts[0].PR.Checks {
			f.Attempts[0].PR.Checks[j].FinishedAt = f.Now.Add(-time.Minute)
		}
		f.Outages = Remember(f, nil)
		if o := f.Outages["update of WL-1"]; !o.Since.Equal(first) || len(f.Outages) != 1 {
			t.Fatalf("%d: remembered %+v, want one since %v", i, f.Outages, first)
		}
	}
	f.Now = f.Now.Add(2 * time.Hour)
	if got := Remember(f, nil); len(got) > 0 {
		t.Errorf("hours later: %+v", got)
	}
}
