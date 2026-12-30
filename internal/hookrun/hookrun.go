// Package hookrun implements the logic behind `lode hook <event>`: the editor
// and git lifecycle hooks that keep a Worklode lease alive around a coding
// session without ever failing the event that triggered them.
//
// Two rules govern every handler:
//
//   - Worklode's own action is GUARDED. Unless the working directory resolves
//     to a Worklode worktree (worktree.Root → Layout.TaskID), the handler
//     does nothing.
//   - Worklode NEVER fails the event. Every backbone call runs under a short
//     timeout and any error (no config, network, 4xx/5xx) is downgraded to a
//     stderr warning; the hook still exits 0. The non-zero exits are the
//     child's own exit code when daisy-chaining (see Run) and the commit-msg
//     citation check, which refuses by design (WL-REQ-1722).
package hookrun

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/harness"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/secrets"
	"github.com/sunstoneinstitute/worklode/internal/skillstore"
	"github.com/sunstoneinstitute/worklode/internal/worktree"
)

// backboneTimeout bounds every backbone call so a slow/unreachable server can
// never stall an editor or git event.
const backboneTimeout = 2 * time.Second

// archiveTimeout bounds one skill archive fetch. Deliberately larger than
// backboneTimeout: archives are bulk payloads, not JSON round trips, and a
// truncated fetch degrades the feature silently (pinned content still
// inlines from the brief; only supporting files and matched dirs vanish).
// A var, not a const — see skillsBudget's note on why, and its note on
// t.Parallel().
var archiveTimeout = 10 * time.Second

// skillsBudget bounds the ENTIRE skill-fetch loop — every pin plus every
// match, however many the brief carries. Without an overall cap, a brief
// with several matches against a hanging endpoint would cost one
// archiveTimeout per skill, serialized; session-start is exactly when an
// agent is waiting to start work. A var, not a const, so tests can shrink
// it (and archiveTimeout/skillFetchConcurrency) instead of waiting out the
// real budget against a deliberately hanging fixture; this package must not
// adopt t.Parallel() while any test relies on that pattern (mirrors
// internal/skillstore's maxExtracted/maxEntries).
var skillsBudget = 10 * time.Second

// skillFetchConcurrency bounds how many archive fetches run at once.
// skillstore.Ensure is safe for concurrent callers (tmp-dir + rename with a
// race-loser fallback, and swapSymlink is tmp+rename too), so only the
// paths map built up here needs its own lock.
var skillFetchConcurrency = 4

// leaseRenewWindow is how close to expiry a still-held lease must be for
// session-start to proactively renew it.
const leaseRenewWindow = 30 * time.Minute

// heartbeatDebounce is the minimum gap between two agent-session heartbeats
// reported from one worktree. Stop fires per assistant turn, which in a fast
// conversation is several times a minute; the backbone does not need that.
const heartbeatDebounce = time.Minute

// Payload is the subset of a hook's stdin JSON that Worklode reads. Claude
// Code sends cwd/session_id/hook_event_name/tool_input; a git pre-commit hook
// sends no stdin at all, so every field is optional.
//
// A harness also sends transcript_path, and Worklode deliberately does not
// read it: token accounting is Edge Agent telemetry's, not this hook's (see
// reportSession).
type Payload struct {
	Cwd           string          `json:"cwd"`
	SessionID     string          `json:"session_id"`
	HookEventName string          `json:"hook_event_name"`
	ToolInput     json.RawMessage `json:"tool_input"`
}

// Options configures a single Run. Stdin/Stdout/Stderr are injected so the
// package is testable; NewClient and Now default to the real config-backed
// client and time.Now when nil.
type Options struct {
	Event string
	// Args is the triggering event's own positional arguments — git's, for
	// the hooks that take any. commit-msg's $1 is the message file.
	Args []string
	// Harness names the harness whose payload shape is on stdin (empty ⇒
	// claude-code, the default for every binding installed before this field
	// existed). Used to normalize the payload before dispatch and as the
	// agent name's fallback; see normalizePayload and agentName.
	Harness string
	Next    []string // downstream command + argv after --next; nil ⇒ no chain
	Stdin   io.Reader
	Stdout  io.Writer
	Stderr  io.Writer

	NewClient func() (*cli.Client, error)
	Now       func() time.Time
}

func (o Options) client() (*cli.Client, error) {
	if o.NewClient != nil {
		return o.NewClient()
	}
	return defaultClient()
}

func (o Options) now() time.Time {
	if o.Now != nil {
		return o.Now()
	}
	return time.Now()
}

// layoutFor resolves the worktree layout for dir — the payload cwd (the same
// directory resolveDir picks), never the process cwd. WL-REQ-269: a hook
// running inside a worktree resolves the base directory from its OWN cwd,
// because .worklode/config.toml is repo content checked out into every
// worktree; resolving from os.Getwd() (as cli.LoadConfig does) can silently
// pick up the wrong repo's config when the two diverge.
//
// This deliberately does not call cli.LoadConfig: LoadConfig's keychain
// token lookup costs ~9ms of subprocess time (go-keyring -> `security
// find-generic-password`), and this runs ahead of the ParseDir guard on
// every hook event — including heartbeat, which fires per assistant turn.
// cli.WorktreeDirFrom reads only the repo-local config file (plus one env
// var); no keychain, no token, no network.
//
// Resolved once per Run(), not per handler or per ParseDir call. A malformed
// worktree_dir (NewLayout rejects it, e.g. an absolute path) degrades to the
// default layout with a warning rather than erroring out — a hook must never
// fail an event.
func layoutFor(opts Options, dir string) worktree.Layout {
	l, err := worktree.NewLayout(cli.WorktreeDirFrom(dir))
	if err != nil {
		warn(opts, "resolve worktree layout: %v (using %s)", err, worktree.DefaultBase)
		l, _ = worktree.NewLayout("")
	}
	return l
}

// leasedWorktree is the uniform guard for the handlers that act on the
// worktree they are running in: the enclosing git worktree root, and the task
// it carries. ok=false ⇒ NOP. root is still returned when only the task id is
// missing, for the one caller (session start) that has something to say about
// a repo that is not a task worktree.
func leasedWorktree(l worktree.Layout, dir string) (root, taskID string, ok bool) {
	root, ok = worktree.Root(dir)
	if !ok {
		return "", "", false // not in a git repo
	}
	taskID, ok = l.TaskID(root)
	if !ok {
		return root, "", false // in a repo, but not a task worktree
	}
	return root, taskID, true
}

