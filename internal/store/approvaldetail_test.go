package store

import (
	"database/sql"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// TestApprovalDecisionFacts: one read answers for every kind of entity at
// once — who wrote it, whether it is a plan, what the project's flow allows,
// a live lease and an earlier approval — each from the actor's own side.
func TestApprovalDecisionFacts(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t) // project "horndb", actor "stig"
	if err := s.CreateActor(t.Context(), "ada", "human", "Ada", false); err != nil {
		t.Fatal(err)
	}
	doc := docForApproval(t, s, "decision-facts", 401) // created_by "stig"
	plan := mustCreateDoc(t, s, DocInput{
		Project: "horndb", Kind: "plan", Number: 402, Slug: "decision-facts-plan",
		Body: specBody, CreatedBy: "stig",
	})
	task := createTask(t, s, taskTestNow, TaskInput{
		ProjectID: "horndb", Title: "reviewed", Body: "b", Priority: "medium",
		Kind: "feature", CreatedBy: "stig",
	})
	tx := mustBegin(t, s)
	stampFlow(t, tx, "doc")
	if _, err := tx.Exec(`UPDATE actors SET github_username = 'StigSB' WHERE id = 'stig'`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := UpsertPR(tx, PullRequest{
		Repo: "acme/site", Number: 42, Title: "t", State: "open",
		HeadRef: task.ID + "-fix", HeadSHA: "sha1", OpenedAt: taskTestNow, Author: "stigsb",
	}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(
		`INSERT INTO leases (task_id, actor_id, worktree, acquired_at, expires_at)
		 VALUES ($1, 'stig', '/wt', $2, $3)`,
		task.ID, taskTestNow, taskTestNow.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	docID := openApprovalID(t, tx, "doc", DocEntityID(doc.ID), "1", "")
	planID := openApprovalID(t, tx, "doc", DocEntityID(plan.ID), "1", "")
	taskID := openApprovalID(t, tx, "task", task.ID, "1", "")
	prID := openApprovalID(t, tx, "pr", PREntityID("acme/site", 42), "sha1", "")
	strayID := openApprovalID(t, tx, "pr", "acme/site#999", "sha1", "")
	impactID := impactFixture(t, tx, "acme/up#1", "acme/dep#1", "ada")
	// An impact decision is not an approval of the entity (WL-REQ-124).
	impactOnlyID := impactFixture(t, tx, "acme/up#2", "acme/dep#2", "ada")
	who := "stig"
	if err := ResolveApproval(tx, impactOnlyID, "approved", &who, taskTestNow); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	ids := []int64{docID, planID, taskID, prID, strayID, impactID, impactOnlyID}

	got, err := s.ApprovalDecisionFacts(t.Context(), "stig", ids)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		id   int64
		want DecisionFacts
	}{
		{"spec", docID, DecisionFacts{Author: "stig", Decider: "stig", FlowSelfReview: true}},
		{"plan", planID, DecisionFacts{Author: "stig", Decider: "stig", Plan: true, FlowSelfReview: true}},
		{"task", taskID, DecisionFacts{Author: "stig", Decider: "stig"}},
		{"pull request under lease", prID, DecisionFacts{Author: "stigsb", Decider: "StigSB", HoldsLease: true}},
		{"pull request nothing matches", strayID, DecisionFacts{Decider: "StigSB"}},
		{"impact, never approved it", impactID, DecisionFacts{Decider: "StigSB"}},
		{"approved only the impact review", impactOnlyID, DecisionFacts{Decider: "StigSB"}},
	} {
		facts := got[c.id]
		facts.note = nil // TestImpactNoteOwners has these
		if facts != c.want {
			t.Errorf("%s: facts = %+v, want %+v", c.name, facts, c.want)
		}
	}

	if got, err = s.ApprovalDecisionFacts(t.Context(), "ada", ids); err != nil {
		t.Fatal(err)
	}
	if !got[impactID].PriorApprover {
		t.Error("ada approved the dependent, but is not its prior approver")
	}
	if got[docID].SelfReviewable() || got[prID].HoldsLease {
		t.Errorf("ada wrote neither and holds no lease: %+v, %+v", got[docID], got[prID])
	}
	if got, err = s.ApprovalDecisionFacts(t.Context(), "", ids); err != nil {
		t.Fatal(err)
	}
	if f := got[docID]; IsSelfApproval(f.Author, f.Decider) || f.PriorApprover {
		t.Errorf("no actor: facts = %+v, want nothing of theirs", f)
	}
}

// TestGetApprovalDetail: the page's read names the entity, the people, the
// stamped flow and the whole history, newest first.
func TestGetApprovalDetail(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	doc := docForApproval(t, s, "approval-detail", 403)
	tx := mustBegin(t, s)
	stampFlow(t, tx, "doc")
	entity := DocEntityID(doc.ID)
	first := openApprovalID(t, tx, "doc", entity, "1", "stig")
	if _, err := DecideApproval(tx, DecideInput{
		ApprovalID: first, Decision: "approve", ActorID: "stig", Now: taskTestNow,
	}); err != nil {
		t.Fatal(err)
	}
	second := openApprovalID(t, tx, "doc", entity, "2", "stig")
	if err := InsertGovernedRefs(tx, taskTestNow, nil, "doc", entity, "1",
		[]GovernedRef{{Kind: "pr", ID: "acme/up#1", Revision: "up-a"}}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	d, err := s.GetApprovalDetail(t.Context(), first)
	if err != nil {
		t.Fatal(err)
	}
	if d.Title != string(doc.Title) || d.URL != "/projects/horndb/spec/403" || d.Project != "horndb" {
		t.Errorf("entity = %q %q in %q", d.Title, d.URL, d.Project)
	}
	if d.EntityRef != "HDB-SPEC-403" {
		t.Errorf("entity_ref = %q, want the document's own number", d.EntityRef)
	}
	if d.ResolvingActorName == "" || d.ExceptionAuthorizedByName != d.ResolvingActorName {
		t.Errorf("names = %q, %q, want the author twice", d.ResolvingActorName, d.ExceptionAuthorizedByName)
	}
	if d.FlowName != "sunstone-story" || d.FlowRev != "3" {
		t.Errorf("flow = %s@%s, want sunstone-story@3", d.FlowName, d.FlowRev)
	}
	if len(d.History) != 2 || d.History[0].ID != second || d.History[1].ID != first ||
		d.History[1].ResolvingActorName != d.ResolvingActorName {
		t.Errorf("history = %+v, want %d then %d", d.History, second, first)
	}
	if len(d.Governed) != 1 || d.Governed[0] != (model.GovernedReference{Kind: "pr", ID: "acme/up#1", Ref: "acme/up#1", Revision: "up-a"}) {
		t.Errorf("governed = %+v", d.Governed)
	}
	if d.DecisionSource != "" {
		t.Errorf("source = %q for a decision no event recorded, want none", d.DecisionSource)
	}

	if d, err = s.GetApprovalDetail(t.Context(), second); err != nil {
		t.Fatal(err)
	}
	if d.Governed == nil || len(d.Governed) != 0 {
		t.Errorf("governed = %#v, want an empty list", d.Governed)
	}
	if _, err = s.GetApprovalDetail(t.Context(), second+1000); err != ErrNotFound {
		t.Errorf("unknown id: err = %v, want ErrNotFound", err)
	}
}

// TestListApprovalsNarrows: project, entity_kind and entity_id each keep only
// their own rows, a pull request's project being its task's.
func TestListApprovalsNarrows(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	if err := s.CreateProject(t.Context(), "other", "Other", "OTH"); err != nil {
		t.Fatal(err)
	}
	doc := docForApproval(t, s, "narrowed", 404)
	otherTask := createTask(t, s, taskTestNow, TaskInput{
		ProjectID: "other", Title: "elsewhere", Body: "b", Priority: "medium",
		Kind: "feature", CreatedBy: "stig",
	})
	piece, err := createDeliverable(s, DeliverableInput{ProjectID: "other", Name: "Map of the wells", CreatedBy: "stig"})
	if err != nil {
		t.Fatal(err)
	}
	tx := mustBegin(t, s)
	if _, _, err := UpsertPR(tx, PullRequest{
		Repo: "acme/site", Number: 5, Title: "t", State: "open",
		HeadRef: otherTask.ID + "-fix", HeadSHA: "sha1", OpenedAt: taskTestNow,
	}, ""); err != nil {
		t.Fatal(err)
	}
	docID := openApprovalID(t, tx, "doc", DocEntityID(doc.ID), "1", "")
	prID := openApprovalID(t, tx, "pr", "acme/site#5", "sha1", "")
	taskID := openApprovalID(t, tx, "task", otherTask.ID, "1", "")
	pieceID := openApprovalID(t, tx, "deliverable", piece.ID, "v1", "")
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		p    model.ApprovalListParams
		want []int64
	}{
		{"everything", model.ApprovalListParams{}, []int64{docID, prID, taskID, pieceID}},
		{"project of a document", model.ApprovalListParams{Project: "horndb"}, []int64{docID}},
		{"project through a pull request's task", model.ApprovalListParams{Project: "other"}, []int64{prID, taskID, pieceID}},
		{"project and kind", model.ApprovalListParams{Project: "other", EntityKind: "task"}, []int64{taskID}},
		{"kind", model.ApprovalListParams{EntityKind: "pr"}, []int64{prID}},
		{"entity", model.ApprovalListParams{EntityID: DocEntityID(doc.ID)}, []int64{docID}},
		{"unknown project", model.ApprovalListParams{Project: "nope"}, nil},
	} {
		c.p.State = "awaiting"
		rows, err := s.ListApprovals(t.Context(), c.p)
		if err != nil {
			t.Fatal(err)
		}
		var got []int64
		for _, r := range rows {
			got = append(got, r.ID)
		}
		if len(got) != len(c.want) {
			t.Errorf("%s: ids = %v, want %v", c.name, got, c.want)
			continue
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("%s: ids = %v, want %v", c.name, got, c.want)
				break
			}
		}
	}
}

// TestGetApprovalDetailImpact: an impact review names what changed upstream
// apart from the revision the earlier approval was for, and lists that
// revision's own references.
func TestGetApprovalDetailImpact(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	if err := s.Tx(t.Context(), func(tx *sql.Tx) error {
		_, _, err := UpsertPR(tx, PullRequest{
			Repo: "acme/up", Number: 30, Title: "Rename the column", URL: "https://github.com/acme/up/pull/30",
			State: "open", HeadRef: "x", HeadSHA: "up-b", OpenedAt: taskTestNow,
		}, "")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	tx := mustBegin(t, s)
	id := impactFixture(t, tx, "acme/up#30", "acme/dep#30", "stig")
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	d, err := s.GetApprovalDetail(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	upstream := model.GovernedReference{Kind: "pr", ID: "acme/up#30", Ref: "acme/up#30", Revision: "up-b",
		Title: "Rename the column", URL: "https://github.com/acme/up/pull/30"}
	if d.ReviewedRevision != "dep-a" || d.Upstream == nil || *d.Upstream != upstream {
		t.Errorf("reviewed %q, upstream %+v; want dep-a and %+v", d.ReviewedRevision, d.Upstream, upstream)
	}
	upstream.Revision = "up-a"
	if len(d.Governed) != 1 || d.Governed[0] != upstream {
		t.Errorf("governed = %+v, want %+v", d.Governed, upstream)
	}
}
