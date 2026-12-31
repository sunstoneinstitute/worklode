package sim

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// backend is the real Worklode server of one night: its handlers over a
// Postgres database of its own, on the world's clock. Nothing listens on a
// port; a link carries each request into the handler.
type backend struct {
	w       *World
	st      *store.Store
	drop    func() error
	handler http.Handler
	clock   func() time.Time

	admin  *cli.Client
	person *cli.Client // starts and stops the unattended run, and makes every person_* fault
	agent  *cli.Client // whoever today's loop runs as
	// The tokens are for clients with a faulty network.
	agentToken, personToken string
	events                  int

	// untold keeps from the server what makes a task unfit for an agent.
	untold bool
	// unordered keeps from it what deploys after what, and deaf has GitHub tell
	// it nothing.
	unordered, deaf bool
	// onMerged breaks the first heartbeat that names a merge by hand (byhand.go).
	onMerged string

	// sawCall is told about every answered call a link carries, before a lost
	// reply is lost. night uses it to see claims.
	sawCall func(method, path string, status int, body []byte)
	// driver is the process that the server has let drive the run last, and
	// drivesFrom since when.
	driver     *process
	drivesFrom time.Time
	gate       *gateNight // nil in a project without the review gate
}

const (
	projectID     = "sim"
	projectKey    = "SIM"
	ownerToken    = "wl_00000000000000000000000000000000000a11ce"
	webhookSecret = "simulated"
	serverURL     = "http://worklode.sim"
)

func newBackend(w *World, opt Options) (*backend, error) {
	b := &backend{w: w, clock: w.Now, untold: opt.Mutant == NoEligibility, unordered: opt.Mutant == NoOrder, deaf: opt.NoWebhooks}
	w.deaf = opt.NoWebhooks
	st, drop, err := store.OpenScratchStore()
	if err != nil {
		return nil, err
	}
	b.st, b.drop = st, drop
	st.SetNowFunc(func() time.Time { return b.clock().UTC() })
	b.gate = newGate(w, b, opt.Mutant)
	w.gate = b.gate
	if err := b.boot(); err != nil {
		return nil, errors.Join(err, drop())
	}
	if err := b.setUp(); err != nil {
		return nil, errors.Join(err, drop())
	}
	return b, nil
}

// boot starts the server's process on the store.
func (b *backend) boot() (err error) {
	cfg := api.Config{BootstrapToken: ownerToken, GitHubWebhookSecret: webhookSecret}
	quiet := slog.Default()
	slog.SetDefault(slog.New(slog.DiscardHandler))
	defer slog.SetDefault(quiet)
	if b.gate != nil {
		b.gate.configure(&cfg)
	}
	b.handler, _, err = api.NewServer(b.st, cfg)
	return err
}

// client talks to the server as token's owner, over a network that never
// fails. Controllers get a faulty one from link.
func (b *backend) client(token string) *cli.Client {
	return cli.NewClientWithTransport(cli.Config{ServerURL: serverURL, Token: token}, &link{b: b})
}

// setUp gives the server the scenario's tasks, each made at its own time.
func (b *backend) setUp() error {
	ctx := context.Background()
	b.admin = b.client(ownerToken)
	setupAt := b.w.start.Add(-24 * time.Hour)
	b.clock = func() time.Time { return setupAt }
	defer func() { b.clock = b.w.Now }()

	if err := b.project(ctx, projectID, projectKey, repoName); err != nil {
		return err
	}
	if err := b.setUpElsewhere(ctx); err != nil {
		return err
	}
	var err error
	if b.person, b.personToken, err = b.actor(ctx, "colleague", "human"); err != nil {
		return err
	}
	if b.agent, b.agentToken, err = b.actor(ctx, "agent", "agent"); err != nil {
		return err
	}
	db := b.st.DBForTests()
	rallies := 0
	for i, t := range b.w.order {
		// Every task exists before the night, whatever the file says; the time
		// only orders them.
		setupAt = b.w.start.Add(time.Duration(i-len(b.w.order)) * time.Second)
		if t.CreatedAt.Before(b.w.start.Add(-time.Hour)) {
			setupAt = t.CreatedAt
		}
		title := t.Title
		if title == "" {
			title = "Task " + t.ID
		}
		project := projectID
		if t.Elsewhere != nil {
			project = elsewhereProject
		}
		if t.Kind == "rally" {
			// A project has one active rally at most, and a scenario may have
			// more. The others go elsewhere: they are nobody's work tonight.
			if rallies++; rallies > 1 {
				project = fmt.Sprintf("%s-rally-%d", projectID, rallies)
				if err := b.project(ctx, project, "R"+string(rune('A'+rallies)), ""); err != nil {
					return err
				}
			}
		}
		parent := ""
		if t.Parent != "" {
			parent = b.w.tasks[t.Parent].ref
		}
		made, _, err := b.admin.CreateTask(ctx, model.CreateTaskInput{
			Project: project, Title: model.Markdown(title), Body: "What to do.", Priority: t.Priority, Kind: t.Kind, Parent: parent,
		})
		if err != nil {
			return fmt.Errorf("create a %s: %w", t.Kind, err)
		}
		t.ref = made.ID
		b.w.byRef[made.ID] = t
		if b.untold {
			continue
		}
		if t.HumanOnly || t.NeedsDecomposition {
			if _, _, err := b.admin.EditTask(ctx, t.ref, model.EditTaskInput{HumanOnly: &t.HumanOnly, NeedsDecomposition: &t.NeedsDecomposition}); err != nil {
				return err
			}
		}
		if t.Assignee != "" {
			// Written straight to the row: assigning through the API needs a
			// project crew, which has nothing to do with the night.
			if _, err := db.Exec(`UPDATE tasks SET assignee = 'colleague' WHERE id = $1`, t.ref); err != nil {
				return err
			}
		}
		if t.Plan != "none" {
			if err := b.plan(ctx, t); err != nil {
				return err
			}
		}
	}
	for _, t := range b.w.order {
		if b.untold {
			break
		}
		for _, by := range t.BlockedBy {
			blocker := b.w.tasks[by]
			if blocker.Kind == "rally" {
				// The API takes no rally as a blocker, and a scenario may have one.
				if _, err := db.Exec(`INSERT INTO task_edges (from_task, to_task, type, created_at) VALUES ($1, $2, 'buildDependsOn', $3)`,
					t.ref, blocker.ref, setupAt); err != nil {
					return err
				}
				continue
			}
			if _, err := b.admin.Block(ctx, t.ref, blocker.ref, "buildDependsOn"); err != nil {
				return err
			}
		}
	}
	if err := b.orders(); err != nil {
		return err
	}
	return b.gate.setUp(ctx)
}

