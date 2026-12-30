//go:build e2e

// browser_test.go drives the built web app in a real browser against the real
// server (WL-REQ-1303): signing in, reading a spec, changing a rule in it,
// comparing the change with the accepted text, accepting it, following
// addresses the web interface once had (WL-RULE-1306), and reading its pages
// on a narrow screen in both themes (WL-REQ-1761).
//
// It needs the app's build and a Chrome-family browser, and skips without
// them. `make test-browser` and CI set LODE_E2E_BROWSER, and then it fails.
package e2e

import (
	"context"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/oidc/oidctest"
	"github.com/sunstoneinstitute/worklode/internal/store"
	"github.com/sunstoneinstitute/worklode/internal/webapp"
)

func TestBrowser(t *testing.T) {
	missing := t.Skip
	if os.Getenv("LODE_E2E_BROWSER") != "" {
		missing = t.Fatal
	}
	if !webapp.Built() {
		missing("the web app is not built into this binary: run `make test-browser`")
	}
	bin := findBrowser()
	if bin == "" {
		missing("no Chrome or Chromium found: install one, or set LODE_E2E_BROWSER to its path")
	}

	ctx := context.Background()
	st := store.OpenTestStore(t)
	iss := oidctest.NewIssuer(t)
	loginAs(iss, "alice")
	srv := httptest.NewUnstartedServer(nil)
	base := "http://" + srv.Listener.Addr().String()
	handler, _, err := api.NewServer(st, api.Config{
		BootstrapToken: bootstrapToken,
		OIDCIssuer:     iss.URL(),
		OIDCClientID:   iss.ClientID,
		PublicURL:      base, // where the login sends the browser back to
		SessionSecret:  "e2e-session-secret",
	})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	srv.Config.Handler = handler
	srv.Start()
	t.Cleanup(srv.Close) // after the browser is gone, which holds an event stream open

	// 1. A person who opens the app is sent to sign in, and lands on Home.
	p := openBrowser(t, bin)
	p.open(base + "/")
	p.see("h1", "Home")
	p.at("/")

	// Their project has one accepted spec with one rule in it.
	admin := cli.NewClient(cli.Config{ServerURL: srv.URL, Token: bootstrapToken})
	if _, _, err := admin.CreateProject(ctx, model.CreateProjectInput{ID: "web", Name: "Web Project", Key: "WEB"}); err != nil {
		t.Fatalf("create project: %v", err)
	}
	tok, _, err := admin.CreateToken(ctx, "alice", "e2e browser", nil)
	if err != nil {
		t.Fatalf("create token for alice: %v", err)
	}
	alice := cli.NewClient(cli.Config{ServerURL: srv.URL, Token: tok.Token})
	spec, _, err := alice.CreateDoc(ctx, model.CreateDocInput{
		Project: "web", Kind: "spec", Number: 1, Slug: "lamps", Owner: "alice",
		Body: "# Lamps\n\n## 1. Colour {#sec-1}\n\nEvery lamp is green.\n",
	})
	if err != nil {
		t.Fatalf("create spec: %v", err)
	}
	if _, _, err := alice.AcceptDoc(ctx, spec.ID); err != nil {
		t.Fatalf("accept spec: %v", err)
	}

	// 2. They read the spec and open the rule's editor from it.
	p.open(base + "/projects/web/spec/1")
	p.see("h1", "Lamps")
	p.see("[aria-label='Text of 1. Colour']", "Every lamp is green.")
	rule := p.eval(`document.querySelector("a[aria-label^='Edit WEB-']").getAttribute("aria-label").slice(5)`)
	p.click("a", "Edit "+rule)

	// 3. They change its text and save.
	// It can be edited once the page holds the lock.
	p.click("[aria-label='Body'][contenteditable='true'] p", "Every lamp is green.")
	p.call("Input.dispatchKeyEvent", map[string]any{"type": "keyDown", "key": "End", "code": "End", "windowsVirtualKeyCode": 35}, nil)
	p.write(" It dims at night.")
	p.click("button", "Save")
	p.until("the change saved", func() bool {
		return p.eval(`[...document.querySelectorAll("button")].find((b) => b.innerText === "Save").disabled`) == "true"
	})
	p.click("button", "Close")

	// 4. The rule's page shows the draft against the accepted version.
	p.see("h1", rule)
	p.see("main", "Draft v2 against accepted v1")
	p.see("ins", "It dims at night.")

	// 5. They accept it, and the spec reads the new text.
	p.click("button", "Accept")
	p.click("button", "Confirm")
	p.see("main", "accepted")
	p.open(base + "/projects/web/spec/1")
	p.see("[aria-label='Text of 1. Colour']", "Every lamp is green. It dims at night.")

	// 6. Addresses the web interface once had lead to today's pages.
	for _, old := range []struct{ address, now, shows string }{
		{"/docs/WEB-SPEC-1", "/projects/web/spec/1", "Lamps"},
		{"/docs/ref/WEB-SPEC-1", "/projects/web/spec/1", "Lamps"},
		{"/rules/" + rule, "/projects/web/rule/1", rule},
		{"/knowledge", "/docs", "Documents"},
		{"/intake", "/ideas", "New idea"},
	} {
		p.open(base + old.address)
		p.at(old.now)
		p.see("main", old.shows)
	}

	// 7. A select and a menu open without a style the page's policy blocks
	// (WL-REQ-1304), which noErrors reports.
	p.open(base + "/tasks")
	p.click("[role='combobox']", "Project")
	p.see("[role='option']", "Web Project")
	p.open(base + "/projects/web")
	p.click("[aria-haspopup='menu']", "More project pages")
	p.see("[role='menuitem']", "Deleted")

	// 8. On a phone no page scrolls sideways, and all text is readable in
	// either theme.
	p.call("Emulation.setDeviceMetricsOverride", map[string]any{"width": 320, "height": 640, "deviceScaleFactor": 1, "mobile": false}, nil)
	for _, theme := range []string{"light", "dark"} {
		p.eval(`localStorage.setItem("worklode.theme", "` + theme + `")`)
		for _, page := range []struct{ path, shows string }{
			{"/", "Home"},
			{"/tasks", "Tasks"},
			{"/projects/web", "Web Project"},
			{"/projects/web/tasks", "Tasks"},
			{"/projects/web/crew", "Crew"},
			{"/projects/web/progress", "Lamps"},
			{"/projects/web/spec/1", "Every lamp is green."},
			{"/projects/web/rule/1", rule},
			{"/ideas/new", "New idea"},
		} {
			p.open(base + page.path)
			p.see("main", page.shows)
			if found := p.eval(layoutFaults); found != "none" {
				t.Errorf("%s in the %s theme at 320px:\n%s", page.path, theme, found)
			}
		}
	}
	p.noErrors()
}

