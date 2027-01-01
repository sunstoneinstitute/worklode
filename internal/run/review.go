package run

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// Policy says which changes a run leaves to a person (WL-REQ-1325). It is
// data, so a repository can bring its own; DefaultPolicy fits most.
type Policy struct {
	// Paths are checked in order, and the first match gives the reason.
	Paths []PathRule
	// Tests are the files that check the rest. A change may add to them, and
	// may not take away from them without a person. The rules about stored data
	// and sign-in leave them out, so list only names that the test program
	// itself goes by, and no folder: other code may import a folder.
	Tests []string
	// TestData is what tests need besides. It is protected like Tests, and no
	// rule leaves it out.
	TestData []string
	// Storage is the code that keeps data. All of it counts as deciding how
	// stored data is read or written, since a changed value or a call to the
	// store's own functions does not show that by itself.
	Storage []string
	// Generated files may change without being readable, because a required
	// check makes them again and compares. List exactly what it compares, and
	// nothing that agents read: what is made from an unread text is unread too.
	Generated []string
	// Records are files of data beside documents. Nothing builds, runs or
	// publishes anything from them, so their kind needs no rule that reads it.
	Records []string
	// Starters are the packages, by their import paths, whose functions take a
	// program or its arguments from their caller. Code that uses one goes to a
	// person whenever it changes, since the change may decide what is started.
	Starters []string
	// Harmless are the libraries that a file may begin to use without a person,
	// as Go import paths, and as npm: and the name of a package. The standard
	// library is judged by the rule itself.
	Harmless []string
	// Told are the Go files whose help texts and descriptions agents read.
	Told []string
	// ReadsMayMerge lets a change to how stored data is read merge without a
	// person. A change to how it is written never does.
	ReadsMayMerge bool
}

// PathRule sends a change to a person because of where it is.
type PathRule struct {
	Reason string // what the file is, as it follows "It changes"
	// Globs match a whole path without regard to case: * stays inside one
	// folder, ** crosses folders.
	Globs []string
}

