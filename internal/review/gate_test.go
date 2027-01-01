package review

import (
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

func head(repo string, n int64, sha, base string) model.ReviewHead {
	return model.ReviewHead{Repo: repo, Number: n, HeadSHA: sha, BaseRef: base}
}

func TestGate(t *testing.T) {
	a1 := head("o/a", 1, "a1", "main")
	a2 := head("o/a", 1, "a2", "main")
	a3 := head("o/a", 1, "a3", "main")
	b1 := head("o/b", 7, "b1", "main")
	b2 := head("o/b", 7, "b2", "main")
	agent := func(approved bool, heads []model.ReviewHead, needs ...string) Verdict {
		return Verdict{Actor: "bot", Approved: approved, Heads: heads, Judged: true, NeedsPerson: needs}
	}
	person := func(who string, approved bool, heads ...model.ReviewHead) Verdict {
		return Verdict{Actor: who, Approved: approved, Person: true, Heads: heads}
	}
	one := []model.ReviewHead{a1}
	two := []model.ReviewHead{a1, b1}
	bot := []string{"bot"}

	tests := map[string]struct {
		in    Change
		state string
		needs int
	}{
		"no pull requests":              {Change{Agents: bot}, "missing", 0},
		"no verdict":                    {Change{Pulls: one, Agents: bot}, "missing", 0},
		"no verdict and no agent":       {Change{Pulls: one}, "missing", 0},
		"agent approves":                {Change{Pulls: one, Agents: bot, Verdicts: []Verdict{agent(true, one)}}, "approved", 0},
		"agent asks for changes":        {Change{Pulls: one, Agents: bot, Verdicts: []Verdict{agent(false, one)}}, "rejected", 0},
		"agent's latest verdict counts": {Change{Pulls: one, Agents: bot, Verdicts: []Verdict{agent(true, one), agent(false, one)}}, "rejected", 0},
		"agent changes its mind":        {Change{Pulls: one, Agents: bot, Verdicts: []Verdict{agent(false, one), agent(true, one)}}, "approved", 0},
		"agent approves, needs a person": {Change{Pulls: one, Agents: bot,
			Verdicts: []Verdict{agent(true, one, "a", "b")}}, "needs_person", 2},
		"needs a person, and one approved": {Change{Pulls: one, Agents: bot,
			Verdicts: []Verdict{person("anna", true, a1), agent(true, one, "a")}}, "approved", 1},
		"rejected, and needs a person": {Change{Pulls: one, Agents: bot,
			Verdicts: []Verdict{agent(false, one, "a", "b")}}, "rejected", 2},
		"a change request is open, and needs a person": {Change{Pulls: one, Agents: bot, OpenRequests: 1,
			Verdicts: []Verdict{agent(true, one, "a")}}, "rejected", 1},
		"agent approves what a run leaves to a person": {Change{Pulls: one, Agents: bot, Left: []string{"x", "a"},
			Verdicts: []Verdict{agent(true, one, "a")}}, "needs_person", 2},
		"a person approves what a run leaves to a person": {Change{Pulls: one, Agents: bot, Left: []string{"x"},
			Verdicts: []Verdict{agent(true, one), person("anna", true, a1)}}, "approved", 1},
		"nobody reviewed what a run leaves to a person": {Change{Pulls: one, Agents: bot, Left: []string{"x"}}, "missing", 1},
		"needed a person before a push": {Change{Pulls: []model.ReviewHead{a2}, Agents: bot,
			Verdicts: []Verdict{agent(true, one, "a")}}, "outdated", 0},
		"another agent does not count": {Change{Pulls: one, Agents: []string{"other"}, Verdicts: []Verdict{agent(true, one)}}, "missing", 0},
		"another agent's rejection does not count": {Change{Pulls: one, Agents: []string{"other"},
			Verdicts: []Verdict{agent(false, one)}}, "missing", 0},
		"no agent configured, an agent approves": {Change{Pulls: one, Verdicts: []Verdict{agent(true, one)}}, "missing", 0},
		"nobody checked the files": {Change{Pulls: one, Agents: bot,
			Verdicts: []Verdict{{Actor: "bot", Approved: true, Heads: one}}}, "outdated", 0},
		"nobody checked the files of a rejection": {Change{Pulls: one, Agents: bot,
			Verdicts: []Verdict{{Actor: "bot", Heads: one}}}, "rejected", 0},
		"a push":                      {Change{Pulls: []model.ReviewHead{a2}, Agents: bot, Verdicts: []Verdict{agent(true, one)}}, "outdated", 0},
		"a push after a rejection":    {Change{Pulls: []model.ReviewHead{a2}, Agents: bot, Verdicts: []Verdict{agent(false, one)}}, "outdated", 0},
		"a push after a person's yes": {Change{Pulls: []model.ReviewHead{a2}, Agents: bot, Verdicts: []Verdict{person("anna", true, a1)}}, "outdated", 0},
		"back to an approved commit": {Change{Pulls: one, Agents: bot,
			Verdicts: []Verdict{agent(true, one), agent(false, []model.ReviewHead{a2})}}, "approved", 0},
		"a push after a person's no, and the agent approves": {Change{Pulls: []model.ReviewHead{a2}, Agents: bot,
			Verdicts: []Verdict{person("anna", false, a1), agent(true, []model.ReviewHead{a2})}}, "needs_person", 1},
		"a push after a person's no": {Change{Pulls: []model.ReviewHead{a2}, Agents: bot,
			Verdicts: []Verdict{agent(true, one), person("anna", false, a1)}}, "outdated", 1},
		"another base branch after a person's no": {Change{Pulls: []model.ReviewHead{head("o/a", 1, "a1", "release")}, Agents: bot,
			Verdicts: []Verdict{person("anna", false, a1), agent(true, []model.ReviewHead{head("o/a", 1, "a1", "release")})}}, "needs_person", 1},
		"the person approves after the push": {Change{Pulls: []model.ReviewHead{a2}, Agents: bot,
			Verdicts: []Verdict{person("anna", false, a1), person("anna", true, a2)}}, "approved", 0},
		"another person approves after the push": {Change{Pulls: []model.ReviewHead{a2}, Agents: bot,
			Verdicts: []Verdict{person("anna", false, a1), person("ben", true, a2)}}, "approved", 0},
		"a person approved between the no and the next push": {Change{Pulls: []model.ReviewHead{a3}, Agents: bot,
			Verdicts: []Verdict{person("anna", false, a1), person("ben", true, a2), agent(true, []model.ReviewHead{a3})}}, "approved", 0},
		"another person approved what the first rejected": {Change{Pulls: []model.ReviewHead{a2}, Agents: bot,
			Verdicts: []Verdict{person("anna", false, a1), person("ben", true, a1), agent(true, []model.ReviewHead{a2})}}, "needs_person", 1},
		"two people asked, one approved": {Change{Pulls: []model.ReviewHead{a3}, Agents: bot,
			Verdicts: []Verdict{person("ben", false, a2), person("anna", false, a1), person("ben", true, a1),
				agent(true, []model.ReviewHead{a3})}}, "needs_person", 1},
		"back to a commit a person approved before their no": {Change{Pulls: one, Agents: bot,
			Verdicts: []Verdict{agent(true, one), person("anna", true, a1), person("anna", false, a2)}}, "needs_person", 1},
		"back to a commit a person approved before another's no": {Change{Pulls: one, Agents: bot,
			Verdicts: []Verdict{agent(true, one), person("ben", true, a1), person("anna", false, a2)}}, "needs_person", 1},
		"back to a commit a person approved, and no agent": {Change{Pulls: one,
			Verdicts: []Verdict{person("anna", true, a1), person("anna", false, a2)}}, "outdated", 1},
		"approved again after going back": {Change{Pulls: one, Agents: bot,
			Verdicts: []Verdict{person("anna", true, a1), person("anna", false, a2), person("ben", true, a1)}}, "approved", 0},
		"back to an approval the no was answered after": {Change{Pulls: one, Agents: bot,
			Verdicts: []Verdict{person("anna", true, a1), person("anna", false, a2), person("ben", true, a3)}}, "outdated", 0},
		"a person asked on two pull requests and approved one": {Change{Pulls: []model.ReviewHead{a2, b2}, Agents: bot,
			Verdicts: []Verdict{person("anna", false, a1), person("anna", false, b1), person("anna", true, b2),
				agent(true, []model.ReviewHead{a2, b2})}}, "needs_person", 1},
		"a person asked on two pull requests and approved both": {Change{Pulls: []model.ReviewHead{a2, b2}, Agents: bot,
			Verdicts: []Verdict{person("anna", false, a1), person("anna", false, b1), person("anna", true, a2, b2)}}, "approved", 0},
		"a person's no on one of two, and another person approves both as they are": {Change{Pulls: two, Agents: bot,
			Verdicts: []Verdict{person("anna", false, a1), person("ben", true, a1, b1)}}, "needs_person", 1},
		"a person approved only the other pull request": {Change{Pulls: []model.ReviewHead{a2, b1}, Agents: bot,
			Verdicts: []Verdict{person("anna", false, a1), person("anna", true, b1), agent(true, []model.ReviewHead{a2, b1})}}, "needs_person", 1},
		"another person approved the same commit and one more": {Change{Pulls: []model.ReviewHead{a2, b1}, Agents: bot,
			Verdicts: []Verdict{person("anna", false, a1), person("ben", true, a1, b1), agent(true, []model.ReviewHead{a2, b1})}}, "needs_person", 1},
		"the rejected pull request was replaced": {Change{Pulls: []model.ReviewHead{b1}, Agents: bot,
			Verdicts: []Verdict{person("anna", false, a1), agent(true, []model.ReviewHead{b1})}}, "needs_person", 1},
		"the replacement was approved": {Change{Pulls: []model.ReviewHead{b1}, Agents: bot,
			Verdicts: []Verdict{person("anna", false, a1), person("ben", true, b1), agent(true, []model.ReviewHead{b1})}}, "approved", 0},
		"a person's no without heads": {Change{Pulls: one, Agents: bot,
			Verdicts: []Verdict{{Actor: "anna", Person: true}, agent(true, one)}}, "needs_person", 1},
		"another base branch": {Change{Pulls: []model.ReviewHead{head("o/a", 1, "a1", "release")}, Agents: bot,
			Verdicts: []Verdict{agent(true, one)}}, "outdated", 0},
		"base branch unknown": {Change{Pulls: []model.ReviewHead{head("o/a", 1, "a1", "")}, Agents: bot,
			Verdicts: []Verdict{agent(true, []model.ReviewHead{head("o/a", 1, "a1", "")})}}, "outdated", 0},
		"head unknown": {Change{Pulls: []model.ReviewHead{head("o/a", 1, "", "main")}, Agents: bot,
			Verdicts: []Verdict{agent(true, []model.ReviewHead{head("o/a", 1, "", "main")})}}, "outdated", 0},
		"same commit, another pull request": {Change{Pulls: []model.ReviewHead{head("o/a", 2, "a1", "main")}, Agents: bot,
			Verdicts: []Verdict{agent(true, one)}}, "outdated", 0},
		"same commit, another repository": {Change{Pulls: []model.ReviewHead{head("o/b", 1, "a1", "main")}, Agents: bot,
			Verdicts: []Verdict{agent(true, one)}}, "outdated", 0},
		"verdict without heads": {Change{Pulls: one, Agents: bot, Verdicts: []Verdict{
			{Actor: "bot", Approved: true, Judged: true}, {Actor: "anna", Approved: true, Person: true}}}, "outdated", 0},
		"two repositories, one covered":  {Change{Pulls: two, Agents: bot, Verdicts: []Verdict{agent(true, one)}}, "outdated", 0},
		"two repositories, both covered": {Change{Pulls: two, Agents: bot, Verdicts: []Verdict{agent(true, two)}}, "approved", 0},
		"two repositories, one moved": {Change{Pulls: []model.ReviewHead{a2, b1}, Agents: bot,
			Verdicts: []Verdict{agent(true, two)}}, "outdated", 0},
		"one of two merged": {Change{Pulls: []model.ReviewHead{b1}, Agents: bot, Verdicts: []Verdict{agent(true, two)}}, "approved", 0},
		"a person overrules the agent": {Change{Pulls: one, Agents: bot,
			Verdicts: []Verdict{agent(false, one), person("anna", true, a1)}}, "approved", 0},
		"a person overrules the agent's later rejection": {Change{Pulls: one, Agents: bot,
			Verdicts: []Verdict{person("anna", true, a1), agent(false, one)}}, "approved", 0},
		"a person rejects over the agent": {Change{Pulls: one, Agents: bot,
			Verdicts: []Verdict{person("anna", false, a1), agent(true, one)}}, "rejected", 0},
		"one person rejects, another approves": {Change{Pulls: one, Agents: bot,
			Verdicts: []Verdict{person("anna", false, a1), person("ben", true, a1)}}, "rejected", 0},
		"a person changes their mind": {Change{Pulls: one, Agents: bot,
			Verdicts: []Verdict{person("anna", false, a1), person("anna", true, a1)}}, "approved", 0},
		"an open change request": {Change{Pulls: one, Agents: bot, OpenRequests: 1,
			Verdicts: []Verdict{agent(true, one), person("anna", true, a1)}}, "rejected", 0},
		"an open change request and no verdict": {Change{Pulls: one, Agents: bot, OpenRequests: 2}, "rejected", 0},
		"an agent's name on a person's session": {Change{Pulls: one, Agents: bot,
			Verdicts: []Verdict{{Actor: "anna", Approved: true, Judged: true, Heads: one}}}, "missing", 0},
		"two agents, one approved": {Change{Pulls: one, Agents: []string{"bot", "bot2"},
			Verdicts: []Verdict{agent(true, one)}}, "missing", 0},
		"two agents, one rejected": {Change{Pulls: one, Agents: []string{"bot2", "bot"},
			Verdicts: []Verdict{agent(false, one)}}, "rejected", 0},
		"two agents approved": {Change{Pulls: one, Agents: []string{"bot", "bot2"},
			Verdicts: []Verdict{agent(true, one), {Actor: "bot2", Approved: true, Judged: true, Heads: one}}}, "approved", 0},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			tc.in.Mode = GateEnforce
			g := tc.in.Gate()
			if g.State != tc.state || len(g.NeedsPerson) != tc.needs || g.Mode != GateEnforce {
				t.Errorf("gate = %+v, want %s with %d reasons", g, tc.state, tc.needs)
			}
			if g.Summary == "" || !slices.Contains(GateStates, g.State) {
				t.Errorf("gate = %+v", g)
			}
		})
	}
}

