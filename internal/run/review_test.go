package run

import (
	"go/parser"
	"go/token"
	"strings"
	"testing"
)

func file(path string, lines ...string) DiffFile {
	f := DiffFile{Path: path, Status: "M"}
	for _, l := range lines {
		switch l[0] {
		case '+':
			f.Added = append(f.Added, l[1:])
		case '-':
			f.Removed = append(f.Removed, l[1:])
		}
	}
	return whole(f)
}

func with(f DiffFile, status, old string) DiffFile {
	f.Status, f.OldPath = status, old
	return f
}

func binary(f DiffFile) DiffFile {
	f.Binary = true
	return f
}

func mode(f DiffFile, m string) DiffFile {
	f.Mode = m
	return f
}

// reference is a generated file where agents are told things.
const reference = "plugins/claude/lode/skills/worklode/references/commands.md"

func TestReviewReason(t *testing.T) {
	code := file("internal/orders/orders.go", "-	return 3", "+	return 4")
	tests := []struct {
		name  string
		files []DiffFile
		want  string // part of the reason; empty when the run may merge
	}{
		// May merge.
		{"code and its test", []DiffFile{code, file("internal/orders/orders_test.go", "+func TestTotals(t *testing.T) {", "+	t.Fatal(1)", "+}")}, ""},
		{"documentation", []DiffFile{file("docs/orders.md", "-Old words.", "+New words, about `DROP TABLE` and passwords.")}, ""},
		{"a new test file with a build tag", []DiffFile{with(file("internal/orders/new_test.go", "+//go:build linux", "+func TestNew(t *testing.T) {}"), "A", "")}, ""},
		{"a new wire field", []DiffFile{file("internal/model/order.go", "+	Total int `json:\"total\"`")}, ""},
		{"a wire field that only moved in its file", []DiffFile{file("internal/model/order.go", "-	Total int `json:\"total\"`", "+	Total int `json:\"total,omitempty\"`")}, ""},
		{"a new command and flag", []DiffFile{file("internal/cmd/order.go", "+		Use: \"order\",", "+	c.Flags().StringVar(&x, \"since\", \"\", \"\")")}, ""},
		{"a flag's help text, where no agent reads it", []DiffFile{file("internal/shop/order.go", "-	c.Flags().StringVar(&x, \"since\", \"\", \"old\")", "+	c.Flags().StringVar(&x, \"since\", \"\", \"new\")")}, ""},
		{"a test that moved to another file", []DiffFile{file("a/a_test.go", "-func TestA(t *testing.T) {", "-	t.Fatal(1)", "+	t.Fatal(2)"), file("a/b_test.go", "+func TestA(t *testing.T) {")}, ""},
		{"a picture", []DiffFile{file("docs/orders.png")}, ""},
		{"a picture git calls binary", []DiffFile{binary(with(file("docs/orders.png"), "A", ""))}, ""},
		{"generated code that git hides", []DiffFile{file("internal/ui/order.templ", "+<p>"), binary(file("internal/ui/order_templ.go"))}, ""},
		{"new generated code", []DiffFile{with(file("internal/ui/order.templ", "+<p>"), "A", ""), binary(with(file("internal/ui/order_templ.go"), "A", ""))}, ""},
		{"generated code whose source is gone too", []DiffFile{with(file("internal/ui/order.templ", "-<p>"), "D", ""), binary(with(file("internal/ui/order_templ.go"), "D", ""))}, ""},
		{"generated types that git hides", []DiffFile{code, binary(file("web/app/src/api/schema.d.ts"))}, ""},
		{"an empty new file", []DiffFile{code, with(file("internal/orders/doc.go"), "A", "")}, ""},
		{"a renamed file without a change", []DiffFile{with(file("internal/orders/b.go"), "R", "internal/orders/a.go")}, ""},
		{"a comment about truncating", []DiffFile{file("internal/cli/table.go", "+// truncate long names")}, ""},

		// Where it is.
		{"the reference that is made from the commands", []DiffFile{code, file(reference, "+- `shop order list` — List orders")}, "agents"},
		{"the reference and a skill", []DiffFile{file(reference, "+x"), file("plugins/claude/lode/skills/worklode/SKILL.md", "+x")}, "agents"},
		{"the reference and another one", []DiffFile{file(reference, "+x"), file("plugins/claude/lode/skills/worklode/references/webhooks.md", "+x")}, "agents"},
		{"the reference is deleted", []DiffFile{with(file(reference, "-x"), "D", "")}, "agents"},
		{"the reference is moved", []DiffFile{with(file("docs/commands.md", "+x"), "R", reference)}, "agents"},
		{"the reference, and git hides how", []DiffFile{file(reference)}, "agents"},
		{"generated sign-in code", []DiffFile{file("internal/ui/login_templ.go", "+x")}, "sign-in"},
		{"nothing", nil, "no files"},
		{"a migration", []DiffFile{code, file("deploy/base/migrations/0150_x.up.sql", "+ALTER TABLE x ADD y int;")}, "migration"},
		{"a migration in another repository", []DiffFile{file("db/migrate/20260101_x.rb", "+x")}, "migration"},
		{"CI", []DiffFile{file(".github/workflows/ci.yml", "+x")}, "CI"},
		{"deploy", []DiffFile{file("deploy/base/server.yaml", "+x")}, "deploy"},
		{"release", []DiffFile{file(".goreleaser.yaml", "+x")}, "release"},
		{"an image", []DiffFile{file("services/api/Dockerfile", "+x")}, "image"},
		{"a script", []DiffFile{file("scripts/check.sh", "+x")}, "scripts"},
		{"the Makefile", []DiffFile{file("Makefile", "+x")}, "scripts"},
		{"a linter's settings", []DiffFile{file(".golangci.yml", "+x")}, "check"},
		{"a dependency", []DiffFile{file("go.mod", "+x")}, "dependencies"},
		{"agent instructions", []DiffFile{file("internal/cmd/CLAUDE.md", "+x")}, "agents"},
		{"a skill", []DiffFile{file("plugins/claude/lode/skills/x/SKILL.md", "+x")}, "agents"},
		{"these rules", []DiffFile{file("internal/run/review.go", "+x")}, "unattended"},
		{"route guards", []DiffFile{file("internal/api/router.go", "+x")}, "which requests"},
		{"permissions", []DiffFile{file("internal/api/authz.go", "+x")}, "sign-in"},
		{"sign-in", []DiffFile{file("internal/api/login.go", "+x")}, "sign-in"},
		{"tokens", []DiffFile{file("internal/tokencrypt/aead.go", "+x")}, "sign-in"},
		{"secrets", []DiffFile{file("internal/secrets/store.go", "+x")}, "sign-in"},
		{"an environment file", []DiffFile{file("app/.env.production", "+x")}, "sign-in"},
		{"the public site", []DiffFile{file("www/index.html", "+x")}, "public"},
		{"a file moved out of a listed place", []DiffFile{with(file("internal/misc/x.go", "+x"), "R", ".github/x.go")}, "CI"},
		{"a listed file that is deleted", []DiffFile{with(file("internal/api/authz_test.go", "-x"), "D", "")}, "sign-in"},
		{"a listed path in capitals", []DiffFile{file("Deploy/Base/Migrations/1.UP.SQL", "+x")}, "migration"},

		// What it takes away.
		{"a deleted test file", []DiffFile{with(file("a/a_test.go", "-x"), "D", "")}, "deletes the test file"},
		{"a deleted test", []DiffFile{file("a/a_test.go", "-func TestA(t *testing.T) {}")}, "TestA"},
		{"a renamed test", []DiffFile{file("a/a_test.go", "-func TestA(t *testing.T) {}", "+func testA(t *testing.T) {}")}, "TestA"},
		{"a skipped test", []DiffFile{file("a/a_test.go", "+	t.Skip(\"later\")")}, "skips"},
		{"a test behind a build tag", []DiffFile{file("a/a_test.go", "+//go:build never")}, "skips"},
		{"a focused test", []DiffFile{file("web/a.test.ts", "+  it.only('adds', () => {")}, "skips"},
		{"fewer assertions", []DiffFile{file("a/a_test.go", "-	t.Errorf(\"x\")", "+	_ = x")}, "assertions"},
		{"a test file that is one no longer", []DiffFile{with(file("a/a.go.txt", "+x"), "R", "a/a_test.go")}, "no longer counts"},
		{"a silenced linter", []DiffFile{file("a/a.go", "+	x() //nolint:errcheck")}, "switches a check off"},
		{"a removed route", []DiffFile{file("internal/api/orders.go", "-	mux.HandleFunc(\"GET /api/v1/orders\", s.list)")}, "route GET /api/v1/orders"},
		{"a renamed route", []DiffFile{file("server/app.js", "-app.get('/orders', list)", "+app.get('/order', list)")}, "route /orders"},
		{"a removed command", []DiffFile{with(file("internal/cmd/order.go", "-		Use:   \"order <id>\","), "D", "")}, "command order"},
		{"a renamed command", []DiffFile{file("internal/cmd/order.go", "-		Use:   \"order <id>\",", "+		Use:   \"orders <id>\",")}, "command order"},
		{"a dropped alias", []DiffFile{file("internal/cmd/order.go", "-	Aliases: []string{\"o\", \"ord\"},", "+	Aliases: []string{\"o\"},")}, "alias ord"},
		{"a renamed flag", []DiffFile{file("internal/cmd/order.go", "-	c.Flags().StringVar(&x, \"since\", \"\", \"\")", "+	c.Flags().StringVar(&x, \"after\", \"\", \"\")")}, "flag --since"},
		{"a renamed wire field", []DiffFile{file("internal/model/order.go", "-	Total int `json:\"total\"`", "+	Total int `json:\"sum\"`")}, "wire field total"},
		{"a wire field of another type", []DiffFile{file("internal/model/order.go", "-	Total int `json:\"total\"`", "+	Total string `json:\"total\"`")}, "type of the wire field"},
		{"a wire field that another file keeps", []DiffFile{file("internal/model/order.go", "-	ID int `json:\"id\"`"), file("internal/model/item.go", "+	ID int `json:\"id\"`")}, "wire field id"},
		{"a header with a token", []DiffFile{file("internal/api/send.go", "+	r.Header.Set(\"Authorization\", v)")}, "credentials"},
		{"TLS without a check", []DiffFile{file("internal/api/send.go", "+	c := &tls.Config{InsecureSkipVerify: true}")}, "credentials"},
		{"code that stores data, without a sign of it", []DiffFile{file("internal/store/orders.go", "-	return 3", "+	return 4")}, "stored data is read or written"},
		{"only a comment in code that stores data", []DiffFile{file("internal/store/orders.go", "-	// Three.", "+	// Four.")}, ""},
		{"a test of code that stores data", []DiffFile{file("internal/store/orders_test.go", "+	t.Fatal(1)")}, ""},
		{"SQL that empties a table", []DiffFile{file("internal/orders/orders.go", "+	_, err := db.Exec(`DELETE FROM orders`)")}, "stored data"},
		{"SQL that drops a column", []DiffFile{file("internal/orders/orders.go", "+	q := \"alter table orders drop column total\"")}, "stored data"},
		{"a binary file", []DiffFile{file("internal/orders/data.bin")}, "cannot be read"},
		{"a new file with a zero byte", []DiffFile{binary(with(file("web/app/src/orders.ts"), "A", ""))}, "cannot be read"},
		{"a binary file that moved and changed", []DiffFile{binary(with(file("web/app/src/b.dat"), "R", "web/app/src/a.dat"))}, "cannot be read"},
		{"a drawing that is no text", []DiffFile{binary(with(file("docs/orders.svg"), "A", ""))}, "cannot be read"},
		{"an object file the build takes in by itself", []DiffFile{binary(with(file("internal/orders/x.syso"), "A", ""))}, "native"},
		{"assembly", []DiffFile{with(file("internal/orders/x_amd64.s", "+	SYSCALL"), "A", "")}, "native"},
		{"a file that becomes a program", []DiffFile{code, mode(file("docs/orders.txt"), "100755")}, "run as a program"},
		{"a new link", []DiffFile{mode(with(file("docs/orders.txt", "+../../../etc/passwd"), "A", ""), "120000")}, "link"},
		{"another repository inside this one", []DiffFile{mode(with(file("internal/x", "+Subproject commit 1"), "A", ""), "160000")}, "another repository"},
		{"a mode nobody knows", []DiffFile{mode(code, "104755")}, "104755"},

		// Generated files are the exact ones a check compares.
		{"new code under a generated name", []DiffFile{binary(with(file("internal/api/evil_templ.go"), "A", ""))}, "cannot be read"},
		{"generated code without its source", []DiffFile{code, binary(file("internal/ui/order_templ.go"))}, "cannot be read"},
		{"generated code that stays when its source goes", []DiffFile{with(file("internal/ui/order.templ", "-<p>"), "D", ""), binary(file("internal/ui/order_templ.go"))}, "cannot be read"},
		{"a generated name in a place no check compares", []DiffFile{file("internal/store/promote.templ", "+<p>"), file("internal/store/promote_templ.go", "+	tx.Exec(q)")}, "stored data"},
		{"generated types in a place no check compares", []DiffFile{binary(file("web/site/schema.d.ts"))}, "cannot be read"},

		// The files that hold these rules up.
		{"what a run may do on the server", []DiffFile{file("internal/api/tasks.go", "+	if false && notInRun() {")}, "unattended"},
		{"where an agent may connect", []DiffFile{file("internal/cmd/runserve.go", "+x")}, "unattended"},
		{"the report of a run", []DiffFile{file("internal/cli/runs.go", "+x")}, "unattended"},
		{"the limits of a run", []DiffFile{file("internal/model/run.go", "+x")}, "unattended"},
		{"how git is run", []DiffFile{file("internal/gitexec/gitexec.go", "+x")}, "unattended"},
		{"who may send a webhook", []DiffFile{file("internal/hooks/github.go", "+x")}, "which requests"},
		{"the rights of the GitHub App", []DiffFile{file("internal/githubauth/app.go", "+x")}, "sign-in"},
		{"sign-in code that only its folder names", []DiffFile{file("internal/oidc/discovery.go", "+	// x")}, "sign-in"},
		{"a folder for OAuth", []DiffFile{file("pkg/oauth2/flow.go", "+	// x")}, "sign-in"},
		{"a folder for SAML", []DiffFile{file("pkg/samlsp/parse.go", "+	// x")}, "sign-in"},
		{"a folder for signing in", []DiffFile{file("web/app/src/login/Form.tsx", "+	// x")}, "sign-in"},
		{"a folder for authorization", []DiffFile{file("pkg/authorization/policy.go", "+	// x")}, "sign-in"},
		{"a folder for permissions", []DiffFile{file("pkg/permissions/table.go", "+	// x")}, "sign-in"},
		{"a folder for sessions", []DiffFile{file("pkg/session/store.go", "+	// x")}, "sign-in"},
		{"a folder for authors", []DiffFile{file("pkg/authors/list.go", "+	x()")}, ""},
		{"records of a study", []DiffFile{file("docs/research/rules/conflicts.jsonl", `+{"a": 1}`), file("docs/research/classes.tsv", "+a	b")}, ""},
		{"a program beside such records", []DiffFile{file("docs/research/rules/count.py", "+x = 1")}, "cannot tell"},
		{"records in another folder of documents", []DiffFile{file("docs/published/data.jsonl", `+{"a": 1}`)}, "cannot tell"},
		{"records beside code", []DiffFile{file("internal/orders/seed.tsv", "+a	b")}, "cannot tell"},
		// Its links open rules to an agent and make merges wait.
		{"the review gate on the server", []DiffFile{file("internal/api/gate.go", "+x")}, "review"},
		{"the list that /follow-up takes its work from", []DiffFile{file("docs/follow-ups.md", "+x")}, "agents"},
		{"the review gate in CI", []DiffFile{file("cmd/lode-gate-check/main.go", "+x")}, "review"},
		{"who approves", []DiffFile{file("internal/api/approvalflows/solo.json", "+x")}, "review"},
		{"what asks for a review", []DiffFile{file("internal/watcher/doclifecycle.go", "+x")}, "review"},
		{"what blocks an approval", []DiffFile{file("internal/review/rules.go", "+x")}, "review"},
		{"where a comment stands", []DiffFile{file("internal/review/anchor.go", "+	x()")}, "review gate"},
		{"what a review takes in", []DiffFile{file("internal/review/critjson/ingest.go", "+	x()")}, "review gate"},
		{"a test of the reviewer", []DiffFile{file("internal/review/anchor_test.go", "+	x()")}, "review gate"},
		{"what the gate posts and lands", []DiffFile{file("internal/api/reviewgateland.go", "+	x()")}, "review gate"},
		{"how GitHub is told to merge", []DiffFile{file("internal/githubauth/merge.go", "+	x()")}, "review gate"},
		{"which rules of GitHub the gate reads", []DiffFile{file("internal/githubauth/rules.go", "+	x()")}, "sign-in"},
		{"the button that merges", []DiffFile{file("internal/api/progressmerge.go", "+	x()")}, "review gate"},
		{"who turns the gate on", []DiffFile{file("internal/cli/projectsettings.go", "+	x()")}, "review gate"},
		{"what the gate knows of a pull request", []DiffFile{file("internal/reconcile/poll.go", "+	x()")}, "review gate"},
		{"the reviewer agent", []DiffFile{file("internal/reviewer/agent.go", "+	x()")}, "review gate"},
		{"a verdict through MCP", []DiffFile{file("internal/mcp/review.go", "+	x()")}, "review gate"},
		{"a verdict from the command line", []DiffFile{file("internal/cmd/approval.go", "+	x()")}, "review gate"},
		{"the page with the verdict", []DiffFile{file("internal/ui/approvals.templ", "+<p>")}, "review gate"},
		{"who reviews a document", []DiffFile{file("internal/cmd/docreviewers.go", "+	x()")}, "review gate"},
		{"what applies migrations", []DiffFile{file("internal/migrateapp/migrateapp.go", "+	x()")}, "migration"},
		{"what deletes old events", []DiffFile{file("internal/api/eventretention.go", "+	x()")}, "stored data"},
		{"where files are stored", []DiffFile{file("internal/blobstore/s3.go", "+	x()")}, "stored data"},
		{"what a run's agent may read", []DiffFile{file("internal/api/runreads.go", "+	x()")}, "unattended"},
		{"a run's check in another file", []DiffFile{file("internal/api/docs.go", "-	if subjectFrom(r).inRun() {")}, "permissions"},
		{"a permission check in another file", []DiffFile{file("internal/api/docs.go", "-	if d := Decide(Request{Subject: sub}); !d.Allowed {")}, "permissions"},
		{"another permission for a write", []DiffFile{file("internal/api/bodylocks.go", "-	perm := permDocWrite", "+	perm := permDocRead")}, "permissions"},
		{"who counts as an admin", []DiffFile{file("internal/api/bodylocks.go", "-	return sub.HasRole(RoleAdmin)")}, "permissions"},
		{"a refusal that goes away", []DiffFile{file("internal/mcp/server.go", "-	http.Error(w, \"no\", http.StatusUnauthorized)")}, "permissions"},
		{"words like those", []DiffFile{file("internal/orders/a.go", "+	permanent, role := decide(request), inRunning()")}, ""},
		{"which programs may sign a user in", []DiffFile{file("internal/api/mcpclients.go", "+	x()")}, "sign-in"},
		{"the page that asks a user to let a program in", []DiffFile{file("internal/ui/consent.templ", "+<p>")}, "sign-in"},
		{"the handles that the server signs", []DiffFile{file("internal/mcp/handle.go", "+	x()")}, "sign-in"},
		{"the command that makes tokens", []DiffFile{file("internal/cmd/admin.go", "+	x()")}, "sign-in"},
		{"the pages that the app answers", []DiffFile{file("internal/api/spa_routes.go", "+	\"/x\",")}, "which requests"},
		{"which skills an agent gets", []DiffFile{file("internal/api/skills.go", "+	x()")}, "agents"},
		{"whose token an MCP tool uses", []DiffFile{file("internal/mcp/client.go", "+x")}, "which requests"},
		{"one more MCP tool", []DiffFile{file("internal/mcp/server.go", "+	s.addMoreTools()")}, ""},
		{"what an agent's hooks do", []DiffFile{file("internal/hookrun/hookrun.go", "+x")}, "agents"},
		{"an agent's settings", []DiffFile{file("internal/harness/claudecode.go", "+x")}, "agents"},
		{"a test that enforces a rule", []DiffFile{file("filerule_test.go", "+	\"internal/api/huge.go\": true,")}, "check"},
		{"a test of what a binary may import", []DiffFile{file("internal/disttest/deps_test.go", "+x")}, "check"},
		{"the test of the rule command", []DiffFile{file("internal/cmd/rule_test.go", "+	t.Fatal(1)")}, ""},
		{"a shell script anywhere", []DiffFile{file("cc-init.sh", "+x")}, "scripts"},
		{"how git reads a folder", []DiffFile{file("internal/cli/.gitattributes", "+*.go binary")}, "git treats"},
		{"a submodule list in a folder", []DiffFile{file("web/.gitmodules", "+x")}, "git treats"},
		{"a deleted file nobody read", []DiffFile{with(file("internal/orders/data.bin"), "D", "")}, "not known"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ReviewReason(Diff{Files: tt.files})
			if tt.want == "" && got != "" {
				t.Fatalf("a person is asked for nothing: %s", got)
			}
			if tt.want != "" && !strings.Contains(got, tt.want) {
				t.Fatalf("reason = %q, want %q in it", got, tt.want)
			}
			if got != "" && (strings.Contains(got, "\n") || !strings.HasSuffix(got, ".")) {
				t.Errorf("reason %q is not one sentence", got)
			}
		})
	}
}