// project makes a project, with a repository when repo is not empty.
func (b *backend) project(ctx context.Context, id, key, repo string) error {
	_, _, err := b.admin.CreateProject(ctx, model.CreateProjectInput{ID: id, Name: id, Key: key})
	if err == nil && repo != "" {
		_, _, err = b.admin.AddRepo(ctx, id, repo, "")
	}
	return err
}

func (b *backend) actor(ctx context.Context, id, kind string) (c *cli.Client, token string, err error) {
	if _, _, err := b.admin.CreateActor(ctx, model.CreateActorInput{ID: id, Kind: kind, DisplayName: id}); err != nil {
		return nil, "", err
	}
	tok, _, err := b.admin.CreateToken(ctx, id, "simulated", nil)
	if err != nil {
		return nil, "", err
	}
	return b.client(tok.Token), tok.Token, nil
}

// plan gives a task a plan document in the state the scenario names. The task
// is tied to it in the row: minting it by accepting the plan could never leave
// the plan a draft.
func (b *backend) plan(ctx context.Context, t *taskTruth) error {
	doc, _, err := b.admin.CreateDoc(ctx, model.CreateDocInput{
		Project: projectID, Kind: "plan", Slug: "plan-for-" + t.ref,
		Body: model.Markdown("# Plan for " + t.ref + "\n\nWhat to do.\n"),
	})
	if err != nil {
		return fmt.Errorf("create a plan: %w", err)
	}
	db := b.st.DBForTests()
	if t.Plan == "accepted" {
		if _, err := db.Exec(`UPDATE docs SET status = 'accepted' WHERE id = $1`, doc.ID); err != nil {
			return err
		}
	}
	_, err = db.Exec(`UPDATE tasks SET plan_doc = $1, plan_task_key = 'only' WHERE id = $2`, doc.ID, t.ref)
	return err
}

// webhook delivers one GitHub event. GitHub's own delivery is not subject to
// the scenario's network faults.
func (b *backend) webhook(event string, payload any) {
	if b.deaf || b.gate.delivers(event, payload) {
		return
	}
	b.deliver(event, payload)
	b.gate.poke()
}

func (b *backend) deliver(event string, payload any) {
	body, err := json.Marshal(payload)
	if err != nil {
		panic(fmt.Sprintf("simulator: %v", err))
	}
	mac := hmac.New(sha256.New, []byte(webhookSecret))
	mac.Write(body)
	b.events++
	req := httptest.NewRequest(http.MethodPost, "/hooks/github", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	req.Header.Set("X-GitHub-Event", event)
	req.Header.Set("X-GitHub-Delivery", fmt.Sprintf("sim-%d", b.events))
	rec := httptest.NewRecorder()
	b.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		panic(fmt.Sprintf("simulator: the server refused a %s event: %d %s", event, rec.Code, rec.Body))
	}
}

// sweep does what the serving store's sweeper does every minute.
func (b *backend) sweep() {
	if _, err := b.st.ExpireLeases(context.Background(), b.w.now); err != nil {
		panic(fmt.Sprintf("simulator: %v", err))
	}
	if _, err := b.st.SweepRuns(context.Background(), b.w.now); err != nil {
		panic(fmt.Sprintf("simulator: %v", err))
	}
}