// clientAndIdentity is the shared prologue of every handler that talks to the
// backbone about a worktree's lease: the client, and the lease identity of
// path. ok=false means the failure has already been warned about, so the
// caller just returns.
func clientAndIdentity(opts Options, path string) (*cli.Client, string, bool) {
	c, err := opts.client()
	if err != nil {
		warn(opts, "load config: %v", err)
		return nil, "", false
	}
	identity, err := worktree.Identity(path)
	if err != nil {
		warn(opts, "resolve worktree identity: %v", err)
		return nil, "", false
	}
	return c, identity, true
}

// fetchBrief reads taskID's brief under the standard backbone timeout.
func fetchBrief(ctx context.Context, c *cli.Client, taskID string) (model.Brief, error) {
	bctx, cancel := context.WithTimeout(ctx, backboneTimeout)
	defer cancel()
	b, _, err := c.Brief(bctx, taskID)
	return b, err
}

// abandoned reports whether the worktree at dir is free to adopt: no live
// lease on the task, and no live coding session in the directory.
func abandoned(brief model.Brief, dir string, now time.Time) bool {
	leaseGone := brief.Lease == nil || brief.Lease.ExpiresAt.Before(now)
	return leaseGone && !sessionMarkerFresh(dir)
}

// defaultClient builds the backbone client from the on-disk config plus the
// LODE_SERVER/LODE_TOKEN overrides.
func defaultClient() (*cli.Client, error) {
	cfg, err := cli.LoadConfig()
	if err != nil {
		return nil, err
	}
	if cfg.ServerURL == "" {
		return nil, errors.New(`server URL not set (LODE_SERVER or ~/.config/worklode/config.toml)`)
	}
	return cli.NewClient(cfg), nil
}

// Event is one accepted `lode hook <event>`.
type Event struct {
	Name    string
	Summary string // one line, present tense: what the handler does
}

// events is the accepted <event> set, in lifecycle order, and the source of
// truth for `lode hook --list` and the command's own help. dispatch below must
// name exactly these — TestEventsAreDispatched holds the two together. The one
// exception is otel-headers: Run answers it directly, before dispatch, since
// it is a credential helper rather than a lifecycle notification (see
// handleOTelHeaders).
var events = []Event{
	{"session-start", "Renew the lease, open the agent session, inject the brief."},
	{"subagent-start", "Inject the instruction to cite rules by ref into a subagent."},
	{"heartbeat", "Report the session as still alive (at most once a minute)."},
	{"session-end", "Close the agent session on this worktree's lease."},
	{"pre-commit", "Push the lease TTL out on commit; never blocks the commit."},
	{"commit-msg", "Refuse a message citing a spec section or failing the spec gate; stamp the Worklode-Task trailer in a task worktree."},
	{"post-merge", "Report a merge that landed on the default branch in this clone."},
	{"post-commit", "Same, for the squash and conflict-resolution merges post-merge never sees."},
	{"worktree-create", "Auto-resume the task's lease when its worktree is created."},
	{"worktree-remove", "Release the task's lease when its worktree is removed."},
	{"worktree-enter", "Open an agent session against the worktree just entered."},
	{"worktree-exit", "Close the agent session on the worktree just left."},
	{"otel-headers", "Print the bearer token header for Claude Code's OTel log exporter."},
}

// Events returns the accepted hook events in lifecycle order.
func Events() []Event { return slices.Clone(events) }

// EventNames returns just the names, in the same order.
func EventNames() []string {
	names := make([]string, 0, len(events))
	for _, e := range events {
		names = append(names, e.Name)
	}
	return names
}

// Run executes one hook invocation and returns the process exit code. It reads
// and buffers the entire payload from opts.Stdin, dispatches Worklode's own
// (guarded, never-failing) action for the event, and — regardless of whether
// that action did anything — runs the --next downstream command if present,
// replaying the original payload on its stdin and propagating its exit code.
// Without --next it returns 0, except when commit-msg refuses a message that
// cites a spec section (WL-REQ-1791) or fails the local gate check
// (WL-REQ-1549): then it returns 1 and runs no --next.
//
// otel-headers is answered before any of that, without reading opts.Stdin at
// all: it is a credential helper Claude Code invokes for its own purposes,
// carrying no payload, and --next composition is meaningless for it. Reading
// stdin anyway would risk blocking forever on an inherited or unclosed pipe —
// every OTel export batch leaving a hung lode-hook process behind.
func Run(ctx context.Context, opts Options) int {
	if opts.Event == "otel-headers" {
		handleOTelHeaders(opts)
		return 0
	}

	raw, _ := io.ReadAll(opts.Stdin) // tolerate read errors / empty stdin

	payload := normalizePayload(opts.Harness, raw)
	dir := resolveDir(payload)
	l := layoutFor(opts, dir)
	if opts.Event == "commit-msg" && refuseCommitMsg(ctx, opts, dir) {
		return 1
	}
	dispatch(ctx, opts, payload, dir, l)

	if len(opts.Next) > 0 {
		return runNext(opts, raw)
	}
	return 0
}

// resolveDir picks the working directory: the payload's cwd, else the
// process's actual working directory, else $PWD.
//
// Process cwd outranks $PWD for hooks with no payload cwd (git's own hooks,
// which send none): git runs a hook with its cwd set to the repository it
// acted on, but $PWD is a shell-maintained env var no subprocess updates, so
// `git -C /other/repo merge` leaves $PWD naming the invoking shell's own
// directory while the hook process's real cwd is /other/repo. Trusting $PWD
// there resolves the wrong repository (WL-68). $PWD is kept only as a
// last-resort fallback for the rare case os.Getwd() itself fails (e.g. the
// cwd was removed out from under the process).
func resolveDir(p Payload) string {
	if p.Cwd != "" {
		return p.Cwd
	}
	if wd, err := os.Getwd(); err == nil {
		return wd
	}
	return os.Getenv("PWD")
}

