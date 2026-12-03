package storederive

import (
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/graphproj"
	"github.com/sunstoneinstitute/worklode/internal/kg/iri"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// CommitKnown reports whether sha names a known main_commits row for repo
// (store.MainIDForSHA != nil, in the caller's transaction). It takes the repo
// rather than closing over one because main_commits is UNIQUE (repo, sha):
// a sha alone is not a key, so a batch projecting artifacts across repos
// would otherwise pass the guard on repo A's sha while minting the IRI from
// repo B.
type CommitKnown func(repo, sha string) bool

// splitRepo splits a GitHub "owner/name" full_name at its first slash, as
// internal/kg/iri.Commit wants it. The backbone always stores repos in this
// form; ok is false when there is no slash, or nothing on either side of it.
func splitRepo(full string) (owner, name string, ok bool) {
	i := strings.IndexByte(full, '/')
	if i <= 0 || i == len(full)-1 {
		return "", "", false
	}
	return full[:i], full[i+1:], true
}

// artifactCoordinate returns the (name, IRI) coordinate for an artifact row.
// git_tag names are stored as bare "owner/name" (applyRelease,
// internal/hooks/github.go) and are host-qualified here to match the IRI
// grammar; the other kinds carry their registry coordinate already.
func artifactCoordinate(a store.Artifact) (name, artifactIRI string) {
	name = a.Name
	if a.Kind == "git_tag" {
		name = graphproj.GitHubHost + "/" + name
	}
	return name, iri.Artifact(a.Kind, name, a.Version)
}

// ArtifactTriples projects one artifacts row (WL-REQ-251). The commit edge is
// guarded: target_commitish is frequently a branch name, and minting a
// commit IRI from one would create a plausible, permanently wrong node —
// emit prov:wasDerivedFrom only when source_sha resolves via known. An
// artifact with no repo, or a malformed one, projects no commit edge at
// all: a repository alone does not identify a commit.
func ArtifactTriples(a store.Artifact, known CommitKnown) []graphproj.Triple {
	name, s := artifactCoordinate(a)
	ts := []graphproj.Triple{
		{S: s, P: graphproj.RDFType, O: graphproj.IRIRef(iri.Term("Artifact"))},
		{S: s, P: iri.Term("artifactKind"), O: graphproj.IRIRef(iri.Concept(a.Kind))},
		{S: s, P: graphproj.OWLVersionInfo, O: graphproj.Text(a.Version)},
		{S: s, P: graphproj.DCTIdentifier, O: graphproj.Text(name)},
	}
	if a.Digest != nil {
		ts = append(ts, graphproj.Triple{S: s, P: iri.Term("digest"), O: graphproj.Text(*a.Digest)})
	}
	if !a.BuiltAt.IsZero() {
		ts = append(ts, graphproj.Triple{S: s, P: graphproj.ProvGeneratedAtTime, O: graphproj.Typed(xsdTime(a.BuiltAt), graphproj.XSDDateTime)})
	}
	if a.Repo != "" && a.SourceSHA != "" && known != nil && known(a.Repo, a.SourceSHA) {
		if owner, repo, ok := splitRepo(a.Repo); ok {
			ts = append(ts, graphproj.Triple{S: s, P: graphproj.ProvWasDerivedFrom,
				O: graphproj.IRIRef(iri.Commit(graphproj.GitHubHost, owner, repo, a.SourceSHA))})
		}
	}
	return ts
}

// EnvironmentTriples projects the fixed instance set {dev, prod} — static,
// matching wl:EnvironmentShape's closure and store.NormalizeEnvironment.
func EnvironmentTriples() []graphproj.Triple {
	var ts []graphproj.Triple
	for _, name := range []string{"dev", "prod"} {
		s := iri.Environment(name)
		ts = append(ts,
			graphproj.Triple{S: s, P: graphproj.RDFType, O: graphproj.IRIRef(iri.Term("Environment"))},
			graphproj.Triple{S: s, P: graphproj.DCTIdentifier, O: graphproj.Text(name)},
		)
	}
	return ts
}

// CommitTriples projects one main_commits row. repo is "owner/name"
// (GitHub full_name); a malformed repo projects nothing — the guard
// posture: an unmintable node is omitted rather than fabricated.
func CommitTriples(host, repo, sha string) []graphproj.Triple {
	owner, name, ok := splitRepo(repo)
	if !ok {
		return nil
	}
	s := iri.Commit(host, owner, name, sha)
	return []graphproj.Triple{
		{S: s, P: graphproj.RDFType, O: graphproj.IRIRef(iri.Term("Commit"))},
		{S: s, P: graphproj.DCTIdentifier, O: graphproj.Text(sha)},
	}
}

// ReleaseCutFromTriples projects one github_release_frontiers row joined to its
// main_commits sha: the release's git_tag artifact wl:cutFrom the frontier
// commit (WL-REQ-251 — github_release_frontiers projects as an edge, not a node;
// the property was spelled wl:covers until WL-REQ-208 took that name for the
// Plan→Section undertaking). repo is "owner/name" (GitHub full_name); a
// malformed repo projects nothing.
func ReleaseCutFromTriples(repo, tag, sha string) []graphproj.Triple {
	owner, name, ok := splitRepo(repo)
	if !ok {
		return nil
	}
	return []graphproj.Triple{{
		S: iri.Artifact("git_tag", graphproj.GitHubHost+"/"+repo, tag),
		P: iri.Term("cutFrom"),
		O: graphproj.IRIRef(iri.Commit(graphproj.GitHubHost, owner, name, sha)),
	}}
}

func xsdTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339)
}
