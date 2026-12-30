package api_test

import (
	"context"
	"database/sql"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// TestCreateDeliverableWithArtifact: the JSON API accepts the address a
// deliverable is verified by (WL-RULE-121) and echoes it back on the read, while
// reported_state stays empty — nothing has reported yet, and the deliverable
// itself never claims a state (§3.2).
func TestCreateDeliverableWithArtifact(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")

	const artifact = "bigquery://sunstone-prod/cow/casualties"
	rr := doReq(t, h, "POST", "/api/v1/projects/proj/deliverables", token,
		model.CreateDeliverableInput{Name: "Casualty datapackage", Artifact: "  " + artifact + "  "})
	if rr.Code != http.StatusCreated {
		t.Fatalf("create status = %d, want 201; body %s", rr.Code, rr.Body.String())
	}
	var created model.Deliverable
	decodeInto(t, rr, &created)
	if created.Artifact != artifact {
		t.Fatalf("created artifact = %q, want %q", created.Artifact, artifact)
	}

	rr = doReq(t, h, "GET", "/api/v1/projects/proj/deliverables", token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("list status = %d, want 200; body %s", rr.Code, rr.Body.String())
	}
	var list model.DeliverableListResponse
	decodeInto(t, rr, &list)
	if len(list.Deliverables) != 1 {
		t.Fatalf("listed %+v, want one deliverable", list.Deliverables)
	}
	got := list.Deliverables[0]
	if got.Artifact != artifact {
		t.Errorf("listed artifact = %q, want %q", got.Artifact, artifact)
	}
	if got.ReportedState != "" || got.ReportedAt != nil {
		t.Errorf("listed reported state = %q at %v, want unreported", got.ReportedState, got.ReportedAt)
	}
}

// TestCreateDeliverableByLabel sends WL-RULE-121's label form through the JSON
// API, so the transport cannot silently drop the selector before it reaches
// the store.
func TestCreateDeliverableByLabel(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")

	rr := doReq(t, h, "POST", "/api/v1/projects/proj/deliverables", token,
		model.CreateDeliverableInput{Name: "Datasets", Label: true})
	if rr.Code != http.StatusCreated {
		t.Fatalf("label create status = %d, want 201; body %s", rr.Code, rr.Body.String())
	}
	var created model.Deliverable
	decodeInto(t, rr, &created)
	if created.Label != "worklode.deliverable=WL/datasets" || created.Artifact != "" {
		t.Fatalf("created label/artifact = %q/%q, want minted label and empty artifact", created.Label, created.Artifact)
	}

	rr = doReq(t, h, "POST", "/api/v1/projects/proj/deliverables", token,
		model.CreateDeliverableInput{Name: "Both", Label: true, Artifact: "gs://proj/both"})
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("label plus artifact status = %d, want 422; body %s", rr.Code, rr.Body.String())
	}
	var errResp model.ErrorResponse
	decodeInto(t, rr, &errResp)
	const wantMsg = "Declare an artifact address or a label, not both."
	if errResp.Fields["artifact"] != wantMsg || errResp.Error != "artifact: "+wantMsg {
		t.Errorf("error = %+v, want %q on artifact", errResp, wantMsg)
	}
}

// TestCreateDeliverableArtifactBounds: the artifact is length-checked and
// nothing else. A catalog address is not a browser link, so schemes the URL
// field refuses are legal here.
func TestCreateDeliverableArtifactBounds(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")

	for _, artifact := range []string{
		"gs://sunstone-prod/cow/casualties",
		"iceberg://warehouse/cow.casualties",
		"urn:datapackage:cow-casualties",
	} {
		rr := doReq(t, h, "POST", "/api/v1/projects/proj/deliverables", token,
			model.CreateDeliverableInput{Name: artifact, Artifact: artifact})
		if rr.Code != http.StatusCreated {
			t.Errorf("%s: status = %d, want 201; body %s", artifact, rr.Code, rr.Body.String())
		}
	}

	rr := doReq(t, h, "POST", "/api/v1/projects/proj/deliverables", token,
		model.CreateDeliverableInput{Name: "too long", Artifact: strings.Repeat("x", 2001)})
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("over-long artifact status = %d, want 422; body %s", rr.Code, rr.Body.String())
	}
}

