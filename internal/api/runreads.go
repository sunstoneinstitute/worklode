// runreads.go narrows what the agent of an unattended run reads (WL-SPEC-86).
// Nobody watches it, and text from anywhere may have misled it, so it sees its
// own project and what its task needs from outside (store/runreads.go says what
// that is). Every read a task-scoped token reaches without naming its own task
// has a runRead in routeGuards; one without is refused in a run.
package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"

	"github.com/sunstoneinstitute/worklode/internal/designdoc"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/repourl"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// runRead reports whether an agent of an unattended run may make this read, and
// may narrow the request to what the agent may see. A request the handler will
// refuse as malformed, or whose subject does not exist, is not its business:
// the handler answers it.
type runRead func(s *server, r *http.Request, sub Subject) (bool, error)

// readInRun is what a run's agent may read through the route.
func (g routeGuard) readInRun(fn runRead) routeGuard {
	g.runRead = fn
	return g
}

// runReadsAll is for a read that holds nothing of any other project, or whose
// handler leaves that out.
func runReadsAll(*server, *http.Request, Subject) (bool, error) { return true, nil }

// runReadsProjectQuery holds a list with a ?project= to the agent's project.
// No project means every project, so the agent's own is filled in.
func runReadsProjectQuery(_ *server, r *http.Request, sub Subject) (bool, error) {
	q := r.URL.Query()
	if slices.ContainsFunc(q["project"], func(p string) bool { return p != "" && p != sub.RunProject }) {
		return false, nil
	}
	q.Set("project", sub.RunProject)
	r.URL.RawQuery = q.Encode()
	return true, nil
}

// runReadsTasks is runReadsProjectQuery for the task list. Its ?root= names one
// task to show, whatever the project says.
func runReadsTasks(s *server, r *http.Request, sub Subject) (bool, error) {
	if root := r.URL.Query().Get("root"); root != "" {
		t, err := s.st.GetTask(r.Context(), root)
		if err != nil {
			return true, ignoreMissing(err)
		}
		if t.Project != sub.RunProject {
			return false, nil
		}
	}
	return runReadsProjectQuery(s, r, sub)
}

// runReadsProject is for a route under /projects/{id}.
func runReadsProject(_ *server, r *http.Request, sub Subject) (bool, error) {
	return r.PathValue("id") == sub.RunProject, nil
}

// runReadsRemote is for a route that takes a repository's ?remote=.
func runReadsRemote(s *server, r *http.Request, sub Subject) (bool, error) {
	repo, err := repourl.Normalize(r.URL.Query().Get("remote"))
	if err != nil {
		return true, nil
	}
	p, err := s.st.ProjectForRepo(r.Context(), repo)
	if err != nil {
		return true, ignoreMissing(err)
	}
	return p.ID == sub.RunProject, nil
}

// runReadsDoc is for the text of the document {id}.
func runReadsDoc(s *server, r *http.Request, sub Subject) (bool, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return true, nil
	}
	ok, err := s.st.RunReadsDoc(r.Context(), sub.RunProject, sub.TaskID, id)
	if err != nil {
		return true, ignoreMissing(err)
	}
	return ok, nil
}

// runReadsOwnDoc is for what people said about the document {id}. A document of
// another project is open for its text only.
func runReadsOwnDoc(s *server, r *http.Request, sub Subject) (bool, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return true, nil
	}
	d, err := s.st.GetDoc(r.Context(), id)
	if err != nil {
		return true, ignoreMissing(err)
	}
	return d.Project == sub.RunProject, nil
}

// runReadsRule is for the text of the rule {id}.
func runReadsRule(s *server, r *http.Request, sub Subject) (bool, error) {
	rule, err := s.pathRule(r)
	if rule == nil || err != nil {
		return true, err
	}
	return s.st.RunReadsRule(r.Context(), sub.RunProject, sub.TaskID, rule.ID)
}

// runReadsOwnRule is runReadsOwnDoc for a rule.
func runReadsOwnRule(s *server, r *http.Request, sub Subject) (bool, error) {
	rule, err := s.pathRule(r)
	if rule == nil || err != nil {
		return true, err
	}
	return rule.Project == sub.RunProject, nil
}

// pathRule is the rule {id} names, or nil when it names none.
func (s *server) pathRule(r *http.Request) (*model.Rule, error) {
	ref, ok := designdoc.ParseRuleRef(r.PathValue("id"))
	if !ok {
		return nil, nil
	}
	rule, err := s.st.GetRule(r.Context(), ref.Key, ref.Number)
	return rule, ignoreMissing(err)
}

func ignoreMissing(err error) error {
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	return err
}

// resolveDocInRun is resolveAnyDocRef for the agent of an unattended run. By
// id or full name it finds what the agent may read, and a number or a slug
// means one of its own project's documents, so it is ambiguous only between
// those and names no candidate from elsewhere.
func (s *server) resolveDocInRun(ctx context.Context, sub Subject, ref string) (model.Doc, error) {
	d, err := s.st.ResolveDocRef(ctx, ref)
	if err == nil {
		ok, err := s.st.RunReadsDoc(ctx, sub.RunProject, sub.TaskID, d.ID)
		if err != nil {
			return model.Doc{}, err
		}
		if !ok {
			return model.Doc{}, fmt.Errorf("%s is outside project %s, and the task does not name it: %w", ref, sub.RunProject, store.ErrForbidden)
		}
		return *d, nil
	}
	if !errors.Is(err, store.ErrNotFound) && !errors.Is(err, store.ErrInvalidInput) {
		return model.Doc{}, err
	}
	docs, err := s.st.ListDocs(ctx, store.DocFilter{Project: sub.RunProject})
	if err != nil {
		return model.Doc{}, err
	}
	p, err := s.st.GetProject(ctx, sub.RunProject)
	if err != nil {
		return model.Doc{}, err
	}
	own, _, err := designdoc.ResolveRef(s.withProjectKeys(ctx, docs), p.Key, ref)
	if amb := (*designdoc.AmbiguousRefError)(nil); errors.As(err, &amb) {
		return model.Doc{}, fmt.Errorf("%s: %w", err, store.ErrInvalidInput)
	}
	if err != nil {
		return model.Doc{}, docRefMiss(ref)
	}
	return own, nil
}

// hiddenSkills lists the skills the subject of ctx is not shown: none, except
// for the agent of an unattended run.
func (s *server) hiddenSkills(ctx context.Context) ([]int64, error) {
	sub := subjectOf(ctx)
	if !sub.inRun() {
		return nil, nil
	}
	return s.st.SkillsOutsideRun(ctx, sub.RunProject, sub.TaskID)
}

// runReadsSkill is for one skill, by {name}.
func runReadsSkill(s *server, r *http.Request, _ Subject) (bool, error) {
	sk, err := s.st.GetSkill(r.Context(), r.PathValue("name"))
	if errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrAmbiguousSkill) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	hidden, err := s.hiddenSkills(r.Context())
	return !slices.Contains(hidden, sk.ID), err
}