// DefaultPolicy is the list of WL-REQ-1325 as paths. It errs on the side of a
// person: a file that only might sign people in or ship a release is listed.
func DefaultPolicy() Policy {
	return Policy{
		Paths: []PathRule{
			{"a database migration or stored data", []string{
				"**/migrations/**", "**/migration/**", "**/migrate/**", "**/alembic/**", "**/*.sql", "**/*.prisma", "**/seeds/**",
				// What applies the migrations, and what deletes stored data by itself.
				"internal/migrateapp/**", "cmd/lode-migrate/**", "internal/api/blobgc*", "internal/api/eventretention*"}},
			{"the CI settings", []string{
				".github/**", ".gitlab/**", ".gitlab-ci*", ".circleci/**", ".buildkite/**", "**/jenkinsfile*", "azure-pipelines*",
				".pre-commit-config.y*ml", ".husky/**", "**/codeowners"}},
			{"the rules an unattended run follows", []string{
				"internal/run/**", "internal/runner/**", "internal/api/run*", "internal/cli/run*", "internal/cmd/run*", "internal/mcp/run*",
				"internal/model/run*", "internal/ui/run*", "internal/api/tasks.go", "internal/worktree/**",
				// The runner runs git with it, outside every sandbox.
				"internal/gitexec/**"}},
			{"the review gate", []string{
				"**/gate/**", "**/gate.*", "**/*gate-check*/**", "internal/review*/**", "internal/watcher/**", "internal/api/docwatch*",
				// A feature has the same name in every layer: the server, its
				// wire types, the commands, the MCP tools and the pages.
				"internal/*/review*", "internal/*/approval*", "internal/*/approval*/**", "internal/*/doc*review*", "internal/*/branchrules*",
				"internal/*/merge.*", "internal/*/merges*", "internal/*/mergestatus*", "internal/*/progressmerge*", "internal/*/githubloops*",
				// A project's settings turn the gate on and name its reviewer agent.
				"internal/*/projectsettings*",
				// It stores the heads, base branches and authors that the gate goes
				// by, as internal/hooks does.
				"internal/reconcile/**"}},
			{"the deploy settings", []string{
				"deploy/**", "deployment/**", "deployments/**", "**/k8s/**", "**/kubernetes/**", "**/helm/**", "charts/**",
				"**/terraform/**", "**/*.tf", "**/*.tfvars", "infra/**", "infrastructure/**", "ansible/**", "clusters/**", "flux/**",
				"**/kustomization.y*ml", "fly.toml", "vercel.json", "netlify.toml", "wrangler.toml", "**/procfile"}},
			{"how the image is built", []string{
				"**/dockerfile*", "**/*.dockerfile", "**/containerfile*", "**/docker-compose*", "**/compose*.y*ml", "**/.dockerignore", "docker/**"}},
			{"the build, release or check scripts", []string{
				"**/makefile", "**/*.mk", "**/justfile", "**/taskfile.y*ml", "scripts/**", "script/**", "bin/**", "tools/**", "**/*release*", "**/.goreleaser*",
				"**/*.sh", "**/*.bash", "**/*.zsh", "**/*.fish", "**/*.ps1", "**/*.bat", "**/*.cmd"}},
			{"the settings of a check", []string{
				"**/.golangci*", "**/.eslintrc*", "**/eslint.config.*", "**/biome.json*", "**/tsconfig*.json", "**/vite*.config.*",
				"**/jest.config.*", "**/playwright.config.*", "**/pytest.ini", "**/tox.ini", "**/mypy.ini", "**/ruff.toml", "**/.coveragerc",
				"**/.oxlintrc*", "**/test/setup.*", "**/githooks/**", "**/*exempt*", "**/*allowlist*", "**/*ignorelist*", "**/*baseline*",
				// Tests that hold the repository to its own rules, and carry their
				// exceptions in themselves.
				"filerule_test.go", "**/deps_test.go", "internal/disttest/**", "internal/model/*rule_test.go", "internal/api/queryrule_test.go",
				"internal/cmd/completionrule_test.go", "internal/cmd/namerule_test.go", "internal/cmd/renderrule_test.go",
				"internal/cmd/agentsurfaces_test.go", "internal/kg/iri/rule_test.go", "internal/cli/clean_test.go", "internal/cmd/cleanoutput_test.go"}},
			{"what developers' tools start by themselves", []string{
				".vscode/**", ".idea/**", ".devcontainer/**", "**/.envrc", "**/mise.toml", "**/.mise.toml", ".air.toml"}},
			{"the dependencies", dependencyGlobs},
			{"native code, or code that was built elsewhere", []string{
				// The Go tool takes the first two into a package by itself.
				"**/*.syso", "**/*.s", "**/*.c", "**/*.h", "**/*.cc", "**/*.cpp", "**/*.cxx", "**/*.m", "**/*.swig*", "**/*.o", "**/*.a", "**/*.so",
				"**/*.dylib", "**/*.dll", "**/*.exe", "**/*.node", "**/*.wasm", "**/*.jar", "**/*.min.js", "**/*.min.css", "**/dist/**", "**/node_modules/**"}},
			{"what agents are told", []string{
				"**/claude*.md", "**/agents*.md", "**/gemini.md", "**/skill.md", "**/skills/**", "**/.claude/**", "**/.claude-plugin/**",
				"**/.agents/**", "**/.codex/**", "**/.cursor/**", "**/.cursorrules", "**/.mcp.json", "**/copilot-instructions.md",
				"plugins/**", ".worklode/**", "model_selection.md",
				// The documents that those send agents to.
				"docs/agent-surfaces.md", "docs/follow-ups.md", "docs/github-advanced-setup.md", "docs/specs.md",
				// What Worklode itself sets up for an agent, runs in its hooks and
				// hands to it.
				"internal/harness/**", "internal/hookrun/**", "internal/hookcmd/**", "cmd/lode-hook/**", "internal/skill*/**",
				"internal/cmd/install*", "internal/*/*instruct*", "internal/*/skill*"}},
			{"which requests are allowed", []string{
				"**/router.*", "**/routes.*", "**/routing.*", "**/middleware*", "**/middleware/**", "**/*guard*",
				"internal/api/server.go", "internal/api/webform.go", "internal/api/spa*", "internal/serverapp/**", "cmd/lode-server/**",
				"internal/hooks/**", "internal/mcp/client.go"}},
			// Most names stand twice: for a file, and for a folder of files that do
			// not say it themselves.
			{"sign-in, permissions, tokens or secrets", []string{
				"**/*oauth*", "**/*oauth*/**", "**/*oidc*", "**/*oidc*/**", "**/*saml*", "**/*saml*/**", "**/auth.*", "**/*auth.*", "**/*auth/**",
				"**/*auth_*", "**/*auth-*", "**/auth-*", "**/auth_*", "**/authn*", "**/authn*/**", "**/authz*", "**/authz*/**",
				"**/*authentic*", "**/*authentic*/**", "**/*authoriz*", "**/*authoriz*/**", "**/*login*", "**/*login*/**", "**/*logout*", "**/*logout*/**",
				"**/*signin*", "**/*signin*/**", "**/*sign-in*", "**/*sign-in*/**", "**/*token*", "**/*token*/**", "**/*secret*", "**/*secret*/**",
				"**/*credential*", "**/*credential*/**", "**/*password*", "**/*password*/**", "**/*passwd*", "**/*crypt*", "**/*crypt*/**",
				"**/*keystore*", "**/*keystore*/**", "**/*permission*", "**/*permission*/**", "**/*rbac*", "**/*rbac*/**",
				"**/*session.*", "**/sessions.*", "**/session/**", "**/sessions/**", "**/*csrf*", "**/*csrf*/**", "**/*consent*", "**/.env*", "**/*.pem", "**/*.key",
				// They hand out tokens and settle what a project may do.
				"internal/*/admin.*", "internal/*/actor*",
				// Which programs may sign a user in, the handles that the server
				// signs, and how it signs in to the graph.
				"internal/api/mcpclients*", "internal/mcp/handle*", "internal/graphserver/**"}},
			{"what the public sees as soon as it merges", []string{
				"www/**", "ns/**"}},
			{"the published interface", []string{
				"**/*.proto", "**/*.graphql", "**/*.graphqls", "**/openapi*.json", "**/openapi*.y*ml", "**/swagger*"}},
			{"how git treats files", []string{"**/.gitattributes", "**/.gitmodules", "**/.lfsconfig", "**/.gitignore"}},
			{"the license", []string{"license*", "**/license", "**/license.*"}},
		},
		Tests: []string{
			"**/*_test.go", "**/*.test.ts", "**/*.test.tsx", "**/*.test.js", "**/*.test.jsx", "**/*.test.mjs", "**/*.spec.ts", "**/*.spec.tsx",
			"**/*.spec.js", "**/*.spec.jsx", "**/*.spec.mjs", "**/test_*.py", "**/*_test.py", "**/conftest.py"},
		TestData: []string{
			"**/*_test.*", "**/tests/**", "**/test/**", "**/__tests__/**", "**/testdata/**", "**/fixtures/**", "**/__snapshots__/**", "**/golden/**",
			"e2e/**"},
		Storage: []string{"**/*store/**", "**/storage/**", "**/db/**", "**/database/**", "**/persistence/**"},
		Generated: []string{
			// scripts/check-generated.sh and scripts/check-openapi-client.sh.
			"internal/api/*_templ.go", "internal/ui/*_templ.go", "internal/ui/assets/app.css", "web/app/src/api/schema.d.ts"},
		Records:  []string{"docs/research/**/*.jsonl", "docs/research/**/*.tsv"},
		Starters: []string{"**/internal/gitexec", "**/internal/refrename", "**/internal/hookrun", "**/internal/hookcmd", "**/internal/runner", "**/internal/runner/**"},
		Harmless: []string{
			"github.com/sunstoneinstitute/worklode/**",
			"github.com/a-h/templ", "github.com/a-h/templ/runtime", "github.com/alecthomas/chroma/v2/**", "github.com/alecthomas/chroma/v2",
			"github.com/jackc/pgx/v5", "github.com/jackc/pgx/v5/**", "github.com/microcosm-cc/bluemonday", "github.com/modelcontextprotocol/go-sdk/mcp",
			"github.com/pelletier/go-toml/v2", "github.com/pmezard/go-difflib/difflib", "github.com/prometheus/client_golang/prometheus/**",
			"github.com/prometheus/client_golang/prometheus", "github.com/prometheus/client_model/go", "github.com/spf13/cobra", "github.com/spf13/pflag",
			"github.com/swaggest/**", "github.com/yuin/**", "go.abhg.dev/goldmark/mermaid", "golang.org/x/net/html/**", "golang.org/x/net/html",
			"golang.org/x/sync/**", "golang.org/x/term", "golang.org/x/text/**", "golang.org/x/time/rate", "gopkg.in/yaml.v3",
			"npm:react", "npm:react/**", "npm:react-dom", "npm:react-dom/client", "npm:@tanstack/**", "npm:@blocknote/**", "npm:@dnd-kit/**", "npm:date-fns", "npm:date-fns/**",
			"npm:lucide-react", "npm:radix-ui", "npm:sonner", "npm:cmdk", "npm:cn", "npm:class-variance-authority", "npm:openapi-fetch", "npm:react-day-picker",
			"npm:prosemirror-*", "npm:y-protocols/**", "npm:y-prosemirror", "npm:yjs", "npm:msw", "npm:vitest", "npm:@testing-library/**"},
		Told: []string{"internal/cmd/**", "internal/mcp/**"},
	}
}