func dispatch(ctx context.Context, opts Options, p Payload, dir string, l worktree.Layout) {
	switch opts.Event {
	case "session-start":
		handleSessionStart(ctx, opts, p, dir, l)
	case "subagent-start":
		emitContext(opts, "SubagentStart", citeRulesContext)
	case "session-end":
		handleSessionEnd(ctx, opts, p, dir, l)
	case "pre-commit":
		handlePreCommit(ctx, opts, dir, l)
	case "commit-msg":
		// No backbone call and no context: the task id is already on disk, and
		// a commit must not wait on the network to get its trailer.
		handleCommitMsg(opts, dir, l)
	case "post-merge", "post-commit":
		// No worktree lookup: these run in the main clone, where there is no
		// lease to find. The guard is per-handler (HEAD must be the default
		// branch), so nothing global relaxes.
		handleLocalMerge(ctx, opts, dir)
	case "worktree-create":
		handleWorktreeCreate(ctx, opts, p, dir, l)
	case "worktree-remove":
		handleWorktreeRemove(ctx, opts, p, dir, l)
	case "heartbeat":
		handleHeartbeat(ctx, opts, p, dir, l)
	case "worktree-enter":
		handleWorktreeEnter(ctx, opts, p, dir, l)
	case "worktree-exit":
		handleWorktreeExit(ctx, opts, p, dir, l)
	default:
		warn(opts, "unknown hook event %q", opts.Event)
	}
}

// runNext spawns the downstream hook, feeding it the original payload bytes on
// stdin and wiring its stdout/stderr through, then returns its exit code. A
// failure to even start the child is a warning and exit 1 (this is the
// downstream chain, not a Worklode action, so a non-zero code is legitimate).
func runNext(opts Options, raw []byte) int {
	cmd := exec.Command(opts.Next[0], opts.Next[1:]...) //nolint:gosec // caller-supplied downstream hook
	cmd.Stdin = bytes.NewReader(raw)
	cmd.Stdout = opts.Stdout
	cmd.Stderr = opts.Stderr
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return exitErr.ExitCode()
		}
		warn(opts, "run --next %v: %v", opts.Next, err)
		return 1
	}
	return 0
}

// agentName is the agent recorded on agent_sessions rows: LODE_AGENT
// overrides, then the --harness id, then claude-code (the default for every
// binding installed before the flag existed).
//
// LODE_AGENT is hand-set, so it can name a harness the backbone has no id
// for — a typo, or one worklode does not know yet. Sending it verbatim gets
// the whole session report rejected (store.TouchAgentSession checks the same
// vocabulary the agent_sessions.agent CHECK constraint holds) and, because
// every backbone failure here is downgraded to a warning so the user's tool
// call still succeeds, the session would just vanish. Folding it onto "other"
// keeps the session, and the warning says which id was not recognised. A
// --harness id needs no such fold: it names an adapter worklode ships, and
// every adapter id is in the vocabulary.
func (o Options) agentName() string {
	a := os.Getenv("LODE_AGENT")
	if a == "" {
		if o.Harness != "" {
			return o.Harness
		}
		return "claude-code"
	}
	if norm := model.NormalizeAgent(a); norm != a {
		warn(o, "LODE_AGENT=%q is not a known agent, recording the session as %q instead (known: %s)",
			a, norm, strings.Join(model.KnownAgents, ", "))
		return norm
	}
	return a
}

// reportSession reports an agent session on taskID and stamps the marker's
// heartbeat time. Like every hookrun backbone call it is bounded and
// downgrades failure to a warning.
//
// Lifecycle only. This hook once also parsed the agent's transcript and
// posted the session's running token total; Edge Agent telemetry is the live
// source of those numbers now, and it reports replacement totals to the same
// backbone endpoint.
//
// A touch can come back with EndedAt set: the lease closed between this
// call's ActiveLease check and its write, so the store left the session
// closed instead of reopening it (see TouchAgentSession's doc comment). That
// is not a heartbeat — stamping the marker here would suppress the next
// real one for up to heartbeatDebounce, so the marker is only stamped when
// the returned session is actually open.
func reportSession(ctx context.Context, opts Options, c *cli.Client, taskID, root, sessionID string) {
	if sessionID == "" {
		return
	}
	if taskID == "" {
		// No task of our own (main checkout, or an unleased worktree): there
		// is no agent_sessions row to touch. Stamp the marker directly so the
		// debounce window still advances.
		if err := recordHeartbeat(root, opts.now()); err != nil {
			warn(opts, "record heartbeat: %v", err)
		}
		return
	}
	sctx, cancel := context.WithTimeout(ctx, backboneTimeout)
	sess, _, err := c.TouchAgentSession(sctx, taskID, opts.agentName(), "", sessionID, nil)
	cancel()
	if err != nil {
		warn(opts, "report agent session on %s: %v", taskID, err)
		return
	}
	if sess.EndedAt == nil {
		if err := recordHeartbeat(root, opts.now()); err != nil {
			warn(opts, "record heartbeat: %v", err)
		}
	}
}

// endSession closes the agent session on taskID. Mirrors reportSession's
// shape — bounded, downgrades failure to a warning, lifecycle only — so the
// two halves of a session's lifecycle (touch/end) enforce the same
// timeout-and-warn contract in exactly one place each.
//
// taskID == "" (main checkout, or an unleased worktree) means no
// agent_sessions row was ever opened here, so there is nothing to close.
func endSession(ctx context.Context, opts Options, taskID, sessionID string) {
	if sessionID == "" || taskID == "" {
		return
	}
	c, err := opts.client()
	if err != nil {
		warn(opts, "load config: %v", err)
		return
	}
	ectx, cancel := context.WithTimeout(ctx, backboneTimeout)
	defer cancel()
	if err := c.EndAgentSession(ectx, taskID, model.EndAgentSessionInput{
		Agent: opts.agentName(), SessionID: sessionID,
	}); err != nil {
		warn(opts, "end agent session on %s: %v", taskID, err)
	}
}