// expireLease ends a task's lease by force, whoever holds it: the lease runs
// out now and the sweeper takes it. The sweeper leaves a lease that an
// unattended run holds alone, so there its effect is written to the rows.
func (b *backend) expireLease(t *taskTruth) bool {
	ctx := context.Background()
	lease, err := b.st.ActiveLease(ctx, t.ref)
	if err != nil {
		return false
	}
	if _, err := b.st.DBForTests().Exec(`UPDATE leases SET expires_at = $1 WHERE id = $2`,
		b.w.now.Add(-time.Second), lease.ID); err != nil {
		panic(fmt.Sprintf("simulator: %v", err))
	}
	if n, err := b.st.ExpireLeases(ctx, b.w.now); err != nil {
		panic(fmt.Sprintf("simulator: %v", err))
	} else if n > 0 {
		return true
	}
	if _, err := b.st.DBForTests().Exec(
		`WITH ended AS (UPDATE leases SET released_at = $1 WHERE id = $2 RETURNING task_id)
		 UPDATE tasks SET state = 'ready' FROM ended WHERE id = ended.task_id AND state = 'in_progress'`,
		b.w.now, lease.ID); err != nil {
		panic(fmt.Sprintf("simulator: %v", err))
	}
	return true
}

// personClaims tries to claim a task for a person on their own machine.
func (b *backend) personClaims(t *taskTruth) bool {
	_, _, err := b.person.ClaimTask(context.Background(), t.ref, "colleague-laptop:/src/"+t.ref, 24*time.Hour)
	if err != nil {
		b.w.logf("a person cannot claim %s: %v", t.ID, err)
	}
	return err == nil
}

func (b *backend) close() error {
	b.gate.close()
	return b.drop()
}

// errNetwork is what a call sees while the network fails, and errNoReply what
// it sees when its effect happened and the answer never came.
var (
	errNetwork = errors.New("dial tcp: connect: connection refused")
	errNoReply = errors.New("read tcp: connection reset by peer")
)

// link is one process's connection to the server.
type link struct {
	b *backend
	// proc is the controller process the calls come from. nil is a person or
	// the simulator itself, whose calls never fail.
	proc *process
}

func (l *link) RoundTrip(req *http.Request) (*http.Response, error) {
	w := l.b.w
	if l.proc != nil {
		l.proc.check()
		if w.down("worklode") {
			return nil, errNetwork
		}
	}
	if err := req.Context().Err(); err != nil {
		return nil, err
	}
	broken := ""
	if l.proc != nil && l.b.onMerged != "" && req.Body != nil {
		sent, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		req.Body = io.NopCloser(bytes.NewReader(sent))
		if namesMerged(req.URL.Path, sent) {
			broken, l.b.onMerged = l.b.onMerged, ""
			w.logf("the first beat that names a merge by hand: %s", broken)
		}
	}
	if broken == "dies" {
		w.ctl.kill(minutes(5), false)
		l.proc.check()
	}
	in := req.Clone(req.Context())
	in.RequestURI = req.URL.RequestURI()
	in.RemoteAddr = "192.0.2.1:1234"
	if in.Body == nil {
		in.Body = http.NoBody
	}
	rec := httptest.NewRecorder()
	l.b.handler.ServeHTTP(rec, in)
	resp := rec.Result()
	resp.Request = req
	body := rec.Body.Bytes()
	if l.proc != nil && l.b.gate != nil && l.b.gate.mutant == NoAnsweredAt {
		body = answeredAt.ReplaceAll(body, nil)
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	l.b.gate.poke()
	if l.proc == nil {
		return resp, nil
	}
	if l.b.sawCall != nil {
		l.b.sawCall(req.Method, req.URL.Path, resp.StatusCode, body)
	}
	if l.b.driver != l.proc && req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/runner") && resp.StatusCode/100 == 2 {
		l.b.driver, l.b.drivesFrom = l.proc, w.now
	}
	l.proc.acted = l.proc.acted || req.Method == http.MethodPost && !strings.HasSuffix(req.URL.Path, "/runner")
	l.proc.check() // the call may have been the last thing it did
	if broken == "lost" {
		return nil, errNoReply
	}
	if req.Method == http.MethodPatch && strings.Contains(req.URL.Path, "/attempts/") && w.hub.breaksAt(thenServer) {
		return nil, errNoReply
	}
	l.proc.check()
	if req.Method != http.MethodGet && w.losesReply("worklode") {
		return nil, errNoReply
	}
	return resp, nil
}

// process is one controller process. When it is killed, the call it is in
// never returns: the call panics with processDied, and playing recovers it.
type process struct {
	name string
	dead bool
	// acted is set by every call that changes something outside the process,
	// so that whoever plays it knows there may be more to do at once.
	acted bool
}

type processDied struct{ p *process }

// check stops a dead process at its next call to anything outside itself.
func (p *process) check() {
	if p.dead {
		panic(processDied{p})
	}
}

// play runs fn as the process, until it returns or the process dies.
func (p *process) play(fn func()) {
	defer func() {
		if r := recover(); r != nil {
			if died, ok := r.(processDied); ok && died.p == p {
				return
			}
			panic(r)
		}
	}()
	if !p.dead {
		fn()
	}
}
