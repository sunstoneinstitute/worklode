// Package meter is the way out of an agent's sandbox. It passes the agent's
// calls to the model provider and makes the launch's spending limit hold, and
// it lets the agent reach the few hosts and packages it needs.
//
// The limit holds because of one rule: a call is forwarded only when the most
// it can cost fits in what is left of the launch's reservation, with every
// other unfinished call counted at the most it can cost. What the meter cannot
// price it refuses, and what it did not see end counts in full. A journal on
// disk keeps the rule across a crash.
//
// Each agent has a socket of its own. The sandbox has no network, only that
// socket, so the socket tells the meter which launch is calling. One listener
// takes four forms of request:
//
//   - POST /v1/messages and its token counter are calls to the model.
//   - CONNECT host:443 is a tunnel to an allowed host, for TLS that asks for the
//     same host.
//   - GET /packages/ is a file that a lock file of the project names, from a
//     package registry.
//   - An absolute http:// address is allowed for one configured Worklode
//     server, which has no TLS in development.
package meter

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/runner"
)

// Config is what a meter needs. Every field is required unless it says
// otherwise.
type Config struct {
	// Dir is the run's directory, which holds the journal. One meter at a time
	// can have it open.
	Dir string
	// Sockets is the directory that holds one directory per agent. Only the
	// runner's user can enter it. A socket's path must fit in about 100 bytes.
	Sockets string
	// SocketsGroup is a group that may pass through Sockets as well, for a Docker
	// daemon that runs as another user. The runner has to be in it. Optional.
	SocketsGroup int
	// Listen is a TCP address to listen on as well, for sandboxes that cannot
	// mount a socket. Optional. A caller is then known by its key alone, and
	// a tunnel needs the key as the proxy's password.
	Listen string

	// NoModel makes a meter that passes on no model calls, for agents whose
	// program runs outside of their sandbox. The next three are then not used, and
	// Listen may not be: the agents have no keys that mean anything.
	NoModel bool
	// ProviderURL is the model provider's address, as in ANTHROPIC_BASE_URL.
	ProviderURL string
	// ProviderKey is the real credential. The agents' keys are derived from
	// it, so a run that was started with one key cannot go on with another.
	ProviderKey string
	Prices      Prices

	// Hosts returns the hosts that an agent may reach: the Worklode server, the
	// project's git hosts and the lines of .worklode/egress.txt (see
	// ParseEgress). The file must come from the default branch: an agent can
	// write to its own copy. A package registry in it stays refused. Optional.
	Hosts func(agentID int64) ([]string, error)
	// Locks returns the files that say which packages an agent may fetch: every
	// one for which IsLockFile is true, from commits of the default branch. An
	// agent could name anything in its own copy. The same path can come twice,
	// from two commits. Optional: without it no package is served.
	Locks func(agentID int64) ([]LockFile, error)
	// Packages is a directory for fetched packages. All runs on a host can share
	// one, and it can be deleted while none is on. Optional: Dir/packages.
	Packages string
	// Plain is the Worklode server when it has no TLS. Optional.
	Plain PlainServer
	// Proxy is the runner's own way out. Optional: http.ProxyFromEnvironment
	// when nil.
	Proxy func(*http.Request) (*url.URL, error)
	// AheadMicros is what a launch may spend before the server knows of it
	// (see runner.Meter.Allow). It is at least the price of a call, whatever it
	// says. Optional: a launch may spend its reservation when it is 0.
	AheadMicros int64
	// Log is optional.
	Log *slog.Logger
	// Metrics is optional.
	Metrics *Metrics
}

// PlainServer is a Worklode server that speaks plain HTTP, in development.
type PlainServer struct {
	// Host is the host:port that the agent uses in the server's address. It
	// must not be localhost or an IP address: programs do not send those
	// through a proxy.
	Host string
	// Addr is the host:port that the meter dials, for example 127.0.0.1:8080.
	Addr string
}

// ErrUnknown means that the journal holds no launch with this id. Its spend is
// not known either, and has to count as the whole reservation.
var ErrUnknown = errors.New("the meter does not know this launch")