var dependencyGlobs = []string{
	"**/go.mod", "**/go.sum", "**/go.work", "**/go.work.sum", "**/vendor/**", "**/package.json", "**/package-lock.json",
	"**/npm-shrinkwrap.json", "**/pnpm-lock.yaml", "**/pnpm-workspace.yaml", "**/yarn.lock", "**/bun.lock*", "**/.npmrc",
	"**/cargo.toml", "**/cargo.lock", "**/requirements*.txt", "**/pyproject.toml", "**/poetry.lock", "**/uv.lock", "**/pipfile*",
	"**/gemfile*", "**/composer.json", "**/composer.lock", "**/pom.xml", "**/build.gradle*", "**/gradle.lockfile", "**/mix.exs",
	"**/mix.lock", "**/flake.nix", "**/flake.lock", "**/*.csproj",
}

// dependencyFile is whether a path names the versions a build uses.
func dependencyFile(p string) bool { return matchAny(dependencyGlobs, p) }

// ReviewReason returns why a change needs a person's review, as one sentence,
// or nothing when a run may merge it on its own (WL-REQ-1325). It uses
// DefaultPolicy.
func ReviewReason(d Diff) string { return DefaultPolicy().ReviewReason(d) }

// ReviewReason returns why a change needs a person's review, or nothing. It
// looks at where the change is, then at what it takes away. In doubt it gives
// a reason: a person who looks for nothing loses a minute, and a change that
// should not have merged at night costs much more.
func (p Policy) ReviewReason(d Diff) string {
	return orAPerson(func() string { return p.reviewReason(d) })
}

