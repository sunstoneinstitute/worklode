package sim

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/rates"
	"github.com/sunstoneinstitute/worklode/internal/runner"
	"github.com/sunstoneinstitute/worklode/internal/runner/meter"
)

// machine is the computer a runner works on: its disk, the sandboxes on it and
// the meter. Disk and sandboxes outlive the runner's process. The meter is the
// real one, in the runner's process, and goes with it: until another runner
// serves the same sockets, an agent's calls reach nobody.
type machine struct {
	w        *World
	dir      string
	boxes    map[int64]*box // by agent id, until Remove
	provider *httptest.Server
	meter    *meter.Meter // nil while no runner runs here
	// allowed is what each agent's calls may come to, as the meter has it.
	allowed  map[int64]int64
	seenCall map[int64]time.Time
	mutant   Mutant
}

// box is one sandbox.
type box struct {
	spec  runner.Spec
	base  string // the commit it started from
	agent *Agent
	away  time.Time // since when its model calls have had no answer
}

const (
	// microModel costs a micro-dollar for a token it writes, so the simulated
	// provider can charge any amount to the micro.
	microModel  = "simulated"
	providerKey = "simulated-provider-key"
	// worstCase is the most a minute's calls could cost, as a multiple of what
	// they do cost. The real meter holds the price of a call's longest possible
	// answer, which nothing in a scenario tells.
	worstCase = 1.5
	// agentPatience is how long an agent waits for a model that does not
	// answer before its process ends (docker/worker/worker.sh).
	agentPatience = 30 * time.Minute
	// ahead is what an agent may spend before the server knows of it.
	ahead = 2_000_000
)

func newMachine(w *World, dir string, mutant Mutant) (*machine, error) {
	m := &machine{w: w, dir: dir, boxes: map[int64]*box{}, seenCall: map[int64]time.Time{}, mutant: mutant}
	if err := os.MkdirAll(filepath.Join(dir, "meter"), 0o700); err != nil {
		return nil, err
	}
	m.provider = httptest.NewServer(http.HandlerFunc(provide))
	return m, nil
}

func (m *machine) close() {
	m.unplug()
	m.provider.Close()
}

