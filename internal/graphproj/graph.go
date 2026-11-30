package graphproj

import (
	"github.com/sunstoneinstitute/worklode/internal/kg/iri"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// ProjectGraphTriples projects one model.ProjectGraph: every task through
// TaskTriples with its governing links, every document through DocTriples
// (without version pointers — the graph read carries none), and one triple per document edge, one covers triple per rule a plan covers, and per
// task-to-document link. A generated_by link is not emitted here because
// DocTriples already states it as prov:wasGeneratedBy. An edge whose far end
// is not among g.Docs names nothing this graph knows and is skipped.
func ProjectGraphTriples(g model.ProjectGraph) []Triple {
	out := map[string][]model.Edge{}
	in := map[string][]model.Edge{}
	for _, e := range g.TaskEdges {
		out[e.From] = append(out[e.From], e)
		in[e.To] = append(in[e.To], e)
	}
	gov := map[string][]model.GraphGovernance{}
	for _, l := range g.GovernedBy {
		gov[l.Task] = append(gov[l.Task], l)
	}
	key := map[int64]string{}
	for _, d := range g.Docs {
		key[d.ID] = DocKey(d)
	}

	var triples []Triple
	for _, t := range g.Tasks {
		triples = append(triples, TaskTriples(t, out[t.ID], in[t.ID], gov[t.ID])...)
	}
	for _, d := range g.Docs {
		triples = append(triples, DocTriples(d, nil)...)
	}
	for _, e := range g.DocEdges {
		from, okF := key[e.From]
		to, okT := key[e.To]
		if !okF || !okT {
			continue
		}
		s, o := iri.Doc(from), iri.Doc(to)
		var p string
		switch e.Type {
		case "implements", "defers":
			p = iri.Term(e.Type)
		case "blockedBy":
			p = iri.Term("blockedByPlan")
		case "requires":
			p = DCTRequires
		case "wasDerivedFrom":
			p = ProvWasDerivedFrom
		default:
			continue
		}
		triples = append(triples, Triple{S: s, P: p, O: IRIRef(o)})
	}
	// covers runs plan to rule (WL-REQ-247), never document to document.
	for _, c := range g.Covers {
		if from, ok := key[c.From]; ok {
			triples = append(triples, Triple{S: iri.Doc(from), P: iri.Term("covers"), O: IRIRef(iri.Rule(g.Project, c.Rule))})
		}
	}
	for _, l := range g.Links {
		to, ok := key[l.Doc]
		if !ok {
			continue
		}
		switch l.Type {
		case "planned_in":
			triples = append(triples, Triple{S: iri.Task(l.Task), P: iri.Term("plannedIn"), O: IRIRef(iri.Doc(to))})
		case "about":
			triples = append(triples, Triple{S: iri.Task(l.Task), P: iri.Term("about"), O: IRIRef(iri.Doc(to))})
		}
	}
	return triples
}
