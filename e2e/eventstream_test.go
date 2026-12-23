//go:build e2e

package e2e

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// TestEventStreamVisibility proves the event stream (WL-REQ-1917) on the
// intake project: a user token receives task events and its own private idea,
// never another author's private idea (WL-RULE-1918), while an admin token
// receives all of them; the project and task filters narrow by attribution
// (WL-REQ-1916); and a ninth open stream for one actor is refused with 429.
//
// A private idea is attributed to no project, so the project-filtered stream
// carries neither idea, and the idea checks run on unfiltered streams.
func TestEventStreamVisibility(t *testing.T) {
	ctx := context.Background()
	st := store.OpenTestStore(t)
	boot := func(intake string) *httptest.Server {
		t.Helper()
		h, _, err := api.NewServer(st, api.Config{BootstrapToken: bootstrapToken, IntakeProject: intake})
		if err != nil {
			t.Fatalf("new server (intake %q): %v", intake, err)
		}
		srv := httptest.NewServer(h)
		t.Cleanup(srv.Close)
		return srv
	}
	// The intake project must exist before a server boots with it set.
	bare := cli.NewClient(cli.Config{ServerURL: boot("").URL, Token: bootstrapToken})
	if _, _, err := bare.CreateProject(ctx, model.CreateProjectInput{ID: "intake", Name: "Intake", Key: "INT"}); err != nil {
		t.Fatalf("create project: %v", err)
	}
	srv := boot("intake")
	admin := cli.NewClient(cli.Config{ServerURL: srv.URL, Token: bootstrapToken})
	user := func(id string) (*cli.Client, string) {
		t.Helper()
		if _, _, err := admin.CreateActor(ctx, model.CreateActorInput{ID: id, Kind: "human", DisplayName: id}); err != nil {
			t.Fatalf("create actor %s: %v", id, err)
		}
		tok, _, err := admin.CreateToken(ctx, id, "e2e stream", nil)
		if err != nil {
			t.Fatalf("create token %s: %v", id, err)
		}
		return cli.NewClient(cli.Config{ServerURL: srv.URL, Token: tok.Token}), tok.Token
	}
	alice, _ := user("alice")
	bob, bobToken := user("bob")

	newTask := func(title string) model.Task {
		t.Helper()
		tk, _, err := admin.CreateTask(ctx, model.CreateTaskInput{Project: "intake", Title: model.Markdown(title), Kind: "feature", Priority: "medium"})
		if err != nil {
			t.Fatalf("create task %q: %v", title, err)
		}
		return tk
	}
	newIdea := func(c *cli.Client, title string) model.Idea {
		t.Helper()
		i, _, err := c.CreateIdea(ctx, model.CreateIdeaInput{Title: model.Markdown(title), Type: "general"})
		if err != nil {
			t.Fatalf("create idea %q: %v", title, err)
		}
		return i
	}
	streamCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	// Every stream starts at the same cursor, so the order streams open in
	// and events land in does not matter. The opening task gives the log a
	// head to start from: a zero cursor would mean "start at the head".
	newTask("opening task")
	after := logHead(t, ctx, admin)
	follow := func(c *cli.Client, p model.EventStreamParams) <-chan model.EventStreamFrame {
		p.After = after
		ch := make(chan model.EventStreamFrame)
		go func() {
			defer close(ch)
			err := c.StreamEvents(streamCtx, p, func(f model.EventStreamFrame) error {
				select {
				case ch <- f:
					return nil
				case <-streamCtx.Done():
					return streamCtx.Err()
				}
			})
			if streamCtx.Err() == nil {
				t.Errorf("stream %+v: %v", p, err)
			}
		}()
		return ch
	}

	t1 := newTask("first task")
	aliceIdea := newIdea(alice, "alice's private idea")
	bobIdea := newIdea(bob, "bob's private idea")
	// t2 is the last event: a stream that has received it has passed every
	// event above, so what it has not received by then it never will.
	t2 := newTask("last task")

	// seen reads ch through t2's creation and returns the entities it was
	// about, as "kind:id".
	seen := func(name string, ch <-chan model.EventStreamFrame) map[string]bool {
		t.Helper()
		got := map[string]bool{}
		for {
			select {
			case f, ok := <-ch:
				if !ok {
					t.Fatalf("%s: stream ended before %s's creation; got %v", name, t2.ID, got)
				}
				a := f.Attribution
				got[a.Kind+":"+a.ID] = true
				if a.Kind == model.EventEntityTask && a.ID == t2.ID {
					if a.Project != "intake" || a.State == "" {
						t.Errorf("%s: attribution = %+v, want project intake and a task state", name, a)
					}
					return got
				}
			case <-streamCtx.Done():
				t.Fatalf("%s: %s's creation never arrived; got %v", name, t2.ID, got)
			}
		}
	}
	task1, task2 := "task:"+t1.ID, "task:"+t2.ID
	mine, theirs := "idea:"+aliceIdea.ID, "idea:"+bobIdea.ID

	for _, c := range []struct {
		name      string
		client    *cli.Client
		params    model.EventStreamParams
		want, not []string
	}{
		{"user, project", alice, model.EventStreamParams{Project: "intake"}, []string{task1}, []string{mine, theirs}},
		{"user", alice, model.EventStreamParams{}, []string{task1, mine}, []string{theirs}},
		{"admin", admin, model.EventStreamParams{}, []string{task1, mine, theirs}, nil},
		{"user, task", alice, model.EventStreamParams{Task: t2.ID}, nil, []string{task1, mine, theirs}},
		{"admin, task", admin, model.EventStreamParams{Task: t2.ID}, nil, []string{task1, mine, theirs}},
	} {
		got := seen(c.name, follow(c.client, c.params))
		for _, k := range c.want {
			if !got[k] {
				t.Errorf("%s stream: missing %s; got %v", c.name, k, got)
			}
		}
		for _, k := range c.not {
			if got[k] {
				t.Errorf("%s stream: received %s; got %v", c.name, k, got)
			}
		}
		if c.params.Task != "" && len(got) != 1 {
			t.Errorf("%s stream: got %v, want only %s", c.name, got, task2)
		}
	}

	// The limit: eight open streams per actor, a ninth is 429.
	open := func() *http.Response {
		t.Helper()
		req, err := http.NewRequestWithContext(streamCtx, http.MethodGet, srv.URL+"/api/v1/events/stream", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+bobToken)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("open stream: %v", err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		return resp
	}
	var held []*http.Response
	for i := range 8 {
		resp := open()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("stream %d status = %d, want 200", i+1, resp.StatusCode)
		}
		held = append(held, resp)
	}
	if resp := open(); resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("ninth stream status = %d, want 429", resp.StatusCode)
	}
	// Closing a stream frees its slot.
	held[0].Body.Close()
	for deadline := time.Now().Add(10 * time.Second); ; {
		resp := open()
		if resp.StatusCode == http.StatusOK {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("stream after closing one status = %d, want 200", resp.StatusCode)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// logHead returns the id of the newest event the bounded log returns, once
// it returns any. A head held back by the commit horizon only makes a stream
// replay more.
func logHead(t *testing.T, ctx context.Context, c *cli.Client) int64 {
	t.Helper()
	head := pollEventListE2E(t, ctx, c, model.EventListParams{}, 1)
	for {
		last := head[len(head)-1].ID
		resp, _, err := c.ListEvents(ctx, model.EventListParams{After: last})
		if err != nil {
			t.Fatalf("ListEvents: %v", err)
		}
		if len(resp.Events) == 0 {
			return last
		}
		head = resp.Events
	}
}