// closeSession ends the session recorded against root's lease and drops its
// marker — the shared tail of session-end and worktree-exit. The session id
// comes from the payload, falling back to the marker for a caller that got no
// stdin.
func closeSession(ctx context.Context, opts Options, p Payload, taskID, root string) {
	sessionID := p.SessionID
	if sessionID == "" {
		sessionID, _ = markerSessionID(root)
	}
	endSession(ctx, opts, taskID, sessionID)
	if err := removeSessionMarker(root); err != nil {
		warn(opts, "remove session marker: %v", err)
	}
}

// purgeSecrets removes a task's materialized secrets when its worktree goes
// away — materialized lifetime equals worktree lifetime (WL-SPEC-74). Local
// only, so it runs BEFORE any backbone call and regardless of their outcome.
//
// Bound to worktree removal, not to a session leaving. A session that exits a
// worktree (WL-REQ-291: `ExitWorktree`, one session working several tasks in
// sequence) still holds that task's lease and can come back, and WL-REQ-71 purges
// on exit only for a lease that is *gone*. Purging on every exit would cost a
// fresh consent and a fresh Touch ID on return — impossible in the
// non-interactive session that is the common case.
func purgeSecrets(opts Options, taskID string) {
	names, err := secrets.PurgeTask(taskID)
	if err != nil {
		warn(opts, "purge secrets for %s: %v", taskID, err)
		return
	}
	if len(names) > 0 {
		warn(opts, "purged secrets for %s: %s", taskID, strings.Join(names, ", "))
	}
}

// --- event handlers ---------------------------------------------------------

func handleSessionStart(ctx context.Context, opts Options, p Payload, dir string, l worktree.Layout) {
	// The citation instruction goes into every checkout's context, whatever
	// else fails (WL-REQ-1791).
	hint := joinContext(citeRulesContext, refLinkHint(opts, dir))
	root, taskID, ok := leasedWorktree(l, dir)
	if !ok {
		if root != "" {
			emitSessionContext(opts, joinContext(hint, offerScan(ctx, opts, root, l)))
			return
		}
		emitSessionContext(opts, hint)
		return
	}
	c, identity, ok := clientAndIdentity(opts, root)
	if !ok {
		emitSessionContext(opts, hint)
		return
	}
	brief, err := fetchBrief(ctx, c, taskID)
	if err != nil {
		warn(opts, "fetch brief for %s: %v", taskID, err)
		emitSessionContext(opts, hint)
		return
	}

	ensureLease(ctx, opts, c, taskID, identity, brief.Lease)

	if err := writeSessionMarker(root, p.SessionID, opts.now()); err != nil {
		warn(opts, "write session marker: %v", err)
	}
	reportSession(ctx, opts, c, taskID, root, p.SessionID)

	skillPaths := ensureSkills(ctx, opts, c, brief, root)
	emitSessionContext(opts, joinContext(hint, compactBrief(brief, skillPaths)))
}

// joinContext joins the session-context sections that have something to say,
// blank-line separated.
func joinContext(sections ...string) string {
	kept := make([]string, 0, len(sections))
	for _, s := range sections {
		if s != "" {
			kept = append(kept, s)
		}
	}
	return strings.Join(kept, "\n\n")
}

// refLinkHint asks the agent to print Worklode ids as links to the instance,
// so a reader can click a task, document or rule ref straight through to the
// cockpit. Empty — so nothing is emitted — unless this terminal is one known
// to render OSC 8, a server URL is configured, and the checkout has not turned
// ref_links off, and the harness is not Claude Code with the lode-pane plugin
// enabled, whose pane draws the links itself (WL-REQ-1944).
//
// It asks for a markdown link, not the escape sequence. An agent's reply is
// text handed to the harness's renderer, not a byte stream it controls, so
// asking it for `\x1b]8;;…` got the four characters and a terminal full of
// raw escapes (WL-854). The renderer is the only party that can emit the
// bytes, and it does so from a markdown link.
func refLinkHint(opts Options, dir string) string {
	if !cli.TerminalHyperlinks() || !cli.RefLinksFrom(dir) {
		return ""
	}
	if (opts.Harness == "" || opts.Harness == "claude-code") &&
		harness.ClaudePluginEnabled(dir, "lode-pane") {
		return ""
	}
	server := cli.ServerURLFrom(dir)
	if server == "" {
		return ""
	}
	return fmt.Sprintf("This terminal renders OSC 8 hyperlinks. In what you print to the "+
		"terminal — never in files, commit messages or code — write every Worklode task "+
		"id (WL-7), document ref (WL-SPEC-4) and rule ref (WL-REQ-12, WL-RULE-12) as a markdown link "+
		"to %s/<id>, "+
		"e.g. [WL-7](%s/WL-7).", server, server)
}

// emitSessionContext writes the brief to stdout in the shape the harness
// actually consumes at session start (WL-287):
//
//   - Claude Code (and the empty default) reads the documented
//     hookSpecificOutput.additionalContext envelope.
//   - Codex reads the same envelope, byte for byte: its
//     session-start.command.output schema declares
//     hookSpecificOutput.{hookEventName,additionalContext} exactly as Claude
//     Code's does, and WL-303 verified end to end against codex-cli 0.147.0
//     that the string reaches the model (WL-REQ-278).
//   - Amp gets plain text: the generated plugin captures the hook's stdout
//     and returns it as the thread's first-turn context message.
//   - Copilot gets nothing: its documented envelope is a *different* shape
//     (flat additionalContext, no hookSpecificOutput wrapper) and no
//     installed CLI existed to verify it against, so shipping one would be
//     the unverified envelope WL-REQ-278 forbids.
//
// Codex rejects unknown keys and drops the context outright when stdout
// looks like JSON but fails its schema, so the envelope must stay exactly
// these two fields — see WL-REQ-278 before adding a third.
func emitSessionContext(opts Options, text string) {
	emitContext(opts, "SessionStart", text)
}

// emitContext is emitSessionContext for any event whose output carries
// additionalContext: event is the hookEventName the envelope names.
func emitContext(opts Options, event, text string) {
	if text == "" {
		return
	}
	switch opts.Harness {
	case "amp":
		fmt.Fprintln(opts.Stdout, text)
	case "copilot":
		// No verified consumer; see above.
	default:
		emitAdditionalContext(opts.Stdout, event, text)
	}
}

