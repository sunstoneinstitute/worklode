package sandbox

import (
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/runner"
)

func TestProcess(t *testing.T) {
	bin := t.TempDir()
	if err := StandIn(bin); err != nil {
		t.Fatal(err)
	}
	lode, err := os.ReadFile("testdata/lode")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "lode"), lode, 0o755); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	var last atomic.Int64
	launcherTest{
		open: func(t *testing.T, m *fakeMeter) runner.Launcher {
			t.Helper()
			l, err := NewProcess(ProcessConfig{Dir: dir, Path: []string{bin}, Sockets: m.sockets})
			if err != nil {
				t.Fatal(err)
			}
			return l
		},
		id: func() int64 { return last.Add(1) },
	}.run(t)
}
