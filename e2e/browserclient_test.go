//go:build e2e

// browserclient_test.go drives a real Chrome for browser_test.go. It speaks
// the DevTools protocol over --remote-debugging-pipe: the same JSON messages a
// WebSocket would carry, NUL-delimited on file descriptors 3 and 4, so it
// needs no dependency. It clicks and types through the browser's own input
// events, never by calling into the page.
package e2e

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// browserWait is how long a page gets to show what a step waits for.
const browserWait = 20 * time.Second

// findBrowser returns a Chrome-family binary: the one LODE_E2E_BROWSER names,
// one on PATH, or one Playwright downloaded. It returns "" when the machine
// has none.
func findBrowser() string {
	if bin := os.Getenv("LODE_E2E_BROWSER"); strings.Contains(bin, "/") {
		return bin
	}
	for _, name := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser"} {
		if path, err := exec.LookPath(name); err == nil {
			return path
		}
	}
	home, _ := os.UserHomeDir()
	for _, pattern := range []string{
		filepath.Join(os.Getenv("PLAYWRIGHT_BROWSERS_PATH"), "chromium-*/chrome-linux*/chrome"),
		filepath.Join(home, ".cache/ms-playwright/chromium-*/chrome-linux*/chrome"),
		filepath.Join(home, "Library/Caches/ms-playwright/chromium-*/chrome-mac*/*.app/Contents/MacOS/*"),
		"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
	} {
		if found, _ := filepath.Glob(pattern); len(found) > 0 {
			return slices.Max(found)
		}
	}
	return ""
}

// cdpMessage is one protocol message in either direction: a command (ID,
// Method, Params), its reply (ID, Result, Error) or an event (Method, Params).
type cdpMessage struct {
	ID        int             `json:"id,omitempty"`
	Method    string          `json:"method,omitempty"`
	Params    json.RawMessage `json:"params,omitempty"`
	SessionID string          `json:"sessionId,omitempty"`
	Result    json.RawMessage `json:"result,omitempty"`
	Error     *struct {
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

// browserPage is one tab of a running browser.
type browserPage struct {
	t       *testing.T
	in      io.Writer
	session string

	mu      sync.Mutex
	nextID  int
	replies map[int]chan cdpMessage
	errors  []string // what the page threw or the browser refused
}

// openBrowser starts bin headless with a throwaway profile and opens a tab.
func openBrowser(t *testing.T, bin string) *browserPage {
	t.Helper()
	fromTest, toBrowser, err := os.Pipe()
	if err != nil {
		t.Fatalf("browser pipe: %v", err)
	}
	fromBrowser, toTest, err := os.Pipe()
	if err != nil {
		t.Fatalf("browser pipe: %v", err)
	}
	var stderr strings.Builder
	cmd := exec.Command(bin,
		"--headless=new", "--remote-debugging-pipe", "--user-data-dir="+t.TempDir(),
		"--no-sandbox", "--no-first-run", "--no-default-browser-check", "--no-proxy-server",
		"--disable-gpu", "--disable-dev-shm-usage", "--disable-extensions",
		"--disable-background-networking", "--disable-sync", "--window-size=1280,900", "about:blank")
	cmd.ExtraFiles = []*os.File{fromTest, toTest}
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start %s: %v", bin, err)
	}
	fromTest.Close()
	toTest.Close()
	p := &browserPage{t: t, in: toBrowser, replies: map[int]chan cdpMessage{}}
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		p.read(fromBrowser)
	}()
	t.Cleanup(func() {
		// Its processes write to the profile until they end, which the test
		// then removes
		toBrowser.Close()
		select {
		case <-gone:
		case <-time.After(5 * time.Second):
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
		fromBrowser.Close()
		if t.Failed() && p.session == "" {
			t.Logf("%s wrote:\n%s", bin, stderr.String())
		}
	})

	var target struct{ TargetID, SessionID string }
	p.call("Target.createTarget", map[string]any{"url": "about:blank"}, &target)
	p.call("Target.attachToTarget", map[string]any{"targetId": target.TargetID, "flatten": true}, &target)
	p.session = target.SessionID
	p.call("Runtime.enable", nil, nil)
	p.call("Log.enable", nil, nil)
	return p
}

// read hands each reply to the call that waits for it and keeps the errors
// the page reports.
func (p *browserPage) read(from io.Reader) {
	r := bufio.NewReader(from)
	for {
		raw, err := r.ReadBytes(0)
		if err != nil {
			p.mu.Lock()
			for id, reply := range p.replies {
				close(reply)
				delete(p.replies, id)
			}
			p.replies = nil
			p.mu.Unlock()
			return
		}
		var msg cdpMessage
		if json.Unmarshal(raw[:len(raw)-1], &msg) != nil {
			continue
		}
		p.mu.Lock()
		if reply := p.replies[msg.ID]; reply != nil {
			delete(p.replies, msg.ID)
			reply <- msg
		}
		if e := pageError(msg); e != "" {
			p.errors = append(p.errors, e)
		}
		p.mu.Unlock()
	}
}

// pageError is the error an event reports: an exception nothing caught, or
// something the browser refused, such as a script the page's policy forbids.
func pageError(msg cdpMessage) string {
	switch msg.Method {
	case "Runtime.exceptionThrown", "Log.entryAdded":
	default:
		return ""
	}
	var event struct {
		ExceptionDetails struct {
			Text      string
			Exception struct{ Description string }
		}
		Entry struct{ Level, Text, URL string }
	}
	if err := json.Unmarshal(msg.Params, &event); err != nil {
		return "unreadable error event: " + string(msg.Params)
	}
	if msg.Method == "Runtime.exceptionThrown" {
		return event.ExceptionDetails.Text + " " + event.ExceptionDetails.Exception.Description
	}
	if event.Entry.Level != "error" {
		return ""
	}
	return event.Entry.Text + " " + event.Entry.URL
}

// call sends one command and decodes its reply into out, when given.
func (p *browserPage) call(method string, params map[string]any, out any) {
	p.t.Helper()
	if params == nil {
		params = map[string]any{}
	}
	raw, err := json.Marshal(params)
	if err != nil {
		p.t.Fatalf("%s: %v", method, err)
	}
	reply := make(chan cdpMessage, 1)
	p.mu.Lock()
	p.nextID++
	msg := cdpMessage{ID: p.nextID, Method: method, Params: raw, SessionID: p.session}
	gone := p.replies == nil
	if !gone {
		p.replies[msg.ID] = reply
	}
	p.mu.Unlock()
	if gone {
		p.t.Fatalf("%s: the browser has ended", method)
	}
	raw, err = json.Marshal(msg)
	if err != nil {
		p.t.Fatalf("%s: %v", method, err)
	}
	if _, err := p.in.Write(append(raw, 0)); err != nil {
		p.t.Fatalf("%s: %v", method, err)
	}
	select {
	case msg, ok := <-reply:
		switch {
		case !ok:
			p.t.Fatalf("%s: the browser ended", method)
		case msg.Error != nil:
			p.t.Fatalf("%s: %s", method, msg.Error.Message)
		case out != nil:
			if err := json.Unmarshal(msg.Result, out); err != nil {
				p.t.Fatalf("%s: %v", method, err)
			}
		}
	case <-time.After(browserWait):
		p.t.Fatalf("%s: no answer from the browser", method)
	}
}

// eval returns what a JavaScript expression gives in the page, as a string.
// An expression that throws gives "", since a page between two documents has
// nothing to read.
func (p *browserPage) eval(expr string) string {
	p.t.Helper()
	var out struct{ Result struct{ Value string } }
	p.call("Runtime.evaluate", map[string]any{
		"expression":    "(() => { try { return String(" + expr + ") } catch { return '' } })()",
		"returnByValue": true,
	}, &out)
	return out.Result.Value
}

// until repeats step until it reports true, and fails naming what it waited
// for, with the page as it stood.
func (p *browserPage) until(what string, step func() bool) {
	p.t.Helper()
	for deadline := time.Now().Add(browserWait); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if step() {
			return
		}
	}
	p.t.Fatalf("%s: not on %s, which reads:\n%s", what, p.eval("location.href"), p.eval("document.body.innerText"))
}