// orAPerson sends a change to a person when the rules themselves fail on it.
func orAPerson(rules func() string) (why string) {
	defer func() {
		if r := recover(); r != nil {
			why = oneLine(fmt.Sprintf("The rules failed on it, so they cannot say what it does: %v.", r))
		}
	}()
	return rules()
}

func (p Policy) reviewReason(d Diff) string {
	if len(d.Files) == 0 {
		return "It has no files to look at."
	}
	for _, r := range p.Paths {
		for _, f := range d.Files {
			for _, name := range []string{f.Path, f.OldPath} {
				if name != "" && matchAny(r.Globs, name) {
					return fmt.Sprintf("It changes %s: %s.", r.Reason, oneLine(name))
				}
			}
		}
	}
	fs := p.read(d)
	for _, rule := range []func([]changed) string{p.lostTest, p.lostInterface, p.riskyLine, p.runsCode, p.storedData, p.unreadable, p.kindUnknown} {
		if why := rule(fs); why != "" {
			return oneLine(why)
		}
	}
	return ""
}

// generated is whether a required check makes the file again and compares it.
// Where each file has its own source, that must be in the change too: the
// check does not notice a file without one.
func (p Policy) generated(f changed, fs []changed) bool {
	if !matchAny(p.Generated, f.Path) {
		return false
	}
	name, ok := strings.CutSuffix(f.Path, "_templ.go")
	return !ok || slices.ContainsFunc(fs, func(s changed) bool { return s.Path == name+".templ" && (s.Status == "D") == (f.Status == "D") })
}

func (p Policy) isTest(name string) bool { return matchAny(p.Tests, name) }

// protected is whether a file is part of the tests or of what they need.
func (p Policy) protected(name string) bool { return p.isTest(name) || matchAny(p.TestData, name) }

