package review

import (
	"path"
	"regexp"
	"slices"
	"strings"
)

// ChangedFile is one file a pull request changes. Previous is its old path when
// the pull request renames it.
type ChangedFile struct {
	Path     string
	Previous string
}

// The reasons the server gives for why a person must approve a change. The
// reviewer agent adds its own.
const (
	reasonMigration = "a database migration"
	reasonAccess    = "sign-in, permissions or secrets"
	reasonDeploy    = "deploy or CI"
	reasonGate      = "the reviewer or its gate"
	reasonTruncated = "GitHub does not list every changed file"
)

// accessPath matches a path that has to do with who may do what. It matches
// parts of words, because the names run together (githubauth, authzmetrics).
// An author is not an authorization.
var accessPath = regexp.MustCompile(`auth(?:[^o]|o[^r]|ori[sz]|$)|oidc|token|secret|session|crypt|passw|credential|permission|guard|login|consent`)

// NeedsPersonFor returns why a person must approve a change to files, from
// their paths alone, or nil. What a path cannot tell, such as a removed command
// or wire field, is for the reviewer agent to report. truncated says that files
// is not the whole list.
func NeedsPersonFor(files []ChangedFile, truncated bool) []string {
	var out []string
	add := func(reason string) {
		if !slices.Contains(out, reason) {
			out = append(out, reason)
		}
	}
	for _, f := range files {
		for _, p := range []string{f.Path, f.Previous} {
			if p == "" {
				continue
			}
			for _, r := range pathReasons(p) {
				add(r)
			}
		}
	}
	slices.Sort(out)
	if truncated {
		add(reasonTruncated)
	}
	return out
}

func pathReasons(p string) []string {
	p = strings.ToLower(strings.TrimPrefix(path.Clean("/"+p), "/"))
	dirs := strings.Split(p, "/")
	base := dirs[len(dirs)-1]
	dirs = dirs[:len(dirs)-1]
	stem, _, _ := strings.Cut(base, ".")

	var out []string
	if slices.Contains(dirs, "migrations") {
		out = append(out, reasonMigration)
	} else if isDeployPath(dirs, base) {
		out = append(out, reasonDeploy)
	}
	if accessPath.MatchString(p) || stem == "router" {
		out = append(out, reasonAccess)
	}
	if isGatePath(dirs, base) {
		out = append(out, reasonGate)
	}
	return out
}

func isDeployPath(dirs []string, base string) bool {
	if len(dirs) > 0 && slices.Contains([]string{"deploy", ".github", ".circleci"}, dirs[0]) {
		return true
	}
	for _, prefix := range []string{"dockerfile", "docker-compose", "compose.y", "kustomization.y",
		".gitlab-ci", ".goreleaser", "goreleaser", "release-please", ".release-please", "release.config", ".releaserc"} {
		if strings.HasPrefix(base, prefix) {
			return true
		}
	}
	return strings.HasSuffix(base, ".dockerfile")
}

// isGatePath matches the reviewer, the gate and the ingestion the gate trusts.
func isGatePath(dirs []string, base string) bool {
	if len(dirs) < 2 || dirs[0] != "internal" {
		return false
	}
	switch dirs[1] {
	case "review", "reviewer", "hooks":
		return true
	case "store", "api", "cmd", "cli":
		for _, prefix := range []string{"review", "mergestatus", "projectsettings"} {
			if strings.HasPrefix(base, prefix) {
				return true
			}
		}
	}
	return false
}