// open goes to a URL, as typing it in the address bar does.
func (p *browserPage) open(url string) {
	p.t.Helper()
	p.call("Page.navigate", map[string]any{"url": url}, nil)
}

// at waits until the page's address is path.
func (p *browserPage) at(path string) {
	p.t.Helper()
	p.until("address "+path, func() bool { return p.eval("location.pathname") == path })
}

// see waits until an element matching selector reads text, or holds it.
func (p *browserPage) see(selector, text string) {
	p.t.Helper()
	expr := fmt.Sprintf("[...document.querySelectorAll(%s)].some((el) => el.checkVisibility() && el.innerText.includes(%s))",
		strconv.Quote(selector), strconv.Quote(text))
	p.until(fmt.Sprintf("%s reading %q", selector, text), func() bool { return p.eval(expr) == "true" })
}

// aim is how long a reader takes to click what has just appeared. An act does
// not count a click in its first 600 ms (web/app/src/hooks/use-aimed.ts).
const aim = 700 * time.Millisecond

// click presses the mouse on the element that matches selector and is named
// name, once it is on screen, enabled and not covered, and has been for a moment.
func (p *browserPage) click(selector, name string) {
	p.t.Helper()
	expr := fmt.Sprintf(`(() => {
		const el = [...document.querySelectorAll(%s)].find((el) =>
			(el.getAttribute("aria-label") ?? el.innerText).trim() === %s && el.checkVisibility() && !el.disabled)
		el.scrollIntoView({ block: "center", behavior: "instant" })
		const box = el.getBoundingClientRect()
		const [x, y] = [box.x + box.width / 2, box.y + box.height / 2]
		return el.contains(document.elementFromPoint(x, y)) ? JSON.stringify({ x, y }) : ""
	})()`, strconv.Quote(selector), strconv.Quote(name))
	var point struct{ X, Y float64 }
	there := func() bool { return json.Unmarshal([]byte(p.eval(expr)), &point) == nil }
	what := fmt.Sprintf("%s named %q", selector, name)
	p.until(what, there)
	time.Sleep(aim)
	p.until(what, there)
	for _, event := range []string{"mousePressed", "mouseReleased"} {
		p.call("Input.dispatchMouseEvent", map[string]any{
			"type": event, "x": point.X, "y": point.Y, "button": "left", "clickCount": 1,
		}, nil)
	}
}

// write types text where the cursor is.
func (p *browserPage) write(text string) {
	p.t.Helper()
	p.call("Input.insertText", map[string]any{"text": text}, nil)
}

// noErrors fails when a page reported an error since the browser opened.
func (p *browserPage) noErrors() {
	p.t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, e := range p.errors {
		p.t.Errorf("the page reported an error: %s", e)
	}
}
