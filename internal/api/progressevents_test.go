package api_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// progressEventsRecorder wraps httptest.NewRecorder and cancels the request's
// context once the awaited text has been written — not on the first write of
// any kind. ListEvents is commit-horizon bounded (see
// internal/store/events.go), and that horizon is cluster-wide: a concurrent
// test elsewhere on the same Postgres instance can hold it back past the
// stream's heartbeat interval, so the just-recorded event can still be
// invisible on the first few polls. The handler correctly emits a heartbeat
// comment while it waits — normal SSE keep-alive, harmless to any consumer —
// so cancelling on "the first write" raced the heartbeat.
//
// await is a substring of the frame the caller is waiting for, because one
// poll can carry several frames and the awaited one is rarely the first: a
// project's log holds a doc.created and a wl:DocumentAccepted before anything
// a task did. Cancelling on "any frame" would end the stream on a frame the
// caller is not asking about, whenever the horizon happens to split the poll.
type progressEventsRecorder struct {
	*httptest.ResponseRecorder
	cancel context.CancelFunc
	await  string
	done   bool
}

func (w *progressEventsRecorder) Write(p []byte) (int, error) {
	n, err := w.ResponseRecorder.Write(p)
	if !w.done && strings.Contains(w.Body.String(), w.await) {
		w.done = true
		w.cancel()
	}
	return n, err
}

