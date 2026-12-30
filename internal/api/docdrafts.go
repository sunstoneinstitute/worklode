package api

import (
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// docdrafts.go shows a spec with the drafts of its rules in place on its page,
// and accepts them together (WL-REQ-1924, WL-REQ-1925). The act is counted by
// worklode_rule_ops_total{op="accept_drafts"}.

// docDrafts is the drafts d's rules have beside its text, for r's caller, and
// that text with them in place. nil when there are none.
func (s *server) docDrafts(r *http.Request, d *model.DocDetail, projects map[string]string) (*model.DocDrafts, string, error) {
	pending := func(sec model.DocSection) bool { return sec.Pending > 0 }
	if d.Kind != "spec" || d.Tombstone != nil || !slices.ContainsFunc(d.Sections, pending) {
		return nil, "", nil
	}
	rules, text, err := s.st.DocDrafts(r.Context(), d.ID)
	if err != nil || len(rules) == 0 {
		return nil, "", err
	}
	viewer := actorIDFrom(r)
	out := &model.DocDrafts{Rules: rules}
	mine := 0
	for i := range rules {
		rules[i].Path = ruleRefPath(rules[i].Rule, projects)
		if rules[i].Mine = viewer != "" && rules[i].Owner == viewer; rules[i].Mine {
			mine++
		}
	}
	switch {
	case viewer == "":
		out.Accept.Reason = "sign in to accept"
	case d.Status != "draft" && d.Status != "accepted":
		out.Accept.Reason = fmt.Sprintf("%s is %s, so its text no longer changes", d.FormatRef(), d.Status)
	case mine == 0:
		out.Accept.Reason = "only a rule's owner accepts its draft, and you own none of these rules"
	default:
		out.Accept.Allowed = true
	}
	return out, text, nil
}

// docView is what the page shows: the view p names when page has it, and
// otherwise the published text. With none named it opens on the drafts for
// someone who wrote one of them, else on the comparison there is, if any
// (WL-REQ-1924, WL-REQ-1926).
func docView(p model.DocPageParams, page *model.DocPage, viewer string) string {
	switch p.View {
	case "drafts", "changes":
		if page.Drafts != nil {
			return p.View
		}
	case "revision":
		if page.Compare != nil {
			return p.View
		}
	case "":
		wrote := func(d model.DocDraft) bool { return viewer != "" && slices.Contains(d.Authors, viewer) }
		switch {
		case p.Body != "":
		case page.Drafts != nil && slices.ContainsFunc(page.Drafts.Rules, wrote):
			return "drafts"
		case page.Compare != nil:
			return "revision"
		}
	}
	return "published"
}

// addDrafts names the authors of each draft on the rule it belongs to, by
// anchor. shown says the text beside them holds the drafts.
func addDrafts(rules map[string]model.DocTextRule, drafts *model.DocDrafts, shown bool) {
	if drafts == nil {
		return
	}
	for _, d := range drafts.Rules {
		rule, ok := rules[d.Anchor]
		if !ok || rule.Ref != d.Rule {
			continue
		}
		rule.Draft, rule.Authors = d.Version, d.Authors
		if shown {
			rule.ShowsDraft, rule.Status = true, "draft"
		}
		rules[d.Anchor] = rule
	}
}

// draftHeadings is sections with the heading each draft gives its own.
func draftHeadings(sections []model.DocSection, drafts *model.DocDrafts) []model.DocSection {
	out := slices.Clone(sections)
	for _, d := range drafts.Rules {
		if i := slices.IndexFunc(out, func(s model.DocSection) bool { return s.Anchor == d.Anchor }); i >= 0 {
			out[i].Heading = d.Heading
		}
	}
	return out
}

// acceptDocRules handles POST /api/v1/docs/{id}/rules/accept.
func (s *server) acceptDocRules(w http.ResponseWriter, r *http.Request) {
	id, ok := docID(w, r)
	if !ok {
		return
	}
	var req model.AcceptDocRulesInput
	if err := readJSON(w, r, &req); err != nil {
		writeBodyErr(w, err)
		return
	}
	out, err := s.st.AcceptDocRules(r.Context(), id, req.Rules, actorIDFrom(r))
	var changed *store.DraftsChangedError
	switch {
	case errors.As(err, &changed):
		writeJSON(w, http.StatusConflict, model.DocDraftsChanged{Error: changed.Error(), Rules: changed.Rules})
	case err != nil:
		s.mapStoreErr(w, err)
	default:
		writeJSON(w, http.StatusOK, out)
	}
}

var docDraftRouteDocs = map[string]routeDoc{
	"POST /api/v1/docs/{id}/rules/accept": {
		summary: "Accept drafts of rules a spec arranges, all or none, as their owner; each accepted spec that arranges one gets one new version",
		request: model.AcceptDocRulesInput{},
		responses: map[int]any{
			http.StatusOK:                  model.AcceptedDocRules{},
			http.StatusForbidden:           model.ErrorResponse{},
			http.StatusConflict:            model.DocDraftsChanged{},
			http.StatusUnprocessableEntity: model.ErrorResponse{},
		},
	},
}