// TestPatchDeliverableMilestone covers PATCH /api/v1/deliverables/{id}'s
// milestone field (WL-REQ-120), mirroring TestPatchTaskMilestone for the
// deliverable side: an empty body is refused before it reaches the store, a
// same-project attach is 200 and stored, an unknown or cross-project
// milestone is refused (422), "" clears it, and the deliverable_attach
// counter is observed once per attempt that reaches the store.
func TestPatchDeliverableMilestone(t *testing.T) {
	t.Parallel()
	st, h, admin, token := newTestServerWithAdmin(t)
	createProject(t, st, "proj")
	createProject(t, st, "proj2")

	rr := doReq(t, h, "POST", "/api/v1/projects/proj/deliverables", token,
		model.CreateDeliverableInput{Name: "Attach target"})
	if rr.Code != http.StatusCreated {
		t.Fatalf("create deliverable status = %d, body %s", rr.Code, rr.Body.String())
	}
	deliverableID := decodeMap(t, rr)["id"].(string)

	rr = doReq(t, h, "POST", "/api/v1/projects/proj/milestones", token,
		model.CreateMilestoneInput{Title: "Internal review"})
	if rr.Code != http.StatusCreated {
		t.Fatalf("create milestone status = %d, body %s", rr.Code, rr.Body.String())
	}
	milestoneID := decodeMap(t, rr)["id"].(string)

	// An empty body is refused.
	rr = doReq(t, h, "PATCH", "/api/v1/deliverables/"+deliverableID, token, map[string]any{})
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("empty body status = %d, want 422; body %s", rr.Code, rr.Body.String())
	}

	// Unknown milestone.
	rr = doReq(t, h, "PATCH", "/api/v1/deliverables/"+deliverableID, token,
		model.EditDeliverableInput{Milestone: strPtr("WL-MILE-9")})
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("unknown milestone status = %d, want 422; body %s", rr.Code, rr.Body.String())
	}

	// Same-project attach.
	rr = doReq(t, h, "PATCH", "/api/v1/deliverables/"+deliverableID, token,
		model.EditDeliverableInput{Milestone: &milestoneID})
	if rr.Code != http.StatusOK {
		t.Fatalf("attach status = %d, body %s", rr.Code, rr.Body.String())
	}
	if got := decodeMap(t, rr)["milestone"]; got != milestoneID {
		t.Fatalf("patch response milestone = %v, want %s", got, milestoneID)
	}
	d, err := st.GetDeliverable(context.Background(), deliverableID)
	if err != nil {
		t.Fatalf("get deliverable: %v", err)
	}
	if d.Milestone != milestoneID {
		t.Fatalf("stored milestone = %q, want %s", d.Milestone, milestoneID)
	}

	// Cross-project attach: WL-REQ-122, containment never crosses a project
	// boundary.
	rr = doReq(t, h, "POST", "/api/v1/projects/proj2/deliverables", token,
		model.CreateDeliverableInput{Name: "Other project deliverable"})
	if rr.Code != http.StatusCreated {
		t.Fatalf("create deliverable in proj2 status = %d, body %s", rr.Code, rr.Body.String())
	}
	otherID := decodeMap(t, rr)["id"].(string)
	rr = doReq(t, h, "PATCH", "/api/v1/deliverables/"+otherID, token,
		model.EditDeliverableInput{Milestone: &milestoneID})
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("cross-project attach status = %d, want 422; body %s", rr.Code, rr.Body.String())
	}

	// "" clears it.
	rr = doReq(t, h, "PATCH", "/api/v1/deliverables/"+deliverableID, token,
		model.EditDeliverableInput{Milestone: strPtr("")})
	if rr.Code != http.StatusOK {
		t.Fatalf("clear status = %d, body %s", rr.Code, rr.Body.String())
	}
	if cleared := decodeMap(t, rr)["milestone"]; cleared != nil && cleared != "" {
		t.Errorf("patch response milestone after clear = %v, want empty", cleared)
	}
	d, err = st.GetDeliverable(context.Background(), deliverableID)
	if err != nil {
		t.Fatalf("get deliverable: %v", err)
	}
	if d.Milestone != "" {
		t.Fatalf("stored milestone after clear = %q, want empty", d.Milestone)
	}

	// Four attempts reach the store (the empty body above never does):
	// unknown (rejected), attach (ok), cross-project (rejected), clear (ok).
	metrics := doReq(t, admin, "GET", "/metrics", "", nil).Body.String()
	if !strings.Contains(metrics, `worklode_milestone_changes_total{action="deliverable_attach",outcome="ok"} 2`) {
		t.Errorf("metrics missing two ok deliverable_attach counts:\n%s", metrics)
	}
	if !strings.Contains(metrics, `worklode_milestone_changes_total{action="deliverable_attach",outcome="rejected"} 2`) {
		t.Errorf("metrics missing two rejected deliverable_attach counts:\n%s", metrics)
	}
}