// ensureSkills lazily fetches brief-referenced skill archives into the local
// content-addressed store, bounded-parallel and bounded overall by
// skillsBudget: however many skills a brief carries, this can never cost
// more than one budget's worth of dead air at session start. Each fetched
// skill is also linked into root's .agents/skills (WL-REQ-276), and the
// worktree's info/exclude gets one ".agents/" line if any link was made.
// Failures are warnings: the pinned content is already inline in the brief,
// and recommended skills degrade to an install hint. Returns name -> local
// path for the ones that are present.
func ensureSkills(ctx context.Context, opts Options, c *cli.Client, b model.Brief, root string) map[string]string {
	dirs, err := skillstore.DefaultDirs()
	if err != nil {
		warn(opts, "skill store: %v", err)
		return nil
	}

	sctx, cancel := context.WithTimeout(ctx, skillsBudget)
	defer cancel()

	var mu sync.Mutex
	paths := map[string]string{}
	var linked []string // set under mu; ensureExcluded runs once, after g.Wait(), never inside this closure
	g, gctx := errgroup.WithContext(sctx)
	g.SetLimit(skillFetchConcurrency)

	ensure := func(name, hash string) {
		if hash == "" {
			return
		}
		g.Go(func() error {
			actx, cancel := context.WithTimeout(gctx, archiveTimeout)
			defer cancel()
			p, err := skillstore.Ensure(dirs, name, hash, func() ([]byte, error) {
				return c.SkillArchive(actx, name, hash)
			})
			// mu also guards opts.Stderr (warn's writer, a *bytes.Buffer in
			// tests, is not safe for concurrent use) and linkWorktreeSkill's
			// filesystem work below — up to skillFetchConcurrency fetches
			// can land here at once, so keep all three inside the lock
			// rather than "optimizing" its scope.
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				warn(opts, "skill %s: %v (run: lode skill install %s)", name, err, name)
				return nil // one skill's failure must never abort the others
			}
			paths[name] = p
			if linkWorktreeSkill(opts, root, name, p) {
				linked = append(linked, name)
			}
			return nil
		})
	}
	for _, p := range b.Skills.Pinned {
		ensure(p.Name, p.Hash)
	}
	for _, m := range b.Skills.Matches {
		ensure(m.Name, m.Hash)
	}
	_ = g.Wait() // every branch above returns nil; errors are warned in place
	if len(linked) > 0 {
		ensureExcluded(opts, root, linked...)
	}
	return paths
}

// linkWorktreeSkill links <root>/.agents/skills/<name> to the store version
// dir, so any harness opened in this worktree reads exactly the skills its
// brief named — a sandbox needs no lode install (WL-REQ-276). Failures
// are warnings; the brief's inline content still stands. Returns whether a
// new link was made, so the caller can gate the single info/exclude append
// on it.
func linkWorktreeSkill(opts Options, root, name, versionDir string) bool {
	dir := filepath.Join(root, ".agents", "skills")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		warn(opts, "worktree skill link %s: %v", name, err)
		return false
	}
	link := filepath.Join(dir, name)
	if cur, err := os.Readlink(link); err == nil && cur == versionDir {
		return false
	}
	// Only remove what is actually ours: a symlink at this exact path. A
	// plain file or directory here was not created by linkWorktreeSkill
	// (Worklode never deletes or repoints a path it did not create — spec
	// WL-REQ-280 row 4), so leave it alone and warn instead of clobbering it.
	if info, err := os.Lstat(link); err == nil {
		if info.Mode()&os.ModeSymlink == 0 {
			warn(opts, "worktree skill link %s: %s exists and is not a symlink; leaving it alone", name, link)
			return false
		}
		if err := os.Remove(link); err != nil {
			warn(opts, "worktree skill link %s: %v", name, err)
			return false
		}
	}
	if err := os.Symlink(versionDir, link); err != nil {
		warn(opts, "worktree skill link %s: %v", name, err)
		return false
	}
	return true
}

// ensureExcluded appends ".agents/" to the repo's info/exclude once — never
// .gitignore: the links are machine-local (WL-REQ-276). Where .agents/skills
// is itself a link into another directory of the repo, the skills' links land
// there, out of that pattern's reach, so each of them gets a line of its own.
// Called once after every skill fetch has finished, never from inside
// ensureSkills's per-skill closure, so concurrent appends are impossible by
// construction.
func ensureExcluded(opts Options, root string, linked ...string) {
	p, err := worktree.ExcludeFile(root)
	if err != nil {
		warn(opts, "git exclude: %v", err)
		return
	}
	data, _ := os.ReadFile(p)
	have := map[string]bool{}
	for _, line := range strings.Split(string(data), "\n") {
		have[strings.TrimSpace(line)] = true
	}
	want := []string{".agents/"}
	if dir := skillLinkDir(root); dir != "" {
		for _, name := range linked {
			want = append(want, "/"+path.Join(dir, name))
		}
	}
	want = slices.DeleteFunc(want, func(line string) bool { return have[line] })
	if len(want) == 0 {
		return
	}
	f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		warn(opts, "git exclude: %v", err)
		return
	}
	defer f.Close()
	// A hand-edited file with no trailing newline would otherwise get
	// ".agents/" merged onto the end of its last pattern.
	if len(data) > 0 && data[len(data)-1] != '\n' {
		fmt.Fprintln(f)
	}
	fmt.Fprintln(f, strings.Join(want, "\n"))
}

// skillLinkDir is the directory of the repo that root's .agents/skills leads
// to, relative to root and with slashes. Empty when that is .agents/skills
// itself, or a place outside root that git does not look at.
func skillLinkDir(root string) string {
	top, err := filepath.EvalSymlinks(root)
	if err != nil {
		return ""
	}
	dir, err := filepath.EvalSymlinks(filepath.Join(root, ".agents", "skills"))
	if err != nil {
		return ""
	}
	rel, err := filepath.Rel(top, dir)
	if err != nil || !filepath.IsLocal(rel) || rel == filepath.Join(".agents", "skills") {
		return ""
	}
	return filepath.ToSlash(rel)
}