// Another repository brings its own list.
func TestPolicyOfAnotherRepository(t *testing.T) {
	p := Policy{Paths: []PathRule{{"the price list", []string{"prices/**"}}}, Tests: []string{"spec/**"}}
	if got := p.ReviewReason(diffOf("prices/2026.csv")); !strings.Contains(got, "the price list: prices/2026.csv") {
		t.Errorf("reason = %q", got)
	}
	d := Diff{Files: []DiffFile{file("deploy/a.go", "+x")}}
	if got := p.ReviewReason(d); got != "" {
		t.Errorf("a path that is not on its list gives %q", got)
	}
}

// A mistake in the rules sends the change to a person.
func TestReviewReasonSurvivesAPanic(t *testing.T) {
	if got, want := orAPerson(func() string { panic("no\nsuch thing") }), "The rules failed on it, so they cannot say what it does: no such thing."; got != want {
		t.Errorf("reason = %q, want %q", got, want)
	}
}

func TestGlob(t *testing.T) {
	for _, tt := range []struct {
		glob, name string
		want       bool
	}{
		{"**/a.go", "a.go", true},
		{"**/a.go", "x/y/a.go", true},
		{"**/a.go", "x/ba.go", false},
		{"deploy/**", "deploy/x/y", true},
		{"deploy/**", "x/deploy/y", false},
		{"**/auth/**", "x/auth/y.go", true},
		{"**/auth/**", "x/author/y.go", false},
		{"*.go", "x/a.go", false},
		{"a.b", "axb", false},
	} {
		if got := matchAny([]string{tt.glob}, tt.name); got != tt.want {
			t.Errorf("%s on %s = %v", tt.glob, tt.name, got)
		}
	}
}

