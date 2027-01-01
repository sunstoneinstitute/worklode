package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sync"
	"time"
)

// reviewBudget is what the reviewer agent has cost per calendar month (UTC),
// kept in a file so a restart does not forget it. Reviews already running when
// the limit is reached finish, so a month can end slightly above it.
type reviewBudget struct {
	path  string
	limit float64 // dollars a month, 0 for none
	now   func() time.Time

	mu  sync.Mutex
	err error // the last failure to record a cost
}

func (b *reviewBudget) read() (map[string]float64, error) {
	spent := map[string]float64{}
	raw, err := os.ReadFile(b.path)
	if errors.Is(err, fs.ErrNotExist) {
		return spent, nil
	}
	if err == nil {
		err = json.Unmarshal(raw, &spent)
	}
	if err != nil {
		return nil, fmt.Errorf("read what reviews have cost: %w", err)
	}
	return spent, nil
}

func (b *reviewBudget) month() string { return b.now().UTC().Format("2006-01") }

// add records the cost of one agent.
func (b *reviewBudget) add(usd float64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	spent, err := b.read()
	if err == nil {
		spent[b.month()] += usd
		raw, _ := json.Marshal(spent) // a map of numbers always encodes
		if err = os.WriteFile(b.path+".new", raw, 0o600); err == nil {
			err = os.Rename(b.path+".new", b.path)
		}
	}
	b.err = err
}

// check is nil while there is money left this month. When the costs cannot be
// recorded it is an error too: an unknown sum is not under the limit.
func (b *reviewBudget) check() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.limit <= 0 {
		return nil
	}
	if b.err != nil {
		return b.err
	}
	spent, err := b.read()
	if err != nil {
		return err
	}
	if s := spent[b.month()]; s >= b.limit {
		return fmt.Errorf("reviews have cost $%.2f this month and the limit is $%.2f: none will run until next month or a higher --monthly-limit", s, b.limit)
	}
	return nil
}