// TestAskedOnGitHub: what somebody asks for on GitHub at 10 o'clock needs a person,
// also after a push, until one approves later. It does not reject the change, and an
// approval of other pull requests says nothing about it.
func TestAskedOnGitHub(t *testing.T) {
	at := func(hour int) time.Time { return time.Date(2026, 12, 1, hour, 0, 0, 0, time.UTC) }
	h, was := head("o/a", 1, "a1", "main"), head("o/a", 1, "a0", "main")
	on := func(who string, approved bool, hour int, h model.ReviewHead) Verdict {
		return Verdict{Actor: who, Approved: approved, Person: who != "bot", Judged: true, At: at(hour), Heads: []model.ReviewHead{h}}
	}
	justAfter := func(v Verdict) Verdict { v.At = v.At.Add(time.Millisecond); return v }
	for name, tc := range map[string]struct {
		verdicts []Verdict
		state    string
		summary  string
		holds    bool
	}{
		"nobody decided":              {nil, "missing", "Waits for a review by bot", true},
		"the agent approved":          {[]Verdict{on("bot", true, 11, h)}, "needs_person", "Approved by bot. A person must approve too: ann asked for changes on GitHub", true},
		"the agent rejected":          {[]Verdict{on("bot", false, 11, h)}, "rejected", "bot asks for changes", true},
		"a person approved before":    {[]Verdict{on("kim", true, 9, h)}, "needs_person", "Approved by kim before ann asked for changes on GitHub", true},
		"in the same second":          {[]Verdict{justAfter(on("kim", true, 10, h))}, "needs_person", "Approved by kim before ann asked for changes on GitHub", true},
		"a person approved since":     {[]Verdict{on("kim", true, 11, h)}, "approved", "Approved by kim", false},
		"since, and then a push":      {[]Verdict{on("kim", true, 11, was), on("bot", true, 12, h)}, "approved", "Approved by bot", false},
		"before, and then a push":     {[]Verdict{on("kim", true, 9, was), on("bot", true, 12, h)}, "needs_person", "Approved by bot. A person must approve too: ann asked for changes on GitHub", true},
		"of another pull request":     {[]Verdict{on("kim", true, 11, head("o/b", 1, "a1", "main")), on("bot", true, 12, h)}, "needs_person", "Approved by bot. A person must approve too: ann asked for changes on GitHub", true},
		"somebody rejects it as well": {[]Verdict{on("kim", false, 11, h)}, "rejected", "kim asks for changes", true},
	} {
		c := Change{Mode: GateEnforce, Pulls: []model.ReviewHead{h}, Agents: []string{"bot"}, Verdicts: tc.verdicts,
			OnGitHub: []GitHubRequest{{By: "ann", At: at(10), Repo: "o/a", Number: 1}}}
		g := c.Gate()
		if g.State != tc.state || g.Summary != tc.summary || slices.Contains(g.NeedsPerson, "ann asked for changes on GitHub") != tc.holds {
			t.Errorf("%s: gate = %+v, want %s (%s), and ann among the reasons: %v", name, g, tc.state, tc.summary, tc.holds)
		}
		if kim := tc.state == "approved" && len(tc.verdicts) == 1; len(tc.verdicts) == 1 && tc.verdicts[0].Approved && tc.verdicts[0].Person && c.Voted("kim", true) != kim {
			t.Errorf("%s: kim has voted: %v, want %v", name, !kim, kim)
		}
	}
}