func FuzzReviewReason(f *testing.F) {
	f.Add("internal/orders/a.go", "", "M", "x := `json:\"a\"`", "Use: \"a\"", "package x\n", "package x\n\nvar a = `\n`\n", true)
	f.Add("a_test.go", "b.go", "R", "func TestA(t *testing.T) {", "t.Skip()", "package x\n", "package x\n/*\n// */import \"os/exec\"\nvar c = exec.\n\tCmd{}\n", true)
	f.Add("\xff\n", "**/", "", "TRUNCATE x", "Aliases: []string{,}", "\x00", "", false)
	f.Add("a.tsx", "", "M", "x", "", "a[b", "import /*\n*/ (x[\"y\"])", true)
	f.Add("a.go", "", "A", "", "", "", "package x\n\nconst a = a + `\r\n`\n\nvar b = \"x\" + a + os.Getenv(a)\n", true)
	f.Fuzz(func(t *testing.T, path, old, status, added, removed, was, is string, read bool) {
		d := Diff{Files: []DiffFile{{Path: path, OldPath: old, Status: status, Added: []string{added}, Removed: []string{removed}, Old: was, New: is, Whole: read}}}
		p := DefaultPolicy()
		got := p.reviewReason(d) // where a mistake in the rules shows
		if strings.Contains(got, "\n") || len(got) > 700 {
			t.Fatalf("reason %q is not one sentence", got)
		}
		if isGo(path) && got == "" && status != "D" {
			if _, err := parser.ParseFile(token.NewFileSet(), "", is, 0); is != "" && err != nil {
				t.Fatalf("a file that does not parse went unseen: %v", err)
			}
			if !read {
				t.Fatal("a file that nobody read went unseen")
			}
		}
		// A listed file next to it always needs a person.
		d.Files = append(d.Files, DiffFile{Path: "deploy/base/x.yaml", Status: "M", Added: []string{"x"}})
		if p.reviewReason(d) == "" {
			t.Fatal("a deploy file next to it went unseen")
		}
	})
}