// ensureLease keeps this worktree's lease healthy at session start: renew a
// still-held lease that is within the renew window, and otherwise re-acquire
// (renew if still nominally ours, re-claim if the sweeper took it). A lease
// held elsewhere, or any backbone error, is a warning only.
func ensureLease(ctx context.Context, opts Options, c *cli.Client, taskID, identity string, lease *model.Lease) {
	now := opts.now()
	if lease != nil && lease.Worktree == identity && lease.ExpiresAt.After(now) {
		if lease.ExpiresAt.Sub(now) >= leaseRenewWindow {
			return // still ours with plenty of headroom
		}
		lctx, cancel := context.WithTimeout(ctx, backboneTimeout)
		defer cancel()
		if _, _, err := c.RenewLease(lctx, taskID, 0); err != nil {
			warn(opts, "renew lease on %s: %v", taskID, err)
		}
		return
	}
	lctx, cancel := context.WithTimeout(ctx, backboneTimeout)
	defer cancel()
	if err := cli.ReacquireOrRenew(lctx, c, taskID, identity, lease); err != nil {
		warn(opts, "re-acquire lease on %s: %v", taskID, err)
	}
}

// offerScan runs at session start OUTSIDE a worktree: it reads the configured
// worktree base directory under the repo root and, for up to five entries that
// parse as Worklode worktrees, flags any whose lease is expired/absent and
// whose session marker is stale/absent as adoptable. No claim, no model call.
// Returns the lines to offer, empty when there is nothing to adopt.
//
// One flat ReadDir, not a walk: the layout puts every worktree exactly one
// level below the base (WL-REQ-269), so there is nothing deeper to find.
func offerScan(ctx context.Context, opts Options, repoRoot string, l worktree.Layout) string {
	base := filepath.Join(repoRoot, filepath.FromSlash(l.Base()))
	entries, err := os.ReadDir(base)
	if err != nil {
		return "" // no base dir ⇒ nothing to offer
	}

	c, err := opts.client()
	if err != nil {
		warn(opts, "load config: %v", err)
		return ""
	}

	now := opts.now()
	var lines []string
	scanned := 0
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		// Cap before resolving the id, not after: TaskID shells out to git
		// for every candidate, so a repo with many worktrees would otherwise
		// pay a subprocess per directory to use at most five of them.
		if scanned >= 5 {
			break
		}
		scanned++

		wtDir := filepath.Join(base, e.Name())
		taskID, ok := l.TaskID(wtDir)
		if !ok {
			continue
		}

		brief, briefErr := fetchBrief(ctx, c, taskID)
		if briefErr != nil {
			continue // best-effort per worktree
		}

		if abandoned(brief, wtDir, now) {
			shown := filepath.ToSlash(filepath.Join(l.Base(), e.Name()))
			lines = append(lines, fmt.Sprintf(
				"Worklode worktree %s (%s: %s) is abandoned — `/lode:resume %s` to adopt it.",
				shown, taskID, brief.Task.Title, shown))
		}
	}

	return strings.Join(lines, "\n")
}

func handleSessionEnd(ctx context.Context, opts Options, p Payload, dir string, l worktree.Layout) {
	root, taskID, _ := leasedWorktree(l, dir)
	if root == "" {
		return
	}
	closeSession(ctx, opts, p, taskID, root)
}

// handlePreCommit keeps this worktree's lease alive across a long working
// session: every commit pushes the TTL out.
//
// It reads the brief first so it can tell the two cases apart. Committing in a
// worktree that holds no lease of ours is ordinary — the lease was swept, or
// released, or the task was already delivered (delivery does not close leases;
// only release, abandon, reopen and the expiry sweep do) — and there is
// nothing to renew and nothing to warn about. Re-claiming here is deliberately
// not done: a git hook must not silently take a claim, and a claim on an
// already-delivered task would fail anyway. Session start and worktree create
// own re-acquisition (ensureLease).
//
// The session report is gated on the same answer: an agent session hangs off
// the active lease, so with no lease of ours it would 404 for exactly the same
// benign reason. Nothing here can block a commit.
func handlePreCommit(ctx context.Context, opts Options, dir string, l worktree.Layout) {
	root, taskID, ok := leasedWorktree(l, dir)
	if !ok {
		return
	}
	c, identity, ok := clientAndIdentity(opts, root)
	if !ok {
		return
	}
	brief, err := fetchBrief(ctx, c, taskID)
	if err != nil {
		warn(opts, "fetch brief for %s: %v (commit not blocked)", taskID, err)
		return
	}
	if brief.Lease == nil || brief.Lease.Worktree != identity {
		return // no lease of ours: benign, and not ours to take
	}

	rctx, cancel := context.WithTimeout(ctx, backboneTimeout)
	defer cancel()
	if _, _, err := c.RenewLease(rctx, taskID, 0); err != nil {
		// Any failure must never block a commit.
		warn(opts, "renew lease on %s: %v (commit not blocked)", taskID, err)
	}

	if heartbeatDue(root, opts.now()) {
		sessionID, _ := markerSessionID(root)
		reportSession(ctx, opts, c, taskID, root, sessionID)
	}
}

func handleWorktreeCreate(ctx context.Context, opts Options, p Payload, dir string, l worktree.Layout) {
	created := payloadPath(p, dir)
	taskID, ok := l.TaskID(created)
	if !ok {
		return // not under the worktree base dir (or unknown path) ⇒ NOP
	}
	c, identity, ok := clientAndIdentity(opts, created)
	if !ok {
		return
	}
	brief, err := fetchBrief(ctx, c, taskID)
	if err != nil {
		warn(opts, "fetch brief for %s: %v", taskID, err)
		return
	}
	if abandoned(brief, created, opts.now()) {
		rctx, cancel := context.WithTimeout(ctx, backboneTimeout)
		defer cancel()
		if err := cli.ReacquireOrRenew(rctx, c, taskID, identity, brief.Lease); err != nil {
			warn(opts, "auto-resume %s: %v", taskID, err)
		}
	}
}

func handleWorktreeRemove(ctx context.Context, opts Options, p Payload, dir string, l worktree.Layout) {
	removed := payloadPath(p, dir)
	taskID, ok := l.TaskID(removed)
	if !ok {
		return
	}
	purgeSecrets(opts, taskID)
	c, err := opts.client()
	if err != nil {
		warn(opts, "load config: %v", err)
		return
	}
	rctx, cancel := context.WithTimeout(ctx, backboneTimeout)
	defer cancel()
	if _, err := c.ReleaseLease(rctx, taskID); err != nil {
		warn(opts, "release lease on %s: %v", taskID, err)
	}
}

