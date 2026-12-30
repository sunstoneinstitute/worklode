package api_test

// deleted_test.go covers what the web app's Deleted page reads and writes: the
// ?deleted= lists with each tombstone, and the two undeletes behind its
// Restore buttons. The tombstone write itself is softdelete_test.go's.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// webAppPost sends a write the way the web app does: no bearer token, the
// page's headers and a JSON body (WL-REQ-1770). An empty body sends none, and
// without a session it acts as the open subject.
func webAppPost(t *testing.T, h http.Handler, path, body string, session ...string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("POST", path, strings.NewReader(body))
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("X-Requested-With", "lode-web")
	req.Header.Set("Content-Type", "application/json")
	for _, c := range session {
		req.AddCookie(&http.Cookie{Name: "wl_session", Value: c})
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

// errorBody is the message and field messages of a refusal.
func errorBody(t *testing.T, rr *httptest.ResponseRecorder) model.ErrorResponse {
	t.Helper()
	var got model.ErrorResponse
	decodeInto(t, rr, &got)
	return got
}

// deleteBoth tombstones the fixture's task and document with a justification,
// which is what a prod instance demands and a dev instance stores all the
// same (WL-REQ-117).
func deleteBoth(t *testing.T, f *deleteFixture, justification string) {
	t.Helper()
	body := model.DeleteInput{Justification: justification}
	if rr := doReq(t, f.h, "DELETE", f.taskPath(""), f.token, body); rr.Code != http.StatusOK {
		t.Fatalf("delete task status = %d, body %s", rr.Code, rr.Body.String())
	}
	if rr := doReq(t, f.h, "DELETE", f.docPath(""), f.token, body); rr.Code != http.StatusOK {
		t.Fatalf("delete doc status = %d, body %s", rr.Code, rr.Body.String())
	}
}

// TestDeletedListsCarryTheTombstone: a prod instance refuses a delete without
// a justification so that someone can review it later, so the lists the page
// reads say who, when and why.
func TestDeletedListsCarryTheTombstone(t *testing.T) {
	t.Parallel()
	f := newDeleteFixture(t, api.InstanceProd)
	const why = "Imported twice; this is the copy nobody worked."
	deleteBoth(t, f, why)

	var tasks model.TaskListResponse
	decodeInto(t, doReq(t, f.h, "GET", "/api/v1/tasks?project=proj&deleted=true", "", nil), &tasks)
	if len(tasks.Tasks) != 1 {
		t.Fatalf("deleted tasks = %+v, want the one", tasks.Tasks)
	}
	if ts := tasks.Tasks[0].Tombstone; ts == nil || ts.DeletedBy != "alice" || ts.Justification != why || ts.DeletedAt.IsZero() {
		t.Errorf("task tombstone = %+v, want alice and the justification", ts)
	}

	var docs model.DocListResponse
	decodeInto(t, doReq(t, f.h, "GET", "/api/v1/docs?project=proj&deleted=true", "", nil), &docs)
	if len(docs.Docs) != 1 {
		t.Fatalf("deleted docs = %+v, want the one", docs.Docs)
	}
	d := docs.Docs[0]
	if d.Tombstone == nil || d.Tombstone.DeletedBy != "alice" || d.Tombstone.Justification != why {
		t.Errorf("doc tombstone = %+v, want alice and the justification", d.Tombstone)
	}
	if d.Slug != "doomed-spec" || !strings.HasSuffix(d.Ref, "-SPEC-44") {
		t.Errorf("doc = %q %q, want its slug and ref", d.Slug, d.Ref)
	}
}

// TestRestoreFromTheWebApp: Restore is the undelete the CLI calls, one row at
// a time, and the event log says it came from the web.
func TestRestoreFromTheWebApp(t *testing.T) {
	t.Parallel()
	f := newDeleteFixture(t, api.InstanceDev)
	deleteBoth(t, f, "noise")

	if rr := webAppPost(t, f.h, f.taskPath("/undelete"), ""); rr.Code != http.StatusOK {
		t.Fatalf("restore task status = %d, body %s", rr.Code, rr.Body.String())
	}
	if ids := listTaskIDs(t, f.h, f.token, ""); len(ids) != 1 || ids[0] != f.task {
		t.Errorf("live tasks after restore = %v, want [%s]", ids, f.task)
	}
	if ids := listDocIDs(t, f.h, f.token, "?deleted=true"); len(ids) != 1 {
		t.Errorf("deleted docs after restoring the task = %v, want the document untouched", ids)
	}
	if rr := webAppPost(t, f.h, f.docPath("/undelete"), ""); rr.Code != http.StatusOK {
		t.Fatalf("restore doc status = %d, body %s", rr.Code, rr.Body.String())
	}
	for _, typ := range []string{"task.undeleted", "doc.undeleted"} {
		if got := queryString(t, f.st, `SELECT source FROM events WHERE type = '`+typ+`'`); got != "web" {
			t.Errorf("%s source = %q, want web", typ, got)
		}
	}
	bodyContains(t, doReq(t, f.admin, "GET", "/metrics", "", nil).Body.String(),
		`worklode_deletes_total{entity="task",op="undelete",outcome="ok"} 1`,
		`worklode_deletes_total{entity="doc",op="undelete",outcome="ok"} 1`)
}

// TestRestoreRefusals: a refusal is a sentence naming the row, because the
// page shows it as it is.
func TestRestoreRefusals(t *testing.T) {
	t.Parallel()
	f := newDeleteFixture(t, api.InstanceDev)
	for path, want := range map[string]string{
		"/api/v1/tasks/WL-999/undelete": "There is no WL-999 to restore.",
		"/api/v1/docs/999999/undelete":  "There is no document 999999 to restore.",
		// Neither is deleted yet: the other person's restore came first
		f.taskPath("/undelete"): f.task + " is not deleted. It may already have been restored.",
		f.docPath("/undelete"):  "-SPEC-44 is not deleted. It may already have been restored.",
	} {
		rr := webAppPost(t, f.h, path, "")
		if rr.Code != http.StatusNotFound && rr.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s status = %d, want a refusal", path, rr.Code)
		}
		if got := errorBody(t, rr).Error; !strings.HasSuffix(got, want) {
			t.Errorf("%s error = %q, want %q", path, got, want)
		}
	}
}

// TestRestoreDocWhoseNumberIsTaken: a deleted document stops reserving its
// number (WL-REQ-117), so restoring it can collide with the live one.
func TestRestoreDocWhoseNumberIsTaken(t *testing.T) {
	t.Parallel()
	f := newDeleteFixture(t, api.InstanceDev)
	deleteBoth(t, f, "noise")
	createDocViaAPI(t, f.h, f.token, model.CreateDocInput{
		Project: "proj", Kind: "spec", Number: 44, Slug: "successor", Body: docSpecBody,
	})
	rr := webAppPost(t, f.h, f.docPath("/undelete"), "")
	if rr.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409; body %s", rr.Code, rr.Body.String())
	}
	if got := errorBody(t, rr).Error; !strings.Contains(got, "another document has taken its number") {
		t.Errorf("error = %q", got)
	}
}

// bodyContains fails the test unless every want string appears in body,
// reporting all misses at once.
func bodyContains(t *testing.T, body string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(body, w) {
			t.Errorf("body missing %q\n--- body ---\n%s", w, body)
		}
	}
}
