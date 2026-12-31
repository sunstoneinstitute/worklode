package api_test

import (
	"context"
	"database/sql"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

func deliveries(t *testing.T, h http.Handler, token, query string) []model.Delivery {
	t.Helper()
	rr := doReq(t, h, "GET", "/api/v1/deliverables"+query, token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("deliverables%s = %d: %s", query, rr.Code, rr.Body)
	}
	var resp model.DeliveryListResponse
	decodeInto(t, rr, &resp)
	if len(resp.States) != 6 || resp.States[0] != model.DeliveryDeclared {
		t.Errorf("states = %q, want declared and the five reportable ones", resp.States)
	}
	return resp.Deliveries
}

func deliveryIDs(list []model.Delivery) []string {
	ids := []string{}
	for _, d := range list {
		ids = append(ids, d.ID)
	}
	return ids
}

// TestDeliveries reads two projects' deliverables at once: the newest report
// and where it says the output is, the review state of the newest revision
// alone (WL-REQ-1913), and both filters.
func TestDeliveries(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	ctx := context.Background()
	if err := st.CreateProject(ctx, "zeta", "Atlas", "ATL"); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateProject(ctx, "cow", "Cost of war", "COW"); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateActor(ctx, "ines", "human", "Ines Marchetti", false); err != nil {
		t.Fatal(err)
	}
	if err := st.Tx(ctx, func(tx *sql.Tx) error {
		m, err := store.CreateMilestone(tx, st.Now(), "cow", "Report out", 0, "")
		if err != nil {
			return err
		}
		for _, in := range []store.DeliverableInput{
			{ProjectID: "cow", Name: "Data", Artifact: "gs://cow/data.csv", MilestoneID: m.ID},
			{ProjectID: "cow", Name: "Report"},
			{ProjectID: "zeta", Name: "Map"},
		} {
			if _, err := store.CreateDeliverable(tx, st.Now(), in); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	report := func(id, artifact, state, version, url string, when time.Time) {
		t.Helper()
		if _, _, err := st.RecordEvent(ctx, "catalog", id+version+state, "artifact.reported", nil, func(tx *sql.Tx, eventID int64) error {
			_, err := store.InsertArtifactEvidence(tx, eventID, model.ArtifactEvidence{
				EntityKind: "deliverable", EntityID: id, Artifact: artifact, Source: "catalog", State: state,
				Provenance: "observed", Version: version, URL: url, OccurredAt: when,
			})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	report("COW-DEL-1", "gs://cow/data.csv", "updated", "2", "https://example.org/data/2", at.Add(time.Hour))
	report("COW-DEL-1", "gs://cow/data.csv", "published", "1", "https://example.org/data/1", at)
	report("ATL-DEL-1", "", "removed", "", "javascript:alert(1)", at)

	approval := func(revision, lane, role, actor, state string) {
		t.Helper()
		if _, err := st.DBForTests().Exec(
			`INSERT INTO approvals (entity_kind, entity_id, subject_revision, lane, required_role, required_actor, state, created_at)
			 VALUES ('deliverable', 'COW-DEL-2', $1, $2, NULLIF($3, ''), NULLIF($4, ''), $5, now())`,
			revision, lane, role, actor, state); err != nil {
			t.Fatal(err)
		}
	}
	approval("draft 1", "desk", "editors", "", "rejected") // history: draft 2 is newer
	approval("draft 2", "desk", "editors", "", "awaiting")
	approval("draft 2", "expert", "", "ines", "awaiting")
	approval("draft 2", "buddy", "peers", "", "approved")

	all := deliveries(t, h, token, "")
	if got, want := deliveryIDs(all), []string{"ATL-DEL-1", "COW-DEL-1", "COW-DEL-2"}; !slices.Equal(got, want) {
		t.Fatalf("ids = %q, want %q: by project name, then as declared", got, want)
	}
	if m := all[0]; m.ProjectName != "Atlas" || m.ReportedState != "removed" || m.ReportedURL != "" {
		t.Errorf("map = %+v, want removed, and no link to an address that is no web page", m)
	}
	if m := all[0].Review; m.State != "none" || m.Label != "No review required" || m.WaitingFor != nil {
		t.Errorf("map review = %+v, want none", m)
	}
	if d := all[1]; d.ReportedState != "updated" || d.ReportedVersion != "2" || d.ReportedURL != "https://example.org/data/2" ||
		d.Artifact != "gs://cow/data.csv" || d.MilestoneTitle != "Report out" {
		t.Errorf("data = %+v, want the newest report and the milestone", d)
	}
	r := all[2].Review
	slices.Sort(r.WaitingFor) // the database sorts by its own collation
	if r.State != "awaiting" || r.Label != "Awaiting review" || r.Approved != 1 || r.Total != 3 ||
		!slices.Equal(r.WaitingFor, []string{"Ines Marchetti", "editors"}) {
		t.Errorf("report review = %+v, want 1 of draft 2's 3, waiting for Ines Marchetti and editors", r)
	}

	for query, want := range map[string][]string{
		"?project=cow":                {"COW-DEL-1", "COW-DEL-2"},
		"?state=declared":             {"COW-DEL-2"},
		"?state=updated":              {"COW-DEL-1"},
		"?project=zeta&state=updated": {},
		"?project=nope":               {},
	} {
		if got := deliveryIDs(deliveries(t, h, token, query)); !slices.Equal(got, want) {
			t.Errorf("%s = %q, want %q", query, got, want)
		}
	}
	if rr := doReq(t, h, "GET", "/api/v1/deliverables?state=done", token, nil); rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("an unknown state = %d, want 422", rr.Code)
	}
}

func TestDeliveryListsMetric(t *testing.T) {
	t.Parallel()
	f := newStreamTestServer(t)
	deliveries(t, f.h, f.workerToken, "")
	deliveries(t, f.h, f.workerToken, "?project=x&state=failed")
	for name, want := range map[string]float64{
		`worklode_delivery_lists_total{filter="none",outcome="empty"}`:   1,
		`worklode_delivery_lists_total{filter="both",outcome="empty"}`:   1,
		`worklode_delivery_lists_total{filter="none",outcome="entries"}`: 0,
	} {
		if got := f.metric(t, name); got != want {
			t.Errorf("%s = %v, want %v", name, got, want)
		}
	}
}

// TestDeliveriesReadTheCurrentVersion: the review of a deliverable with
// submitted versions is that of its current one, and an upstream change shows
// there only while its question is open.
func TestDeliveriesReadTheCurrentVersion(t *testing.T) {
	t.Parallel()
	e := newSignoffEnv(t)
	review := func(when, state string, approved, total int, waiting ...string) {
		t.Helper()
		list := deliveries(t, e.h, e.admin, "?project=heat")
		i := slices.IndexFunc(list, func(d model.Delivery) bool { return d.ID == e.id[methodology] })
		if r := list[i].Review; r.State != state || r.Approved != approved || r.Total != total || !slices.Equal(r.WaitingFor, waiting) {
			t.Errorf("%s: review = %+v, want %s %d/%d waiting for %q", when, r, state, approved, total, waiting)
		}
	}
	e.enter("research")
	e.submit(dataset, "d1")
	e.submit(analysis, commit(1))
	e.signOff(analysis, "v1")
	e.submit(methodology, "m1")
	e.approve(methodology, "methodology/science-lead", "v1")
	review("one of two", "awaiting", 1, 2, "domain-experts")
	e.approve(methodology, "methodology/domain-expert", "v1")
	review("signed off", "approved", 2, 2)

	e.submit(analysis, commit(2))
	review("question open", "awaiting", 2, 3)
	q := e.impact(methodology, "awaiting")[0]
	e.explain(q.ID)
	e.want(http.StatusOK, "POST", decidePath(q.ID), e.person["science-leads"],
		model.DecideApprovalInput{Verdict: "approve", Revision: q.SubjectRevision}, nil)
	review("question answered", "approved", 2, 2)

	e.submit(methodology, "m2")
	review("next version", "awaiting", 0, 2, "domain-experts", "science-leads")
}
