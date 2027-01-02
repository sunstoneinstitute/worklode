// progress.go serves the project Progress page's data (WL-REQ-1334): one bulk
// read of the project's corpus and task set (store.ProjectProgress), derived
// into model.ProjectProgress by internal/progress, plus the acts the reader
// may take on it. Nothing is stored and nothing is cached: every state is
// recomputed per request, so it can never disagree with `lode doc todo`. The
// page itself is the SPA's (web/app/src/pages/ProjectProgress.tsx).
package api

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/progress"
	"github.com/sunstoneinstitute/worklode/internal/store"
	"github.com/sunstoneinstitute/worklode/internal/watcher"
)

// readProgress is the read behind every progress answer by spec: the derived
// model for sub, narrowed to specs when it names any.
func (s *server) readProgress(ctx context.Context, project *store.Project, sub Subject, specs []int64) (model.ProjectProgress, error) {
	return s.deriveProgress(ctx, project, sub, progress.Derive, func() (progress.Input, error) {
		return s.st.ProjectProgress(ctx, project.ID, sub.ActorID, specs)
	})
}

// readProgressByUserStory is the same with a row per user story (WL-REQ-1844).
func (s *server) readProgressByUserStory(ctx context.Context, project *store.Project, sub Subject) (model.ProjectProgress, error) {
	return s.deriveProgress(ctx, project, sub, progress.DeriveByUserStory, func() (progress.Input, error) {
		return s.st.ProjectProgressByUserStory(ctx, project.ID, sub.ActorID)
	})
}

// deriveProgress derives what read finds, and adds each document's and rule's
// URL and the acts sub may take. The event cursor is read first, so a stream
// followed from it repeats an event this answer already shows rather than
// missing one.
func (s *server) deriveProgress(ctx context.Context, project *store.Project, sub Subject, derive func(progress.Input) model.ProjectProgress, read func() (progress.Input, error)) (model.ProjectProgress, error) {
	cursor, err := s.st.EventLogHorizonID(ctx)
	if err != nil {
		return model.ProjectProgress{}, err
	}
	in, err := read()
	if err != nil {
		return model.ProjectProgress{}, err
	}
	p := derive(in)
	p.EventCursor = cursor
	keys := map[string]string{project.Key: project.ID}
	urls := func(sections []model.ProgressSection, plans []model.ProgressPlan) {
		for i := range sections {
			sections[i].URL = ruleRefPath(sections[i].Rule, keys)
		}
		for i := range plans {
			plans[i].URL = progressDocURL(project.ID, "plan", plans[i].Doc, plans[i].Ref)
		}
	}
	for _, g := range p.Groups {
		for i := range g.Specs {
			spec := &g.Specs[i]
			spec.URL = progressDocURL(project.ID, "spec", spec.Doc, spec.Ref)
			urls(spec.Sections, spec.Plans)
		}
		for i := range g.UserStories {
			us := &g.UserStories[i]
			if us.Ref != "" {
				us.URL = ruleRefPath(us.Ref, keys)
			}
			urls(us.Sections, us.Plans)
		}
	}
	// The acts belong to a browser session (WL-REQ-1771), so a token's
	// answer names none.
	if sub.Via != authToken {
		var docs []int64
		var owners []string
		var drafts []bool
		addPlans := func(plans []model.ProgressPlan) {
			for _, plan := range plans {
				docs, owners, drafts = append(docs, plan.Doc), append(owners, plan.Owner), append(drafts, plan.Status == "draft")
			}
		}
		for _, g := range p.Groups {
			for _, spec := range g.Specs {
				docs, owners, drafts = append(docs, spec.Doc), append(owners, spec.Owner), append(drafts, spec.Status == "draft")
				addPlans(spec.Plans)
			}
			for _, us := range g.UserStories {
				addPlans(us.Plans)
			}
		}
		standings, err := s.st.ReviewStandings(ctx, docs)
		if err != nil {
			return model.ProjectProgress{}, err
		}
		names, err := s.st.ActorDisplayNames(ctx, owners)
		if err != nil {
			return model.ProjectProgress{}, err
		}
		// Only the owner may accept a draft, so only theirs need their texts read.
		var mine []int64
		for i, doc := range docs {
			if sub.Via == authSession && owners[i] == sub.ActorID && drafts[i] {
				mine = append(mine, doc)
			}
		}
		texts, err := s.st.AcceptTexts(ctx, mine)
		if err != nil {
			return model.ProjectProgress{}, err
		}
		s.offerProgressActs(&p, sub, standings, names, texts)
	}
	return p, nil
}

// progressDocURL is a document's page, from the ref the derivation carries.
func progressDocURL(project, kind string, doc int64, ref string) string {
	_, n, _ := model.SplitTaskID(ref) // <KEY>-<KIND>-<n> ends the way a task id does
	return model.DocCanonicalURL(model.Doc{ID: doc, Project: project, Kind: kind, Number: n})
}