func TestGateSummary(t *testing.T) {
	h := []model.ReviewHead{head("o/a", 1, "a1", "main")}
	was := []model.ReviewHead{head("o/a", 1, "a0", "main")}
	for want, c := range map[string]Change{
		"1 change request is open":                              {OpenRequests: 1},
		"3 change requests are open, see review 4 and review 9": {OpenRequests: 3, OpenIn: []int64{4, 9}},
		"Approved by bot. A person must approve too: anna asked for changes earlier": {Verdicts: []Verdict{
			{Actor: "anna", Person: true, Heads: was}, {Actor: "bot", Approved: true, Judged: true, Heads: h}}},
	} {
		c.Pulls, c.Agents = h, []string{"bot"}
		if got := c.Gate().Summary; got != want {
			t.Errorf("summary = %q, want %q", got, want)
		}
	}
}

func TestStatus(t *testing.T) {
	for _, tc := range []struct {
		mode, state string
		draft       bool
		want, says  string
	}{
		{GateEnforce, "approved", false, "success", "sum"},
		{GateEnforce, "approved", true, "pending", "Draft. sum"},
		{GateEnforce, "rejected", false, "failure", "sum"},
		{GateEnforce, "rejected", true, "failure", "sum"},
		{GateEnforce, "missing", false, "pending", "sum"},
		{GateEnforce, "outdated", false, "pending", "sum"},
		{GateEnforce, "needs_person", false, "pending", "sum"},
		{GateAdvisory, "rejected", true, "success", "Advisory: sum"},
		{GateAdvisory, "missing", false, "success", "Advisory: sum"},
	} {
		state, says := Status(tc.mode, model.ReviewGate{State: tc.state, Summary: "sum"}, tc.draft)
		if state != tc.want || says != tc.says {
			t.Errorf("Status(%s, %s, draft %v) = %s %q, want %s %q", tc.mode, tc.state, tc.draft, state, says, tc.want, tc.says)
		}
	}
	order := []string{"success", "pending", "failure"}
	for i, a := range order {
		for j, b := range order {
			if WorseStatus(a, b) != (i > j) {
				t.Errorf("WorseStatus(%s, %s) = %v", a, b, i <= j)
			}
		}
	}
}

