package meter

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"net"
	"sync"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/runner"
)

// Why the meter does not admit a call.
var (
	errShort   = errors.New("the call does not fit in what is left of the launch's money")
	errBusy    = errors.New("other calls of this launch hold the money this one needs, or the server does not know of it yet")
	errStopped = errors.New("the launch is stopped")
	errClosed  = errors.New("the launch has ended")
	errPaused  = errors.New("the meter is paused")
)

// account is one launch's money. Its rule is
//
//	settled + held <= ceiling <= reserved
//
// where held is the sum of the bounds of the calls that have no settlement
// yet, and ceiling is what the server knows that the launch may have spent.
// admit is the only place that raises held, and checks the rule under mu before
// it does.
type account struct {
	m       *Meter
	agent   int64
	nonce   []byte
	keyHash [sha256.Size]byte

	mu       sync.Mutex
	changed  chan struct{} // closed and replaced whenever a waiting call should look again
	reserved pico
	allowed  pico // the ceiling is this or reserved, whichever is less
	settled  pico
	guessed  pico // the part of settled that is only a bound
	held     pico
	calls    map[int64]*call
	lastCall int64
	queue    []*call // waiting for money, first come first served
	lastAt   time.Time
	short    bool
	stopped  string // why no further call is admitted
	closed   bool
	down     bool

	slots     chan struct{}   // one for each request being read, waiting or under way
	hosts     map[string]bool // where its tunnels may go
	pins      *pins           // the packages that it may fetch
	server    *listener
	tunnels   map[net.Conn]bool
	ctx       context.Context // ends with the launch
	end       context.CancelFunc
	inFlight  sync.WaitGroup
	closeOnce sync.Once
	closeErr  error
}

// call is one request to the provider.
type call struct {
	id     int64
	bound  pico
	cancel context.CancelFunc // ends its connection to the provider
}

func newAccount(m *Meter, agent int64) *account {
	ctx, end := context.WithCancel(context.Background())
	return &account{
		ctx:     ctx,
		end:     end,
		m:       m,
		allowed: m.ahead,
		agent:   agent,
		changed: make(chan struct{}),
		calls:   map[int64]*call{},
		tunnels: map[net.Conn]bool{},
		slots:   make(chan struct{}, 64),
	}
}

// opening is the journal's line for this launch as it is now.
func (a *account) opening(at time.Time) entry {
	return entry{
		Kind: kindOpen, Agent: a.agent, At: at.Unix(),
		Reserved: a.reserved.micros(), Nonce: a.nonce, KeyHash: a.keyHash[:],
	}
}

// matches reports whether key is this launch's key, in the same time whatever
// the answer.
func (a *account) matches(key string) bool {
	h := sha256.Sum256([]byte(key))
	return subtle.ConstantTimeCompare(h[:], a.keyHash[:]) == 1
}

// wake makes every waiting call look again. The caller holds mu.
func (a *account) wake() {
	close(a.changed)
	a.changed = make(chan struct{})
}

// refusal is why no call at all is admitted right now. The caller holds mu.
func (a *account) refusal() error {
	switch {
	case a.closed:
		return errClosed
	case a.stopped != "":
		return errStopped
	case a.m.paused.Load():
		return errPaused
	}
	return nil
}

func (a *account) open() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.refusal()
}

// enter takes a slot for a request, and leave gives it back.
func (a *account) enter() (leave func(), err error) {
	if err := a.open(); err != nil {
		return nil, err
	}
	select {
	case a.slots <- struct{}{}:
		return func() { <-a.slots }, nil
	default:
		return nil, errBusy
	}
}

// money is what a call could hold right now, and what it could hold if no
// other call were under way and the server knew of it.
func (a *account) money() (free, left pico) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.free(), a.reserved - a.settled
}

// free is what a call can hold right now. The caller holds mu.
func (a *account) free() pico { return min(a.allowed, a.reserved) - a.settled - a.held }

// allow raises the ceiling.
func (a *account) allow(ceiling pico) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if ceiling > a.allowed {
		a.allowed = ceiling
		a.wake()
	}
}

// next is the ceiling the launch needs next: room for what it spends until the
// one after that, and for the call that waits. The caller holds mu.
func (a *account) next() pico {
	room := a.m.ahead
	if len(a.queue) > 0 {
		room = max(room, a.queue[0].bound)
	}
	return min(a.settled.plus(a.held).plus(room), a.reserved)
}

