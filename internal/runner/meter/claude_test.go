package meter

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestClaudeCode runs a real Claude Code against the meter and the fake
// provider. It runs only when METER_TEST_CLAUDE names the program, because it
// depends on what is installed. Run it without a network, so that a mistake
// here cannot reach a real provider:
//
//	go test -c -trimpath -o /tmp/meter.test ./internal/runner/meter
//	unshare -n sh -c 'ip link set lo up; METER_TEST_CLAUDE=$(command -v claude) /tmp/meter.test -test.v -test.run TestClaudeCode'
func TestClaudeCode(t *testing.T) {
	program := os.Getenv("METER_TEST_CLAUDE")
	if program == "" {
		t.Skip("METER_TEST_CLAUDE is not set")
	}
	const model = "claude-test-model"
	price := testPrices[0]
	price.Model = model

	setup := func(t *testing.T, reserved int64) (*bed, func(args ...string) (string, error, time.Duration)) {
		b := newBed(t, func(c *Config) { c.Prices = PriceList{price} }, nil)
		key := b.open(1, reserved)
		// The sandbox's side: a port on its own loopback that leads to the
		// socket.
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ln.Close() })
		go func() {
			for {
				in, err := ln.Accept()
				if err != nil {
					return
				}
				go func() {
					defer in.Close()
					out, err := net.Dial("unix", filepath.Join(b.m.SocketDir(1), SocketName))
					if err != nil {
						return
					}
					defer out.Close()
					go func() { io.Copy(out, in); out.(*net.UnixConn).CloseWrite() }()
					io.Copy(in, out)
				}()
			}
		}()
		home, work := t.TempDir(), t.TempDir()
		return b, func(args ...string) (string, error, time.Duration) {
			cmd := exec.Command(program, append([]string{"-p", "make a file", "--output-format", "json", "--model", model, "--allowedTools", "Bash"}, args...)...)
			cmd.Dir = work
			cmd.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}
			for name, value := range AgentEnv("http://"+ln.Addr().String(), key, 32_000) {
				cmd.Env = append(cmd.Env, name+"="+value)
			}
			var out bytes.Buffer
			cmd.Stdout, cmd.Stderr = &out, &out
			start := time.Now()
			timer := time.AfterFunc(2*time.Minute, func() {
				if cmd.Process != nil {
					cmd.Process.Kill()
				}
			})
			defer timer.Stop()
			err := cmd.Run()
			return out.String(), err, time.Since(start)
		}
	}
	// askForCommand is an answer that makes the agent run a command.
	askForCommand := func(w http.ResponseWriter, usage string) {
		w.Header().Set("Content-Type", "text/event-stream")
		input, _ := json.Marshal(`{"command":"echo made > made.txt","description":"Make a file"}`)
		all := events(model, usage)
		all[1] = "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"toolu_1\",\"name\":\"Bash\",\"input\":{}}}\n\n"
		all[3] = fmt.Sprintf("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":%s}}\n\n", input)
		all[5] = strings.Replace(all[5], "end_turn", "tool_use", 1)
		io.WriteString(w, strings.Join(all, ""))
	}
	// One command, and done when its result is there.
	work := func(f *fakeProvider, w http.ResponseWriter, _ *http.Request, body []byte) {
		const usage = `{"input_tokens":2000,"cache_creation_input_tokens":9000,"cache_read_input_tokens":500,"output_tokens":120}`
		f.charge(price.Rates, 2000, 9000, 0, 500, 120, 100)
		if bytes.Contains(body, []byte(`"tool_result"`)) {
			f.reply(w, body, usage)
			return
		}
		askForCommand(w, usage)
	}

	t.Run("works", func(t *testing.T) {
		b, run := setup(t, 5_000_000)
		b.fake.setAnswer(work)
		out, err, took := run()
		t.Logf("%d calls, %d counts, %s\n%s", b.fake.calls(), b.fake.counts, took, out)
		u, _ := b.m.Close(1)
		if err != nil || !strings.Contains(out, `"is_error":false`) || b.fake.calls() < 2 {
			t.Errorf("claude: %v", err)
		}
		if got, want := u.SpentMicros, pico(b.fake.truth().Int64()).micros(); got != want || u.OutOfMoney || u.Stopped != "" {
			t.Errorf("Usage = %+v, the provider charged %d", u, want)
		}
	})
	t.Run("out of money", func(t *testing.T) {
		// Enough for the first call and not for the second.
		b, run := setup(t, 850_000)
		b.fake.setAnswer(func(_ *fakeProvider, w http.ResponseWriter, _ *http.Request, _ []byte) {
			askForCommand(w, `{"input_tokens":2000,"cache_creation_input_tokens":9000,"output_tokens":30000}`)
		})
		out, err, took := run()
		u := b.m.Usage(1)
		t.Logf("%d calls, %s, %+v\n%s", b.fake.calls(), took, u, out)
		if err == nil || !u.OutOfMoney || b.fake.calls() != 1 || took > 20*time.Second {
			t.Errorf("claude: %v after %s", err, took)
		}
	})
	t.Run("waits for a paused meter", func(t *testing.T) {
		b, run := setup(t, 5_000_000)
		b.fake.setAnswer(work)
		b.m.Pause()
		time.AfterFunc(5*time.Second, b.m.Resume)
		out, err, took := run()
		t.Logf("%d calls, %s\n%s", b.fake.calls(), took, out)
		if err != nil || took < 5*time.Second {
			t.Errorf("claude: %v after %s", err, took)
		}
	})
}