// getProjectProgress handles GET /api/v1/projects/{id}/progress. The project
// is read first so an unknown id 404s rather than answering with an empty
// corpus. A project with no spec is not a 404 here: the page has nothing to
// draw then and says so, but "this project has no specs" is a real answer to
// an API question.
func (s *server) getProjectProgress(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	projectID := r.PathValue("id")
	var params model.ProjectProgressParams
	if err := readQuery(r, &params); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	project, err := s.st.GetProject(ctx, projectID)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	var p model.ProjectProgress
	switch params.By {
	case "", model.ProgressBySpec:
		p, err = s.readProgress(ctx, project, subjectFrom(r), nil)
	case model.ProgressByUserStory:
		p, err = s.readProgressByUserStory(ctx, project, subjectFrom(r))
	default:
		writeErr(w, http.StatusUnprocessableEntity, "by must be "+model.ProgressBySpec+" or "+model.ProgressByUserStory)
		return
	}
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// getProgressSpec handles GET /api/v1/projects/{id}/progress/spec/{doc}: one
// spec's row (WL-REQ-1787), from a read narrowed to that spec so a live
// refresh does not read the whole project. The group and next act still
// derive from that spec's own covering plans, exactly as the full answer
// computes them. 404 for a doc that is not a live spec of this project.
func (s *server) getProgressSpec(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	projectID := r.PathValue("id")
	docID, ok := pathInt64(w, r, "doc")
	if !ok {
		return
	}
	project, err := s.st.GetProject(ctx, projectID)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	p, err := s.readProgress(ctx, project, subjectFrom(r), []int64{docID})
	if err != nil {
		s.observeProgressFragmentRender("spec", "error")
		s.mapStoreErr(w, err)
		return
	}
	spec, ok := progressDerivedSpec(p, docID)
	if !ok {
		s.observeProgressFragmentRender("spec", "not_found")
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	s.observeProgressFragmentRender("spec", "ok")
	writeJSON(w, http.StatusOK, spec)
}

// progressDerivedSpec finds one spec in a derived model.ProjectProgress by
// its document id, or false when it holds none.
func progressDerivedSpec(p model.ProjectProgress, doc int64) (model.ProgressSpec, bool) {
	for _, g := range p.Groups {
		for _, spec := range g.Specs {
			if spec.Doc == doc {
				return spec, true
			}
		}
	}
	return model.ProgressSpec{}, false
}

// getProgressSummary handles GET /api/v1/projects/{id}/progress/summary: the
// rally band, the four group counts, the bar and the draft rally
// (WL-REQ-1787), everything the page draws outside the spec rows. These
// facts are project-wide, so the read is the unfiltered one.
func (s *server) getProgressSummary(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	projectID := r.PathValue("id")
	project, err := s.st.GetProject(ctx, projectID)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	p, err := s.readProgress(ctx, project, subjectFrom(r), nil)
	if err != nil {
		s.observeProgressFragmentRender("summary", "error")
		s.mapStoreErr(w, err)
		return
	}
	s.observeProgressFragmentRender("summary", "ok")
	writeJSON(w, http.StatusOK, model.ProgressSummary{Rally: p.Rally, Draft: p.Draft, Counts: p.Counts, Bar: p.Bar})
}

// --- the acts a reader may take (WL-REQ-1783) ------------------------------

// offerProgressActs puts on p every act the page offers sub, each with the
// reason sub may not take it. The write routes hold the same gates; this only
// lets the page say no before a click does. standings are by document id,
// names the owners' display names by actor id, texts what an accept is about, by
// document id, for the documents sub may accept.
func (s *server) offerProgressActs(p *model.ProjectProgress, sub Subject, standings map[int64]store.ReviewStanding, names map[string]string, texts map[int64]model.AcceptDocInput) {
	viewer := ""
	if sub.Via == authSession {
		viewer = sub.ActorID
	}
	// signedIn is an act any signed-in reader may take.
	signedIn := func(act, to string) model.ProgressOffer {
		o := model.ProgressOffer{Act: act}
		if viewer == "" {
			o.Reason = "sign in to " + to
		}
		return o
	}
	accept := func(doc int64, ref, owner string) model.ProgressOffer {
		o := offerAccept(ref, owner, names[owner], viewer)
		if o.Reason == "" {
			o.Version, o.SHA256 = texts[doc].Version, texts[doc].SHA256
		}
		return o
	}
	review := func(doc int64, ref, page string) model.ProgressOffer {
		o := signedIn("review", "request a review")
		switch standing := standings[doc]; {
		case o.Reason != "":
		case standing.Open != 0:
			o.Reason = "a review of " + ref + " is already open"
			o.Link = &model.SentencePart{Text: fmt.Sprintf("Review %d is open", standing.Open), URL: fmt.Sprintf("/projects/%s/reviews/%d", url.PathEscape(p.Project), standing.Open)}
		case standing.Reviewers == 0:
			o.Reason = ref + " has no reviewers yet"
			o.Link = &model.SentencePart{Text: "No reviewers", URL: page}
		}
		return o
	}
	offerPlans := func(plans []model.ProgressPlan) {
		for j := range plans {
			plan := &plans[j]
			plan.Acts = nil
			if plan.State == "draft" {
				plan.Acts = append(plan.Acts, accept(plan.Doc, plan.Ref, plan.Owner))
			}
			plan.Acts = append(plan.Acts, review(plan.Doc, plan.Ref, plan.URL))
			for k := range plan.Tasks {
				if m := plan.Tasks[k].Merge; m != nil {
					switch {
					case s.appAuth == nil:
						m.Reason = "no GitHub App is configured"
					case m.Reason == "" && viewer == "":
						m.Reason = "sign in to merge"
					}
				}
			}
		}
	}
	for _, g := range p.Groups {
		for i := range g.Specs {
			spec := &g.Specs[i]
			spec.Acts = nil
			// A draft spec is accepted from its row the way a draft plan is
			// from its line; an accepted one has nothing to accept.
			if spec.Status == "draft" {
				spec.Acts = append(spec.Acts, accept(spec.Doc, spec.Ref, spec.Owner))
			}
			// An open planning task is drawn as a link instead: minting a
			// second is not an act the page offers.
			if spec.PlanningTask == "" && progress.OwesPlan(*spec) {
				spec.Acts = append(spec.Acts, signedIn("plan", "create a planning task"))
			}
			// A spec with nothing outstanding is a no-op the route answers
			// with added 0, not an act to leave out.
			spec.Acts = append(spec.Acts, signedIn("rally", "assemble a rally"), review(spec.Doc, spec.Ref, spec.URL))
			offerPlans(spec.Plans)
		}
		for i := range g.UserStories {
			offerPlans(g.UserStories[i].Plans)
		}
	}
	if p.Draft != nil {
		p.Draft.Acts = []model.ProgressOffer{
			signedIn("confirm", "publish a rally"), signedIn("discard", "discard a rally"),
		}
	}
}

// offerAccept is Accept on one draft document. Only its owner may take it,
// because that is the only actor store.AcceptDoc admits (WL-REQ-170). name is
// what the reason calls the owner, their id when it is empty.
func offerAccept(ref, owner, name, viewer string) model.ProgressOffer {
	o := model.ProgressOffer{Act: "accept"}
	switch {
	case viewer == "":
		o.Reason = "sign in to accept"
	case owner == "":
		o.Reason = ref + " has no owner to accept it"
	case owner != viewer:
		o.Reason = ref + " is owned by " + cmp.Or(name, owner)
	}
	return o
}

// hasSpecs says whether the web app offers the project's Progress page. It is
// not carried on model.CockpitProject, whose shape WL-SPEC-82 fixes. A failed
// read logs and hides the entry: the page it leads to
// would fail the same way.
func (s *server) hasSpecs(ctx context.Context, projectID string) bool {
	has, err := s.st.ProjectHasSpecs(ctx, projectID)
	if err != nil {
		s.log.Error("check project specs", "err", err, "project", projectID)
		return false
	}
	return has
}

// getSpecProgress handles GET /api/v1/docs/{id}/progress: one spec's progress
// for the caller (WL-REQ-1963), from a ProjectProgress read narrowed to that
// spec. 404 for a document that is not a live spec. Tasks the caller may not
// read are dropped from the plans and kept in every count (WL-RULE-1918).
func (s *server) getSpecProgress(w http.ResponseWriter, r *http.Request) {
	id, ok := docID(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	d, err := s.st.GetDoc(ctx, id)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	sub := subjectFrom(r)
	in, err := s.st.ProjectProgress(ctx, d.Project, sub.ActorID, []int64{id})
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	sp, ok := progress.DeriveSpec(in, id, sub.ActorID)
	if !ok {
		writeErr(w, http.StatusNotFound, "not a spec")
		return
	}
	for i := range sp.Plans {
		sp.Plans[i].Tasks = slices.DeleteFunc(sp.Plans[i].Tasks, func(t model.ProgressTask) bool {
			return !mayReadTask(sub, t.ID)
		})
	}
	writeJSON(w, http.StatusOK, sp)
}

// mayReadTask is the task visibility predicate (WL-RULE-1918): what the task's
// own read route, GET /api/v1/tasks/{id}, admits. A task-scoped token reads
// only its bound task there.
func mayReadTask(sub Subject, task string) bool {
	return Decide(Request{Subject: sub, Permission: permTaskRead}).Allowed &&
		(sub.TaskID == "" || sub.TaskID == task)
}

// --- writes (WL-REQ-1337) -------------------------------------------------

// maxActBody caps an act's body at 64 KiB. These bodies name documents and
// plans; nothing legitimate approaches the cap.
const maxActBody = 64 << 10

// readActBody reads the JSON object an act posts into dst, which may be nil
// for a route that takes no fields and so may be sent no body. It returns what
// is wrong with the body, or "".
func readActBody(w http.ResponseWriter, r *http.Request, dst any) string {
	r.Body = http.MaxBytesReader(w, r.Body, maxActBody)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return "the body could not be read"
	}
	if dst == nil && len(raw) == 0 {
		return ""
	}
	// Read once into raw fields before decoding into dst, so a body naming
	// an actor is refused by the rule it breaks rather than as an unknown
	// field. Rule 6: the acting actor is the session's, never the body's.
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return "the body is not a JSON object"
	}
	if _, named := fields["actor"]; named {
		return "the actor is the session"
	}
	if dst != nil {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(dst); err != nil {
			return "the body could not be read: " + err.Error()
		}
	}
	return ""
}

// beginProgressWrite opens every write of this page. apiGuard has already
// refused a request that is not same-origin, lacks the page header, is not
// JSON, or comes without a browser session (WL-REQ-1338 rules 2 to 4,
// WL-REQ-1771). What is left is the body, at most 64 KiB and never naming an
// actor, and the project. It answers a refusal itself and returns ok false.
// route is the metric label, not a path.
func (s *server) beginProgressWrite(w http.ResponseWriter, r *http.Request, route string, dst any) (Subject, string, bool) {
	s.setWebHeaders(w) // frame-ancestors 'none' on a write's reply too
	if msg := readActBody(w, r, dst); msg != "" {
		s.observeProgressWrite(route, "refused")
		writeErr(w, http.StatusUnprocessableEntity, msg)
		return Subject{}, "", false
	}
	projectID := r.PathValue("id")
	if _, err := s.st.GetProject(r.Context(), projectID); err != nil {
		s.observeProgressWrite(route, "refused")
		s.mapStoreErr(w, err)
		return Subject{}, "", false
	}
	return subjectFrom(r), projectID, true
}

// progressAccept handles POST /api/v1/projects/{id}/progress/accept (WL-REQ-1783). It
// performs exactly what POST /api/v1/docs/{id}/accept performs — the same
// typed event, the same store.AcceptDoc — so the owner gate (WL-REQ-170) and, for
// a plan, minting its tasks in the same transaction (WL-REQ-174) are the
// store's. This page can never accept what `lode doc accept` would refuse.
//
// Two refusals are the route's own. A document of another project is a 404:
// the route is project-scoped, whatever the caller may do with that document
// elsewhere. A document that is not draft is a 409, because draft is the
// state the button is offered on (WL-REQ-1783) and a plan is otherwise re-acceptable
// while accepted, which would turn a stale page's second click into a silent
// no-op reported as success. Neither discloses anything the viewer did not
// just read off the page.
func (s *server) progressAccept(w http.ResponseWriter, r *http.Request) {
	var body model.ProgressAcceptInput
	sub, projectID, ok := s.beginProgressWrite(w, r, "accept", &body)
	if !ok {
		return
	}
	ctx := r.Context()

	doc, err := s.st.GetDoc(ctx, body.Doc)
	if err != nil {
		s.observeProgressWrite("accept", progressWriteOutcome(err))
		s.mapStoreErr(w, err)
		return
	}
	if doc.Project != projectID {
		s.observeProgressWrite("accept", "refused")
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	if doc.Status != "draft" {
		s.observeProgressWrite("accept", "conflict")
		writeErr(w, http.StatusConflict, fmt.Sprintf("doc %d is %s, not draft", doc.ID, doc.Status))
		return
	}

	accepted, minted, inserted, err := s.emitDocAccepted(ctx, doc, sub.ActorID, body.AcceptDocInput)
	switch {
	// A ChangedError goes to mapStoreErr below, which names what changed.
	//
	// The backbone refused the state, not the actor: the depth gate, a plan
	// that will not parse, or a document that left draft between the check
	// above and the row lock. WL-REQ-1338 rule 4 makes that a 409 here rather than
	// mapStoreErr's 422, which on this route means a malformed body.
	case errors.Is(err, store.ErrInvalidInput):
		s.observeProgressWrite("accept", "conflict")
		writeErr(w, http.StatusConflict, err.Error())
	case err != nil:
		s.observeProgressWrite("accept", progressWriteOutcome(err))
		s.mapStoreErr(w, err)
	case !inserted:
		// Someone else accepted this document at this version while the
		// request was in flight, so nothing was applied here. Reporting it as
		// a success would credit this actor with an accept the owner gate
		// never admitted (WL-REQ-1338 rule 7).
		s.observeProgressWrite("accept", "conflict")
		writeErr(w, http.StatusConflict, fmt.Sprintf("doc %d was already accepted", doc.ID))
	default:
		s.st.RecordPlanTasksMinted(len(minted))
		s.observeProgressWrite("accept", "ok")
		writeJSON(w, http.StatusOK, model.ProgressAcceptResponse{
			Doc: accepted.ID, Status: accepted.Status, Minted: len(minted),
		})
	}
}

// progressWriteOutcome bounds a store error to one of the write metric's
// outcomes: "refused" is the act declined — an unknown document, an actor
// who is not the owner, a closed project — and "error" is a fault. Every write
// on this page classifies its store errors through this one function.
func progressWriteOutcome(err error) string {
	if errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrForbidden) || errors.Is(err, store.ErrProjectClosed) {
		return "refused"
	}
	if errors.As(err, new(*store.ChangedError)) {
		return "conflict"
	}
	return "error"
}

// progressPlan handles POST /api/v1/projects/{id}/progress/plan (WL-REQ-1783): mint the
// planning task for a spec, the same task WL-RULE-179 mints when the spec is
// accepted. Title and guard come from internal/watcher, so a task minted
// here and one minted on acceptance are the same thing.
//
// The guard runs before anything else: an open design task about the spec is
// returned as the answer, with existing true, so a second click on a stale
// page mints nothing (WL-REQ-1338 rule 7). Only then does the route check what the
// button is offered on — an unplanned requirement, or a spec with no rule yet —
// and refuse any other spec with a 409.
func (s *server) progressPlan(w http.ResponseWriter, r *http.Request) {
	var body model.ProgressPlanInput
	sub, projectID, ok := s.beginProgressWrite(w, r, "plan", &body)
	if !ok {
		return
	}
	ctx := r.Context()

	doc, err := s.st.GetDoc(ctx, body.Doc)
	if err != nil {
		s.observeProgressWrite("plan", progressWriteOutcome(err))
		s.mapStoreErr(w, err)
		return
	}
	// A document of another project, or one that is not a spec, is not found
	// on this route: the planning task is about a spec of this project and
	// nothing else.
	if doc.Project != projectID || doc.Kind != "spec" {
		s.observeProgressWrite("plan", "refused")
		writeErr(w, http.StatusNotFound, "not found")
		return
	}

	open, err := s.st.OpenTaskForDoc(ctx, doc.ID, "design")
	if err != nil {
		s.observeProgressWrite("plan", progressWriteOutcome(err))
		s.mapStoreErr(w, err)
		return
	}
	if open != "" {
		s.observeProgressWrite("plan", "ok")
		writeJSON(w, http.StatusOK, model.ProgressPlanResponse{Task: open, Existing: true})
		return
	}

	unplanned, err := s.specHasUnplanned(ctx, projectID, doc.ID)
	if err != nil {
		s.observeProgressWrite("plan", progressWriteOutcome(err))
		s.mapStoreErr(w, err)
		return
	}
	if !unplanned {
		s.observeProgressWrite("plan", "conflict")
		writeErr(w, http.StatusConflict, fmt.Sprintf("doc %d has no unplanned requirement", doc.ID))
		return
	}

	var minted string
	err = s.recordEvent(ctx, "web", "task.created",
		map[string]any{"doc": store.DocIRI(*doc), "kind": "design", "route": "progress/plan"},
		func(tx *sql.Tx, eventID int64) error {
			id, err := s.mintPlanningTask(ctx, tx, doc, sub.ActorID, eventID)
			if err != nil {
				return err
			}
			minted = id
			// The id is allocated inside this transaction, after the payload
			// was marshalled, so the event names its task from here (WL-RULE-179).
			return store.AttributeEventToTask(tx, eventID, id)
		})
	if err != nil {
		s.observeProgressWrite("plan", progressWriteOutcome(err))
		s.mapStoreErr(w, err)
		return
	}
	s.observeProgressWrite("plan", "ok")
	writeJSON(w, http.StatusOK, model.ProgressPlanResponse{Task: minted})
}

// progressSpec is one spec's row as the page derives it, or nil when the
// project's progress model holds no such spec. Every write that has to know
// what the page showed reads it through here rather than a query of its own,
// so a route can never refuse an act the page offered, or offer one the route
// refuses.
func (s *server) progressSpec(ctx context.Context, projectID string, doc int64) (*model.ProgressSpec, error) {
	in, err := s.st.ProjectProgress(ctx, projectID, "", []int64{doc})
	if err != nil {
		return nil, err
	}
	if spec, ok := progressDerivedSpec(progress.Derive(in), doc); ok {
		return &spec, nil
	}
	return nil, nil
}

// specHasUnplanned reports whether the spec still has something no plan
// covers (WL-REQ-1335) — WL-REQ-1783's condition for offering the Plan button.
func (s *server) specHasUnplanned(ctx context.Context, projectID string, doc int64) (bool, error) {
	spec, err := s.progressSpec(ctx, projectID, doc)
	if err != nil || spec == nil {
		return false, err
	}
	return progress.OwesPlan(*spec), nil
}

// mintPlanningTask creates WL-RULE-179's planning task about doc inside tx —
// WL-REQ-1783's act. Title and body come from internal/watcher, so a task minted
// here, one minted by the Plan button, and one minted when the spec was
// accepted are all the same thing. The caller guards with OpenTaskForDoc
// first; this mints unconditionally.
func (s *server) mintPlanningTask(ctx context.Context, tx *sql.Tx, doc *model.Doc, actorID string, eventID int64) (string, error) {
	t, err := store.CreateTask(tx, s.st.Now(), store.TaskInput{
		ProjectID:  doc.Project,
		Title:      watcher.PlanningTitle(string(doc.Title)),
		Body:       watcher.PlanningBody(s.withProjectKey(ctx, *doc).FormatRef(), doc.Version),
		Kind:       "design",
		Priority:   "medium",
		AboutDoc:   doc.ID,
		CreatedBy:  actorID,
		InformedBy: eventID,
	}, eventID)
	if err != nil {
		return "", err
	}
	return t.ID, nil
}

// --- the rally act (WL-REQ-1337) -----------------------------------------

// progressRallyAdd handles POST /api/v1/projects/{id}/progress/rally/add: put the
// work that drives one spec to completion into the project's draft rally,
// minting what does not exist yet. Membership is progress.RallyMembers, a
// pure rule over the same derivation the page rendered, so the button and the
// route cannot disagree about what "the rest of this spec" means.
//
// Everything the act does commits together under one rally.assembled event:
// the draft rally is created if the project has none, the planning task and
// the accept prompts are minted, and every member is added. Adding is
// set-like in the store, so a second add of the same spec reuses what the
// first minted and answers 200 with added 0 (WL-REQ-1338 rule 7).
func (s *server) progressRallyAdd(w http.ResponseWriter, r *http.Request) {
	var body model.ProgressRallyAddInput
	sub, projectID, ok := s.beginProgressWrite(w, r, "rally/add", &body)
	if !ok {
		return
	}
	ctx := r.Context()

	doc, err := s.st.GetDoc(ctx, body.Doc)
	if err != nil {
		s.observeProgressWrite("rally/add", progressWriteOutcome(err))
		s.mapStoreErr(w, err)
		return
	}
	// A rally is assembled from a spec of this project. Anything else is not
	// found here, whatever it is elsewhere.
	if doc.Project != projectID || doc.Kind != "spec" {
		s.observeProgressWrite("rally/add", "refused")
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	spec, err := s.progressSpec(ctx, projectID, doc.ID)
	if err != nil {
		s.observeProgressWrite("rally/add", progressWriteOutcome(err))
		s.mapStoreErr(w, err)
		return
	}
	if spec == nil {
		s.observeProgressWrite("rally/add", "refused")
		writeErr(w, http.StatusNotFound, "not found")
		return
	}

	// The one fact RallyMembers needs and the derivation does not carry: the
	// open prompt to accept each draft plan, which is a member in its own
	// right once it exists (WL-REQ-1784).
	facts := map[string]progress.PlanFacts{}
	for _, p := range spec.Plans {
		if p.State != "draft" {
			continue
		}
		open, err := s.st.OpenTaskForDoc(ctx, p.Doc, "decision")
		if err != nil {
			s.observeProgressWrite("rally/add", progressWriteOutcome(err))
			s.mapStoreErr(w, err)
			return
		}
		facts[p.Ref] = progress.PlanFacts{DecisionTask: open}
	}
	members := progress.RallyMembers(*spec, facts)

	var rallyID string
	var added int
	err = s.recordEvent(ctx, "web", "rally.assembled",
		map[string]any{"doc": store.DocIRI(*doc), "route": "progress/rally/add"},
		func(tx *sql.Tx, eventID int64) error {
			now := s.st.Now()
			rally, err := store.EnsureDraftRally(tx, now, projectID, sub.ActorID, eventID)
			if err != nil {
				return err
			}
			rallyID = rally.ID
			ids := slices.Clone(members.Execute)
			if members.NeedsPlanning {
				id, err := s.mintPlanningTask(ctx, tx, doc, sub.ActorID, eventID)
				if err != nil {
					return err
				}
				ids = append(ids, id)
			}
			for _, planDoc := range members.NeedsAccept {
				t, err := store.MintAcceptDecision(tx, now, planDoc, sub.ActorID, eventID)
				if err != nil {
					return err
				}
				ids = append(ids, t.ID)
			}
			added, err = store.AddRallyMembers(tx, now, rally.ID, ids, eventID)
			if err != nil {
				return err
			}
			// The rally's id is only known inside this transaction when the
			// add created it, so the event names its task from here.
			return store.AttributeEventToTask(tx, eventID, rally.ID)
		})
	if err != nil {
		s.observeProgressWrite("rally/add", progressWriteOutcome(err))
		s.mapStoreErr(w, err)
		return
	}

	band, err := s.st.DraftRallyBand(ctx, projectID)
	if err != nil || band == nil {
		s.observeProgressWrite("rally/add", "error")
		s.mapStoreErr(w, err)
		return
	}
	s.observeProgressWrite("rally/add", "ok")
	writeJSON(w, http.StatusOK, model.ProgressRallyAddResponse{
		Rally: rallyID, Added: added, Members: band.Members, Specs: band.Specs,
	})
}

// progressRallyConfirm handles POST /api/v1/projects/{id}/progress/rally/confirm:
// publish the draft rally, which is what WL-REQ-99 calls activation. The
// backbone allows one active rally per project and migration 0069's partial
// unique index is what enforces it, so a project that already has one is
// refused there rather than by a check here — and the refusal names the rally
// holding the slot, which is the sentence the footer shows (WL-REQ-1784).
func (s *server) progressRallyConfirm(w http.ResponseWriter, r *http.Request) {
	s.progressRallyMove(w, r, "rally/confirm", "ready")
}

// progressRallyDiscard handles POST /api/v1/projects/{id}/progress/rally/discard:
// abandon the draft rally, which drops it from every reader and takes its
// edges out of the footer's count.
func (s *server) progressRallyDiscard(w http.ResponseWriter, r *http.Request) {
	s.progressRallyMove(w, r, "rally/discard", "abandoned")
}

// progressRallyMove is the body Confirm and Discard share: both move the one
// draft rally out of draft, and both are a 409 when the project has none —
// the footer is not drawn without one, so a request arriving here came from a
// stale page.
func (s *server) progressRallyMove(w http.ResponseWriter, r *http.Request, route, to string) {
	_, projectID, ok := s.beginProgressWrite(w, r, route, nil)
	if !ok {
		return
	}
	ctx := r.Context()

	rally, err := s.st.DraftRally(ctx, projectID)
	if errors.Is(err, store.ErrNotFound) {
		s.observeProgressWrite(route, "conflict")
		writeErr(w, http.StatusConflict, "this project has no draft rally")
		return
	}
	if err != nil {
		s.observeProgressWrite(route, progressWriteOutcome(err))
		s.mapStoreErr(w, err)
		return
	}

	err = s.recordTaskEvent(ctx, "web", "task.transition", rally.ID,
		map[string]string{"from": "draft", "to": to, "route": "progress/" + route},
		func(tx *sql.Tx, eventID int64) error {
			return store.Transition(tx, s.st.Now(), rally.ID, "draft", to, eventID)
		})
	switch {
	case err == nil:
		s.observeProgressWrite(route, "ok")
		writeJSON(w, http.StatusOK, model.ProgressRallyResponse{Rally: rally.ID, State: to})
	// The project already has an active rally (the unique index refused the
	// publish), or the draft moved between the read above and the write.
	// Both are the page being stale, which is a 409, not a fault.
	case errors.Is(err, store.ErrInvalidInput), errors.Is(err, store.ErrBadTransition):
		s.observeProgressWrite(route, "conflict")
		s.writeRallyConflict(ctx, w, projectID, err)
	default:
		s.observeProgressWrite(route, progressWriteOutcome(err))
		s.mapStoreErr(w, err)
	}
}

// writeRallyConflict writes the 409 a refused Confirm gets. When the project
// has an active rally it is named, in the sentence WL-REQ-1784 puts in the footer,
// so the page can say which rally holds the slot without a second read; with
// no active rally the store's own reason stands.
func (s *server) writeRallyConflict(ctx context.Context, w http.ResponseWriter, projectID string, cause error) {
	active, err := s.st.ActiveRally(ctx, projectID)
	if err != nil {
		writeErr(w, http.StatusConflict, cause.Error())
		return
	}
	writeJSON(w, http.StatusConflict, model.ProgressRallyConflict{
		Error:  active.ID + " is already active; finish or abandon it first",
		Active: active.ID,
	})
}

// --- the live stream (WL-REQ-1339) --------------------------------------

// progressEvents handles GET /api/v1/projects/{id}/progress/events: the
// project's slice of the event log, followed live on the fan-out
// (WL-REQ-1919), so the Progress page redraws on what changed rather than
// polling the whole derivation. Cursor, heartbeats, Last-Event-ID and
// re-authentication are the fan-out's, shared with streamEvents. Where this
// route differs: only the events the subject may read (WL-RULE-1918) and
// attributed to this route's project become frames. A project with nothing
// this page shows still advances its cursor and sends nothing.
//
// permWebRead, not permEventStream: every reader of the page may follow it,
// which WL-REQ-1786 allows because a frame carries nothing about a task,
// plan or spec that reader could not already read off the page itself.
func (s *server) progressEvents(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	projectID := r.PathValue("id")
	if _, err := s.st.GetProject(ctx, projectID); err != nil {
		s.mapStoreErr(w, err)
		return
	}
	var p model.ProgressEventsParams
	if err := readQuery(r, &p); err != nil {
		writeBodyErr(w, err)
		return
	}

	ctx, rc, cursor, stop, ok := s.beginEventStream(w, r, "progress event stream", "event id")
	if !ok {
		return
	}

	s.observeProgressStreamOpen()
	defer s.observeProgressStreamClose()
	defer stop()

	if cursor < 0 {
		var err error
		if cursor, err = s.st.EventLogHorizonID(ctx); err != nil {
			s.observeEventStreamClosed("progress", s.streamEnd(ctx, "find progress stream head", err))
			return
		}
	}

	s.follow(ctx, w, r, rc, "progress", cursor, func(ctx context.Context, sub Subject, events []store.Event, attrs []model.EventAttribution) (int, bool, error) {
		// A GitHub correlation is added to the recorded payload by the
		// delivery's second transaction. Stop before an event whose apply is
		// still running, otherwise advancing past it would permanently lose
		// the task frame; the fan-out reads it again from this cursor.
		// Applied events with no correlation are complete and may still be
		// consumed.
		for i, e := range events {
			kind := progress.FrameKind(e.Type)
			if e.Source == "github" && !e.Applied && attrs[i].Kind != model.EventEntityTask &&
				(kind == "pr" || kind == "ci") {
				events, attrs = events[:i], attrs[:i]
				break
			}
		}
		shown, shownAttrs, err := s.visibleEvents(ctx, sub, events, attrs)
		if err != nil {
			return 0, false, fmt.Errorf("decide progress event visibility: %w", err)
		}
		s.observeEventStreamWithheld("progress", len(events)-len(shown))
		if len(shown) == 0 {
			return len(events), false, nil
		}
		frames, err := s.progressFrames(ctx, projectID, shown, shownAttrs)
		if err != nil {
			return 0, false, fmt.Errorf("place progress frames: %w", err)
		}
		if len(frames) == 0 {
			return len(events), false, nil
		}
		for _, f := range frames {
			if err := writeProgressFrame(w, f); err != nil {
				return 0, false, streamWriteErr(err)
			}
		}
		if err := rc.Flush(); err != nil {
			return 0, false, streamWriteErr(err)
		}
		s.observeProgressStreamFrames(len(frames))
		s.observeEventStreamSent("progress", len(frames))
		return len(events), true, nil
	})
}

// progressFrame pairs one derived model.ProgressEventFrame with the id of
// the backbone event that produced it — the id: line, and what an encoding
// failure is attributed to.
type progressFrame struct {
	id    int64
	frame model.ProgressEventFrame
}

// progressOrigin is what a frame takes from the event that produced it:
// which event, its type and time, and the task's state when it names a task.
type progressOrigin struct {
	eventID int64
	typ     string
	at      time.Time
	state   string
}

// progressFrames shapes one poll's attributed events into the frames this
// project's stream sends. Attribution (store.AttributeEvents) says which task,
// document or rule each event names and its project; a task or document outside
// projectID, another entity kind, or nothing is dropped (WL-REQ-1339), as is an
// event whose type this page does not model (progress.FrameKind). A rule of any
// project stays, because a spec of projectID may arrange it.
// What is left is placed under its plan and specs in one batched
// store.ProgressPlacements call, never one call per event.
//
// A delivery event transitions a set of tasks, so its attribution lists them
// in Tasks and it fans out into one frame per task. A supersede fans out over
// its Rules likewise. When several events in a
// poll name the same entity, the latest one is the frame's event.
func (s *server) progressFrames(ctx context.Context, projectID string, events []store.Event, attrs []model.EventAttribution) ([]progressFrame, error) {
	var taskIDs, ruleRefs []string
	var docIDs []int64
	taskOrigin, ruleOrigin := map[string]progressOrigin{}, map[string]progressOrigin{}
	docOrigin := map[int64]progressOrigin{}
	for i, e := range events {
		if progress.FrameKind(e.Type) == "" {
			continue
		}
		a := attrs[i]
		o := progressOrigin{eventID: e.ID, typ: e.Type, at: e.ReceivedAt}
		switch a.Kind {
		case model.EventEntityTask:
			tasks := a.Tasks
			if len(tasks) == 0 {
				tasks = []model.EventTask{{ID: a.ID, Project: a.Project, State: a.State}}
			}
			for _, t := range tasks {
				if t.Project != projectID {
					continue
				}
				if _, seen := taskOrigin[t.ID]; !seen {
					taskIDs = append(taskIDs, t.ID)
				}
				o.state = t.State
				taskOrigin[t.ID] = o
			}
		case model.EventEntityDoc:
			id, err := strconv.ParseInt(a.ID, 10, 64)
			if err != nil || a.Project != projectID {
				continue
			}
			if _, seen := docOrigin[id]; !seen {
				docIDs = append(docIDs, id)
			}
			docOrigin[id] = o
		case model.EventEntityRule:
			rules := a.Rules
			if len(rules) == 0 {
				rules = []model.EventRule{{ID: a.ID, Project: a.Project}}
			}
			for _, r := range rules {
				if _, seen := ruleOrigin[r.ID]; !seen {
					ruleRefs = append(ruleRefs, r.ID)
				}
				ruleOrigin[r.ID] = o
			}
		}
	}
	if len(taskIDs) == 0 && len(docIDs) == 0 && len(ruleRefs) == 0 {
		return nil, nil
	}

	placements, err := s.st.ProgressPlacements(ctx, projectID, taskIDs, docIDs, ruleRefs)
	if err != nil {
		return nil, err
	}

	out := make([]progressFrame, 0, len(placements))
	for _, p := range placements {
		// A document placement's Plan is the document itself, or, for a bare
		// spec, the sole entry of Specs.
		var o progressOrigin
		switch {
		case p.Task != "":
			o = taskOrigin[p.Task]
		case p.Rule != "":
			o = ruleOrigin[p.Rule]
		case p.Plan != 0:
			o = docOrigin[p.Plan]
		case len(p.Specs) == 1:
			o = docOrigin[p.Specs[0]]
		}
		out = append(out, progressFrame{
			id: o.eventID,
			frame: model.ProgressEventFrame{
				Event: o.typ, Task: p.Task, State: o.state,
				Plan: p.Plan, Specs: p.Specs, Rally: p.Rally, At: o.at,
			},
		})
	}
	return out, nil
}

// writeProgressFrame writes one SSE message for a resolved touch, mirroring
// writeEventFrame. event: is always the constant "progress" here — unlike
// the raw log follow, nothing about this frame's shape is attacker-supplied,
// so there is no line-break to strip.
func writeProgressFrame(w io.Writer, f progressFrame) error {
	data, err := json.Marshal(f.frame)
	if err != nil {
		return fmt.Errorf("%w %d: %w", errEncodeEvent, f.id, err)
	}
	_, err = fmt.Fprintf(w, "id: %d\nevent: progress\ndata: %s\n\n", f.id, data)
	return err
}

// progressWriteDoc is the routeDoc every Progress write shares: what the page
// sends and gets back, and the 409 the backbone refuses with.
func progressWriteDoc(summary string, request, ok any) routeDoc {
	return routeDoc{summary: summary, request: request, responses: map[int]any{
		http.StatusOK:                  ok,
		http.StatusNotFound:            model.ErrorResponse{},
		http.StatusConflict:            model.ErrorResponse{},
		http.StatusUnprocessableEntity: model.ErrorResponse{},
	}}
}

// progressRouteDocs documents the routes this file and progressmerge.go serve;
// see routeDoc in openapi.go.
var progressRouteDocs = map[string]routeDoc{
	"GET /api/v1/docs/{id}/progress": {
		summary: "Get one spec's progress for the caller",
		responses: map[int]any{
			http.StatusOK:       model.SpecProgress{},
			http.StatusNotFound: model.ErrorResponse{},
		},
	},
	"GET /api/v1/projects/{id}/progress": {
		summary: "Get a project's progress, by spec or by user story",
		params:  model.ProjectProgressParams{},
		responses: map[int]any{
			http.StatusOK:                  model.ProjectProgress{},
			http.StatusNotFound:            model.ErrorResponse{},
			http.StatusUnprocessableEntity: model.ErrorResponse{},
		},
	},
	"GET /api/v1/projects/{id}/progress/spec/{doc}": {
		summary: "Get one spec's row of a project's progress",
		responses: map[int]any{
			http.StatusOK:       model.ProgressSpec{},
			http.StatusNotFound: model.ErrorResponse{},
		},
	},
	"GET /api/v1/projects/{id}/progress/summary": {
		summary:   "Get a project's progress without its spec rows",
		responses: map[int]any{http.StatusOK: model.ProgressSummary{}},
	},
	"GET /api/v1/projects/{id}/progress/events": {
		summary:             "Follow a project's progress live over server-sent events",
		responseContentType: "text/event-stream",
		// Each frame's data: line is one ProgressEventFrame.
		responses: map[int]any{http.StatusOK: model.ProgressEventFrame{}},
		params:    model.ProgressEventsParams{},
	},
	"POST /api/v1/projects/{id}/progress/accept": progressWriteDoc(
		"Accept a draft spec or plan as its owner", model.ProgressAcceptInput{}, model.ProgressAcceptResponse{}),
	"POST /api/v1/projects/{id}/progress/plan": progressWriteDoc(
		"Create the planning task for a spec that has something unplanned", model.ProgressPlanInput{}, model.ProgressPlanResponse{}),
	"POST /api/v1/projects/{id}/progress/rally/add": progressWriteDoc(
		"Add a spec's remaining work to the project's draft rally", model.ProgressRallyAddInput{}, model.ProgressRallyAddResponse{}),
	"POST /api/v1/projects/{id}/progress/rally/confirm": {
		summary: "Publish the project's draft rally",
		responses: map[int]any{
			http.StatusOK:       model.ProgressRallyResponse{},
			http.StatusConflict: model.ProgressRallyConflict{},
		},
	},
	"POST /api/v1/projects/{id}/progress/rally/discard": {
		summary: "Discard the project's draft rally",
		responses: map[int]any{
			http.StatusOK:       model.ProgressRallyResponse{},
			http.StatusConflict: model.ErrorResponse{},
		},
	},
	"POST /api/v1/projects/{id}/progress/merge": {
		summary: "Merge a task's pull request, or queue it for merge",
		request: model.ProgressMergeInput{},
		responses: map[int]any{
			http.StatusOK:                 model.ProgressMergeResponse{},
			http.StatusNotFound:           model.ErrorResponse{},
			http.StatusConflict:           model.ErrorResponse{},
			http.StatusBadGateway:         model.ErrorResponse{},
			http.StatusServiceUnavailable: model.ErrorResponse{},
		},
	},
}