var (
	reTestName = regexp.MustCompile("^\\s*(?:func (Test\\w+|Benchmark\\w+|Fuzz\\w+|Example\\w*)\\(|(?:it|test|describe)(?:\\.each\\(.*\\))?\\(\\s*([\"'`].+?[\"'`])\\s*,|(?:async )?def (test_\\w+)\\(|(?:async )?fn (test_\\w+)\\()")
	reSkip     = regexp.MustCompile(`\bt\.Skip(f|Now)?\(|\btesting\.Short\(\)|\b(it|test|describe|context)\.(skip|todo|only|fixme)\b|\b(xit|xdescribe|xtest|fit|fdescribe)\(|@(pytest\.mark|unittest)\.(skip|xfail|expectedFailure)|\bpytest\.skip\(|\bself\.skipTest\(|#\[ignore|@(Disabled|Ignore)\b|^\s*(//go:build|// \+build)\b`)
	reAssert   = regexp.MustCompile(`\bt\.(Error|Errorf|Fatal|Fatalf|Fail|FailNow)\(|\b(require|assert|check|must|expect)(\.\w+)*\(|^\s*assert\b|\bself\.assert\w+\(|\bassert(_\w+)?!\(`)
	reSilence  = regexp.MustCompile(`//\s*nolint|eslint-disable|biome-ignore|@ts-(ignore|expect-error|nocheck)|#\s*(noqa|type:\s*ignore|pragma: no cover)|#\[allow\(|spec-gate:ignore|govulncheck:ignore|istanbul ignore|c8 ignore`)
)

// lostTest finds a test that is gone, skipped or asserts less than before.
func (p Policy) lostTest(fs []changed) string {
	added := map[string]bool{}
	for _, f := range fs {
		plus, _ := f.testNames()
		for _, n := range plus {
			added[n] = true
		}
	}
	for _, f := range fs {
		wasTest := p.protected(f.Path) || f.OldPath != "" && p.protected(f.OldPath)
		for _, l := range f.Added {
			if reSilence.MatchString(l) {
				return fmt.Sprintf("It switches a check off for a line in %s.", f.Path)
			}
		}
		if !wasTest {
			continue
		}
		if f.Status == "D" {
			return fmt.Sprintf("It deletes the test file %s.", f.Path)
		}
		if f.OldPath != "" && (!p.protected(f.Path) || p.isTest(f.OldPath) && !p.isTest(f.Path)) {
			return fmt.Sprintf("It moves the test file %s where it no longer counts as a test.", f.OldPath)
		}
		_, gone := f.testNames()
		for _, n := range gone {
			if !added[n] {
				return fmt.Sprintf("It removes or renames the test %s in %s.", n, f.Path)
			}
		}
		if f.Status != "A" {
			for _, l := range slices.Concat(f.Added, texts(f.plus)) {
				if reSkip.MatchString(l) {
					return fmt.Sprintf("It skips a test in %s.", f.Path)
				}
			}
			if f.covers() {
				return fmt.Sprintf("It adds a comment or a text over many lines to the test file %s, which may switch off what stands in it.", f.Path)
			}
		}
		if f.assertions() < 0 {
			return fmt.Sprintf("It removes more assertions than it adds in the test file %s.", f.Path)
		}
	}
	return ""
}

// testNames returns the tests that a file has now and had not before, and
// those that it has no more.
func (c changed) testNames() (plus, gone []string) {
	if c.is != nil {
		without := func(a, b []string) []string {
			return slices.DeleteFunc(slices.Clone(a), func(n string) bool { return slices.Contains(b, n) })
		}
		return without(c.is.tests, c.was.tests), without(c.was.tests, c.is.tests)
	}
	names := func(lines []codeLine) []string {
		var out []string
		for _, l := range lines {
			if n := testName(l.text); n != "" {
				out = append(out, n)
			}
		}
		return out
	}
	return names(c.plus), names(c.minus)
}

// assertions is how many more a file has than before.
func (c changed) assertions() int {
	if c.is != nil {
		return c.is.asserts - c.was.asserts
	}
	n := 0
	for _, l := range c.plus {
		if reAssert.MatchString(l.text) {
			n++
		}
	}
	for _, l := range c.minus {
		if reAssert.MatchString(l.text) {
			n--
		}
	}
	return n
}