// strPtr is a small helper for a literal *string in a table or struct
// literal, where &"x" is not legal Go.
func strPtr(s string) *string { return &s }

// stampStoryFlow puts the shipped `story` flow on a project, the way Task 10's
// apply surface will. Reading it from api.LoadApprovalFlows keeps the test
// honest about the flow the instance actually ships.
func stampStoryFlow(t *testing.T, st *store.Store, projectID string) {
	t.Helper()
	flows, err := api.LoadApprovalFlows("")
	if err != nil {
		t.Fatal(err)
	}
	story := flowByName(t, flows, "story")
	tx, err := st.DBForTests().Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback() //nolint:errcheck // committed below on the happy path
	if err := store.SetProjectApprovalFlow(tx, projectID,
		model.ApprovalFlowSnapshot{Flow: story}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

// deliverableApproval is one materialized row, read straight from the table:
// the awaiting queue's joins do not carry deliverable-kind rows yet (WL-719).
type deliverableApproval struct{ entityID, lane, state, rev, role, createdBy string }

func deliverableApprovals(t *testing.T, st *store.Store) []deliverableApproval {
	t.Helper()
	rows, err := st.DBForTests().Query(
		`SELECT entity_id, lane, state, subject_revision,
		        COALESCE(required_role, ''), COALESCE(created_by, '')
		   FROM approvals WHERE entity_kind = 'deliverable'
		  ORDER BY entity_id, lane`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []deliverableApproval
	for rows.Next() {
		var r deliverableApproval
		if err := rows.Scan(&r.entityID, &r.lane, &r.state, &r.rev, &r.role, &r.createdBy); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestDeliverableCreationMaterializesFlowLanes: WL-REQ-124's "materialized as an
// awaiting row when the entity is created". A stamped project's new
// deliverable owes its flow's lanes immediately; a project with no snapshot
// owes nothing; and two same-named deliverables owe a set each, because the
// requirement is keyed on the entity id and not on the name that matched it.
func TestDeliverableCreationMaterializesFlowLanes(t *testing.T) {
	t.Parallel()
	st, h, admin, token := newTestServerWithAdmin(t)
	createProject(t, st, "story")
	createProject(t, st, "plain")
	stampStoryFlow(t, st, "story")

	create := func(project, name string) string {
		t.Helper()
		rr := doReq(t, h, "POST", "/api/v1/projects/"+project+"/deliverables", token,
			model.CreateDeliverableInput{Name: name})
		if rr.Code != http.StatusCreated {
			t.Fatalf("create %s status = %d, body %s", name, rr.Code, rr.Body.String())
		}
		return decodeMap(t, rr)["id"].(string)
	}

	first := create("story", "Methodology")
	rows := deliverableApprovals(t, st)
	if len(rows) != 2 {
		t.Fatalf("materialized %d lanes, want 2: %+v", len(rows), rows)
	}
	want := []deliverableApproval{
		{first, "methodology/domain-expert", "awaiting", "", "domain-experts", "worklode"},
		{first, "methodology/science-lead", "awaiting", "", "science-leads", "worklode"},
	}
	for i := range want {
		if rows[i] != want[i] {
			t.Errorf("row %d = %+v, want %+v", i, rows[i], want[i])
		}
	}

	metrics := doReq(t, admin, "GET", "/metrics", "", nil).Body.String()
	if !strings.Contains(metrics, `worklode_approval_requirements_total{origin="flow"} 2`) {
		t.Errorf("metrics missing two flow-materialized requirements:\n%s", metrics)
	}

	// A deliverable no lane targets, and one in a project with no snapshot:
	// neither owes anything.
	create("story", "Interview notes")
	create("plain", "Methodology")
	if rows := deliverableApprovals(t, st); len(rows) != 2 {
		t.Fatalf("after two unmatched deliverables, %d rows: %+v", len(rows), rows)
	}

	// The same name again is a second entity, so it owes its own lanes.
	second := create("story", "Methodology")
	rows = deliverableApprovals(t, st)
	if len(rows) != 4 {
		t.Fatalf("after the second Methodology, %d rows, want 4: %+v", len(rows), rows)
	}
	ids := map[string]int{}
	for _, r := range rows {
		ids[r.entityID]++
	}
	if ids[first] != 2 || ids[second] != 2 {
		t.Errorf("lanes per entity = %v, want 2 for %s and 2 for %s", ids, first, second)
	}
	metrics = doReq(t, admin, "GET", "/metrics", "", nil).Body.String()
	if !strings.Contains(metrics, `worklode_approval_requirements_total{origin="flow"} 4`) {
		t.Errorf("metrics missing four flow-materialized requirements:\n%s", metrics)
	}
}

// TestGetDeliverableAPI covers GET /api/v1/deliverables/{id}: the read
// projection carries the reported state/timestamp alongside the declared
// fields, and an unknown id 404s (WL-715).
func TestGetDeliverableAPI(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")

	rr := doReq(t, h, "POST", "/api/v1/projects/proj/deliverables", token,
		model.CreateDeliverableInput{Name: "Casualty datapackage", Artifact: "bigquery://sunstone-prod/cow/casualties"})
	if rr.Code != http.StatusCreated {
		t.Fatalf("create status = %d, want 201; body %s", rr.Code, rr.Body.String())
	}
	id := decodeMap(t, rr)["id"].(string)

	rr = doReq(t, h, "GET", "/api/v1/deliverables/"+id, token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("get status = %d, want 200; body %s", rr.Code, rr.Body.String())
	}
	var got model.Deliverable
	decodeInto(t, rr, &got)
	if got.ID != id || got.Name != "Casualty datapackage" {
		t.Fatalf("get = %+v, want id/name of the created deliverable", got)
	}
	if got.ReportedState != "" || got.ReportedAt != nil {
		t.Errorf("reported state = %q at %v, want unreported", got.ReportedState, got.ReportedAt)
	}

	rr = doReq(t, h, "GET", "/api/v1/deliverables/WL-DEL-999", token, nil)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("get unknown status = %d, want 404; body %s", rr.Code, rr.Body.String())
	}
}

// --- user-reported state (WL-RULE-121) -----------------------------------------

// seedDeliverable creates a deliverable that declares no artifact address, so
// its reports land against the empty address the projection coalesces to.
func seedDeliverable(t *testing.T, st *store.Store, projectID, name string) string {
	t.Helper()
	var id string
	if err := st.Tx(context.Background(), func(tx *sql.Tx) error {
		d, err := store.CreateDeliverable(tx, st.Now(), store.DeliverableInput{
			ProjectID: projectID, Name: name,
		})
		if err != nil {
			return err
		}
		id = d.ID
		return nil
	}); err != nil {
		t.Fatalf("seed deliverable %s: %v", name, err)
	}
	return id
}

// TestUserReportedStateSurfacesWithProvenance is the whole path in one: a
// person reports a state on a deliverable that declares no address, and the
// list projection carries both the state and the provenance that says a person
// claimed it rather than an emitter observing it.
func TestUserReportedStateSurfacesWithProvenance(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	projectID := seedProjectWithKey(t, st, "COW")
	id := seedDeliverable(t, st, projectID, "Report PDF")

	rr := doReq(t, h, "POST", "/api/v1/deliverables/"+id+"/report", token,
		model.ReportDeliverableInput{State: "published", Note: "uploaded to the site"})
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rr.Code, rr.Body)
	}
	list := doReq(t, h, "GET", "/api/v1/projects/"+projectID+"/deliverables", token, nil)
	var resp model.DeliverableListResponse
	decodeInto(t, list, &resp)
	if got := resp.Deliverables[0]; got.ReportedState != "published" ||
		got.ReportedProvenance != "user_reported" {
		t.Errorf("state %q provenance %q", got.ReportedState, got.ReportedProvenance)
	}
	source := queryString(t, st,
		`SELECT source FROM artifact_evidence WHERE entity_id = $1`, id)
	if source != "cli" {
		t.Errorf("evidence source = %q, want cli", source)
	}
}

// TestReportDeliverableRejectsBadState pins the 422: an unknown state names
// the five legal ones and nothing is recorded, not even an event.
func TestReportDeliverableRejectsBadState(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	projectID := seedProjectWithKey(t, st, "COW")
	id := seedDeliverable(t, st, projectID, "Report PDF")

	rr := doReq(t, h, "POST", "/api/v1/deliverables/"+id+"/report", token,
		model.ReportDeliverableInput{State: "shipped"})
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422; body %s", rr.Code, rr.Body.String())
	}
	for _, state := range model.ArtifactStates {
		if !strings.Contains(rr.Body.String(), state) {
			t.Errorf("the 422 message does not name %q: %s", state, rr.Body.String())
		}
	}
	if n := queryString(t, st,
		`SELECT COUNT(*)::text FROM events WHERE type = 'deliverable.reported'`); n != "0" {
		t.Errorf("event rows = %s, want 0", n)
	}
}

// TestReportDeliverableUnknownID pins the 404, whose message the web app shows
// beside the Report button.
func TestReportDeliverableUnknownID(t *testing.T) {
	t.Parallel()
	_, h, token := newTestServer(t)

	rr := doReq(t, h, "POST", "/api/v1/deliverables/COW-DEL-9/report", token,
		model.ReportDeliverableInput{State: "published"})
	if rr.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404; body %s", rr.Code, rr.Body.String())
	}
	if got := errorBody(t, rr).Error; got != "There is no deliverable COW-DEL-9. It may have been deleted." {
		t.Errorf("error = %q", got)
	}
}