// handleHeartbeat reports that this worktree's session is still alive. Bound
// to Stop, StopFailure, SubagentStop and Notification: between them they cover
// a session that finishes a turn, dies on an API error, spends a long turn in
// subagents, or sits blocked on a human. Debounced against the marker so a
// fast conversation does not flood the backbone.
//
// The marker is the authority for both the session id and the debounce
// window, and this handler keeps it that way: a missing marker is self-healed
// (a worktree that lost its marker would otherwise go silent forever), and a
// marker recording a different session id than the payload (e.g. after a
// /clear) is brought up to date rather than left stale for the next
// marker-only caller (pre-commit). Either case reports immediately — a
// debounce window that was never actually started for this id is not one to
// wait out.
func handleHeartbeat(ctx context.Context, opts Options, p Payload, dir string, l worktree.Layout) {
	root, taskID, _ := leasedWorktree(l, dir)
	if root == "" {
		return // not inside a git worktree at all ⇒ nothing to report, nowhere to debounce
	}

	m, hasMarker := readSessionMarker(root)
	sessionID := p.SessionID
	if sessionID == "" {
		sessionID = m.SessionID
	}
	if sessionID == "" {
		return // no marker and no payload id ⇒ nothing to report
	}

	if !hasMarker || (p.SessionID != "" && p.SessionID != m.SessionID) {
		if err := writeSessionMarker(root, sessionID, opts.now()); err != nil {
			warn(opts, "write session marker: %v", err)
		}
	} else if !heartbeatDue(root, opts.now()) {
		return
	}

	c, err := opts.client()
	if err != nil {
		warn(opts, "load config: %v", err)
		return
	}
	reportSession(ctx, opts, c, taskID, root, sessionID)
}

// handleWorktreeEnter reports the session against the lease of the worktree it
// just moved into. One session can work several tasks in sequence; each gets
// its own row, keyed by (lease, agent, session id). It writes the marker here
// too — symmetric with handleSessionStart — because the session is now live
// in THIS worktree: without a marker, heartbeats here would debounce off
// forever (no marker ⇒ nothing due) and sessionMarkerFresh would read this
// worktree as abandoned while it is actively being worked.
func handleWorktreeEnter(ctx context.Context, opts Options, p Payload, dir string, l worktree.Layout) {
	root, taskID, _ := leasedWorktree(l, payloadPath(p, dir))
	if root == "" {
		return
	}
	c, err := opts.client()
	if err != nil {
		warn(opts, "load config: %v", err)
		return
	}
	// An empty session id would make a marker that only confuses
	// markerSessionID/heartbeatDue (both treat "" as "no session"), so only
	// write one when there is a real id to write.
	if p.SessionID != "" {
		if err := writeSessionMarker(root, p.SessionID, opts.now()); err != nil {
			warn(opts, "write session marker: %v", err)
		}
	}
	reportSession(ctx, opts, c, taskID, root, p.SessionID)
}

// handleWorktreeExit closes the session's row on the worktree it is leaving
// and removes its marker — symmetric with handleSessionEnd.
//
// Alone among the worktree hooks it requires an explicit tool_input path and
// never falls back to the payload cwd (dir is unused, kept for dispatch
// symmetry): by the time a PostToolUse fires, cwd is the worktree being
// returned TO, so the fallback would end the wrong session. A session that
// leaves without an explicit exit still ages out — last_seen_at stops
// advancing, and the lease close ends the row for good.
func handleWorktreeExit(ctx context.Context, opts Options, p Payload, dir string, l worktree.Layout) {
	exited := pathFromToolInput(p.ToolInput)
	if exited == "" {
		return
	}
	// root is the worktree being LEFT, so its turns are the ones that bill
	// against this lease.
	root, taskID, ok := leasedWorktree(l, exited)
	if !ok {
		return
	}
	closeSession(ctx, opts, p, taskID, root)
}

// payloadPath returns the created/removed worktree path from the payload's
// tool_input, falling back to the resolved cwd (dir). The exact tool_input
// field name is not contractually fixed, so pathFromToolInput searches
// defensively; ParseDir then decides whether the result is under the
// worktree base dir.
func payloadPath(p Payload, dir string) string {
	if path := pathFromToolInput(p.ToolInput); path != "" {
		return path
	}
	return dir
}

// pathFromToolInput extracts a filesystem path from a tool_input object,
// checking the likely key names first and then any key containing "path".
func pathFromToolInput(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return ""
	}
	for _, k := range []string{"path", "worktree_path", "created_path", "removed_path", "dir", "directory", "target", "destination"} {
		if v, ok := m[k].(string); ok && v != "" {
			return v
		}
	}
	for k, v := range m {
		if s, ok := v.(string); ok && s != "" && strings.Contains(strings.ToLower(k), "path") {
			return s
		}
	}
	return ""
}

// --- Claude Code output -----------------------------------------------------

// emitAdditionalContext writes an additionalContext object for event to
// stdout — the documented way a session-start or subagent-start hook injects
// context.
func emitAdditionalContext(w io.Writer, event, text string) {
	out := map[string]any{
		"hookSpecificOutput": map[string]any{
			"hookEventName":     event,
			"additionalContext": text,
		},
	}
	b, err := json.Marshal(out)
	if err != nil {
		return
	}
	fmt.Fprintln(w, string(b))
}

// blockerIDs joins the blockers' task ids, each once: a brief has one entry per
// edge.
func blockerIDs(blockers []model.BriefBlocker) string {
	names := make([]string, 0, len(blockers))
	for _, blk := range blockers {
		if !slices.Contains(names, blk.ID) {
			names = append(names, blk.ID)
		}
	}
	return strings.Join(names, ", ")
}