// Meter implements runner.Meter.
type Meter struct {
	cfg       Config
	log       *slog.Logger
	provider  *url.URL
	transport *http.Transport // to the provider
	// plainTransport goes to the Worklode server on this host, so it uses no
	// proxy.
	plainTransport *http.Transport
	packages       *packages
	journal        *journal
	paused         atomic.Bool
	ahead          pico // maxPico without Config.AheadMicros
	tcp            *listener

	mu       sync.Mutex
	accounts map[int64]*account

	// Tests replace these.
	now        func() time.Time
	resolve    func(ctx context.Context, host string) ([]netip.Addr, error)
	dial       func(ctx context.Context, network, addr string) (net.Conn, error)
	maxWait    time.Duration // for money held by other calls
	maxIdle    time.Duration // between two pieces of an answer
	maxCall    time.Duration // for a whole answer
	closeGrace time.Duration // for calls in flight when a launch ends
	helloWait  time.Duration // for a tunnel's first TLS message, all of it
	tunnelIdle time.Duration
}

var _ runner.Meter = (*Meter)(nil)

// New reads the run's journal, or starts one. A launch in it goes on when Open
// is called for it again; its unfinished calls count at their bounds.
func New(cfg Config) (*Meter, error) {
	m := &Meter{
		cfg:        cfg,
		log:        cfg.Log,
		accounts:   map[int64]*account{},
		now:        time.Now,
		maxWait:    2 * time.Minute,
		maxIdle:    5 * time.Minute,
		maxCall:    time.Hour,
		closeGrace: 10 * time.Second,
		helloWait:  30 * time.Second,
		tunnelIdle: 10 * time.Minute,
		dial:       (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		resolve: func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		},
	}
	if m.log == nil {
		m.log = slog.New(slog.DiscardHandler)
	}
	if m.ahead = maxPico; cfg.AheadMicros > 0 {
		m.ahead = pico(min(cfg.AheadMicros, int64(maxPico)/picoPerMicro) * picoPerMicro)
	}
	if m.cfg.Proxy == nil {
		m.cfg.Proxy = http.ProxyFromEnvironment
	}
	if err := m.checkModel(); err != nil {
		return nil, err
	}
	if err := cfg.Plain.check(); err != nil {
		return nil, err
	}
	m.transport = &http.Transport{
		Proxy:                 m.cfg.Proxy,
		DialContext:           func(ctx context.Context, network, addr string) (net.Conn, error) { return m.dial(ctx, network, addr) },
		ForceAttemptHTTP2:     true,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 15 * time.Minute,
		MaxIdleConnsPerHost:   64,
		IdleConnTimeout:       90 * time.Second,
		DisableCompression:    true,
	}
	m.plainTransport = &http.Transport{DialContext: m.transport.DialContext, IdleConnTimeout: 90 * time.Second}
	if err := os.MkdirAll(cfg.Sockets, 0o700); err != nil {
		return nil, fmt.Errorf("make the directory of the meter's sockets: %w", err)
	}
	if err := closeSockets(cfg.Sockets, cfg.SocketsGroup); err != nil {
		return nil, fmt.Errorf("close the directory of the meter's sockets to others: %w", err)
	}
	j, entries, err := openJournal(cfg.Dir)
	if err != nil {
		return nil, err
	}
	m.journal = j
	if err := m.replay(entries); err != nil {
		j.close()
		return nil, err
	}
	if m.packages, err = newPackages(m, cmp.Or(cfg.Packages, filepath.Join(cfg.Dir, "packages"))); err != nil {
		j.close()
		return nil, err
	}
	if cfg.Listen != "" {
		ln, err := net.Listen("tcp", cfg.Listen)
		if err != nil {
			j.close()
			return nil, fmt.Errorf("listen for agents: %w", err)
		}
		m.tcp = m.serve(ln, nil)
	}
	cfg.Metrics.watch(m)
	return m, nil
}

// closeSockets lets nobody but the runner into dir, and one group pass it.
func closeSockets(dir string, group int) error {
	if group == 0 {
		return os.Chmod(dir, 0o700)
	}
	if err := os.Chown(dir, -1, group); err != nil {
		return err
	}
	return os.Chmod(dir, 0o710)
}

