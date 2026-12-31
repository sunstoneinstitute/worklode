package meter

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
)

// cache keeps what was fetched from the registries, for every agent on this
// host. A file gets its last name when it is whole and checked, and never
// changes after that, so several meters can use one directory.
type cache struct {
	dir  string
	jobs sync.WaitGroup

	mu     sync.Mutex
	busy   map[string]*filling
	closed bool
}

// filling is a file on its way. Whoever wants it waits for done.
type filling struct {
	done chan struct{}
	err  error
}

func newCache(dir string) (*cache, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("make the directory for packages: %w", err)
	}
	return &cache{dir: dir, busy: map[string]*filling{}}, nil
}

// close waits for the files on their way, and lets no other one start.
func (c *cache) close() {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	c.jobs.Wait()
}

// get opens the file for key. When there is none, fill writes it, or returns an
// error when it must not be used. Agents that want the same file wait for one
// fill, which goes on when they leave. filled tells that this call started it.
func (c *cache) get(ctx context.Context, key string, fill func(*os.File) error) (f *os.File, filled bool, err error) {
	sum := sha256.Sum256([]byte(key))
	path := filepath.Join(c.dir, hex.EncodeToString(sum[:]))
	c.mu.Lock()
	job := c.busy[path]
	if job == nil {
		// Under the lock: a fill that has just ended is either seen as a job
		// or as a file.
		if f, err = os.Open(path); !errors.Is(err, fs.ErrNotExist) {
			c.mu.Unlock()
			return f, false, err
		}
		if c.closed {
			c.mu.Unlock()
			return nil, false, errors.New("the meter has ended")
		}
		job, filled = &filling{done: make(chan struct{})}, true
		c.busy[path] = job
		c.jobs.Go(func() {
			job.err = c.fill(path, fill)
			c.mu.Lock()
			delete(c.busy, path)
			c.mu.Unlock()
			close(job.done)
		})
	}
	c.mu.Unlock()
	select {
	case <-job.done:
	case <-ctx.Done():
		return nil, filled, ctx.Err()
	}
	if job.err != nil {
		return nil, filled, job.err
	}
	f, err = os.Open(path)
	return f, filled, err
}

func (c *cache) fill(path string, fill func(*os.File) error) error {
	tmp, err := os.CreateTemp(c.dir, "new-*")
	if err != nil {
		return fmt.Errorf("store a package: %w", err)
	}
	defer tmp.Close()
	if err = fill(tmp); err == nil {
		// Synced, so that a crash of the host cannot leave half a file under
		// the last name.
		err = errors.Join(tmp.Chmod(0o400), tmp.Sync())
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		os.Remove(tmp.Name())
	}
	return err
}