// compactBrief renders a brief as a few lines of plain text suitable for
// injecting as session context. skillPaths is name -> local dir for skills
// ensureSkills managed to fetch; a skill missing from it either had no hash
// (pinned) or failed to fetch (falls back to an install hint).
func compactBrief(b model.Brief, skillPaths map[string]string) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "%s: %s [%s, %s]", b.Task.ID, b.Task.Title, b.Task.State, b.Task.Priority)
	if b.Branch != "" {
		fmt.Fprintf(&sb, "\nbranch: %s", b.Branch)
	}
	if len(b.Task.Secrets) > 0 {
		fmt.Fprintf(&sb, "\nsecrets: %s (use `lode secret exec`)", strings.Join(b.Task.Secrets, ", "))
	}
	if body := strings.TrimSpace(b.Body); body != "" {
		if i := strings.IndexByte(body, '\n'); i >= 0 {
			body = body[:i]
		}
		fmt.Fprintf(&sb, "\n%s", body)
	}
	if len(b.OpenBlockers) > 0 {
		fmt.Fprintf(&sb, "\nopen blockers: %s", blockerIDs(b.OpenBlockers))
	}
	if len(b.MergeHeldBy) > 0 {
		fmt.Fprintf(&sb, "\nmerge held by: %s", blockerIDs(b.MergeHeldBy))
	}
	if len(b.BlockingPlans) > 0 {
		refs := make([]string, 0, len(b.BlockingPlans))
		for _, p := range b.BlockingPlans {
			refs = append(refs, cmp.Or(p.Ref, p.Slug))
		}
		fmt.Fprintf(&sb, "\nblocking plans: %s", strings.Join(refs, ", "))
	}
	if len(b.Skills.Pinned)+len(b.Skills.Matches) > 0 {
		fmt.Fprintf(&sb, "\n## Skills\n")
		var inlined int     // running total of bytes inlined so far, across ALL pins
		var overBudget bool // sticky: once one pin doesn't fit, none after it are considered either
		for _, p := range b.Skills.Pinned {
			fmt.Fprintf(&sb, "\n### Pinned: %s\n", p.Name)
			path := skillPaths[p.Name]
			if !overBudget && inlined+len(p.Content) <= maxInlinedSkillBytes {
				inlined += len(p.Content)
				fmt.Fprintf(&sb, "%s\n", p.Content)
				if path != "" {
					fmt.Fprintf(&sb, "(supporting files: %s)\n", path)
				}
				continue
			}
			// Never truncate mid-document: half a SKILL.md is worse than
			// none, since the model would act on incomplete instructions.
			overBudget = true
			fmt.Fprintf(&sb, "(content omitted — %s; read it at %s)\n",
				humanKB(len(p.Content)), skillLocation(p.Name, path))
		}
		if len(b.Skills.Matches) > 0 {
			fmt.Fprintf(&sb, "\n### Possibly relevant org skills\nRead the SKILL.md if relevant to this task:\n")
			for _, m := range b.Skills.Matches {
				fmt.Fprintf(&sb, "- %s (%.4f): %s — %s\n",
					m.Name, m.Score, m.Description, skillLocation(m.Name, skillPaths[m.Name]))
			}
		}
	}
	return sb.String()
}

// maxInlinedSkillBytes caps the total bytes of pinned SKILL.md content
// compactBrief will inline, summed across every pin — not a per-pin cap and
// not a pin-count cap, since one large pin costs far more context than
// several small ones.
const maxInlinedSkillBytes = 32 << 10

// skillLocation is where the agent can read a skill: its SKILL.md in the local
// store when the archive was fetched (path non-empty), else the install hint.
func skillLocation(name, path string) string {
	if path != "" {
		return filepath.Join(path, "SKILL.md")
	}
	return "lode skill install " + name
}

// humanKB renders a byte count in kilobytes to one decimal place.
func humanKB(n int) string {
	return fmt.Sprintf("%.1f KB", float64(n)/1024)
}

// --- session marker ---------------------------------------------------------

// The marker itself lives in internal/worktree, which `lode` also reads to
// learn the session a command belongs to. These aliases keep the rest of this
// file (and its tests) on the unexported spelling they were written against.
type sessionMarker = worktree.SessionMarker

var (
	markerPath        = worktree.SessionMarkerPath
	readSessionMarker = worktree.ReadSessionMarker
	writeMarker       = worktree.WriteSessionMarker
	markerSessionID   = worktree.SessionID
)

// writeSessionMarker writes the current process's session marker for root.
// LastHeartbeatAt is left empty rather than stamped with now: heartbeatDue
// already treats an unparseable/absent stamp as due, and recordHeartbeat
// (called only after a heartbeat actually reaches the backbone) is the sole
// writer of that field. Stamping it here would claim a heartbeat that never
// happened and could suppress a real one for up to heartbeatDebounce.
func writeSessionMarker(root, sessionID string, now time.Time) error {
	return writeMarker(root, sessionMarker{
		SessionID: sessionID,
		PID:       os.Getpid(),
		StartedAt: now.Format(time.RFC3339),
	})
}

// heartbeatDue reports whether root's session is due another heartbeat. No
// marker means no session to report, so nothing is due. An unparseable
// timestamp counts as due — reporting once too often beats going silent.
func heartbeatDue(root string, now time.Time) bool {
	m, ok := readSessionMarker(root)
	if !ok || m.SessionID == "" {
		return false
	}
	last, err := time.Parse(time.RFC3339, m.LastHeartbeatAt)
	if err != nil {
		return true
	}
	return now.Sub(last) >= heartbeatDebounce
}

// recordHeartbeat stamps root's marker with the time of a heartbeat that was
// just reported to the backbone.
func recordHeartbeat(root string, now time.Time) error {
	m, ok := readSessionMarker(root)
	if !ok {
		return nil
	}
	m.LastHeartbeatAt = now.Format(time.RFC3339)
	return writeMarker(root, m)
}

// removeSessionMarker deletes root's session marker; a missing marker is fine.
func removeSessionMarker(root string) error {
	path, err := markerPath(root)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// sessionMarkerFresh reports whether a coding session is live in root.
func sessionMarkerFresh(root string) bool { return worktree.SessionLive(root) }

// warn prints a non-fatal hook warning to stderr. Warnings never change the
// exit code — stderr is the safe channel that can't corrupt an editor's hook
// output stream.
func warn(opts Options, format string, args ...any) {
	if opts.Stderr == nil {
		return
	}
	fmt.Fprintf(opts.Stderr, "worklode hook: "+format+"\n", args...)
}
