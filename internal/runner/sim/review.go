package sim

import (
	"path"
	"strings"
)

// needsReview says why a person must approve a change before it merges, as far
// as its paths can show it, or nothing. It is the simulator's own reading of
// WL-REQ-1325 for this repository, made from the text of that rule and the names
// of the files. Extend it from there too, and never from run.ReviewReason: only
// then can the one find a mistake in the other. The agents of today's loop
// judge by it too, so neither way gains from it.
//
// A path alone does not show a removed command, route or wire field, a doubt,
// or a departure from a rule. Nor does it show a change to how stored data is
// read or written: the lines an agent writes here are comments. A real change
// to internal/store goes to a person, so a real night lands less of that kind.
func needsReview(touches []string) string {
	for _, p := range touches {
		if strings.HasSuffix(p, "_test.go") {
			continue
		}
		for _, rule := range reviewPaths {
			for _, pattern := range rule.paths {
				if inside, ok := strings.CutSuffix(pattern, "/"); ok && strings.HasPrefix(p, inside+"/") {
					return rule.why
				}
				if ok, _ := path.Match(pattern, p); ok {
					return rule.why
				}
			}
		}
	}
	return ""
}

// reviewPaths are folders, which end in a slash, and files.
var reviewPaths = []struct {
	why   string
	paths []string
}{
	{"it adds a migration", []string{"deploy/base/migrations/"}},
	{"it changes how migrations run", []string{"internal/migrateapp/", "cmd/lode-migrate/"}},
	{"it changes the route guards", []string{"internal/api/router.go", "internal/api/authz.go"}},
	{"it changes sign-in, tokens or secrets", []string{
		"internal/oidc/", "internal/githubauth/", "internal/tokencrypt/", "internal/secrets/",
		"internal/api/oidc*.go", "internal/api/cliauth.go", "internal/api/mcpoauth.go", "internal/api/session.go",
		"internal/api/secrets.go", "internal/api/tasktoken.go",
		"internal/cli/login.go", "internal/cli/secrets.go", "internal/cli/token*.go",
		"internal/cmd/login.go", "internal/cmd/logout.go", "internal/cmd/secrets*.go",
		"internal/model/auth.go", "internal/model/oauth.go", "internal/model/secrets.go", "internal/store/github_tokens.go",
		"internal/ui/cliauth*", "internal/runner/credential.go", "internal/runner/secrets.go",
	}},
	{"it changes the deploy, CI or the release", []string{
		"deploy/", ".github/", "docker/", "Dockerfile*", "docker-compose.yml",
	}},
	{"it changes the reviewer", []string{"internal/review/", "internal/api/review*.go"}},
	{"it changes the review gate", []string{
		"internal/api/approval*.go", "internal/api/approvalflows/", "internal/store/review*.go", "internal/store/approval*.go",
		"internal/mcp/review.go", "internal/run/review.go",
	}},
}
