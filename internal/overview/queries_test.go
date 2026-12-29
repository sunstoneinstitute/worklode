package overview

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/graphproj/graphtest"
	"github.com/sunstoneinstitute/worklode/internal/ns"
)

func TestQueriesConfineLayersByGraphFamily(t *testing.T) {
	v := violationsQuery("2026-07-30")
	for _, want := range []string{
		`"https://worklode.io/ns/graph/observed/"`,
		`"https://worklode.io/ns/graph/declared/"`,
		`"2026-07-30"^^xsd:date`,
		"wl:AcceptedDeviation",
	} {
		if !strings.Contains(v, want) {
			t.Errorf("violations query missing %s:\n%s", want, v)
		}
	}
	if !strings.Contains(staleIntentQuery(), "graph/declared/") {
		t.Error("stale-intent query does not scope to the declared family")
	}
}

// TestDeviationsAreConfinedToTheDeclaredFamily: a deviation is sanctioned by
// a design document, so both the suppression and the listing must reject one
// written into an observed graph — otherwise a buggy deriver suppresses its
// own violations, and `--acknowledged` lists more than suppression honours.
func TestDeviationsAreConfinedToTheDeclaredFamily(t *testing.T) {
	want := `FILTER(STRSTARTS(STR(?vg), "https://worklode.io/ns/graph/declared/"))`
	if v := violationsQuery("2026-07-30"); !strings.Contains(v, want) {
		t.Errorf("violations query does not confine the deviation graph:\n%s", v)
	}
	ack := acknowledgedQuery()
	if !strings.Contains(ack, `FILTER(STRSTARTS(STR(?g), "https://worklode.io/ns/graph/declared/"))`) {
		t.Errorf("acknowledged query does not confine the deviation graph:\n%s", ack)
	}
}

// TestTaskRequiresQueryMatchesEveryKind: the graph store runs no reasoner, so
// the query has to name both sub-properties beside the family (WL-REQ-1901).
func TestTaskRequiresQueryMatchesEveryKind(t *testing.T) {
	base := graphtest.Endpoint(t)
	run := fmt.Sprintf("urn:wl1547:%d:%d", os.Getpid(), time.Now().UnixNano())
	var ttl string
	for _, typ := range ns.DependencyEdges {
		ttl += fmt.Sprintf("<%s:a> <%s> <%s:%s> .\n", run, ns.Property("task_edges", typ), run, typ)
	}
	graphtest.PutGraph(t, base, run, []byte(ttl))
	for _, typ := range ns.DependencyEdges {
		want := map[string]string{"from": run + ":a", "to": run + ":" + typ}
		if !slices.ContainsFunc(graphtest.Select(t, base, taskRequiresQuery), func(r map[string]string) bool { return maps.Equal(r, want) }) {
			t.Errorf("no row for a %s triple", typ)
		}
	}
}
