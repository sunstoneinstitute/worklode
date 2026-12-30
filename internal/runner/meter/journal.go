package meter

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"syscall"
)

// journalName is the journal's file in the run directory.
const journalName = "meter.jsonl"

// entry is one line of the journal. A call is written before it is forwarded
// and settled after its answer, so a call without a settlement may have cost
// its bound.
type entry struct {
	Kind  string `json:"kind"`
	Agent int64  `json:"agent"`
	At    int64  `json:"at"` // Unix seconds

	// open
	Reserved int64  `json:"reserved_micros,omitempty"`
	Nonce    []byte `json:"nonce,omitempty"`
	KeyHash  []byte `json:"key_sha256,omitempty"`

	// call, settle
	Call int64 `json:"call,omitempty"`
	Cost pico  `json:"cost_pico,omitempty"` // the bound of a call, the price of a settlement
	// Guess is set on a settlement whose Cost is only the bound.
	Guess bool `json:"guess,omitempty"`

	// stop
	Why string `json:"why,omitempty"`
}

const (
	kindOpen   = "open"   // a launch may spend Reserved
	kindCall   = "call"   // a call was admitted at the bound Cost
	kindSettle = "settle" // a call turned out to cost Cost
	kindShort  = "short"  // a call was refused for lack of money
	kindStop   = "stop"   // something could not be counted; no more calls
	kindClose  = "close"  // the key is dead
)

// journal is the file that a crash cannot take back. Every line is on disk
// before append returns.
type journal struct {
	mu     sync.Mutex
	file   *os.File
	broken error // a failed write; the file's state is unknown from then on
}

// errJournal means that the journal cannot be written, so no call may be made.
var errJournal = errors.New("the meter's journal cannot be written")

// openJournal reads the run's journal, or starts one, and keeps it locked
// against a second meter.
func openJournal(dir string) (*journal, []entry, error) {
	path := filepath.Join(dir, journalName)
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, nil, fmt.Errorf("open the meter's journal: %w", err)
	}
	fail := func(err error) (*journal, []entry, error) {
		f.Close()
		return nil, nil, fmt.Errorf("the meter's journal %s: %w", path, err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return fail(errors.New("another meter has it open"))
		}
		return fail(err)
	}
	entries, good, err := readJournal(f)
	if err != nil {
		return fail(err)
	}
	if err := f.Truncate(good); err != nil {
		return fail(err)
	}
	if _, err := f.Seek(good, io.SeekStart); err != nil {
		return fail(err)
	}
	if err := f.Sync(); err != nil {
		return fail(err)
	}
	// The file's name must survive a crash too.
	d, err := os.Open(dir)
	if err != nil {
		return fail(err)
	}
	err = d.Sync()
	d.Close()
	if err != nil {
		return fail(err)
	}
	return &journal{file: f}, entries, nil
}

// readJournal returns the entries and the length of the file up to the last
// whole one. A crash can tear only the last line, and a torn line was never
// acted on: append had not returned. A bad line anywhere else means that the
// file is not what this package wrote, and nothing in it can be trusted.
func readJournal(r io.Reader) (entries []entry, good int64, err error) {
	br := bufio.NewReader(r)
	for line := 1; ; line++ {
		raw, err := br.ReadBytes('\n')
		if err != nil && err != io.EOF {
			return nil, 0, err
		}
		if len(raw) == 0 {
			return entries, good, nil
		}
		var e entry
		whole := err == nil
		if whole {
			dec := json.NewDecoder(bytes.NewReader(raw))
			dec.DisallowUnknownFields()
			whole = dec.Decode(&e) == nil
		}
		if !whole {
			if _, err := br.Peek(1); err != io.EOF {
				return nil, 0, fmt.Errorf("line %d is damaged", line)
			}
			return entries, good, nil
		}
		entries = append(entries, e)
		good += int64(len(raw))
	}
}

// append writes e and returns once it is on disk. After one failure it always
// fails: what the file holds is then unknown, and a later line could follow a
// torn one.
func (j *journal) append(e entry) error {
	line, err := json.Marshal(e)
	if err != nil {
		return err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.broken != nil {
		return j.broken
	}
	_, err = j.file.Write(append(line, '\n'))
	if err == nil {
		err = j.file.Sync()
	}
	if err != nil {
		j.broken = fmt.Errorf("%w: %w", errJournal, err)
		return j.broken
	}
	return nil
}

// failed returns the error that every append would return.
func (j *journal) failed() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.broken
}

func (j *journal) close() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.broken == nil {
		j.broken = fmt.Errorf("%w: the meter is shut down", errJournal)
	}
	return j.file.Close()
}
