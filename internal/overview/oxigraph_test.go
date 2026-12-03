package overview_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/graphproj/graphtest"
	"github.com/sunstoneinstitute/worklode/internal/graphserver"
	"github.com/sunstoneinstitute/worklode/internal/kg/iri"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/overview"
)

const ttlPrefixes = "@prefix wl:   <https://worklode.io/ns/ontology#> .\n" +
	"@prefix wlc:  <https://worklode.io/ns/concept/> .\n" +
	"@prefix dct:  <http://purl.org/dc/terms/> .\n" +
	"@prefix dcat: <http://www.w3.org/ns/dcat#> .\n" +
	"@prefix prov: <http://www.w3.org/ns/prov#> .\n" +
	"@prefix rdf:  <http://www.w3.org/1999/02/22-rdf-syntax-ns#> .\n" +
	"@prefix xsd:  <http://www.w3.org/2001/XMLSchema#> .\n"

// driftFixture is one run's §4.1/§4.2 fixture. The drift queries read every
// declared and observed graph, so another build's data or a crashed run's
// leftovers answer too: every IRI here is run-unique, and every assertion
// keeps only the rows naming this fixture's components (own*).
type driftFixture struct {
	a, b, c, doc, dev, declared, observed string
}

func newDriftFixture() driftFixture {
	slug := uniqueSlug("drift")
	comp := func(n string) string { return iri.Component("github.com/wl811/" + slug + "/" + n) }
	return driftFixture{
		a: comp("a"), b: comp("b"), c: comp("c"),
		doc:      "urn:wl811:" + slug + ":doc",
		dev:      "urn:wl811:" + slug + ":dev",
		declared: iri.DeclaredGraph(slug),
		observed: iri.RepoObservedGraph("go-imports", "github.com", "wl811", slug),
	}
}

func (f driftFixture) mine(comp string) bool { return comp == f.a || comp == f.b || comp == f.c }

func (f driftFixture) ownEdges(rows []model.DriftEdge) []model.DriftEdge {
	var out []model.DriftEdge
	for _, r := range rows {
		if f.mine(r.From) {
			out = append(out, r)
		}
	}
	return out
}

func (f driftFixture) ownDeviations(rows []model.Deviation) []model.Deviation {
	var out []model.Deviation
	for _, r := range rows {
		if f.mine(r.From) {
			out = append(out, r)
		}
	}
	return out
}

func (f driftFixture) ownGaps(rows []model.Gap) []string {
	var out []string
	for _, r := range rows {
		if f.mine(r.Component) {
			out = append(out, r.Component)
		}
	}
	return out
}

// declaredTTL plants A→B and B→C plus a doc governing A; extra is appended
// verbatim (the deviation tests re-PUT the graph with it).
func (f driftFixture) declaredTTL(extra string) []byte {
	return []byte(fmt.Sprintf(ttlPrefixes+`
<%s> dct:requires <%s> .
<%s> dct:requires <%s> .
<%s> a wl:DesignDoc ; wl:describes <%s> .
%s`, f.a, f.b, f.b, f.c, f.doc, f.a, extra))
}

// observedTTL plants A→B (agreement) and A→C (violation); components typed.
// B→C has no observed counterpart, so it is the stale-intent edge.
func (f driftFixture) observedTTL() []byte {
	return []byte(fmt.Sprintf(ttlPrefixes+`
<%s> dct:requires <%s> .
<%s> dct:requires <%s> .
<%s> a wl:Component . <%s> a wl:Component . <%s> a wl:Component .
`, f.a, f.b, f.a, f.c, f.a, f.b, f.c))
}

func (f driftFixture) deviationTTL(validUntil string) string {
	return fmt.Sprintf(`<%s> a wl:AcceptedDeviation ;
    rdf:subject <%s> ; rdf:predicate dct:requires ; rdf:object <%s> ;
    wl:sanctionedBy <%s> ;
    dct:valid "%s"^^xsd:date .
`, f.dev, f.a, f.c, f.doc, validUntil)
}

// seed loads both layers into Oxigraph and returns a production client
// whose reads go through the translating proxy.
func seed(t *testing.T, declaredExtra func(driftFixture) string) (driftFixture, *graphserver.Client) {
	t.Helper()
	f := newDriftFixture()
	base := graphtest.Endpoint(t)
	extra := ""
	if declaredExtra != nil {
		extra = declaredExtra(f)
	}
	graphtest.PutGraph(t, base, f.declared, f.declaredTTL(extra))
	graphtest.PutGraph(t, base, f.observed, f.observedTTL())
	return f, graphClient(t)
}