// TestReportDeliverableFromTheWebApp pins the web app's half: the same
// evidence, still marked as a person's claim, under the source "web".
func TestReportDeliverableFromTheWebApp(t *testing.T) {
	t.Parallel()
	st, h, _ := newTestServer(t)
	projectID := seedProjectWithKey(t, st, "COW")
	id := seedDeliverable(t, st, projectID, "Report PDF")

	rr := webAppPost(t, h, "/api/v1/deliverables/"+id+"/report", `{"state":"updated","note":""}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", rr.Code, rr.Body.String())
	}
	for query, want := range map[string]string{
		`SELECT source FROM events WHERE type = 'deliverable.reported'`:           "web",
		`SELECT source FROM artifact_evidence WHERE entity_id = '` + id + `'`:     "web",
		`SELECT provenance FROM artifact_evidence WHERE entity_id = '` + id + `'`: "user_reported",
	} {
		if got := queryString(t, st, query); got != want {
			t.Errorf("%s = %q, want %q", query, got, want)
		}
	}
}

// TestDeliverableListSaysWhoReported: a person's report is told apart from an
// emitter's observation, and the list names the states a person may report.
func TestDeliverableListSaysWhoReported(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	projectID := seedProjectWithKey(t, st, "COW")
	observed := seedAddressDeliverable(t, st, projectID, "Datapackage", "https://data.example/cow.zip")
	reported := seedDeliverable(t, st, projectID, "Report PDF")
	silent := seedDeliverable(t, st, projectID, "Story")
	if rr := doReq(t, h, "POST", "/api/v1/artifact-reports", token,
		artifactReportBody("https://data.example/cow.zip")); rr.Code != http.StatusOK {
		t.Fatalf("artifact report status = %d; body %s", rr.Code, rr.Body.String())
	}
	if rr := doReq(t, h, "POST", "/api/v1/deliverables/"+reported+"/report", token,
		model.ReportDeliverableInput{State: "published"}); rr.Code != http.StatusOK {
		t.Fatalf("report status = %d; body %s", rr.Code, rr.Body.String())
	}

	var list model.DeliverableListResponse
	decodeInto(t, doReq(t, h, "GET", "/api/v1/projects/"+projectID+"/deliverables", token, nil), &list)
	want := map[string]string{observed: "observed", reported: "user_reported", silent: ""}
	for _, d := range list.Deliverables {
		if d.ReportedProvenance != want[d.ID] {
			t.Errorf("%s provenance = %q, want %q", d.Name, d.ReportedProvenance, want[d.ID])
		}
	}
	if !slices.Equal(list.ReportStates, model.ArtifactStates) {
		t.Errorf("report_states = %v, want %v", list.ReportStates, model.ArtifactStates)
	}
}

// deliverableJSON reads one deliverable through the JSON API.
func deliverableJSON(t *testing.T, h http.Handler, token, id string) model.Deliverable {
	t.Helper()
	rr := doReq(t, h, "GET", "/api/v1/deliverables/"+id, token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("get deliverable %s: status %d; body %s", id, rr.Code, rr.Body.String())
	}
	var d model.Deliverable
	decodeInto(t, rr, &d)
	return d
}

// TestReportDeliverableMetric pins worklode_deliverable_reports_total: the
// surface that reported and how it went.
func TestReportDeliverableMetric(t *testing.T) {
	t.Parallel()
	st, h, admin, token := newTestServerWithAdmin(t)
	projectID := seedProjectWithKey(t, st, "COW")
	id := seedDeliverable(t, st, projectID, "Report PDF")

	if rr := doReq(t, h, "POST", "/api/v1/deliverables/"+id+"/report", token,
		model.ReportDeliverableInput{State: "published"}); rr.Code != http.StatusOK {
		t.Fatalf("report status = %d; body %s", rr.Code, rr.Body.String())
	}
	if rr := doReq(t, h, "POST", "/api/v1/deliverables/"+id+"/report", token,
		model.ReportDeliverableInput{State: "shipped"}); rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("bad-state status = %d, want 422", rr.Code)
	}

	metrics := doReq(t, admin, "GET", "/metrics", "", nil)
	body := metrics.Body.String()
	for _, want := range []string{
		`worklode_deliverable_reports_total{outcome="reported",source="cli"} 1`,
		`worklode_deliverable_reports_total{outcome="invalid",source="cli"} 1`,
		`worklode_deliverable_reports_total{outcome="reported",source="web"} 0`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics body missing %q", want)
		}
	}
}

// TestDeclareDeliverableFromTheWebApp: the web app's form declares through the
// JSON API, and the event log says it came from the web.
func TestDeclareDeliverableFromTheWebApp(t *testing.T) {
	t.Parallel()
	st, h, _ := newTestServer(t)
	createProject(t, st, "proj")

	rr := webAppPost(t, h, "/api/v1/projects/proj/deliverables",
		`{"name":" Casualty datapackage ","description":"Verified records.","url":"https://example.org/data",
		  "artifact":"bigquery://proj.releases.casualties","label":false,"milestone":""}`)
	if rr.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201; body %s", rr.Code, rr.Body.String())
	}
	items, err := st.ListDeliverables(context.Background(), "proj")
	if err != nil {
		t.Fatalf("list deliverables: %v", err)
	}
	if len(items) != 1 || items[0].Name != "Casualty datapackage" || items[0].Artifact != "bigquery://proj.releases.casualties" {
		t.Fatalf("stored deliverables = %+v, want the one declared", items)
	}
	if events := storeEventsOfType(t, st, "deliverable.created", 1); events[0].Source != "web" {
		t.Errorf("event source = %q, want web", events[0].Source)
	}
}

// TestDeclareDeliverableRefusalsNameTheField: each refusal is a sentence under
// the field at fault (WL-REQ-1811), and none of them writes a row. The URL
// guard keeps a javascript: address out of the stored row.
func TestDeclareDeliverableRefusalsNameTheField(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createProject(t, st, "other")
	for project, name := range map[string]string{"proj": "Datasets", "other": "Elsewhere"} {
		if rr := doReq(t, h, "POST", "/api/v1/projects/"+project+"/deliverables", token,
			model.CreateDeliverableInput{Name: name, Label: true}); rr.Code != http.StatusCreated {
			t.Fatalf("seed %s = %d; body %s", name, rr.Code, rr.Body.String())
		}
	}
	rr := doReq(t, h, "POST", "/api/v1/projects/other/milestones", token, model.CreateMilestoneInput{Title: "Theirs"})
	elsewhere := decodeMap(t, rr)["id"].(string)

	for _, tt := range []struct {
		name, field, want string
		in                model.CreateDeliverableInput
	}{
		{"no name", "name", "A name is required.", model.CreateDeliverableInput{Name: "  "}},
		{"long name", "name", "This is 201 characters long, and at most 200 fit.", model.CreateDeliverableInput{Name: strings.Repeat("å", 201)}},
		{"long description", "description", "at most 4000 fit.", model.CreateDeliverableInput{Name: "x", Description: model.Markdown(strings.Repeat("d", 4001))}},
		{"script url", "url", "absolute http:// or https://", model.CreateDeliverableInput{Name: "x", URL: "javascript:alert(1)"}},
		{"relative url", "url", "absolute http:// or https://", model.CreateDeliverableInput{Name: "x", URL: "/data/casualties"}},
		{"address and label", "artifact", "not both", model.CreateDeliverableInput{Name: "x", Artifact: "gs://a/b", Label: true}},
		{"label taken", "name", "already has a deliverable with the label", model.CreateDeliverableInput{Name: "datasets", Label: true}},
		{"no such milestone", "milestone", "There is no milestone WL-MILE-99.", model.CreateDeliverableInput{Name: "x", Milestone: "WL-MILE-99"}},
		{"another project's milestone", "milestone", "is in project other", model.CreateDeliverableInput{Name: "x", Milestone: elsewhere}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rr := doReq(t, h, "POST", "/api/v1/projects/proj/deliverables", token, tt.in)
			if rr.Code != http.StatusUnprocessableEntity {
				t.Fatalf("status = %d, want 422; body %s", rr.Code, rr.Body.String())
			}
			if got := errorBody(t, rr).Fields; len(got) != 1 || !strings.Contains(got[tt.field], tt.want) {
				t.Errorf("fields = %v, want %q on %s", got, tt.want, tt.field)
			}
		})
	}
	items, err := st.ListDeliverables(context.Background(), "proj")
	if err != nil {
		t.Fatalf("list deliverables: %v", err)
	}
	if len(items) != 1 {
		t.Errorf("refused declarations left %d deliverables, want the seeded one", len(items))
	}
}

// TestDeliverablesAPI checks the JSON surface: create, list, project scoping and
// the rejections.
func TestDeliverablesAPI(t *testing.T) {
	t.Parallel()
	// A closed instance: the trailing assertion in this test expects an
	// anonymous request to 401, which WL-1115 reserves for "no credential at
	// all" — a WebOpen instance would hand it the open subject instead.
	st, h, token := newTestServerWithConfig(t, api.Config{})
	createProject(t, st, "proj")

	rr := doReq(t, h, "POST", "/api/v1/projects/proj/deliverables", token, map[string]any{
		"name": "Methodology note", "description": "How the counting works.",
	})
	if rr.Code != http.StatusCreated {
		t.Fatalf("create status = %d, want 201; body %s", rr.Code, rr.Body.String())
	}
	created := decodeMap(t, rr)
	if created["id"] != "WL-DEL-1" || created["project"] != "proj" {
		t.Errorf("created = %v, want id WL-DEL-1 in project proj", created)
	}
	if _, ok := created["state"]; ok {
		t.Error("the deliverable JSON carries a state field; spec 029 §3.2 stores none")
	}
	if created["created_by"] != "alice" {
		t.Errorf("created_by = %v, want the authenticated actor", created["created_by"])
	}

	rr = doReq(t, h, "GET", "/api/v1/projects/proj/deliverables", token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("list status = %d, want 200; body %s", rr.Code, rr.Body.String())
	}
	list, ok := decodeMap(t, rr)["deliverables"].([]any)
	if !ok || len(list) != 1 {
		t.Fatalf("list = %v, want one deliverable", decodeMap(t, rr))
	}

	for _, tt := range []struct {
		name string
		body map[string]any
	}{
		{"no name", map[string]any{"name": " "}},
		{"script url", map[string]any{"name": "x", "url": "javascript:alert(1)"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rr := doReq(t, h, "POST", "/api/v1/projects/proj/deliverables", token, tt.body)
			if rr.Code != http.StatusUnprocessableEntity {
				t.Errorf("status = %d, want 422; body %s", rr.Code, rr.Body.String())
			}
		})
	}

	rr = doReq(t, h, "POST", "/api/v1/projects/nosuch/deliverables", token, map[string]any{"name": "x"})
	if rr.Code != http.StatusNotFound {
		t.Errorf("unknown project status = %d, want 404", rr.Code)
	}
	rr = doReq(t, h, "GET", "/api/v1/projects/proj/deliverables", "", nil)
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("unauthenticated list status = %d, want 401", rr.Code)
	}
}