// layoutFaults lists what breaks WL-REQ-1761 on the open page, or is "none":
// scrolling sideways, and text under 4.5:1 against what is behind it (3:1 when
// large).
// A canvas turns each CSS colour into RGB.
const layoutFaults = `(() => {
	const faults = []
	const over = document.scrollingElement.scrollWidth - innerWidth
	if (over > 0) faults.push("scrolls sideways by " + over + "px")
	const canvas = document.createElement("canvas").getContext("2d", { willReadFrequently: true })
	const paint = (colours) => {
		canvas.fillStyle = "#fff"
		canvas.fillRect(0, 0, 1, 1)
		for (const c of colours) { canvas.fillStyle = c; canvas.fillRect(0, 0, 1, 1) }
		const [r, g, b] = [...canvas.getImageData(0, 0, 1, 1).data].map((v) => v / 255)
			.map((v) => v <= 0.03928 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4)
		return 0.2126 * r + 0.7152 * g + 0.0722 * b + 0.05
	}
	const texts = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT)
	while (texts.nextNode()) {
		const text = texts.currentNode.data.trim(), el = texts.currentNode.parentElement, box = el.getBoundingClientRect()
		if (!text || box.width < 2 || box.height < 2 || !el.checkVisibility({ opacityProperty: true, visibilityProperty: true })) continue
		if (el.closest("[disabled], [aria-disabled=true], [aria-hidden=true]")) continue
		const behind = []
		for (let e = el; e; e = e.parentElement) behind.unshift(getComputedStyle(e).backgroundColor)
		const style = getComputedStyle(el), size = parseFloat(style.fontSize)
		const back = paint(behind), fore = paint([...behind, style.color])
		const ratio = Math.max(back, fore) / Math.min(back, fore)
		if (ratio < (size >= 24 || (size >= 18.66 && style.fontWeight >= 700) ? 3 : 4.5)) faults.push(ratio.toFixed(2) + ":1 " + text.slice(0, 40))
	}
	return faults.join("\n") || "none"
})()`