// graphClient returns a production client whose reads reach the test
// endpoint through the translating proxy, planting nothing.
func graphClient(t *testing.T) *graphserver.Client {
	t.Helper()
	return graphserver.New(sparqlProxy(t, graphtest.Endpoint(t)).URL, nil)
}

func TestDriftBothDirections(t *testing.T) {
	f, c := seed(t, nil)

	v, err := overview.Violations(t.Context(), c)
	if err != nil {
		t.Fatalf("Violations: %v", err)
	}
	if v = f.ownEdges(v); len(v) != 1 || v[0].From != f.a || v[0].To != f.c {
		t.Fatalf("violations = %+v; want exactly A requires C", v)
	}

	st, err := overview.StaleIntent(t.Context(), c)
	if err != nil {
		t.Fatalf("StaleIntent: %v", err)
	}
	if st = f.ownEdges(st); len(st) != 1 || st[0].From != f.b || st[0].To != f.c {
		t.Fatalf("stale intent = %+v; want exactly B requires C", st)
	}
}

func TestDeviationSuppressesUntilExpiry(t *testing.T) {
	// Active deviation for A→C (expires next year): 4.1 must drop it.
	future := time.Now().UTC().AddDate(1, 0, 0).Format("2006-01-02")
	f, c := seed(t, func(f driftFixture) string { return f.deviationTTL(future) })

	v, err := overview.Violations(t.Context(), c)
	if err != nil {
		t.Fatalf("Violations: %v", err)
	}
	if v = f.ownEdges(v); len(v) != 0 {
		t.Fatalf("violations = %+v; the active deviation must suppress A→C", v)
	}
	// Stale intent is unaffected by suppression (the deviation never
	// asserts the edge into the declared layer).
	st, _ := overview.StaleIntent(t.Context(), c)
	if st = f.ownEdges(st); len(st) != 1 {
		t.Fatalf("stale intent = %+v; must be unchanged by the deviation", st)
	}
	// It is listable.
	ack, err := overview.Acknowledged(t.Context(), c)
	if ack = f.ownDeviations(ack); err != nil || len(ack) != 1 || ack[0].Expired {
		t.Fatalf("acknowledged = %+v, %v; want one active deviation", ack, err)
	}

	// Expire it — re-PUT the declared graph with a past dct:valid: the
	// violation re-surfaces and the deviation lists as expired.
	base := graphtest.Endpoint(t)
	graphtest.PutGraph(t, base, f.declared, f.declaredTTL(f.deviationTTL("2020-01-01")))
	v, _ = overview.Violations(t.Context(), c)
	if v = f.ownEdges(v); len(v) != 1 {
		t.Fatalf("violations after expiry = %+v; want A→C re-surfaced", v)
	}
	ack, _ = overview.Acknowledged(t.Context(), c)
	if ack = f.ownDeviations(ack); len(ack) != 1 || !ack[0].Expired {
		t.Fatalf("acknowledged after expiry = %+v; want it listed as expired", ack)
	}
}

func TestGaps(t *testing.T) {
	f, c := seed(t, nil)
	gaps, err := overview.Gaps(t.Context(), c)
	if err != nil {
		t.Fatalf("Gaps: %v", err)
	}
	// B and C have no governing doc; A does.
	if got, want := f.ownGaps(gaps), []string{f.b, f.c}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("gaps = %v; want the two ungoverned components %v", got, want)
	}
}

// sparqlProxy bridges the production graphserver.Client's read surface
// (POST /sparql) to Oxigraph's POST /query, passing body, Content-Type and
// Accept through unchanged and copying the status and body back. Everything
// upstream of the proxy — the client, the queries — is production code.
func sparqlProxy(t *testing.T, oxigraphBase string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/sparql", func(w http.ResponseWriter, r *http.Request) {
		fwd, err := http.NewRequestWithContext(r.Context(), http.MethodPost, oxigraphBase+"/query", r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		fwd.Header.Set("Content-Type", r.Header.Get("Content-Type"))
		fwd.Header.Set("Accept", r.Header.Get("Accept"))
		resp, err := http.DefaultClient.Do(fwd)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		w.WriteHeader(resp.StatusCode)
		io.Copy(w, resp.Body)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// uniqueSlug is run-unique: the pid separates concurrent test binaries, the
// clock separates runs and calls within one.
func uniqueSlug(prefix string) string {
	return fmt.Sprintf("wl811-%s-%d-%d", prefix, os.Getpid(), time.Now().UnixNano())
}