func TestVoted(t *testing.T) {
	h := head("o/a", 1, "a1", "main")
	c := Change{Pulls: []model.ReviewHead{h}, Agents: []string{"bot"}, Verdicts: []Verdict{
		{Actor: "bot", Approved: true, Heads: []model.ReviewHead{h}},
		{Actor: "anna", Person: true, Heads: []model.ReviewHead{h}},
	}}
	if c.Voted("bot", false) {
		t.Error("an approval nobody checked the files of counts as a vote")
	}
	if !c.Voted("anna", true) || c.Voted("ben", true) {
		t.Error("Voted is wrong about a person")
	}
	c.Verdicts = []Verdict{{Actor: "ben", Approved: true, Person: true, Heads: []model.ReviewHead{h}},
		{Actor: "anna", Person: true, Heads: []model.ReviewHead{head("o/a", 1, "a2", "main")}}}
	if c.Voted("ben", true) {
		t.Error("an approval from before a request for changes counts as a vote")
	}
}

func TestSameHeads(t *testing.T) {
	a, b := head("o/a", 1, "a1", "main"), head("o/b", 2, "b1", "main")
	for name, tc := range map[string]struct {
		sent, pulls []model.ReviewHead
		want        bool
	}{
		"equal":       {[]model.ReviewHead{b, a}, []model.ReviewHead{a, b}, true},
		"missing one": {[]model.ReviewHead{a}, []model.ReviewHead{a, b}, false},
		"one extra":   {[]model.ReviewHead{a, b}, []model.ReviewHead{a}, false},
		"named twice": {[]model.ReviewHead{a, a}, []model.ReviewHead{a, b}, false},
		"none":        {nil, nil, false},
		"other head":  {[]model.ReviewHead{head("o/a", 1, "a2", "main")}, []model.ReviewHead{a}, false},
		"other base":  {[]model.ReviewHead{head("o/a", 1, "a1", "dev")}, []model.ReviewHead{a}, false},
	} {
		if got := SameHeads(tc.sent, tc.pulls); got != tc.want {
			t.Errorf("%s: SameHeads = %v, want %v", name, got, tc.want)
		}
	}
}

