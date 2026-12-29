package graphproj

import (
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/ns"
)

// TestEveryEdgeTermProjects feeds one edge of every stored edge type in
// ns.EdgeTerms through the projection its table uses and checks the declared
// property comes out, so a stored edge type cannot go unprojected
// (WL-REQ-1709, WL-REQ-1710).
func TestEveryEdgeTermProjects(t *testing.T) {
	ids := map[string]string{"AL": "alpha"}
	d := model.Doc{Kind: "plan", Project: "alpha", Number: 4}
	for _, term := range ns.EdgeTerms {
		var triples []Triple
		switch term.Table {
		case "task_edges":
			triples = TaskTriples(model.Task{ID: "AL-1"}, []model.Edge{{From: "AL-1", To: "AL-2", Type: term.Type}}, nil, nil)
		case "task_governed_by":
			triples = TaskTriples(model.Task{ID: "AL-1"}, nil, nil, []model.GraphGovernance{{Task: "AL-1", RuleProject: "alpha", Rule: 12}})
		case "doc_edges":
			toDoc := model.DocEdge{Type: term.Type, ToDoc: 9, ToKind: "spec", ToProject: "alpha", ToNumber: 25}
			e := toDoc
			if term.TargetsRule() {
				e = model.DocEdge{Type: term.Type, ToRule: "AL-REQ-12"}
				// A rule-range edge that resolved to no rule names no node.
				if got := DocEdgeTriples(d, []model.DocEdge{toDoc}, ids); len(got) > 0 {
					t.Errorf("%s.%s to a document projected %v, want nothing", term.Table, term.Type, got)
				}
			}
			triples = DocEdgeTriples(d, []model.DocEdge{e}, ids)
		case "rule_edges", "inline_refs":
			r := model.Rule{Project: "alpha", ProjectKey: "AL", Ref: "AL-REQ-12", Number: 12,
				Edges: []model.RuleEdge{{Type: term.Type, From: "AL-REQ-12", To: "AL-REQ-13"}}}
			triples = RuleTriples(d, []model.Rule{r}, nil, ids)
		default:
			t.Errorf("%s.%s: no probe for table %s; add its projection to graphproj and a probe to this test", term.Table, term.Type, term.Table)
			continue
		}
		want := term.Property
		if term.Table == "task_edges" && term.Type == "dependsOn" {
			// The family is never emitted (WL-REQ-1901).
			want = ns.Property("task_edges", "buildDependsOn")
		}
		found := false
		for _, tr := range triples {
			found = found || tr.P == want
		}
		if !found {
			t.Errorf("%s.%s: no triple with predicate %s", term.Table, term.Type, want)
		}
	}
}
