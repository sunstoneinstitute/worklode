package api

import (
	"cmp"
	"context"
	"database/sql"
	"net/http"
	"strconv"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/designdoc"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// ruleRef reads the {id} path value as a rule ref such as WL-REQ-12; any
// infix resolves the rule by its number.
func ruleRef(w http.ResponseWriter, r *http.Request) (designdoc.RuleRef, bool) {
	ref, ok := designdoc.ParseRuleRef(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusBadRequest, "rule id must look like WL-REQ-12")
		return designdoc.RuleRef{}, false
	}
	return ref, true
}

// getRule handles GET /api/v1/rules/{id}, where {id} is a rule ref
// such as WL-REQ-12.
func (s *server) getRule(w http.ResponseWriter, r *http.Request) {
	ref, ok := ruleRef(w, r)
	if !ok {
		return
	}
	var p model.BodyParams
	if err := readQuery(r, &p); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	wantBlocks, ok := asBlocks(w, p)
	if !ok {
		return
	}
	c, err := s.st.GetRule(r.Context(), ref.Key, ref.Number)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	refs, err := s.st.InlineRefsOf(r.Context(), "rule", strconv.FormatInt(c.ID, 10))
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	detail := model.RuleDetail{Rule: *c, InlineRefs: refs}
	if detail.Accept, err = s.ruleAccept(r.Context(), c, actorIDFrom(r)); err != nil {
		s.mapStoreErr(w, err)
		return
	}
	if detail.LastAcceptedVersion, err = s.st.LastAcceptedRuleVersion(r.Context(), c.ID); err != nil {
		s.mapStoreErr(w, err)
		return
	}
	if wantBlocks {
		if detail.BlocksBody, err = s.readingBlocks(r.Context(), p, "rule", c.Body, c.Project, nil); err != nil {
			s.mapStoreErr(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, detail)
}

// ruleAccept is whether actor may accept c's newest version, nil when that is
// no draft. The store decides again when the accept is made.
func (s *server) ruleAccept(ctx context.Context, c *model.Rule, actor string) (*model.RuleAccept, error) {
	if c.Status != "draft" {
		return nil, nil
	}
	a := &model.RuleAccept{Substantive: c.Version > 1, SHA256: store.RuleTextSHA256(string(c.Heading), string(c.Body))}
	owner, err := s.st.RuleAcceptOwner(ctx, c.ID)
	switch {
	case err != nil:
		return nil, err
	case actor == "":
		a.Reason = "sign in to accept"
	case owner == "":
		a.Reason = "This rule has no owner, and no spec that arranges it has one, so nobody can accept it."
	case owner != actor:
		a.Reason = "Only " + s.actorName(ctx, owner) + ", who owns it, can accept this draft."
	default:
		a.Allowed = true
	}
	return a, nil
}

// actorName is what a sentence calls the actor id: their display name, or the
// id when they have none or the names are unreadable.
func (s *server) actorName(ctx context.Context, id string) string {
	names, err := s.st.ActorDisplayNames(ctx, []string{id})
	if err != nil {
		s.log.Warn("naming an actor by id: display names unreadable", "actor", id, "err", err)
	}
	return cmp.Or(names[id], id)
}

// editRule handles PUT /api/v1/rules/{id}: the rule's next draft text
// (WL-REQ-1298). It writes only the rule; the specs arranging it show
// the draft once it is accepted.
func (s *server) editRule(w http.ResponseWriter, r *http.Request) {
	ref, ok := ruleRef(w, r)
	if !ok {
		return
	}
	var req model.EditRuleInput
	if err := readJSON(w, r, &req); err != nil {
		writeBodyErr(w, err)
		return
	}
	if req.Blocks != nil {
		if req.Body, ok = blocksMarkdown(w, req.Body != "", req.Blocks); !ok {
			return
		}
		req.Blocks = nil
	}
	c, err := s.st.EditRule(r.Context(), ref.Key, ref.Number, req, actorIDFrom(r))
	if err != nil {
		s.mapSaveErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

// patchRule handles PATCH /api/v1/rules/{id}: owner, tags and kind (S15). The
// text is PUT; this is the metadata write, the way docs split body from owner.
func (s *server) patchRule(w http.ResponseWriter, r *http.Request) {
	ref, ok := ruleRef(w, r)
	if !ok {
		return
	}
	var req model.RuleMetaInput
	if err := readJSON(w, r, &req); err != nil {
		writeBodyErr(w, err)
		return
	}
	payload := map[string]any{"rule": r.PathValue("id"), "owner": req.Owner, "tags": req.Tags, "kind": req.Kind}
	err := s.recordEvent(r.Context(), "cli", "rule.updated", payload,
		func(tx *sql.Tx, eventID int64) error {
			id, err := store.RuleIDByRef(tx, ref.Key, ref.Number)
			if err != nil {
				return err
			}
			return store.SetRuleMeta(tx, id, req, eventID)
		})
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	c, err := s.st.GetRule(r.Context(), ref.Key, ref.Number)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

// addRule handles POST /api/v1/rules: a standalone rule at draft version 1,
// owned by the caller and arranged in no document (WL-REQ-1296).
func (s *server) addRule(w http.ResponseWriter, r *http.Request) {
	var req model.AddRuleInput
	if err := readJSON(w, r, &req); err != nil {
		writeBodyErr(w, err)
		return
	}
	req.Project = strings.TrimSpace(req.Project)
	c, err := s.st.AddRule(r.Context(), req, actorIDFrom(r))
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, c)
}

// acceptRule handles POST /api/v1/rules/{id}/accept: the rule's owner
// accepts its newest draft version (WL-REQ-1296, WL-REQ-1298).
func (s *server) acceptRule(w http.ResponseWriter, r *http.Request) {
	ref, ok := ruleRef(w, r)
	if !ok {
		return
	}
	var req model.AcceptRuleInput
	if err := readOptionalJSON(w, r, &req); err != nil {
		writeBodyErr(w, err)
		return
	}
	c, err := s.st.AcceptRule(r.Context(), ref.Key, ref.Number, req, actorIDFrom(r))
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

// arrangeRule handles POST /api/v1/docs/{id}/rules: place an existing rule
// in a spec, in place on a draft or in the candidate revision of an accepted
// one (WL-REQ-1297). Answers with the rule.
func (s *server) arrangeRule(w http.ResponseWriter, r *http.Request) {
	id, ok := docID(w, r)
	if !ok {
		return
	}
	var req model.ArrangeRuleInput
	if err := readJSON(w, r, &req); err != nil {
		writeBodyErr(w, err)
		return
	}
	ref, ok := designdoc.ParseRuleRef(req.Rule)
	if !ok {
		writeErr(w, http.StatusBadRequest, "rule must look like WL-REQ-12")
		return
	}
	now := s.st.Now()
	if err := s.recordDocEvent(w, r, "arrange", "doc.rule_arranged", id, req,
		func(tx *sql.Tx, eventID int64) error {
			_, err := store.ArrangeRule(tx, now, id, req, actorIDFrom(r), eventID)
			return err
		}); err != nil {
		return
	}
	s.writeRule(w, r, ref)
}

// unarrangeRule handles DELETE /api/v1/docs/{id}/rules/{rule}: remove a rule
// from a spec without withdrawing it (WL-REQ-1297).
func (s *server) unarrangeRule(w http.ResponseWriter, r *http.Request) {
	id, ok := docID(w, r)
	if !ok {
		return
	}
	rule := r.PathValue("rule")
	ref, ok := designdoc.ParseRuleRef(rule)
	if !ok {
		writeErr(w, http.StatusBadRequest, "rule must look like WL-REQ-12")
		return
	}
	now := s.st.Now()
	if err := s.recordDocEvent(w, r, "unarrange", "doc.rule_unarranged", id, map[string]string{"rule": rule},
		func(tx *sql.Tx, eventID int64) error {
			return store.UnarrangeRule(tx, now, id, rule, actorIDFrom(r), eventID)
		}); err != nil {
		return
	}
	s.writeRule(w, r, ref)
}

// writeRule answers with a rule read back after a write.
func (s *server) writeRule(w http.ResponseWriter, r *http.Request, ref designdoc.RuleRef) {
	c, err := s.st.GetRule(r.Context(), ref.Key, ref.Number)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

// listRuleVersions handles GET /api/v1/rules/{id}/versions.
func (s *server) listRuleVersions(w http.ResponseWriter, r *http.Request) {
	ref, ok := ruleRef(w, r)
	if !ok {
		return
	}
	vs, err := s.st.ListRuleVersions(r.Context(), ref.Key, ref.Number)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, vs)
}

// getRuleVersion handles GET /api/v1/rules/{id}/versions/{n}.
func (s *server) getRuleVersion(w http.ResponseWriter, r *http.Request) {
	ref, ok := ruleRef(w, r)
	if !ok {
		return
	}
	n, err := strconv.Atoi(r.PathValue("n"))
	if err != nil || n <= 0 {
		writeErr(w, http.StatusBadRequest, "version must be a positive integer")
		return
	}
	var p model.BodyParams
	if err := readQuery(r, &p); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	wantBlocks, ok := asBlocks(w, p)
	if !ok {
		return
	}
	c, err := s.st.GetRuleVersion(r.Context(), ref.Key, ref.Number, n)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	if wantBlocks {
		if c.BlocksBody, err = s.readingBlocks(r.Context(), p, "rule", c.Body, c.Project, nil); err != nil {
			s.mapStoreErr(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, c)
}

// getRuleClosure handles GET /api/v1/rules/{id}/closure: the rule and every
// rule reachable over refines and specDependsOn (WL-REQ-1367).
func (s *server) getRuleClosure(w http.ResponseWriter, r *http.Request) {
	ref, ok := ruleRef(w, r)
	if !ok {
		return
	}
	c, err := s.st.RuleClosure(r.Context(), ref.Key, ref.Number)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

// listRuleReferrers handles GET /api/v1/rules/{id}/referrers: everything that
// points at the rule (WL-REQ-1974).
//
// No dedicated metric: 200, 400 and 404 are http_requests_total's {route, code}.
func (s *server) listRuleReferrers(w http.ResponseWriter, r *http.Request) {
	ref, ok := ruleRef(w, r)
	if !ok {
		return
	}
	refs, err := s.st.RuleReferrers(r.Context(), ref.Key, ref.Number)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, model.RuleReferrersResponse{Referrers: refs})
}

// getRuleLint handles GET /api/v1/projects/{id}/rules/lint: the project's
// corpus against the targets of WL-REQ-1367.
func (s *server) getRuleLint(w http.ResponseWriter, r *http.Request) {
	projectID := r.PathValue("id")
	if _, err := s.st.GetProject(r.Context(), projectID); err != nil {
		s.mapStoreErr(w, err)
		return
	}
	l, err := s.st.RuleLint(r.Context(), projectID)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, l)
}

// listRules handles GET /api/v1/rules. ?project= and ?status= narrow the
// list; ?doc= takes any document ref (WL-SPEC-73, a slug, an id) and returns
// that document's arrangement in order.
//
// No dedicated metric: 200, 404 on an unknown doc and 422 on a bad status or
// an ambiguous doc ref are http_requests_total's {route, code}.
func (s *server) listRules(w http.ResponseWriter, r *http.Request) {
	var p model.RuleListParams
	if err := readQuery(r, &p); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	f := store.RuleFilter{Project: p.Project, Status: p.Status, HideTerminal: p.HideTerminal}
	if f.Status == "all" { // every status, as on GET /api/v1/docs
		f.Status, f.HideTerminal = "", false
	}
	if ref := strings.TrimSpace(p.Doc); ref != "" {
		id, err := s.docIDByRef(r.Context(), ref)
		if err != nil {
			s.mapStoreErr(w, err)
			return
		}
		f.Doc = id
	}
	rules, err := s.st.ListRules(r.Context(), f)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rules)
}

// docIDByRef resolves a document ref to its id; see resolveAnyDocRef.
func (s *server) docIDByRef(ctx context.Context, ref string) (int64, error) {
	d, err := s.resolveAnyDocRef(ctx, ref)
	if err != nil {
		return 0, err
	}
	return d.ID, nil
}

// ruleRouteDocs documents the routes this file's handlers serve; see routeDoc in openapi.go.
var ruleRouteDocs = map[string]routeDoc{
	"GET /api/v1/rules": {
		summary:   "List rules, optionally filtered by project, status or document",
		responses: map[int]any{http.StatusOK: []model.Rule{}},
		params:    model.RuleListParams{},
	},
	"POST /api/v1/rules": {
		summary:   "Add a standalone rule, arranged in no document, at draft version 1",
		request:   model.AddRuleInput{},
		responses: map[int]any{http.StatusCreated: model.Rule{}},
	},
	"POST /api/v1/rules/{id}/accept": {
		summary:   "Accept a rule's newest draft version; owner only, and refused when it is no longer the draft the caller names. Specs arranging it move to it, and a substantive version mints a review when several specs arrange the rule and another reviewer owes an approval",
		request:   model.AcceptRuleInput{},
		responses: map[int]any{http.StatusOK: model.Rule{}, http.StatusConflict: model.ErrorResponse{}},
	},
	"POST /api/v1/docs/{id}/rules": {
		summary:   "Arrange an existing rule in a spec; an accepted spec gets it in its candidate revision",
		request:   model.ArrangeRuleInput{},
		responses: map[int]any{http.StatusOK: model.Rule{}},
	},
	"DELETE /api/v1/docs/{id}/rules/{rule}": {
		summary:   "Remove a rule from a spec without withdrawing it; an accepted spec loses it in its candidate revision",
		responses: map[int]any{http.StatusOK: model.Rule{}},
	},
	"GET /api/v1/rules/{id}": {
		summary:   "Get a rule by ref, with its inline references and whether the caller may accept its draft; ?as=blocks adds its body as editor blocks",
		responses: map[int]any{http.StatusOK: model.RuleDetail{}},
		params:    model.BodyParams{},
	},
	"PUT /api/v1/rules/{id}": {
		summary:   "Write a rule's heading and body, as Markdown or as editor blocks, as its next draft version",
		request:   model.EditRuleInput{},
		responses: map[int]any{http.StatusOK: model.Rule{}, http.StatusUnprocessableEntity: model.ErrorResponse{}, http.StatusConflict: bodySaveConflict},
	},
	"PATCH /api/v1/rules/{id}": {
		summary:   "Edit a rule's owner, tags and kind",
		request:   model.RuleMetaInput{},
		responses: map[int]any{http.StatusOK: model.Rule{}},
	},
	"GET /api/v1/rules/{id}/closure": {
		summary:   "Get a rule with its context closure over refines and specDependsOn",
		responses: map[int]any{http.StatusOK: model.RuleClosure{}},
	},
	"GET /api/v1/rules/{id}/referrers": {
		summary:   "List every document, rule, task and inline reference pointing at a rule, marking those that make a new version substantive",
		responses: map[int]any{http.StatusOK: model.RuleReferrersResponse{}},
	},
	"GET /api/v1/projects/{id}/rules/lint": {
		summary:   "Lint a project's rules against the corpus targets",
		responses: map[int]any{http.StatusOK: model.RuleLint{}},
	},
	"GET /api/v1/rules/{id}/versions": {
		summary:   "List a rule's versions",
		responses: map[int]any{http.StatusOK: []model.RuleVersion{}},
	},
	"GET /api/v1/rules/{id}/versions/{n}": {
		summary:   "Get a rule at one of its versions; ?as=blocks adds that version's body as editor blocks",
		responses: map[int]any{http.StatusOK: model.RuleVersionDetail{}},
		params:    model.BodyParams{},
	},
}