func TestStricterGate(t *testing.T) {
	for _, tc := range [][3]string{
		{"off", "advisory", "advisory"}, {"enforce", "advisory", "enforce"}, {"", "", "off"}, {"nonsense", "advisory", "advisory"},
	} {
		if got := StricterGate(tc[0], tc[1]); got != tc[2] {
			t.Errorf("StricterGate(%q, %q) = %q, want %q", tc[0], tc[1], got, tc[2])
		}
	}
}

func TestStatusDescription(t *testing.T) {
	if got := StatusDescription("a\nb  c"); got != "a b c" {
		t.Errorf("got %q", got)
	}
	got := StatusDescription(strings.Repeat("ø", 200))
	if n := utf8.RuneCountInString(got); n != 140 || !utf8.ValidString(got) || !strings.HasSuffix(got, "…") {
		t.Errorf("got %d characters: %q", n, got)
	}
}

func TestNeedsPersonFor(t *testing.T) {
	for p, want := range map[string][]string{
		"README.md":                                   nil,
		"internal/store/tasks.go":                     nil,
		"docs/authoring.md":                           nil,
		"internal/model/author.go":                    nil,
		"deploy/base/migrations/NEW-x.up.sql":         {reasonMigration},
		"db/migrations/1.sql":                         {reasonMigration},
		"internal/api/authz.go":                       {reasonAccess},
		"internal/api/router.go":                      {reasonAccess},
		"internal/githubauth/merge.go":                {reasonAccess},
		"internal/api/oidc.go":                        {reasonAccess},
		"internal/api/tasktoken.go":                   {reasonAccess},
		"internal/secretbox/box.go":                   {reasonAccess},
		"pkg/Crypto.go":                               {reasonAccess},
		"internal/api/sessions.go":                    {reasonAccess},
		"docs/authorization.md":                       {reasonAccess},
		"deploy/base/kustomization.yaml":              {reasonDeploy},
		".github/workflows/ci.yml":                    {reasonDeploy},
		"Dockerfile.server":                           {reasonDeploy},
		"cmd/x/Dockerfile":                            {reasonDeploy},
		"docker-compose.yml":                          {reasonDeploy},
		".goreleaser.yaml":                            {reasonDeploy},
		"internal/reviewer/run.go":                    {reasonGate},
		"internal/review/gate.go":                     {reasonGate},
		"internal/store/reviewgate.go":                {reasonGate},
		"internal/store/mergestatus.go":               {reasonGate},
		"internal/api/reviews.go":                     {reasonGate},
		"internal/hooks/github.go":                    {reasonGate},
		"internal/api/../../deploy/base/x.yaml":       {reasonDeploy},
		"web/reviewer.ts":                             nil,
		"docs/review.md":                              nil,
		"internal/cmd/reviewserve.go":                 {reasonGate},
		"internal/store/projectsettings.go":           {reasonGate},
		"deploy/overlays/prod/oidc-secret.sealed.yml": {reasonAccess, reasonDeploy},
	} {
		slices.Sort(want)
		if got := NeedsPersonFor([]ChangedFile{{Path: p}}, false); !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", p, got, want)
		}
	}
	// A renamed file counts under both names.
	if got := NeedsPersonFor([]ChangedFile{{Path: "old/x.sql", Previous: "db/migrations/x.sql"}}, false); !slices.Equal(got, []string{reasonMigration}) {
		t.Errorf("renamed: %q", got)
	}
	got := NeedsPersonFor([]ChangedFile{{Path: "a.go"}, {Path: "deploy/a"}, {Path: "deploy/b"}}, true)
	if !slices.Equal(got, []string{reasonDeploy, reasonTruncated}) {
		t.Errorf("truncated: %q", got)
	}
}