// checkModel looks at what the meter needs for model calls.
func (m *Meter) checkModel() (err error) {
	if m.cfg.NoModel {
		if m.cfg.Listen != "" || m.cfg.ProviderKey != "" {
			return errors.New("a meter without a model listens on sockets only, and holds no provider key")
		}
		return nil
	}
	if key := m.cfg.ProviderKey; len(key) < 8 || strings.ContainsAny(key, " \t\r\n\"\\") {
		return errors.New("the meter needs the model provider's key")
	}
	if m.cfg.Prices == nil {
		return errors.New("the meter needs prices")
	}
	m.provider, err = providerURL(m.cfg.ProviderURL)
	return err
}

func providerURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" {
		return nil, errors.New("the model provider's address is not a plain URL")
	}
	if u.Scheme != "https" {
		ip, err := netip.ParseAddr(u.Hostname())
		if u.Scheme != "http" || err != nil || !ip.IsLoopback() {
			return nil, errors.New("the model provider's address must be https")
		}
	}
	u.Path = strings.TrimSuffix(u.Path, "/")
	return u, nil
}

// replay rebuilds the accounts from the journal.
func (m *Meter) replay(entries []entry) error {
	for i, e := range entries {
		bad := func(what string) error {
			return fmt.Errorf("the meter's journal, line %d: %s", i+1, what)
		}
		a := m.accounts[e.Agent]
		if a == nil {
			if e.Kind != kindOpen {
				return bad("a launch that was never opened")
			}
			a = newAccount(m, e.Agent)
			m.accounts[e.Agent] = a
		}
		if e.At > 0 && e.Kind == kindCall {
			a.lastAt = time.Unix(e.At, 0)
		}
		if e.Cost < 0 {
			return bad("a negative amount")
		}
		switch e.Kind {
		case kindOpen:
			if len(e.KeyHash) != len(a.keyHash) || e.Reserved < 0 || e.Reserved > int64(maxPico)/picoPerMicro {
				return bad("a launch that cannot be read")
			}
			copy(a.keyHash[:], e.KeyHash)
			a.nonce = e.Nonce
			a.reserved = pico(e.Reserved * picoPerMicro)
		case kindCall:
			// Calls that were admitted together can be written in any order.
			if a.calls[e.Call] != nil {
				return bad("a call that was there before")
			}
			a.lastCall = max(a.lastCall, e.Call)
			a.calls[e.Call] = &call{id: e.Call, bound: e.Cost}
		case kindSettle:
			if a.calls[e.Call] == nil {
				return bad("the settlement of an unknown call")
			}
			delete(a.calls, e.Call)
			a.settled = a.settled.plus(e.Cost)
			if e.Guess {
				a.guessed = a.guessed.plus(e.Cost)
			}
		case kindShort:
			a.short = true
		case kindStop:
			a.stopped = e.Why
		case kindClose:
			a.closed = true
		default:
			return bad("an unknown kind of line")
		}
	}
	// Nobody will settle the calls that are left. They may have run to their
	// end at the provider, so they cost their bounds.
	for _, a := range m.accounts {
		for id, c := range a.calls {
			a.settled, a.guessed = a.settled.plus(c.bound), a.guessed.plus(c.bound)
			delete(a.calls, id)
		}
		// What the server knew is not in the journal. It was no less than this.
		a.allowed = max(a.settled, m.ahead)
	}
	return nil
}

// SocketDir is the directory to mount into an agent's sandbox, read-only. It
// holds the socket, named SocketName. A restarted meter puts a new socket into
// the same directory, so mount the directory and not the socket.
func (m *Meter) SocketDir(agentID int64) string {
	return filepath.Join(m.cfg.Sockets, strconv.FormatInt(agentID, 10))
}

// SocketName is the socket's name in SocketDir.
const SocketName = "meter.sock"

// Addr is the TCP address the meter listens on, or nil.
func (m *Meter) Addr() net.Addr {
	if m.tcp == nil {
		return nil
	}
	return m.tcp.ln.Addr()
}

// key derives an agent's key. Whoever reads the journal finds the nonce and a
// hash of the key, but cannot make the key without the provider's.
func (m *Meter) key(agentID int64, nonce []byte) string {
	mac := hmac.New(sha256.New, []byte(m.cfg.ProviderKey))
	fmt.Fprintf(mac, "worklode meter key\x00%d\x00", agentID)
	mac.Write(nonce)
	return "wlmeter-" + hex.EncodeToString(mac.Sum(nil))
}

