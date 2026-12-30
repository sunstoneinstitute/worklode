package run

import (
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
	return f
}

func with(f DiffFile, status, old string) DiffFile {
	f.Status, f.OldPath = status, old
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
		{"a flag's help text", []DiffFile{file("internal/cmd/order.go", "-	c.Flags().StringVar(&x, \"since\", \"\", \"old\")", "+	c.Flags().StringVar(&x, \"since\", \"\", \"new\")")}, ""},
		{"a test that moved to another file", []DiffFile{file("a/a_test.go", "-func TestA(t *testing.T) {", "-	t.Fatal(1)", "+	t.Fatal(2)"), file("a/b_test.go", "+func TestA(t *testing.T) {")}, ""},
		{"a picture", []DiffFile{file("docs/orders.png")}, ""},
		{"generated code that git hides", []DiffFile{file("internal/ui/order.templ", "+<p>"), file("internal/ui/order_templ.go")}, ""},
		{"a renamed file without a change", []DiffFile{with(file("internal/orders/b.go"), "R", "internal/orders/a.go")}, ""},
		{"a comment about truncating", []DiffFile{file("internal/cli/table.go", "+// truncate long names")}, ""},

		{"a new command, and the reference made from it", []DiffFile{code, file(reference, "+- `shop order list` — List orders", "-  Flags: --all", "+  Flags: --all, --since")}, ""},
		{"a command's words in the reference", []DiffFile{code, file(reference, "-- `shop order add` — Add an order", "+- `shop order add` — Add one order")}, ""},

		// Where it is.
		{"the reference loses a command", []DiffFile{code, file(reference, "-- `shop order add` — Add an order", "+- `shop order new` — Add an order")}, "command shop order add"},
		{"the reference loses a flag", []DiffFile{code, file(reference, "-  Flags: --all, --since", "+  Flags: --since")}, "flag --all"},
		{"the reference loses a flag that another command keeps", []DiffFile{code, file(reference, "-  Flags: --all", "-  Flags: --all, --since", "+  Flags: --all, --since")}, "flag --all"},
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
		{"a deleted test", []DiffFile{file("a/a_test.go", "-func TestA(t *testing.T) {")}, "TestA"},
		{"a renamed test", []DiffFile{file("a/a_test.go", "-func TestA(t *testing.T) {", "+func testA(t *testing.T) {")}, "TestA"},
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
	f.Add("internal/orders/a.go", "", "M", "x := `json:\"a\"`", "Use: \"a\"")
	f.Add("a_test.go", "b.go", "R", "func TestA(t *testing.T) {", "t.Skip()")
	f.Add("\xff\n", "**/", "", "TRUNCATE x", "Aliases: []string{,}")
	f.Fuzz(func(t *testing.T, path, old, status, added, removed string) {
		d := Diff{Files: []DiffFile{{Path: path, OldPath: old, Status: status, Added: []string{added}, Removed: []string{removed}}}}
		got := ReviewReason(d)
		if strings.Contains(got, "\n") || len(got) > 700 {
			t.Fatalf("reason %q is not one sentence", got)
		}
		// A listed file next to it always needs a person.
		d.Files = append(d.Files, DiffFile{Path: "deploy/base/x.yaml", Status: "M", Added: []string{"x"}})
		if ReviewReason(d) == "" {
			t.Fatal("a deploy file next to it went unseen")
		}
	})
}
