//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// TestDoneCheckEndToEnd closes tasks by hand with the real lode binary in a
// real clone (WL-REQ-135). A project with a repo declares merge without anyone
// saying so, a task can declare something else, and every close goes through
// whatever the check finds. The lease ends with the close (WL-REQ-136).
func TestDoneCheckEndToEnd(t *testing.T) {
	ctx := context.Background()
	reg := prometheus.NewRegistry()
	handler, adminHandler, err := api.NewServer(store.OpenTestStore(t), api.Config{
		BootstrapToken: bootstrapToken, Metrics: reg,
	})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	srv := httptest.NewServer(handler)
	defer srv.Close()
	admin := cli.NewClient(cli.Config{ServerURL: srv.URL, Token: bootstrapToken})
	if _, _, err := admin.CreateProject(ctx, model.CreateProjectInput{ID: "demo", Name: "Demo", Key: "DEMO"}); err != nil {
		t.Fatalf("create project: %v", err)
	}
	if _, _, err := admin.AddRepo(ctx, "demo", repo, ""); err != nil {
		t.Fatalf("add repo: %v", err)
	}
	if _, _, err := admin.CreateActor(ctx, model.CreateActorInput{ID: "agent-1", Kind: "agent", DisplayName: "Agent One"}); err != nil {
		t.Fatalf("create actor: %v", err)
	}
	tok, _, err := admin.CreateToken(ctx, "agent-1", "e2e done check", nil)
	if err != nil {
		t.Fatalf("create token: %v", err)
	}
	agent := cli.NewClient(cli.Config{ServerURL: srv.URL, Token: tok.Token})
	dataset, _, err := agent.CreateDeliverable(ctx, "demo", model.CreateDeliverableInput{Name: "Dataset"})
	if err != nil {
		t.Fatalf("create deliverable: %v", err)
	}

	t.Setenv("LODE_SERVER", srv.URL)
	t.Setenv("LODE_TOKEN", tok.Token)
	t.Setenv("LODE_PROJECT", "")
	bin := filepath.Join(t.TempDir(), "lode")
	build := exec.Command("go", "build", "-trimpath", "-o", bin, "./cmd/lode")
	build.Dir = store.ModuleRootForTests()
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build lode: %v\n%s", err, out)
	}
	root := initE2ECloneOf(t, repo)
	lode := func(args ...string) (stdout, stderr string) {
		t.Helper()
		var out, errOut bytes.Buffer
		c := exec.Command(bin, args...)
		c.Dir, c.Stdout, c.Stderr = root, &out, &errOut
		if err := c.Run(); err != nil {
			t.Fatalf("lode %v: %v\n%s", args, err, errOut.String())
		}
		return out.String(), errOut.String()
	}

	land := func(branch string) {
		t.Helper()
		commitOnBranch(t, root, branch, branch+".txt", "work\n")
		e2eGit(t, root, "merge", "--no-ff", "-m", "Merge "+branch, branch)
	}
	// closeTask closes id by hand, checks the task and its lease ended, and returns
	// what the check said.
	closeTask := func(id string) string {
		t.Helper()
		_, stderr := lode("task", "set", "state", "merged", id)
		d, _, err := agent.GetTask(ctx, id)
		if err != nil {
			t.Fatalf("get %s: %v", id, err)
		}
		if d.State != "merged" || d.Lease != nil {
			t.Errorf("%s after the close = %q, lease %+v; want merged without a lease", id, d.State, d.Lease)
		}
		return stderr
	}
	landed, landedBranch := claimForMerge(t, ctx, agent, "Landed", "e2e-done-wt-1")
	if _, _, err := agent.SubmitTask(ctx, landed); err != nil {
		t.Fatalf("submit: %v", err)
	}
	if d, _, err := agent.GetTask(ctx, landed); err != nil || d.Lease == nil {
		t.Fatalf("lease in review = %+v, %v; want it kept", d.Lease, err)
	}
	land(landedBranch)
	// The close ends a token scoped to its task, and the merge is recorded all
	// the same.
	scoped, _, err := agent.MintTaskToken(ctx, landed, model.TaskTokenInput{})
	if err != nil {
		t.Fatalf("mint task token: %v", err)
	}
	t.Setenv("LODE_TOKEN", scoped.Token)
	if got := closeTask(landed); got != "" {
		t.Errorf("landed: stderr = %q, want none", got)
	}
	t.Setenv("LODE_TOKEN", tok.Token)

	open, openBranch := claimForMerge(t, ctx, agent, "Not landed", "e2e-done-wt-2")
	commitOnBranch(t, root, openBranch, "wip.txt", "wip\n")
	if got := closeTask(open); !strings.Contains(got, "no merge of "+openBranch+" was found on main") {
		t.Errorf("not landed: stderr = %q, want a warning naming the branch and main", got)
	}

	manual, _ := claimForMerge(t, ctx, agent, "By hand", "e2e-done-wt-3")
	lode("task", "edit", manual, "--deliverable", "manual")
	if got := closeTask(manual); got != "" {
		t.Errorf("manual: stderr = %q, want none", got)
	}

	data, _ := claimForMerge(t, ctx, agent, "Make the dataset", "e2e-done-wt-4")
	lode("task", "edit", data, "--deliverable", dataset.ID)
	if got := closeTask(data); !strings.Contains(got, dataset.ID+" (Dataset) is unreported") {
		t.Errorf("unreported deliverable: stderr = %q", got)
	}

	again, _ := claimForMerge(t, ctx, agent, "Publish the dataset", "e2e-done-wt-5")
	lode("task", "edit", again, "--deliverable", dataset.ID)
	if _, _, err := agent.ReportDeliverable(ctx, dataset.ID, model.ReportDeliverableInput{State: "published"}); err != nil {
		t.Fatalf("report deliverable: %v", err)
	}
	if got, want := closeTask(again), dataset.ID+" (Dataset): published (user-reported)\n"; got != want {
		t.Errorf("reported deliverable: stderr = %q, want %q", got, want)
	}

	// One merge was found, and it counts as a local merge report.
	rec := httptest.NewRecorder()
	adminHandler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if want := `worklode_local_merge_reports_total{result="advanced"} 1`; !strings.Contains(rec.Body.String(), want) {
		t.Errorf("/metrics misses %s", want)
	}
}