// openProgressEvents issues one GET .../progress/events?after=0 and returns
// once a frame containing await cancels the request, or once ctx itself is
// done — whichever comes first. await "" waits for any progress frame. A
// caller that expects no frame at all supplies an already-timeout-bound ctx;
// a caller that expects one should still bound ctx, so a genuine handler
// regression fails the test instead of hanging it.
func openProgressEvents(t *testing.T, ctx context.Context, h http.Handler, project, await string) *progressEventsRecorder {
	t.Helper()
	ctx, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	if await == "" {
		await = "event: progress"
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/projects/"+project+"/progress/events?after=0", nil).WithContext(ctx)
	rec := &progressEventsRecorder{ResponseRecorder: httptest.NewRecorder(), cancel: cancel, await: await}
	h.ServeHTTP(rec, req)
	return rec
}

// progressFramesOfType decodes every data: line in body and returns the
// frames whose event type is typ, in the order the stream wrote them.
func progressFramesOfType(t *testing.T, body, typ string) []model.ProgressEventFrame {
	t.Helper()
	var out []model.ProgressEventFrame
	rest := body
	for {
		_, after, ok := strings.Cut(rest, "data: ")
		if !ok {
			return out
		}
		line, tail, _ := strings.Cut(after, "\n")
		rest = tail
		var frame model.ProgressEventFrame
		if err := json.Unmarshal([]byte(line), &frame); err != nil {
			t.Fatalf("decode frame data %q: %v", line, err)
		}
		if frame.Event == typ {
			out = append(out, frame)
		}
	}
}

// progressFrameFor is progressFramesOfType narrowed to the plan a frame
// names — plan 0 meaning "whatever it names" — for a caller that expects
// exactly one such frame. One poll carries a frame per document it touched,
// and only one of them is the frame under test.
func progressFrameFor(t *testing.T, body, typ string, plan int64) model.ProgressEventFrame {
	t.Helper()
	var frames []model.ProgressEventFrame
	for _, f := range progressFramesOfType(t, body, typ) {
		if plan == 0 || f.Plan == plan {
			frames = append(frames, f)
		}
	}
	if len(frames) != 1 {
		t.Fatalf("got %d %s frames for plan %d, want 1, in body %q", len(frames), typ, plan, body)
	}
	return frames[0]
}

// TestProgressEventsHandler covers the route end to end: a task.transition
// recorded for a task minted from an accepted plan reaches this project's
// stream as a frame naming the spec that plan covers, and the frames-sent
// counter moves; the same event is invisible to a second project's stream,
// which is §5.1's project scoping (drop refs whose Project is not the
// route's).
func TestProgressEventsHandler(t *testing.T) {
	t.Parallel()
	api.SetStreamPollInterval(t, 20*time.Millisecond)
	api.SetStreamHeartbeatInterval(t, 50*time.Millisecond)
	st, h, admin, token := newTestServerWithAdmin(t)
	createProject(t, st, "proj")
	createProject(t, st, "other")

	spec := createDocViaAPI(t, h, token, model.CreateDocInput{
		Project: "proj", Kind: "spec", Number: 66, Slug: "066-progress",
		Body: progressSpecBody,
	})
	plan := createDocViaAPI(t, h, token, model.CreateDocInput{
		Project: "proj", Kind: "plan", Slug: "066-progress-plan",
		Body: progressPlanBody,
	})
	rr := doReq(t, h, "POST", docPath(plan.ID, "/accept"), token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("accept plan status = %d, body %s", rr.Code, rr.Body.String())
	}
	var accepted model.AcceptDocResponse
	decodeInto(t, rr, &accepted)
	if len(accepted.Tasks) == 0 {
		t.Fatalf("accepting the plan minted no tasks")
	}
	taskID := accepted.Tasks[0].ID

	if _, _, err := st.RecordEvent(context.Background(), "system", "progress-events-1",
		"task.transition", []byte(`{"task":"`+taskID+`"}`), nil); err != nil {
		t.Fatalf("record task.transition: %v", err)
	}

	// Bounded, not indefinite: a real handler regression must fail the test,
	// not hang it. 20s matches store.AwaitCommitHorizon's own deadline for
	// the same cluster-wide-horizon wait, since a slow horizon is the one
	// legitimate reason this takes a while (see progressEventsRecorder).
	frameCtx, cancelFrame := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancelFrame()
	rec := openProgressEvents(t, frameCtx, h, "proj", "task.transition")
	body := rec.Body.String()
	if !strings.Contains(body, "event: progress") {
		t.Fatalf("no progress frame in body: %q", body)
	}
	frame := progressFrameFor(t, body, "task.transition", 0)
	if frame.Task != taskID {
		t.Errorf("frame task = %q, want %q", frame.Task, taskID)
	}
	if frame.Event != "task.transition" {
		t.Errorf("frame event = %q, want task.transition", frame.Event)
	}
	found := false
	for _, s := range frame.Specs {
		if s == spec.ID {
			found = true
		}
	}
	if !found {
		t.Errorf("frame specs = %v, want to include spec doc %d", frame.Specs, spec.ID)
	}

	// The counter is the number of frames this one stream wrote, which is
	// every "data: " line in its body — the document events on the spec and
	// the plan among them (WL-768), not the task transition alone.
	want := fmt.Sprintf("worklode_progress_stream_frames_sent_total %d", strings.Count(body, "data: "))
	metrics := doReq(t, admin, "GET", "/metrics", "", nil)
	if !strings.Contains(metrics.Body.String(), want) {
		t.Errorf("%q not found in /metrics:\n%s", want, metrics.Body.String())
	}

	// The same event, followed from a project it is not about, yields
	// nothing: no frame reaches "other"'s stream within a bounded wait.
	shortCtx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	other := openProgressEvents(t, shortCtx, h, "other", "")
	if body := other.Body.String(); strings.Contains(body, "event: progress") {
		t.Errorf("other project's stream got a frame it should not see: %q", body)
	}
}

// TestProgressEventsWaitsForWebhookCorrelation covers the gap between the
// two durable webhook transactions. The event is readable after the first
// commit, but its task is added by the second. The stream must hold its
// cursor at that event until the apply commits, then emit the correlated
// task frame rather than losing it behind the cursor.
func TestProgressEventsWaitsForWebhookCorrelation(t *testing.T) {
	t.Parallel()
	api.SetStreamPollInterval(t, 20*time.Millisecond)
	api.SetStreamHeartbeatInterval(t, 50*time.Millisecond)
	st, h, _, token := newTestServerWithAdmin(t)
	createProject(t, st, "proj")

	plan := createDocViaAPI(t, h, token, model.CreateDocInput{
		Project: "proj", Kind: "plan", Slug: "webhook-correlation",
		Body: progressPlanBody,
	})
	rr := doReq(t, h, "POST", docPath(plan.ID, "/accept"), token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("accept plan status = %d, body %s", rr.Code, rr.Body.String())
	}
	var accepted model.AcceptDocResponse
	decodeInto(t, rr, &accepted)
	if len(accepted.Tasks) == 0 {
		t.Fatal("accepting the plan minted no tasks")
	}
	taskID := accepted.Tasks[0].ID

	applyStarted := make(chan struct{})
	finishApply := make(chan struct{})
	recorded := make(chan error, 1)
	go func() {
		_, _, err := st.RecordEventThenApply(context.Background(), "github", "progress-webhook-correlation",
			"pull_request.opened", []byte(`{"pull_request":{"number":648}}`),
			func(tx *sql.Tx, eventID int64) error {
				close(applyStarted)
				<-finishApply
				if err := store.MergeEventPayload(tx, eventID, map[string]any{"task": taskID}); err != nil {
					return err
				}
				return store.MarkEventApplied(tx, eventID, st.Now())
			})
		recorded <- err
	}()
	<-applyStarted

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	streamed := make(chan *progressEventsRecorder, 1)
	go func() { streamed <- openProgressEvents(t, ctx, h, "proj", "pull_request.opened") }()

	// Several polls fit in this window. A broken stream consumes the
	// unresolved event here and can no longer see it after apply commits.
	time.Sleep(150 * time.Millisecond)
	close(finishApply)
	if err := <-recorded; err != nil {
		t.Fatalf("record and apply webhook: %v", err)
	}
	rec := <-streamed
	frame := progressFrameFor(t, rec.Body.String(), "pull_request.opened", plan.ID)
	if frame.Task != taskID {
		t.Errorf("frame task = %q, want %q", frame.Task, taskID)
	}
}

// TestProgressEventsDocumentFrames is WL-REQ-1339's other half: a
// document event on a plan reaches the stream as a frame with task empty and
// plan set. Both events a plan's life starts with are checked, because before
// WL-768 each failed to name its document for a different reason —
// doc.created recorded id 0 (the row does not exist until apply runs), and
// the typed wl:DocumentAccepted names its subject by IRI and nothing else.
// progressFrames drops a touch it cannot resolve to an id, so neither event
// produced a frame at all.
//
// Two streams, because one document's events collapse into one frame per
// poll: the second is opened only after the accept, so each event is the
// latest one naming the plan when its stream reads it.
func TestProgressEventsDocumentFrames(t *testing.T) {
	t.Parallel()
	api.SetStreamPollInterval(t, 20*time.Millisecond)
	api.SetStreamHeartbeatInterval(t, 50*time.Millisecond)
	st, h, _, token := newTestServerWithAdmin(t)
	createProject(t, st, "proj")

	spec := createDocViaAPI(t, h, token, model.CreateDocInput{
		Project: "proj", Kind: "spec", Number: 66, Slug: "066-progress",
		Body: progressSpecBody,
	})
	plan := createDocViaAPI(t, h, token, model.CreateDocInput{
		Project: "proj", Kind: "plan", Slug: "066-progress-plan",
		Body: progressPlanBody,
	})

	// The plan's own doc.created. Awaited by the plan id rather than the
	// event type, because the spec's doc.created is in the same poll and is
	// not the frame under test. See TestProgressEventsHandler on why these
	// waits are bounded at 20s.
	created := progressDocFrame(t, h, "proj", fmt.Sprintf(`"plan":%d`, plan.ID), "doc.created", plan.ID)
	if created.Task != "" {
		t.Errorf("doc.created frame task = %q, want empty", created.Task)
	}
	if created.Plan != plan.ID {
		t.Errorf("doc.created frame plan = %d, want the plan %d", created.Plan, plan.ID)
	}
	if !slices.Contains(created.Specs, spec.ID) {
		t.Errorf("doc.created frame specs = %v, want to include spec doc %d", created.Specs, spec.ID)
	}

	if rr := doReq(t, h, "POST", docPath(plan.ID, "/accept"), token, nil); rr.Code != http.StatusOK {
		t.Fatalf("accept plan status = %d, body %s", rr.Code, rr.Body.String())
	}

	accepted := progressDocFrame(t, h, "proj", "wl:DocumentAccepted", "wl:DocumentAccepted", plan.ID)
	if accepted.Task != "" {
		t.Errorf("wl:DocumentAccepted frame task = %q, want empty", accepted.Task)
	}
	if accepted.Plan != plan.ID {
		t.Errorf("wl:DocumentAccepted frame plan = %d, want the plan %d", accepted.Plan, plan.ID)
	}
	if !slices.Contains(accepted.Specs, spec.ID) {
		t.Errorf("wl:DocumentAccepted frame specs = %v, want to include spec doc %d",
			accepted.Specs, spec.ID)
	}
}

// TestProgressEventsReachTheirSpec: whatever changes what a Progress page shows
// sends a frame that names the spec whose row it is in. A delete is the case
// that is easy to lose: the row it names is hidden from every list by the time
// the stream looks for its place, and without a frame the page goes on showing
// what is gone (WL-REQ-1339). One stream per step, for the reason
// TestProgressEventsDocumentFrames gives.
func TestProgressEventsReachTheirSpec(t *testing.T) {
	t.Parallel()
	api.SetStreamPollInterval(t, 20*time.Millisecond)
	api.SetStreamHeartbeatInterval(t, 50*time.Millisecond)
	st, h, _, token := newTestServerWithAdmin(t)
	createProject(t, st, "proj")
	spec := seedProgressProject(t, h, token, "proj")
	row, _ := specIn(t, progressOf(t, h, "proj", ""), "WL-SPEC-66")
	plan := row.Plans[0]
	task := plan.Tasks[0].ID
	rule := row.Sections[0].Rule

	why := map[string]any{"justification": "filed twice"}
	for _, step := range []struct {
		method, path string
		body         any
		event        string
	}{
		{"DELETE", "/api/v1/tasks/" + task, why, "task.deleted"},
		{"POST", "/api/v1/tasks/" + task + "/undelete", nil, "task.undeleted"},
		{"DELETE", docPath(plan.Doc, ""), why, "doc.deleted"},
		{"POST", docPath(plan.Doc, "/undelete"), nil, "doc.undeleted"},
		{"DELETE", docPath(spec.ID, ""), why, "doc.deleted"},
		{"POST", docPath(spec.ID, "/undelete"), nil, "doc.undeleted"},
		{"PATCH", "/api/v1/rules/" + rule, map[string]any{"tags": []string{"net"}}, "rule.updated"},
		{"POST", "/api/v1/approvals", map[string]any{"entity_kind": "task", "entity_id": task}, "approval.required"},
		{"POST", "/api/v1/merges", map[string]any{"repo": "acme/app", "sha": "abcdef1", "tasks": []string{task}}, "merge.local"},
	} {
		if rr := doReq(t, h, step.method, step.path, token, step.body); rr.Code/100 != 2 {
			t.Fatalf("%s %s = %d, body %s", step.method, step.path, rr.Code, rr.Body)
		}
		// See TestProgressEventsHandler on why this wait is bounded at 20s
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		body := openProgressEvents(t, ctx, h, "proj", `"event":"`+step.event+`"`).Body.String()
		cancel()
		frames := progressFramesOfType(t, body, step.event)
		if !slices.ContainsFunc(frames, func(f model.ProgressEventFrame) bool { return slices.Contains(f.Specs, spec.ID) }) {
			t.Errorf("after %s %s: %s frames %+v, want one that names spec doc %d", step.method, step.path, step.event, frames, spec.ID)
		}
	}
}

// TestProgressEventsOfARule: every act on a rule reaches the Progress page of
// each spec that arranges it, also a spec of another project, and names only
// that page's own specs. A supersede is about every rule of its map.
func TestProgressEventsOfARule(t *testing.T) {
	t.Parallel()
	api.SetStreamPollInterval(t, 20*time.Millisecond)
	api.SetStreamHeartbeatInterval(t, 50*time.Millisecond)
	st, h, _, token := newTestServerWithAdmin(t)
	createProject(t, st, "proj")
	createProject(t, st, "guest")
	spec := seedProgressProject(t, h, token, "proj")
	next := createDocViaAPI(t, h, token, model.CreateDocInput{Project: "proj", Kind: "spec", Number: 67, Slug: "067-next", Body: progressSpecBody})
	guest := createDocViaAPI(t, h, token, model.CreateDocInput{Project: "guest", Kind: "spec", Number: 1, Slug: "001-guest", Body: progressSpecBody})
	page := progressOf(t, h, "proj", "")
	row, _ := specIn(t, page, "WL-SPEC-66")
	rule, old := row.Sections[0].Rule, row.Sections[1].Rule
	row, _ = specIn(t, page, "WL-SPEC-67")
	successor := row.Sections[1].Rule
	if rr := doReq(t, h, "POST", docPath(guest.ID, "/rules"), token, map[string]any{"rule": rule}); rr.Code != http.StatusOK {
		t.Fatalf("arrange %s in the other project's spec = %d, body %s", rule, rr.Code, rr.Body)
	}

	edge := map[string]any{"type": "buildDependsOn", "to": old}
	for _, step := range []struct {
		method, path string
		body         any
		event        string
		proj         []int64 // the specs of proj that hear of it
	}{
		{"PUT", "/api/v1/rules/" + rule, map[string]any{"heading": "Why", "body": "Another why."}, "rule.edited", []int64{spec.ID}},
		{"POST", "/api/v1/rules/" + rule + "/accept", map[string]any{}, "rule.accepted", []int64{spec.ID}},
		{"PATCH", "/api/v1/rules/" + rule, map[string]any{"tags": []string{"net"}}, "rule.updated", []int64{spec.ID}},
		{"POST", "/api/v1/rules/" + rule + "/edges", edge, "rule.linked", []int64{spec.ID}},
		{"DELETE", "/api/v1/rules/" + rule + "/edges", edge, "rule.unlinked", []int64{spec.ID}},
		{"POST", "/api/v1/projects/proj/rules/supersede", map[string]any{"entries": []map[string]any{
			{"old": old, "new": []string{successor}}, {"old": rule, "new": []string{}},
		}}, "rule.superseded", []int64{spec.ID, next.ID}},
	} {
		if rr := doReq(t, h, step.method, step.path, token, step.body); rr.Code/100 != 2 {
			t.Fatalf("%s %s = %d, body %s", step.method, step.path, rr.Code, rr.Body)
		}
		for project, want := range map[string][]int64{"proj": step.proj, "guest": {guest.ID}} {
			// See TestProgressEventsHandler on why this wait is bounded at 20s
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			body := openProgressEvents(t, ctx, h, project, `"event":"`+step.event+`"`).Body.String()
			cancel()
			var named []int64
			for _, f := range progressFramesOfType(t, body, step.event) {
				named = append(named, f.Specs...)
			}
			slices.Sort(named)
			if named = slices.Compact(named); !slices.Equal(named, want) {
				t.Errorf("%s on the page of %s names specs %v, want %v", step.event, project, named, want)
			}
		}
	}
}

// TestProgressEventsDeliveryFansOut is WL-775: a delivery event transitions a
// set of tasks at once, so its payload names them in "tasks" and the stream
// must emit one frame per task. Before the fix the touch carried a kind and
// no id, contributed no frame at all, and §5.3's per-cell landed pulse never
// fired on the delivery path.
func TestProgressEventsDeliveryFansOut(t *testing.T) {
	t.Parallel()
	api.SetStreamPollInterval(t, 20*time.Millisecond)
	api.SetStreamHeartbeatInterval(t, 50*time.Millisecond)
	st, h, _, token := newTestServerWithAdmin(t)
	createProject(t, st, "proj")

	createDocViaAPI(t, h, token, model.CreateDocInput{
		Project: "proj", Kind: "spec", Number: 66, Slug: "066-progress",
		Body: progressSpecBody,
	})
	plan := createDocViaAPI(t, h, token, model.CreateDocInput{
		Project: "proj", Kind: "plan", Slug: "066-progress-plan",
		Body: progressPlanBody,
	})
	rr := doReq(t, h, "POST", docPath(plan.ID, "/accept"), token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("accept plan status = %d, body %s", rr.Code, rr.Body.String())
	}
	var accepted model.AcceptDocResponse
	decodeInto(t, rr, &accepted)
	if len(accepted.Tasks) < 2 {
		t.Fatalf("accepting the plan minted %d tasks, want at least 2", len(accepted.Tasks))
	}
	moved := []string{accepted.Tasks[0].ID, accepted.Tasks[1].ID}

	payload, err := json.Marshal(map[string]any{"tasks": moved})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.RecordEvent(context.Background(), "system", "progress-delivery-1",
		"deployment_status.success", payload, nil); err != nil {
		t.Fatalf("record deployment_status.success: %v", err)
	}

	// Bounded for the same reason as TestProgressEventsHandler's wait.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	rec := openProgressEvents(t, ctx, h, "proj", moved[1])
	body := rec.Body.String()

	var got []string
	for _, f := range progressFramesOfType(t, body, "deployment_status.success") {
		got = append(got, f.Task)
	}
	slices.Sort(got)
	want := slices.Clone(moved)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("delivery frames named tasks %v, want one frame per transitioned task %v, in body %q",
			got, want, body)
	}
}

// progressDocFrame opens one stream, waits for a frame containing await, and
// returns the single frame of type typ in what it read.
func progressDocFrame(t *testing.T, h http.Handler, project, await, typ string, plan int64) model.ProgressEventFrame {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	rec := openProgressEvents(t, ctx, h, project, await)
	return progressFrameFor(t, rec.Body.String(), typ, plan)
}