// TestRejections: only the verdicts that make the gate say rejected are named, the
// last of each reviewer.
func TestRejections(t *testing.T) {
	now, old := head("o/a", 1, "a2", "main"), head("o/a", 1, "a1", "main")
	v := func(review int64, who string, approved bool, h model.ReviewHead) Verdict {
		return Verdict{Actor: who, Person: who != "bot", Judged: true, Approved: approved, Heads: []model.ReviewHead{h}, Review: review}
	}
	for name, tc := range map[string]struct {
		verdicts []Verdict
		want     []int64
	}{
		"none":                           {nil, nil},
		"the agent":                      {[]Verdict{v(1, "bot", false, now)}, []int64{1}},
		"the agent, before a push":       {[]Verdict{v(1, "bot", false, old)}, nil},
		"the agent changed its mind":     {[]Verdict{v(1, "bot", false, now), v(2, "bot", true, now)}, nil},
		"the agent, overruled":           {[]Verdict{v(1, "bot", false, now), v(2, "anna", true, now)}, nil},
		"people, by their last verdict":  {[]Verdict{v(1, "anna", false, now), v(2, "ben", false, now), v(3, "anna", false, now)}, []int64{2, 3}},
		"a person and the agent":         {[]Verdict{v(1, "bot", false, now), v(2, "anna", false, now)}, []int64{2, 1}},
		"a person, and another approves": {[]Verdict{v(1, "anna", false, now), v(2, "ben", true, now), v(3, "bot", false, now)}, []int64{1}},
	} {
		c := Change{Pulls: []model.ReviewHead{now}, Agents: []string{"bot"}, Verdicts: tc.verdicts}
		var got []int64
		for _, r := range c.Rejections() {
			got = append(got, r.Review)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
		if rejected := c.Gate().State == "rejected"; rejected != (len(tc.want) > 0) {
			t.Errorf("%s: rejected = %v, and %d rejections", name, rejected, len(tc.want))
		}
	}
}

func TestRow(t *testing.T) {
	at := func(shas ...string) (out []model.ReviewHead) {
		for i, sha := range shas {
			out = append(out, head("o/a", int64(i+1), sha, "main"))
		}
		return out
	}
	no := func(who, sha string) Verdict { return Verdict{Actor: who, Heads: at(sha)} }
	yes := func(who, sha string) Verdict { return Verdict{Actor: who, Heads: at(sha), Approved: true} }
	person := func(v Verdict) Verdict { v.Person = true; return v }
	for name, tc := range map[string]struct {
		verdicts []Verdict
		by       string
		times    int
	}{
		"nobody":                     {},
		"at each commit":             {[]Verdict{no("bot", "1"), no("bot", "2"), no("bot", "3")}, "bot", 3},
		"twice at one commit":        {[]Verdict{no("bot", "1"), no("bot", "1"), no("bot", "2")}, "bot", 2},
		"since it approved":          {[]Verdict{no("bot", "1"), no("bot", "2"), yes("bot", "3"), no("bot", "4")}, "bot", 1},
		"since a person approved":    {[]Verdict{no("bot", "1"), person(yes("anna", "1")), no("bot", "1")}, "bot", 1},
		"since a person asked":       {[]Verdict{no("bot", "1"), no("bot", "2"), person(no("anna", "2"))}, "", 0},
		"the one who does it longer": {[]Verdict{no("too", "1"), no("bot", "1"), yes("bot", "2"), no("too", "2"), no("bot", "3")}, "too", 2},
		"another agent":              {[]Verdict{no("other", "1"), no("other", "2")}, "", 0},
	} {
		t.Run(name, func(t *testing.T) {
			if by, times := (Change{Agents: []string{"bot", "too"}, Verdicts: tc.verdicts}).Row(); by != tc.by || times != tc.times {
				t.Errorf("Row() = %q, %d, want %q, %d", by, times, tc.by, tc.times)
			}
		})
	}
}
