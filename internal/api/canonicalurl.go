// canonicalurl.go serves the S20 canonical URL scheme for tasks and
// documents: /projects/{proj}/{kind}/{n}, with /{ver} for a document
// version. The rule kind has its own literal routes in rulepage.go. The
// root routes /tasks/{id}, /docs/{ref} and /docs/versions/{id}/{n} redirect
// here.

package api

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/ns"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// docKinds are the document kinds a canonical URL can name. rule is not
// here: its literal routes win over the {kind} wildcard.
var docKinds = []string{"spec", "plan"}

// taskCanonicalURL is a task's canonical URL (S20). It is "" when
// the id is not <projectKey>-<n>, so the caller keeps serving the page at
// /tasks/{id}.
func taskCanonicalURL(t *model.Task, projectKey string) string {
	key, n, ok := model.SplitTaskID(t.ID)
	if !ok || key != projectKey {
		return ""
	}
	return fmt.Sprintf("/projects/%s/%s/%d", url.PathEscape(t.Project), t.Kind, n)
}

// taskHref is the link to a task's page: its canonical URL, or /tasks/{id}
// when it has none.
func taskHref(t *model.Task, projectKey string) string {
	if u := taskCanonicalURL(t, projectKey); u != "" {
		return u
	}
	return "/tasks/" + t.ID
}

// pullRequestURL is GitHub's page for an approval's "repo#number" entity id
// (store.PREntityID), "" for any other id.
func pullRequestURL(entityID string) string {
	repo, n, ok := strings.Cut(entityID, "#")
	if !ok || repo == "" || n == "" {
		return ""
	}
	return "https://github.com/" + repo + "/pull/" + n
}

// withQuery appends r's raw query to path, so a redirect keeps parameters
// such as ?body=source.
func withQuery(path string, r *http.Request) string {
	if r.URL.RawQuery == "" {
		return path
	}
	return path + "?" + r.URL.RawQuery
}

// projectEntityPage handles GET /projects/{proj}/{kind}/{n} and its /{ver}
// sibling. A document kind serves the document's page in the web app, or one
// version of it (projectDocAddress); a task kind serves the task's page there
// (taskAddress). Tasks have no versions. A {ver} of
// "edit" is the SPA's body editor (spaViaCanonical), which resolves {kind}
// itself.
func (s *server) projectEntityPage(w http.ResponseWriter, r *http.Request) {
	if r.PathValue("ver") == "edit" {
		s.spaShell(w, r)
		return
	}
	p, redirected := s.projectFromPath(w, r, r.PathValue("proj"))
	if p == nil || redirected {
		return
	}
	n, err := strconv.Atoi(r.PathValue("n"))
	if err != nil || n <= 0 {
		webErr(w, http.StatusNotFound, "not found")
		return
	}
	kind, ver := r.PathValue("kind"), r.PathValue("ver")
	switch {
	case slices.Contains(docKinds, kind):
		s.projectDocAddress(w, r, p, kind, n, ver)
	// "task" is no task kind: it is a kind-free alias that redirects below.
	case (slices.Contains(ns.TaskKinds, kind) || kind == "task") && ver == "":
		s.taskAddress(w, r, fmt.Sprintf("%s-%d", p.Key, n))
	default:
		webErr(w, http.StatusNotFound, "not found")
	}
}

// projectDocAddress serves the document branch of projectEntityPage: the
// document's page or one version's in the web app (WL-REQ-1757), once the
// address is known to name something. ?v=<n> is a 302 to the version path. The
// navigation metric is recorded here because the route also serves tasks,
// which are not a navigation destination.
func (s *server) projectDocAddress(w http.ResponseWriter, r *http.Request, p *store.Project, kind string, n int, ver string) {
	d, err := s.docInProject(r.Context(), p, kind, n)
	if err != nil {
		webErr(w, http.StatusNotFound, "not found")
		return
	}
	if ver == "" {
		if v := r.URL.Query().Get("v"); v != "" {
			http.Redirect(w, r, model.DocCanonicalURL(d)+"/"+url.PathEscape(v), http.StatusFound)
			return
		}
	}
	sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
	defer func() { s.observeNavigation("knowledge", navOutcome(sw.status)) }()
	if ver == "" {
		s.spaShell(sw, r)
		return
	}
	version, err := strconv.Atoi(ver)
	if err != nil || version <= 0 || version > math.MaxInt32 {
		webErr(sw, http.StatusNotFound, "not found")
		return
	}
	s.docVersionShell(sw, r, d.ID, version)
}

// taskPage handles GET /tasks/{id}.
func (s *server) taskPage(w http.ResponseWriter, r *http.Request) {
	s.taskAddress(w, r, r.PathValue("id"))
}

// taskAddress answers an address that names the task id: with the task's page
// in the web app (WL-REQ-1755) at its own address, a redirect there from any
// other (the task's bare id, an id it had before, another kind), and 404 when
// there is no such task.
func (s *server) taskAddress(w http.ResponseWriter, r *http.Request, id string) {
	t, err := s.st.GetTask(r.Context(), id)
	if err != nil {
		s.webStoreErr(w, err)
		return
	}
	path, _, err := s.taskPaths(r.Context(), t)
	if err != nil {
		s.webStoreErr(w, err)
		return
	}
	if decoded, err := url.PathUnescape(path); err == nil && decoded != r.URL.Path {
		http.Redirect(w, r, withQuery(path, r), http.StatusFound)
		return
	}
	s.spaShell(w, r)
}