// covers is whether a script or a page gets the beginning of a comment or a
// text that goes on after its line. What it covers is off, and no line of it
// has changed.
func (c changed) covers() bool {
	if c.is != nil || document(c.Path) {
		return false
	}
	for _, l := range c.plus {
		if strings.Count(l.text, "/*") > strings.Count(l.text, "*/") || strings.Count(l.text, "`")%2 == 1 ||
			strings.Count(l.text, `"""`)%2 == 1 || strings.Count(l.text, "'''")%2 == 1 {
			return true
		}
	}
	return false
}

func testName(l string) string {
	m := reTestName.FindStringSubmatch(l)
	if m == nil {
		return ""
	}
	return strings.Join(m[1:], "")
}

var (
	reWireField = regexp.MustCompile("^\\s*(\\S+)\\s+(.+?)\\s+`[^`]*json:\"([^,\"]+)")
	reRoute     = []*regexp.Regexp{
		regexp.MustCompile(`["'` + "`" + `]((?:GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS) /[^"'` + "`" + `\s]*)["'` + "`" + `]`),
		regexp.MustCompile(`(?i)\b(?:app|router|r|mux|server|api|blueprint|bp|e|g)\.(?:handle(?:func)?|route|get|post|put|patch|delete|all|use|method)\(\s*["'` + "`" + `](/[^"'` + "`" + `]*)["'` + "`" + `]`),
	}
	reCommand = regexp.MustCompile(`\bUse:\s*"([\w-]+)`)
	reAlias   = regexp.MustCompile(`\bAliases:\s*\[\]string\{(.+)\}`)
	reFlag    = regexp.MustCompile(`\bFlags\(\)\.\w+\((?:&?[\w.\[\]]+,\s*)?"([\w-]+)"`)
)

// lostInterface finds a route, a wire field, a command or a flag that the
// change takes away, or gives another name or type.
func (p Policy) lostInterface(fs []changed) string {
	kept := map[string]bool{}
	types := map[string][]string{} // a file's wire fields and the types they get
	for _, f := range fs {
		for _, l := range f.plus {
			if l.inText {
				continue // it says so, and does not do it
			}
			for _, k := range interfaces(l.text) {
				kept[k[0]+k[1]] = true
			}
			if m := reWireField.FindStringSubmatch(l.text); m != nil {
				types[f.Path+" "+m[3]] = append(types[f.Path+" "+m[3]], m[2])
			}
		}
	}
	for _, f := range fs {
		if p.isTest(f.Path) || document(f.Path) {
			continue
		}
		for _, l := range f.minus {
			for _, k := range interfaces(l.text) {
				if !kept[k[0]+k[1]] {
					return fmt.Sprintf("It removes or renames the %s %s in %s.", k[0], k[1], f.Path)
				}
			}
			m := reWireField.FindStringSubmatch(l.text)
			if m == nil || m[3] == "-" {
				continue
			}
			now, ok := types[f.Path+" "+m[3]]
			if !ok {
				return fmt.Sprintf("It removes, renames or moves the wire field %s in %s.", m[3], f.Path)
			}
			if !slices.Contains(now, m[2]) {
				return fmt.Sprintf("It changes the type of the wire field %s in %s.", m[3], f.Path)
			}
		}
	}
	return ""
}

// interfaces returns the routes, commands and flags a line declares.
func interfaces(l string) [][2]string {
	var out [][2]string
	for _, re := range reRoute {
		for _, m := range re.FindAllStringSubmatch(l, 5) {
			out = append(out, [2]string{"route", m[1]})
		}
	}
	if m := reCommand.FindStringSubmatch(l); m != nil {
		out = append(out, [2]string{"command", m[1]})
	}
	if m := reAlias.FindStringSubmatch(l); m != nil {
		for _, a := range strings.Split(m[1], ",") {
			out = append(out, [2]string{"command alias", strings.Trim(a, ` "`)})
		}
	}
	for _, m := range reFlag.FindAllStringSubmatch(l, 5) {
		out = append(out, [2]string{"flag", "--" + m[1]})
	}
	return out
}