// Open implements runner.Meter. A second Open can lower the reservation but
// not raise it.
func (m *Meter) Open(agentID int64, reservedMicros int64) (string, error) {
	if reservedMicros < 0 || reservedMicros > int64(maxPico)/picoPerMicro {
		return "", fmt.Errorf("a reservation of %d micros is out of range", reservedMicros)
	}
	hosts, err := m.allowedHosts(agentID)
	if err != nil {
		return "", err
	}
	pins, err := m.allowedPackages(agentID)
	if err != nil {
		return "", err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	a := m.accounts[agentID]
	if a == nil {
		a = newAccount(m, agentID)
		a.nonce = make([]byte, 32)
		if _, err := rand.Read(a.nonce); err != nil {
			return "", err
		}
		a.keyHash = sha256.Sum256([]byte(m.key(agentID, a.nonce)))
		a.reserved = pico(reservedMicros * picoPerMicro)
		if err := m.write(a.opening(m.now())); err != nil {
			return "", err
		}
		m.accounts[agentID] = a
	}
	key := m.key(agentID, a.nonce)
	hash := sha256.Sum256([]byte(key))
	if subtle.ConstantTimeCompare(hash[:], a.keyHash[:]) != 1 {
		return "", errors.New("the launch was opened with another provider key, so its own key is lost")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return "", errClosed
	}
	if lower := pico(reservedMicros * picoPerMicro); lower < a.reserved {
		a.reserved = lower
		a.wake()
		if err := m.write(a.opening(m.now())); err != nil {
			return "", err
		}
	}
	a.hosts, a.pins = hosts, pins
	if a.server == nil {
		ln, err := listenSocket(m.SocketDir(agentID))
		if err != nil {
			return "", err
		}
		a.server = m.serve(ln, a)
	}
	return key, nil
}

// Usage implements runner.Meter.
func (m *Meter) Usage(agentID int64) runner.Usage {
	a := m.account(agentID)
	if a == nil {
		return runner.Usage{Stopped: ErrUnknown.Error()}
	}
	return a.usage()
}

// Allow implements runner.Meter.
func (m *Meter) Allow(agentID int64, ceilingMicros int64) {
	if a := m.account(agentID); a != nil {
		a.allow(pico(min(max(ceilingMicros, 0), int64(maxPico)/picoPerMicro) * picoPerMicro))
	}
}

// Close implements runner.Meter. It can be called again, and returns the same.
func (m *Meter) Close(agentID int64) (runner.Usage, error) {
	a := m.account(agentID)
	if a == nil {
		return runner.Usage{}, ErrUnknown
	}
	err := a.close()
	return a.usage(), err
}

// Pause implements runner.Meter. Calls that were forwarded already go on.
func (m *Meter) Pause() { m.pause(true) }

// Resume implements runner.Meter.
func (m *Meter) Resume() { m.pause(false) }

func (m *Meter) pause(on bool) {
	m.paused.Store(on)
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, a := range m.accounts {
		a.mu.Lock()
		a.wake()
		a.mu.Unlock()
	}
}

// Shutdown ends the meter without ending the launches: their sandboxes live
// on, and a new meter on the same directories serves them. Calls in flight are
// cut and count at their bounds.
func (m *Meter) Shutdown() error {
	m.Pause()
	if m.tcp != nil {
		m.tcp.close()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, a := range m.accounts {
		a.hangUp()
	}
	m.transport.CloseIdleConnections()
	m.plainTransport.CloseIdleConnections()
	m.packages.close()
	return m.journal.close()
}

func (m *Meter) account(agentID int64) *account {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.accounts[agentID]
}

// byKey finds the launch that a key belongs to.
func (m *Meter) byKey(key string) *account {
	m.mu.Lock()
	defer m.mu.Unlock()
	var found *account
	for _, a := range m.accounts {
		if a.matches(key) {
			found = a
		}
	}
	return found
}

func (m *Meter) write(e entry) error {
	err := m.journal.append(e)
	if err != nil {
		m.log.Error("the meter's journal cannot be written; every call is refused", "err", err)
	}
	return err
}

// scrub takes the provider's key out of anything that leaves the meter. The
// provider has no reason to send it back; this is for the day it does.
func (m *Meter) scrub(b []byte) []byte {
	key := []byte(m.cfg.ProviderKey)
	if !bytes.Contains(b, key) {
		return b
	}
	return bytes.ReplaceAll(b, key, bytes.Repeat([]byte("*"), len(key)))
}

// listener is one place where agents reach the meter.
type listener struct {
	ln  net.Listener
	srv *http.Server
}

// serve answers on ln: for one launch, or for whoever has a key when a is nil.
func (m *Meter) serve(ln net.Listener, a *account) *listener {
	l := &listener{ln: ln, srv: &http.Server{
		Handler:           &handler{m: m, a: a},
		ReadHeaderTimeout: 30 * time.Second,
		IdleTimeout:       5 * time.Minute,
		ErrorLog:          slog.NewLogLogger(m.log.Handler(), slog.LevelDebug),
	}}
	go func() { _ = l.srv.Serve(ln) }()
	return l
}

// close also removes the socket's file, but never its directory, which a
// sandbox may have mounted. The file goes before close returns: later, it could
// be the next meter's.
func (l *listener) close() {
	_ = l.ln.Close()
	_ = l.srv.Close()
}

// listenSocket puts a socket into dir. The sandbox runs as another user, so
// everybody may connect; the directory above dir keeps other users out.
func listenSocket(dir string) (net.Listener, error) {
	path := filepath.Join(dir, SocketName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("make an agent's socket directory: %w", err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		return nil, fmt.Errorf("open an agent's socket directory: %w", err)
	}
	// A meter that crashed left its socket behind. The journal's lock says
	// that no other meter is using it.
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("remove an old socket: %w", err)
	}
	ln, err := net.Listen("unix", path)
	if errors.Is(err, syscall.EINVAL) {
		// No agent can ever start here, and the system's own words do not say why.
		return nil, fmt.Errorf("listen for an agent: a socket's path may have about 100 characters, and this one has %d, so give the runner a shorter --state-dir: %w", len(path), err)
	}
	if err != nil {
		return nil, fmt.Errorf("listen for an agent: %w", err)
	}
	if err := os.Chmod(path, 0o666); err != nil {
		ln.Close()
		return nil, fmt.Errorf("open an agent's socket: %w", err)
	}
	return ln, nil
}

// AgentEnv is the environment that makes Claude Code and other programs in a
// sandbox use the meter. base is the address inside the sandbox that leads to
// the meter, for example http://127.0.0.1:3128. maxOutput becomes the output
// limit of every call: the meter has to hold its price until the call ends, so
// a high one makes a launch run out of money early. When base leads to a meter
// on TCP, the proxy variables also need the key: http://agent:<key>@host:port.
func AgentEnv(base, key string, maxOutput int64) map[string]string {
	env := map[string]string{
		"ANTHROPIC_BASE_URL":            base,
		"ANTHROPIC_AUTH_TOKEN":          key,
		"CLAUDE_CODE_MAX_OUTPUT_TOKENS": strconv.FormatInt(maxOutput, 10),
		// Wait out a paused meter and a busy provider. A refusal for lack of
		// money still ends the agent at once.
		"CLAUDE_CODE_RETRY_WATCHDOG": "1",
		// The meter refuses these, or they cost more for nothing.
		"CLAUDE_CODE_DISABLE_FAST_MODE":            "1",
		"CLAUDE_CODE_DISABLE_REFUSAL_FALLBACK":     "1",
		"FORCE_PROMPT_CACHING_5M":                  "1",
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1",
		"DISABLE_AUTOUPDATER":                      "1",
	}
	for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy"} {
		env[name] = base
	}
	for _, name := range []string{"NO_PROXY", "no_proxy"} {
		env[name] = "127.0.0.1,localhost"
	}
	return env
}

// readAll reads at most limit bytes and fails when there are more.
func readAll(r io.Reader, limit int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err == nil && int64(len(b)) > limit {
		err = errTooLarge
	}
	return b, err
}

var errTooLarge = errors.New("too large")