// projectFromPath resolves {proj}: a project id as is; an uppercase project
// key redirects to the same path with the id in its place and reports true.
// A miss writes 404 and returns nil.
//
// The id is tried first and the key only when no project has that id, so a
// project whose id is not lowercase still resolves. createProject checks the
// shape of the key and not of the id, so an uppercase id is legal, and
// reading the case of {proj} to pick the lookup made those projects
// unreachable: no key can match an id.
func (s *server) projectFromPath(w http.ResponseWriter, r *http.Request, proj string) (*store.Project, bool) {
	p, err := s.st.GetProject(r.Context(), proj)
	if err == nil {
		return p, false
	}
	if !errors.Is(err, store.ErrNotFound) {
		s.webStoreErr(w, err)
		return nil, false
	}
	p, err = s.st.ProjectByKey(r.Context(), proj)
	if err != nil {
		webErr(w, http.StatusNotFound, "not found")
		return nil, false
	}
	target := strings.Replace(r.URL.Path, "/projects/"+proj+"/", "/projects/"+p.ID+"/", 1)
	http.Redirect(w, r, withQuery(target, r), http.StatusFound)
	return p, true
}

// docAddress handles GET /docs/{ref}. A numbered document's shorthand redirects
// to its canonical URL (S20), with ?v=<n> going to the version path. A
// numeric database id is the page of a document with no number: a tombstone,
// or a row predating WL-REQ-122's backfill.
func (s *server) docAddress(w http.ResponseWriter, r *http.Request) {
	ref := strings.TrimSpace(r.PathValue("id"))
	if ref == "" {
		webErr(w, http.StatusNotFound, "not found")
		return
	}
	var d model.Doc
	if id, err := strconv.ParseInt(ref, 10, 64); err == nil {
		if d, err = s.docByAddress(r.Context(), model.DocPageParams{ID: id}); err != nil || id <= 0 {
			webErr(w, http.StatusNotFound, "not found")
			return
		}
	} else {
		if d, err = s.resolveDocRefWeb(r.Context(), ref, ""); err != nil {
			webErr(w, http.StatusNotFound, "not found")
			return
		}
		p, err := s.st.GetProject(r.Context(), d.Project)
		if err != nil || d.Number != 0 && ref != docWebRef(d, p.Key) {
			webErr(w, http.StatusNotFound, "not found")
			return
		}
	}
	q := r.URL.Query()
	v := strings.TrimSpace(q.Get("v"))
	q.Del("v")
	switch {
	case d.Number != 0 && d.Tombstone == nil:
		u := model.DocCanonicalURL(d)
		if v != "" {
			u += "/" + v
		}
		if len(q) > 0 {
			u += "?" + q.Encode()
		}
		http.Redirect(w, r, u, http.StatusFound)
	case v != "":
		http.Redirect(w, r, fmt.Sprintf("/docs/versions/%d/%s", d.ID, url.PathEscape(v)), http.StatusFound)
	case ref != strconv.FormatInt(d.ID, 10):
		http.Redirect(w, r, withQuery(model.DocPageURL(d.ID), r), http.StatusFound)
	default:
		s.spaShell(w, r)
	}
}

// docVersionAddress handles GET /docs/versions/{id}/{n}: one version of a
// document, current or superseded (WL-REQ-164), addressed by the document's
// numeric id like its JSON API sibling. A numbered document redirects to its
// canonical version path (S20).
func (s *server) docVersionAddress(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		webErr(w, http.StatusBadRequest, "doc id must be a positive integer")
		return
	}
	version, err := strconv.Atoi(r.PathValue("n"))
	if err != nil || version <= 0 || version > math.MaxInt32 {
		webErr(w, http.StatusBadRequest, "version must be a positive integer")
		return
	}
	d, err := s.st.GetDoc(r.Context(), id)
	if err != nil {
		s.webStoreErr(w, err)
		return
	}
	if d.Number != 0 && d.Tombstone == nil {
		http.Redirect(w, r, fmt.Sprintf("%s/%d", model.DocCanonicalURL(*d), version), http.StatusFound)
		return
	}
	s.docVersionShell(w, r, d.ID, version)
}

// docVersionShell answers a version page's address: the app, or 404 when the
// document has no such version.
func (s *server) docVersionShell(w http.ResponseWriter, r *http.Request, id int64, version int) {
	if _, err := s.st.GetDocVersion(r.Context(), id, version); err != nil {
		s.webStoreErr(w, err)
		return
	}
	s.spaShell(w, r)
}

// docWebRef is a document's own reference, <KEY>-<KIND>-<n>, which every kind
// carries (WL-REQ-122).
func docWebRef(d model.Doc, projectKey string) string {
	return projectKey + "-" + strings.ToUpper(d.Kind) + "-" + strconv.Itoa(d.Number)
}