var (
	reCredential = regexp.MustCompile(`(?i)(?-i:\bperm[A-Z]\w*|\bRole[A-Z]\w*|\bHasRole\(|\bDecide\(Request\b|\b(in|notIn|refuseIn)Run\()|\bstatus(unauthorized|forbidden)\b|\bauthorization\b|\bbearer\b|set-?cookie\b|\bcsrf\b|sec-fetch-site|x-requested-with|\bpassword\b|\bapi[_-]?key\b|\bclient[_-]?secret\b|\bprivate[_ -]key\b|\bjwt\b|\bhmac\.|\bbcrypt\b|insecureskipverify|rejectunauthorized|verify\s*=\s*false`)
	reDataLoss   = regexp.MustCompile(`(?i:\b(drop|truncate)\s+(table|column|schema|database|index|type)\b|\balter\s+table\b|\bdelete\s+from\s+\w+\s*(;|"|` + "`" + `|$))|\bTRUNCATE\s+\w+`)
)

// riskyLine finds sign-in code and destructive SQL outside the files that are
// known for them.
func (p Policy) riskyLine(fs []changed) string {
	for _, f := range fs {
		if p.isTest(f.Path) || document(f.Path) || p.generated(f, fs) {
			continue
		}
		for _, l := range texts(slices.Concat(f.plus, f.minus)) {
			if reCredential.MatchString(l) {
				return fmt.Sprintf("It touches a line about sign-in, permissions or credentials in %s.", f.Path)
			}
			if reDataLoss.MatchString(l) {
				return fmt.Sprintf("It touches SQL that can remove stored data in %s.", f.Path)
			}
		}
	}
	return ""
}

// unreadable finds a change the rules above could not read, or that lines do
// not show.
func (p Policy) unreadable(fs []changed) string {
	for _, f := range fs {
		switch f.Mode {
		case "":
		case "100755":
			return fmt.Sprintf("It lets %s run as a program.", f.Path)
		case "120000":
			return fmt.Sprintf("It makes %s a link to another file.", f.Path)
		case "160000":
			return fmt.Sprintf("It puts another repository at %s.", f.Path)
		default:
			return fmt.Sprintf("It gives %s the file mode %s.", f.Path, f.Mode)
		}
		if f.Status != "D" && (isGo(f.Path) || isScript(f.Path) && !p.generated(f, fs)) {
			switch {
			case f.err != nil:
				return fmt.Sprintf("It changes %s, and %v.", f.Path, f.err)
			case !f.Whole:
				return fmt.Sprintf("It changes %s, which could not be read whole, so what it does now is not known.", f.Path)
			}
		}
		if p.generated(f, fs) || picture(f.Path) || !f.Binary && len(f.Added)+len(f.Removed) > 0 {
			continue
		}
		switch {
		case f.Status == "D":
			if f.Binary || !document(f.Path) {
				return fmt.Sprintf("It deletes %s, and what was in it is not known.", f.Path)
			}
		case !f.Binary && (f.Status == "A" || f.Status == "R"):
			// An empty new file, or a move without a change.
		default:
			return fmt.Sprintf("It changes %s in a way that cannot be read as text.", f.Path)
		}
	}
	return ""
}

func document(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".md", ".txt", ".rst", ".adoc":
		return true
	case "":
		return strings.EqualFold(path.Base(name), "readme")
	}
	return false
}

// picture is whether a file is a picture or a font, which nobody reads as lines.
// An SVG is text.
func picture(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".ico", ".woff", ".woff2", ".ttf", ".otf":
		return true
	}
	return false
}

func matchAny(globs []string, name string) bool {
	name = strings.ToLower(strings.TrimPrefix(name, "./"))
	return slices.ContainsFunc(globs, func(g string) bool { return globRegexp(g).MatchString(name) })
}

var globs sync.Map // glob to *regexp.Regexp

// globRegexp turns a glob into an anchored pattern over a lower-case path.
func globRegexp(glob string) *regexp.Regexp {
	if re, ok := globs.Load(glob); ok {
		return re.(*regexp.Regexp)
	}
	var b strings.Builder
	b.WriteString(`\A`)
	g := strings.ToLower(glob)
	for i := 0; i < len(g); i++ {
		switch {
		case strings.HasPrefix(g[i:], "**/"):
			b.WriteString(`(?s:.*/)?`)
			i += 2
		case strings.HasPrefix(g[i:], "**"):
			b.WriteString(`(?s:.*)`)
			i++
		case g[i] == '*':
			b.WriteString(`[^/]*`)
		default:
			b.WriteString(regexp.QuoteMeta(g[i : i+1]))
		}
	}
	b.WriteString(`\z`)
	re := regexp.MustCompile(b.String())
	globs.Store(glob, re)
	return re
}
