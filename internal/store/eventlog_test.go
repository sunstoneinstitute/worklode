package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// openEventTx begins a transaction the test commits or rolls back itself.
func openEventTx(t *testing.T, s *Store) *sql.Tx {
	t.Helper()
	tx, err := s.db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tx.Rollback() })
	return tx
}

// takeXID gives tx its transaction id now, as any earlier write would.
func takeXID(t *testing.T, tx *sql.Tx) {
	t.Helper()
	if _, err := tx.Exec(`SELECT pg_current_xact_id()`); err != nil {
		t.Fatal(err)
	}
}

const insertTestEvent = insertEvent + `'system', $1, 'test.event', '{}', now()) RETURNING id`

// insertOldEvent is the insert of a server from before nextEventID.
const insertOldEvent = `INSERT INTO events (source, external_id, type, payload, received_at)
	VALUES ('system', $1, 'test.event', '{}', now()) RETURNING id`

func writeEvent(t *testing.T, tx *sql.Tx, insert, ext string) (id int64) {
	t.Helper()
	if err := tx.QueryRow(insert, ext).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func commit(t *testing.T, tx *sql.Tx) {
	t.Helper()
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func idsOf(events []Event) []int64 {
	ids := []int64{}
	for _, e := range events {
		ids = append(ids, e.ID)
	}
	return ids
}

// follower reads the log the two ways it is read by id: a subscriber's durable
// offset, and a client's own cursor over ListEvents.
type follower struct {
	s        *Store
	cursor   int64
	bySub    []int64
	byCursor []int64
}

func newFollower(t *testing.T, s *Store) *follower {
	t.Helper()
	if err := s.EnsureEventSubscriber(t.Context(), "sub"); err != nil {
		t.Fatal(err)
	}
	return &follower{s: s}
}

func (f *follower) read(ctx context.Context, limit int) error {
	batch, err := f.s.ReadEventBatch(ctx, "sub", limit)
	if err != nil {
		return err
	}
	f.bySub = append(f.bySub, idsOf(batch)...)
	page, err := f.s.ListEvents(ctx, EventFilter{After: f.cursor, Limit: limit})
	if errors.Is(err, ErrEventLogHeld) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(page) > 0 {
		f.cursor = page[len(page)-1].ID
		f.byCursor = append(f.byCursor, idsOf(page)...)
	}
	return nil
}

// want reads a few times and checks what has been delivered in all.
func (f *follower) want(t *testing.T, ids ...int64) {
	t.Helper()
	for range 5 {
		if err := f.read(t.Context(), 10); err != nil {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !slices.Equal(f.bySub, ids) || !slices.Equal(f.byCursor, ids) {
		t.Fatalf("delivered to the subscriber %v and to the cursor %v, want %v", f.bySub, f.byCursor, ids)
	}
}

func (f *follower) lag(t *testing.T) int64 {
	t.Helper()
	lags, err := f.s.EventSubscriberLags(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	statuses, err := f.s.EventSubscriberStatuses(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if lags[0].Lag != statuses[0].Lag {
		t.Fatalf("lag is %d in the metric and %d in the status", lags[0].Lag, statuses[0].Lag)
	}
	return lags[0].Lag
}

// The case a cutoff by transaction id loses (WL-REQ-106): the transaction with
// the newer xid takes the lower event id, and the one with the older xid takes
// the higher id and commits first. No transaction older than its writer is
// then open, yet the lower id can still commit.
func TestLowerEventIDInNewerTransactionIsNotPassedOver(t *testing.T) {
	t.Parallel()
	for _, end := range []struct {
		name string
		low  func(*testing.T, *sql.Tx)
		kept bool
	}{
		{"low id commits", commit, true},
		{"low id rolls back", func(t *testing.T, tx *sql.Tx) {
			if err := tx.Rollback(); err != nil {
				t.Fatal(err)
			}
		}, false},
	} {
		t.Run(end.name, func(t *testing.T) {
			t.Parallel()
			s := openTestStore(t)
			f := newFollower(t, s)

			older, newer := openEventTx(t, s), openEventTx(t, s)
			takeXID(t, older)
			takeXID(t, newer)
			low := writeEvent(t, newer, insertTestEvent, "low")
			high := writeEvent(t, older, insertTestEvent, "high")
			commit(t, older)

			f.want(t)
			pos, err := s.EventLogPosition(t.Context())
			if err != nil || pos != (EventLogPosition{Settled: low - 1, Head: high}) {
				t.Fatalf("position = %+v, %v; want settled below %d and head %d", pos, err, low, high)
			}
			// The committed event waits, and the lag says so.
			if lag := f.lag(t); lag != high {
				t.Fatalf("lag = %d while event %d waits, want %d", lag, high, high)
			}

			end.low(t, newer)
			if end.kept {
				f.want(t, low, high)
			} else {
				f.want(t, high)
			}
			if err := s.AckEvents(t.Context(), "sub", high); err != nil {
				t.Fatal(err)
			}
			if lag := f.lag(t); lag != 0 {
				t.Fatalf("lag = %d after acking every event, want 0", lag)
			}
		})
	}
}

// Each open transaction holds back only what is at or above its own first id,
// and one that writes several events holds the first.
func TestThreeEventWritersSettleInIDOrder(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	f := newFollower(t, s)

	c, b, a := openEventTx(t, s), openEventTx(t, s), openEventTx(t, s)
	takeXID(t, c)
	takeXID(t, b)
	takeXID(t, a)
	id1 := writeEvent(t, a, insertTestEvent, "a1")
	id2 := writeEvent(t, b, insertTestEvent, "b1")
	id3 := writeEvent(t, c, insertTestEvent, "c1")
	id4 := writeEvent(t, b, insertTestEvent, "b2")
	id5 := writeEvent(t, c, insertTestEvent, "c2")

	commit(t, c)
	f.want(t)
	commit(t, a)
	f.want(t, id1)
	commit(t, b)
	f.want(t, id1, id2, id3, id4, id5)
}

// An open transaction that took no event id holds nothing back, however old.
func TestUnrelatedTransactionDoesNotHoldTheEventLog(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	f := newFollower(t, s)

	other := openEventTx(t, s)
	if _, err := other.Exec(`INSERT INTO event_subscribers (name, updated_at) VALUES ('open', now())`); err != nil {
		t.Fatal(err)
	}
	id, _, err := s.RecordEvent(t.Context(), "system", "seen", "test.event", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.want(t, id)
}

// A reader that starts over, here on another server process, computes the same
// position: nothing it had to remember is lost, and nothing is passed over.
func TestEventReaderRestart(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	f := newFollower(t, s)

	older, newer := openEventTx(t, s), openEventTx(t, s)
	takeXID(t, older)
	takeXID(t, newer)
	low := writeEvent(t, newer, insertTestEvent, "low")
	high := writeEvent(t, older, insertTestEvent, "high")
	commit(t, older)
	f.want(t)

	restart := func() {
		again, err := Open(s.dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { again.Close() })
		if err := again.ResetEventRead(t.Context(), "sub"); err != nil {
			t.Fatal(err)
		}
		f.s = again
	}
	restart()
	f.want(t)
	commit(t, newer)
	restart()
	f.want(t, low, high)
}

// The ways an id is taken before it is published, or never is: a reservation
// ahead of any write, one undone with its savepoint, and, during a rolling
// deploy, a server that publishes nothing. Each is refused or waited for.
func TestUnpublishedEventIDHoldsTheLog(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		take func(t *testing.T, tx *sql.Tx)
		want []string
	}{
		{"old server", func(t *testing.T, tx *sql.Tx) { writeEvent(t, tx, insertOldEvent, "low") }, []string{"low", "high"}},
		{"old server, id reserved first", func(t *testing.T, tx *sql.Tx) {
			var id int64
			if err := tx.QueryRow(`SELECT nextval(pg_get_serial_sequence('events', 'id'))`).Scan(&id); err != nil {
				t.Fatal(err)
			}
		}, []string{"high"}},
		{"savepoint rolled back", func(t *testing.T, tx *sql.Tx) {
			for _, q := range []string{`SAVEPOINT s`, `SELECT ` + nextEventID, `ROLLBACK TO SAVEPOINT s`} {
				if _, err := tx.Exec(q); err != nil {
					t.Fatal(err)
				}
			}
		}, []string{"high"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := openTestStore(t)
			ctx := t.Context()
			f := newFollower(t, s)
			older, newer := openEventTx(t, s), openEventTx(t, s)
			takeXID(t, older)
			tc.take(t, newer)
			high := writeEvent(t, older, insertTestEvent, "high")
			commit(t, older)

			if got, err := s.ReadEventBatch(ctx, "sub", 10); err != nil || len(got) != 0 {
				t.Fatalf("ReadEventBatch = %v, %v; want nothing yet", got, err)
			}
			if got, err := s.ListEvents(ctx, EventFilter{}); !errors.Is(err, ErrEventLogHeld) {
				t.Fatalf("ListEvents = %v, %v; want ErrEventLogHeld", got, err)
			}
			if lag := f.lag(t); lag != high {
				t.Fatalf("lag = %d while event %d waits, want %d", lag, high, high)
			}

			// A read already waiting answers as soon as the holder is gone.
			go func() {
				time.Sleep(50 * time.Millisecond)
				newer.Commit()
			}()
			got, err := s.ReadEventBatch(ctx, "sub", 10)
			if err != nil {
				t.Fatal(err)
			}
			var exts []string
			for _, e := range got {
				exts = append(exts, e.ExternalID)
			}
			if !slices.Equal(exts, tc.want) {
				t.Fatalf("delivered %v, want %v", exts, tc.want)
			}
		})
	}
}

// Old servers that never stop writing cannot hold the log: only the ones open
// at the first look are waited for.
func TestOverlappingOldWritersDoNotStarveReaders(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	id, _, err := s.RecordEvent(t.Context(), "system", "first", "test.event", nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Two transactions of 60ms, each begun half-way through the other, so one
	// is open at every moment.
	stop := make(chan struct{})
	var wg sync.WaitGroup
	open := make(chan struct{}, 2)
	for w := range 2 {
		wg.Go(func() {
			time.Sleep(time.Duration(w) * 30 * time.Millisecond)
			var prev *sql.Tx
			for i := 0; ; i++ {
				tx, err := s.db.BeginTx(context.Background(), nil)
				if err != nil {
					t.Error(err)
					return
				}
				if _, err := tx.Exec(insertOldEvent, fmt.Sprintf("old-%d-%d", w, i)); err != nil {
					t.Error(err)
				}
				if prev != nil {
					prev.Commit()
				}
				if i == 0 {
					open <- struct{}{}
				}
				prev = tx
				select {
				case <-stop:
					tx.Commit()
					return
				case <-time.After(60 * time.Millisecond):
				}
			}
		})
	}
	<-open
	<-open
	pos, err := s.EventLogPosition(t.Context())
	close(stop)
	wg.Wait()
	if err != nil || pos.Settled < id {
		t.Fatalf("position under a steady load of old writers = %+v, %v; want settled at %d or above", pos, err, id)
	}
}

// Overlapping writers of every shape, against readers that restart: every
// committed event is delivered exactly once and in id order, to a subscriber
// and to a client's cursor.
func TestEveryCommittedEventIsDeliveredOnce(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	ctx := t.Context()
	f := newFollower(t, s)

	const writers, rounds = 8, 40
	seed := uint64(time.Now().UnixNano())
	t.Logf("seed %d", seed)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var committed []int64
	for w := range writers {
		rng := rand.New(rand.NewPCG(seed, uint64(w)))
		wg.Go(func() {
			pause := func() { time.Sleep(time.Duration(rng.IntN(3000)) * time.Microsecond) }
			for r := range rounds {
				var ids []int64
				err := func() error {
					tx, err := s.db.BeginTx(ctx, nil)
					if err != nil {
						return err
					}
					defer tx.Rollback()
					if rng.IntN(2) == 0 {
						if _, err := tx.Exec(`SELECT pg_current_xact_id()`); err != nil {
							return err
						}
						pause()
					}
					// One writer in four is a server of the previous release.
					insert := insertTestEvent
					if w%4 == 0 {
						insert = insertOldEvent
					}
					for i := range 1 + rng.IntN(3) {
						var id int64
						if err := tx.QueryRow(insert, fmt.Sprintf("%d-%d-%d", w, r, i)).Scan(&id); err != nil {
							return err
						}
						ids = append(ids, id)
						pause()
					}
					if rng.IntN(4) == 0 {
						ids = nil
						return tx.Rollback()
					}
					return tx.Commit()
				}()
				if err != nil {
					t.Error(err)
					return
				}
				mu.Lock()
				committed = append(committed, ids...)
				mu.Unlock()
			}
		})
	}

	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	rng := rand.New(rand.NewPCG(seed, writers))
	for running := true; running; {
		select {
		case <-done:
			running = false
		default:
		}
		if err := f.read(ctx, 1+rng.IntN(10)); err != nil {
			t.Fatal(err)
		}
		if rng.IntN(5) == 0 && len(f.bySub) > 0 {
			// The consumer acks what it handled and another takes over.
			if err := s.AckEvents(ctx, "sub", f.bySub[len(f.bySub)-1]); err != nil {
				t.Fatal(err)
			}
			if err := s.ResetEventRead(ctx, "sub"); err != nil {
				t.Fatal(err)
			}
		}
	}
	for n := -1; n != len(f.bySub)+len(f.byCursor); {
		n = len(f.bySub) + len(f.byCursor)
		if err := f.read(ctx, 200); err != nil {
			t.Fatal(err)
		}
	}
	slices.Sort(committed)
	if !slices.Equal(f.bySub, committed) {
		t.Errorf("subscriber got %d events, want the %d committed, once each in id order", len(f.bySub), len(committed))
	}
	if !slices.Equal(f.byCursor, committed) {
		t.Errorf("cursor got %d events, want the %d committed, once each in id order", len(f.byCursor), len(committed))
	}
}

// Many events in one transaction take one lock, so a large one cannot fill the
// server's lock table.
func TestOneTransactionPublishesOneEventID(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	tx := openEventTx(t, s)
	for i := range 5 {
		writeEvent(t, tx, insertTestEvent, fmt.Sprintf("e%d", i))
	}
	var n int
	if err := tx.QueryRow(`SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND pid = pg_backend_pid()`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("one transaction holds %d advisory locks for 5 events, want 1", n)
	}
	// The next transaction on the same connection publishes its own.
	commit(t, tx)
	conn, err := s.db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for i := range 2 {
		tx, err := conn.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		id := writeEvent(t, tx, insertTestEvent, fmt.Sprintf("next%d", i))
		pos, err := s.EventLogPosition(t.Context())
		if err != nil || pos.Settled >= id {
			t.Errorf("position = %+v, %v while event %d is open", pos, err, id)
		}
		commit(t, tx)
	}
}

// What the log's order rests on outside eventlog.go: a sequence that hands out
// one id at a time, and no other way to take an id.
func TestEventIDsAreTakenOneWay(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	var cache int64
	if err := s.db.QueryRow(`SELECT cache_size FROM pg_sequences WHERE sequencename = 'events_id_seq'`).Scan(&cache); err != nil {
		t.Fatal(err)
	}
	if cache != 1 {
		t.Errorf("events_id_seq has CACHE %d: a session would use ids it reserved in an earlier transaction, without the lock readers look for", cache)
	}

	takesID := regexp.MustCompile(`(?i)insert\s+into\s+events\s*\((\s*id\s*,)?|(nextval|currval|setval)\([^)]*\bevents(_id_seq)?\b`)
	root := ".."
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") ||
			path == filepath.Join(root, "store", "eventlog.go") {
			return err
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, m := range takesID.FindAllSubmatch(src, -1) {
			if len(m[1]) == 0 { // an insert that names the id got it from nextEventID
				t.Errorf("%s: %q takes an event id past nextEventID; use insertEvent", path, m[0])
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