// provide is the model provider: it charges what the request asks it to.
func provide(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Messages []struct{ Content string }
	}
	body, err := io.ReadAll(r.Body)
	if err == nil {
		err = json.Unmarshal(body, &in)
	}
	if err != nil || len(in.Messages) != 1 {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	cost, err := strconv.ParseInt(in.Messages[0].Content, 10, 64)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"id":"msg_1","type":"message","role":"assistant","model":%q,"content":[],"stop_reason":"end_turn","usage":{"input_tokens":0,"output_tokens":%d}}`,
		microModel, cost)
}

// plug starts the meter for a runner's process.
func (m *machine) plug() error {
	price := meter.Price{Model: microModel, Speed: rates.Standard, Rates: rates.Rates{Output: 1_000_000}}
	mt, err := meter.New(meter.Config{
		Dir: filepath.Join(m.dir, "meter"), Sockets: filepath.Join(m.dir, "s"),
		ProviderURL: m.provider.URL, ProviderKey: providerKey, Prices: meter.PriceList{price}, AheadMicros: ahead,
		Proxy: func(*http.Request) (*url.URL, error) {
			if m.w.down("model") {
				return nil, errNetwork
			}
			return nil, nil //nolint:nilnil // no proxy, no error: what this hook means by it
		},
	})
	if err != nil {
		return err
	}
	m.meter, m.allowed = mt, map[int64]int64{}
	return nil
}

// unplug is the end of the runner's process, as far as the meter goes.
func (m *machine) unplug() {
	if m.meter != nil {
		m.meter.Shutdown() //nolint:errcheck // its journal is on disk already
		m.meter = nil
	}
}

// charge is one minute of an agent's calls to the model.
func (m *machine) charge(b *box, amount int64) verdict {
	v := m.call(b, amount)
	switch {
	case v != away:
		b.away = time.Time{}
	case b.away.IsZero():
		b.away = m.w.now
	case m.w.now.Sub(b.away) >= agentPatience:
		m.w.logf("agent %d has waited for the model for long enough", b.agent.id)
		return refused
	}
	return v
}

func (m *machine) call(b *box, amount int64) verdict {
	if m.mutant == NoReservation {
		if m.meter == nil || m.w.down("model") {
			return away
		}
		m.seenCall[b.spec.Agent.ID] = m.w.now
		return paid
	}
	if m.meter == nil {
		return away
	}
	// The meter makes a call wait until the server knows of it, and the world's
	// clock stands still meanwhile. So such a call comes again a minute later.
	id, most := b.spec.Agent.ID, int64(float64(amount)*worstCase)+1
	if would := m.meter.Usage(id).SpentMicros + most; would > m.allowed[id] && would <= b.spec.Agent.ReservedMicros {
		return away
	}
	body := fmt.Sprintf(`{"model":%q,"max_tokens":%d,"inference_geo":"global","messages":[{"role":"user","content":"%d"}]}`,
		microModel, most, amount)
	req, err := http.NewRequest(http.MethodPost, "http://meter/v1/messages", bytes.NewReader([]byte(body)))
	if err != nil {
		panic(fmt.Sprintf("simulator: %v", err))
	}
	req.Header.Set("Authorization", "Bearer "+b.spec.Env[envMeterKey])
	socket := filepath.Join(m.meter.SocketDir(b.spec.Agent.ID), meter.SocketName)
	transport := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	resp, err := transport.RoundTrip(req)
	if err != nil {
		return away
	}
	defer resp.Body.Close()
	said, _ := io.ReadAll(resp.Body)
	if resp.StatusCode == http.StatusOK {
		m.seenCall[b.spec.Agent.ID] = m.w.now
		return paid
	}
	if resp.Header.Get("X-Should-Retry") == "true" || resp.StatusCode >= 500 {
		return away
	}
	m.w.logf("the meter refuses agent %d: %s", b.agent.id, bytes.TrimSpace(said))
	return refused
}

// envMeterKey is where the agent finds its key for the meter.
const envMeterKey = "ANTHROPIC_AUTH_TOKEN"

// meterPort is the meter as one runner process sees it, on the world's clock.
type meterPort struct {
	m    *machine
	proc *process
}

var _ runner.Meter = meterPort{}

func (p meterPort) Open(agent, reserved int64) (string, error) {
	p.proc.check()
	key, err := p.m.meter.Open(agent, reserved)
	if p.m.allowed[agent] == 0 {
		p.m.allowed[agent] = max(ahead, p.m.meter.Usage(agent).SpentMicros)
	}
	return key, err
}

func (p meterPort) Usage(agent int64) runner.Usage {
	p.proc.check()
	return p.onWorldTime(agent, p.m.meter.Usage(agent))
}

func (p meterPort) Close(agent int64) (runner.Usage, error) {
	p.proc.check()
	p.proc.acted = true
	u, err := p.m.meter.Close(agent)
	return p.onWorldTime(agent, u), err
}

func (p meterPort) Allow(agent, ceiling int64) {
	p.proc.check()
	p.m.meter.Allow(agent, ceiling)
	p.m.allowed[agent] = max(p.m.allowed[agent], ceiling)
}

func (p meterPort) onWorldTime(agent int64, u runner.Usage) runner.Usage {
	u.LastCallAt = p.m.seenCall[agent]
	if b := p.m.boxes[agent]; p.m.mutant == NoReservation && b != nil {
		u.SpentMicros, u.ConfirmedMicros, u.OutOfMoney = 0, 0, false
		if !b.agent.alive {
			u.SpentMicros = b.agent.spent // the bill comes when it is over
		}
	}
	return u
}

func (p meterPort) Pause()  { p.m.meter.Pause() }
func (p meterPort) Resume() { p.m.meter.Resume() }

// launcherPort starts the world's agents where the real launcher starts
// containers.
type launcherPort struct {
	m    *machine
	proc *process
}

var _ runner.Launcher = launcherPort{}

func (p launcherPort) Start(_ context.Context, spec runner.Spec) error {
	p.proc.check()
	m, w := p.m, p.m.w
	if m.boxes[spec.Agent.ID] != nil {
		return nil
	}
	t := w.byRef[spec.Task]
	if t == nil {
		return fmt.Errorf("no task %s", spec.Task)
	}
	on, err := w.hub.git(spec.Workspace, "agent", "symbolic-ref", "--short", "HEAD")
	if err != nil || on != spec.Branch {
		return fmt.Errorf("the workspace is on %q, not on %s: %w", on, spec.Branch, err)
	}
	b := &box{spec: spec, base: w.hub.must(spec.Workspace, "agent", "rev-parse", "HEAD")}
	b.agent = &Agent{task: t, purpose: spec.Agent.Purpose, prompt: spec.Prompt, dir: spec.Workspace, charge: func(amount int64) verdict { return m.charge(b, amount) }}
	m.boxes[spec.Agent.ID] = b
	p.proc.acted = true
	w.startAgent(b.agent)
	p.proc.check()
	return nil
}

func (p launcherPort) List(_ context.Context, run int64) ([]runner.Status, error) {
	p.proc.check()
	var out []runner.Status
	for id, b := range p.m.boxes {
		if b.spec.RunID != run {
			continue
		}
		a := b.agent
		s := runner.Status{AgentID: id, Alive: a.alive, StartedAt: a.startedAt, EndedAt: a.endedAt, ActiveAt: a.activeAt}
		if a.calledAt.After(s.ActiveAt) {
			s.ActiveAt = a.calledAt // every answer of the model is a line in the agent's log
		}
		switch {
		case a.alive:
		case a.state == agentDone:
			s.Result = &runner.Result{Outcome: model.AgentDone, Title: a.task.Title, Body: "What was asked for."}
		default:
			s.ExitCode = 137
		}
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b runner.Status) int { return int(a.AgentID - b.AgentID) })
	return out, nil
}

func (p launcherPort) Kill(_ context.Context, agent int64) error {
	p.proc.check()
	if b := p.m.boxes[agent]; b != nil {
		p.proc.acted = true
		b.agent.end(agentDead)
	}
	return nil
}

// Export does what docker/worker/export.sh does with a workspace like the ones
// here: the branch, and a commit of what is not committed. The script takes ten
// times as long, for cases an agent of this world never makes.
// TestExportIsTheScripts holds the two together.
func (p launcherPort) Export(_ context.Context, agent int64, out io.Writer) error {
	p.proc.check()
	b := p.m.boxes[agent]
	if b == nil {
		return errors.New("no such sandbox")
	}
	if p.m.mutant == NoExport && b.agent.state != agentDone {
		return p.m.exportNothing(b, out)
	}
	return p.m.export(b, out)
}

func (m *machine) export(b *box, out io.Writer) error {
	h := m.w.hub
	dir, err := os.MkdirTemp(m.dir, "export-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	ours := filepath.Join(dir, "ours.git")
	if _, err := h.git(b.spec.Workspace, "agent", "clone", "-q", "--bare", "--shared", ".", ours); err != nil {
		return err
	}
	// The index of the clone, so the workspace's own is not touched.
	index := filepath.Join(dir, "index")
	in := func(args ...string) (string, error) {
		return h.git(b.spec.Workspace, "agent", append([]string{"--git-dir=" + ours, "--work-tree=" + b.spec.Workspace, "-c", "core.bare=false"}, args...)...)
	}
	h.index = index
	defer func() { h.index = "" }()
	head := "refs/heads/" + b.spec.Branch
	if _, err := in("read-tree", head); err != nil {
		return err
	}
	if _, err := in("add", "-A", "--", "."); err != nil {
		return err
	}
	tree, err := in("write-tree")
	if err != nil {
		return err
	}
	was, err := in("rev-parse", head+"^{tree}")
	if err != nil {
		return err
	}
	refs := []string{head}
	if tree != was {
		sha, err := in("commit-tree", tree, "-p", head, "-m", "Uncommitted work of an unattended agent")
		if err != nil {
			return err
		}
		if _, err := in("update-ref", runner.SnapshotRef, sha); err != nil {
			return err
		}
		refs = append(refs, runner.SnapshotRef)
	}
	return m.bundle(in, b, refs, dir, out)
}

func (m *machine) bundle(in func(...string) (string, error), b *box, refs []string, dir string, out io.Writer) error {
	file := filepath.Join(dir, "bundle")
	args := append([]string{"bundle", "create", "-q", file}, refs...)
	if _, err := in("rev-parse", "--verify", "-q", b.base+"^"); err == nil {
		args = append(args, "--not", b.base+"^@")
	}
	if _, err := in(args...); err != nil {
		return err
	}
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(out, f)
	return err
}

// exportNothing is the mutant that settles a dead agent without its work.
func (m *machine) exportNothing(b *box, out io.Writer) error {
	dir, err := os.MkdirTemp(m.dir, "export-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	h := m.w.hub
	ours := filepath.Join(dir, "ours.git")
	if _, err := h.git(b.spec.Workspace, "agent", "clone", "-q", "--bare", "--shared", ".", ours); err != nil {
		return err
	}
	in := func(args ...string) (string, error) { return h.git(ours, "agent", args...) }
	if _, err := in("update-ref", "refs/heads/"+b.spec.Branch, b.base); err != nil {
		return err
	}
	return m.bundle(in, b, []string{"refs/heads/" + b.spec.Branch}, dir, out)
}

func (p launcherPort) Remove(_ context.Context, agent int64) error {
	p.proc.check()
	b := p.m.boxes[agent]
	if b == nil {
		return nil
	}
	if b.agent.alive {
		return fmt.Errorf("agent %d is still running", agent)
	}
	p.proc.acted = true
	delete(p.m.boxes, agent)
	return os.RemoveAll(b.spec.Workspace)
}