// admit holds bound for a call and writes that to the journal. Only after it
// returns may the call be forwarded. A call that fits once the calls before it
// are settled, or once the server knows of it, waits; one that can never fit is
// refused at once.
// cancel must end the call's connection to the provider.
func (a *account) admit(ctx context.Context, bound pico, cancel context.CancelFunc) (*call, error) {
	c := &call{bound: bound, cancel: cancel}
	timer := time.NewTimer(a.m.maxWait)
	defer timer.Stop()

	a.mu.Lock()
	a.queue = append(a.queue, c)
	for {
		if err := a.refusal(); err != nil {
			a.leave(c)
			a.mu.Unlock()
			return nil, err
		}
		if bound > a.reserved-a.settled {
			a.leave(c)
			first := !a.short
			a.short = true
			a.mu.Unlock()
			if first {
				// Only so that a restarted runner knows it too: a failure
				// here takes nothing from the refusal.
				_ = a.m.write(entry{Kind: kindShort, Agent: a.agent})
			}
			return nil, errShort
		}
		if a.queue[0] == c && bound <= a.free() {
			break
		}
		changed := a.changed
		a.mu.Unlock()
		var err error
		select {
		case <-changed:
		case <-timer.C:
			err = errBusy
		case <-ctx.Done():
			err = ctx.Err()
		}
		a.mu.Lock()
		if err != nil {
			a.leave(c)
			a.mu.Unlock()
			return nil, err
		}
	}
	a.lastCall++
	c.id = a.lastCall
	a.calls[c.id] = c
	a.held += bound
	a.lastAt = a.m.now()
	at := a.lastAt.Unix()
	a.inFlight.Add(1)
	a.leave(c)
	a.mu.Unlock()

	if err := a.m.write(entry{Kind: kindCall, Agent: a.agent, At: at, Call: c.id, Cost: bound}); err != nil {
		// The line may or may not be on disk. The money stays held, as it
		// would after a restart that finds the line.
		a.inFlight.Done()
		return nil, err
	}
	return c, nil
}

// leave takes c out of the queue and lets the next one look. The caller holds
// mu.
func (a *account) leave(c *call) {
	for i, q := range a.queue {
		if q == c {
			a.queue = append(a.queue[:i:i], a.queue[i+1:]...)
			break
		}
	}
	a.wake()
}

// settle replaces a call's bound by what it cost. The journal comes first: if
// it cannot be written, the bound stays held here as it does there. outcome is
// for the metrics, and says whether anybody saw what the call cost: if not, cost
// is the most it can be.
func (a *account) settle(c *call, cost pico, outcome string) {
	defer a.inFlight.Done()
	guess := outcome == callUnseen || outcome == callUnpriced
	if err := a.m.write(entry{Kind: kindSettle, Agent: a.agent, Call: c.id, Cost: cost, Guess: guess}); err != nil {
		a.m.cfg.Metrics.call(callUnseen, c.bound)
		return
	}
	a.m.cfg.Metrics.call(outcome, cost)
	a.mu.Lock()
	a.settled = a.settled.plus(cost)
	if guess {
		a.guessed = a.guessed.plus(cost)
	}
	a.held -= c.bound
	delete(a.calls, c.id)
	a.wake()
	a.mu.Unlock()
}

// stop ends the launch's spending for good. Its reason is for people.
func (a *account) stop(why string) {
	a.mu.Lock()
	first := a.stopped == ""
	if first {
		a.stopped = why
		a.wake()
	}
	a.mu.Unlock()
	if first {
		a.m.log.Error("the meter stopped a launch", "agent", a.agent, "why", why)
		_ = a.m.write(entry{Kind: kindStop, Agent: a.agent, Why: why})
	}
}

// answered records whether the provider answered the latest call.
func (a *account) answered(ok bool) {
	a.mu.Lock()
	a.down = !ok
	a.mu.Unlock()
}

func (a *account) usage() runner.Usage {
	a.mu.Lock()
	defer a.mu.Unlock()
	u := runner.Usage{
		SpentMicros:     a.settled.plus(a.held).micros(),
		ConfirmedMicros: int64(a.settled-a.guessed) / picoPerMicro,
		CeilingMicros:   a.next().micros(),
		LastCallAt:      a.lastAt,
		OutOfMoney:      a.short,
		Down:            a.down,
		Stopped:         a.stopped,
	}
	if err := a.m.journal.failed(); err != nil && u.Stopped == "" {
		u.Stopped = errJournal.Error()
	}
	return u
}

// close stops the key, gives calls in flight a moment to end and settles the
// rest at their bounds. Tunnels end at once.
func (a *account) close() error {
	a.closeOnce.Do(func() {
		a.mu.Lock()
		again := a.closed // before a restart
		a.closed = true
		a.wake()
		a.mu.Unlock()
		a.endTunnels()

		done := make(chan struct{})
		go func() { a.inFlight.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(a.m.closeGrace):
		}
		a.hangUp()
		if !again {
			a.closeErr = a.m.write(entry{Kind: kindClose, Agent: a.agent})
		}
	})
	return a.closeErr
}

// hangUp ends every connection of the launch and waits until its calls are
// settled.
func (a *account) hangUp() {
	a.endTunnels()
	a.mu.Lock()
	for _, c := range a.calls {
		c.cancel()
	}
	server := a.server
	a.mu.Unlock()
	a.inFlight.Wait()
	if server != nil {
		server.close()
	}
}

func (a *account) endTunnels() {
	a.end()
	a.mu.Lock()
	defer a.mu.Unlock()
	for conn := range a.tunnels {
		conn.Close()
	}
}

// addTunnel ties a connection's life to the launch's. It reports false when
// the launch has ended.
func (a *account) addTunnel(c net.Conn) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return false
	}
	a.tunnels[c] = true
	return true
}

func (a *account) dropTunnel(c net.Conn) {
	a.mu.Lock()
	delete(a.tunnels, c)
	a.mu.Unlock()
}
