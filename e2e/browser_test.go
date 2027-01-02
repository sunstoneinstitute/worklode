//go:build e2e

// browser_test.go drives the built web app in a real browser against the real
// server (WL-REQ-1303): signing in, reading a spec, changing a rule in it,
// comparing the change with the accepted text, accepting it, following
// addresses the web interface once had (WL-RULE-1306), reading its pages on a
// narrow screen in both themes (WL-REQ-1761), being told that the open page is
// out of date (WL-REQ-1997), and acting at several widths.
//
// It needs the app's build and a Chrome-family browser, and skips without
// them. `make test-browser` and CI set LODE_E2E_BROWSER, and then it fails.
package e2e

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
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
	serve := func(intake string) http.Handler {
		handler, _, err := api.NewServer(st, api.Config{
			BootstrapToken: bootstrapToken,
			OIDCIssuer:     iss.URL(),
			OIDCClientID:   iss.ClientID,
			PublicURL:      base, // where the login sends the browser back to
			SessionSecret:  "e2e-session-secret",
			IntakeProject:  intake,
		})
		if err != nil {
			t.Fatalf("new server: %v", err)
		}
		return handler
	}
	// The project shared ideas go to has to exist before a server can use it
	first := httptest.NewServer(serve(""))
	_, _, err := cli.NewClient(cli.Config{ServerURL: first.URL, Token: bootstrapToken}).
		CreateProject(ctx, model.CreateProjectInput{ID: "ideas", Name: "Ideas", Key: "IDEA"})
	first.Close()
	if err != nil {
		t.Fatalf("create the intake project: %v", err)
	}
	srv.Config.Handler = serve("ideas")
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

	// 8. On a phone no page scrolls sideways, not even one whose names have no
	// space to break at (WL-REQ-335), and in either theme all text is readable
	// and every control and the mark of focus can be seen.
	long := func(start string, n int) string { return start + strings.Repeat("rheinufer", n/9) }
	if _, _, err := admin.CreateActor(ctx, model.CreateActorInput{ID: "long", Kind: "human", DisplayName: long("Person", 80)}); err != nil {
		t.Fatalf("create actor: %v", err)
	}
	if _, _, err := admin.CreateProject(ctx, model.CreateProjectInput{ID: "long", Name: long("Project", 120), Key: "LONG"}); err != nil {
		t.Fatalf("create project: %v", err)
	}
	if _, _, err := admin.AddCrewMember(ctx, "long", "long", "member", false, false); err != nil {
		t.Fatalf("add to crew: %v", err)
	}
	if _, _, err := alice.CreateDoc(ctx, model.CreateDocInput{
		Project: "long", Kind: "spec", Number: 1, Slug: "long", Owner: "long",
		Body: model.Markdown("# " + long("Spec", 200) + "\n\n## 1. " + long("Rule", 200) + " {#sec-1}\n\nSee https://example.org/" + long("page", 200) + ".\n"),
	}); err != nil {
		t.Fatalf("create spec: %v", err)
	}
	code := "`" + long("code", 200) + "`"
	if _, _, err := alice.CreateDoc(ctx, model.CreateDocInput{
		Project: "long", Kind: "plan", Number: 1, Slug: "shapes", Owner: "long",
		Body: model.Markdown("# Shapes\n\n> Quoted " + code + "\n\n::: {.callout-note}\nNoted " + code + "\n:::\n\n" +
			"- [ ] Plain task\n- [x] Task <kbd>T</kbd>\n\n1. Plain\n2. Key <kbd>K</kbd>\n3. Last\n\n" +
			"```\n" + long("line", 200) + "\n```\n\n| A | B |\n|---|---|\n| " + code + " | b |\n\n| A | B |\n|---|---|\n| " + code + " <kbd>K</kbd> | b |\n\n```mermaid\nflowchart LR\n  A[A box with a label of several words] -->|and a line with one| B{Is it held?}\n```\n\n" +
			"```python\n@wraps\nclass Lamp(int):\n    def glow(self, n=12): return \"on\"  # note\n```\n\n```diff\n-old\n+new\n```\n\n<details><summary>More</summary>\n\n```go\nreturn 12 // note\n```\n\n</details>\n"),
	}); err != nil {
		t.Fatalf("create plan: %v", err)
	}
	task, _, err := alice.CreateTask(ctx, model.CreateTaskInput{Project: "long", Title: model.Markdown(long("Task", 200)), Body: "Text", Priority: "high", Kind: "feature"})
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	if _, _, err := admin.AssignTask(ctx, task.ID, "long"); err != nil {
		t.Fatalf("assign task: %v", err)
	}
	idea, _, err := alice.CreateIdea(ctx, model.CreateIdeaInput{Title: model.Markdown(long("Idea", 200)), Body: model.Markdown(long("Pitch", 200)), Type: "story-pitch", StoryType: "data-story"})
	if err != nil {
		t.Fatalf("create idea: %v", err)
	}
	if _, _, err := alice.ShareIdea(ctx, idea.ID); err != nil {
		t.Fatalf("share idea: %v", err)
	}
	p.call("Emulation.setDeviceMetricsOverride", map[string]any{"width": 320, "height": 640, "deviceScaleFactor": 1, "mobile": false}, nil)
	for _, theme := range []string{"light", "dark"} {
		p.eval(`localStorage.setItem("worklode.theme", "` + theme + `")`)
		for _, page := range []struct{ path, shows string }{
			{"/", "Home"},
			{"/tasks", "Tasks"},
			{"/intake", "Idearheinufer"},
			{"/projects/web", "Web Project"},
			{"/projects/web/tasks", "Tasks"},
			{"/projects/web/crew", "Crew"},
			{"/projects/web/progress", "Lamps"},
			{"/projects/web/spec/1", "Every lamp is green."},
			{"/projects/web/rule/1", rule},
			{"/projects/web/deliverables/new", "Declare a deliverable"},
			{"/ideas/new", "New idea"},
			{"/projects", "Projectrheinufer"},
			{"/projects/long", "Taskrheinufer"},
			{"/projects/long/crew", "Personrheinufer"},
			{"/ideas", "Idearheinufer"},
			{"/ideas/" + idea.ID + "/intake", "Pitchrheinufer"},
			{"/tasks/" + task.ID, "Personrheinufer"},
			{"/projects/long/spec/1", "Rulerheinufer"},
			{"/projects/long/rule/1", "Rulerheinufer"},
			{"/projects/long/plan/1", "Quoted coderheinufer"},
		} {
			p.open(base + page.path)
			p.see("main", page.shows)
			if found := p.eval(layoutFaults); found != "none" {
				t.Errorf("%s in the %s theme at 320px:\n%s", page.path, theme, found)
			}
		}
	}

	// The items of a list stand in line, whether the editor has a block for
	// them or the server drew them, and what scrolls is a stop for Tab.
	p.open(base + "/projects/long/plan/1")
	for want, script := range map[string]string{
		"1": `new Set([...["Plain task", "Task", "Plain", "Key", "Last"]].map((text) => {
			const texts = document.createTreeWalker(document.querySelector(".bn-view"), NodeFilter.SHOW_TEXT)
			const range = document.createRange()
			while (texts.nextNode()) if (texts.currentNode.data.trim() === text) { range.selectNode(texts.currentNode); break }
			return Math.round(range.getBoundingClientRect().left)
		})).size`,
		// Measured with the styles they are drawn with, labels fit their shapes
		// (WL-REQ-1304). noErrors reports a style the policy blocks.
		"true": `[...document.querySelectorAll(".bn-drawing .node")].every((node) => {
			const [shape, label] = [".label-container", "foreignObject > *"].map((part) => node.querySelector(part).getBoundingClientRect())
			return Math.abs(shape.left + shape.right - label.left - label.right) < 2 && Math.abs(shape.top + shape.bottom - label.top - label.bottom) < 2
		}) && document.querySelectorAll(".bn-drawing .node").length === 2`,
		// The theme loop above measures each colour against what is behind it
		"comment function inserted keyword number string removed type": `["comment.hl-c1", "function.hl-nf", "inserted.hl-gi", "keyword.hl-k", "number.hl-mi", "string.hl-s2", "removed.hl-gd", "type.hl-nc"]
			.filter((part) => document.querySelector(".bn-view pre " + part.slice(part.indexOf(".")))).map((part) => part.split(".")[0]).join(" ")`,
		"Code, Table, Table, Code": `[...document.querySelectorAll(".bn-view [tabindex='0'][role=group]")].map((box) => box.ariaLabel).join(", ")`,
	} {
		p.until("the plan shows "+want, func() bool { return p.eval(script) == want })
	}

	// 9. When somebody changes a document behind its open page, the page says so
	// at once when its reader comes back to it, and Reload shows the new text
	// (WL-REQ-1997). The notice is as readable as the page.
	plan, _, err := alice.CreateDoc(ctx, model.CreateDocInput{Project: "web", Kind: "plan", Number: 1, Slug: "hang", Owner: "alice", Body: "# Hang the lamps\n\nIn the hall.\n"})
	if err != nil {
		t.Fatalf("create plan: %v", err)
	}
	p.call("Emulation.setDeviceMetricsOverride", map[string]any{"width": 390, "height": 800, "deviceScaleFactor": 1, "mobile": false}, nil)
	for theme, place := range map[string]string{"light": "In the kitchen.", "dark": "In the yard."} {
		p.eval(`localStorage.setItem("worklode.theme", "` + theme + `")`)
		p.open(base + "/projects/web/plan/1")
		p.see("h1", "Hang the lamps")
		if _, _, err := alice.UpdateDocBody(ctx, plan.ID, model.UpdateDocBodyInput{Body: model.Markdown("# Hang the lamps\n\n" + place + "\n")}); err != nil {
			t.Fatalf("edit plan: %v", err)
		}
		p.eval(`dispatchEvent(new Event("visibilitychange"))`)
		p.see("[data-sonner-toast]", "WEB-PLAN-1 has changed since you opened it.")
		if found := p.eval(layoutFaults); found != "none" {
			t.Errorf("the change notice in the %s theme at 390px:\n%s", theme, found)
		}
		p.click("[data-sonner-toast] button", "Reload")
		p.see("main", place)
	}

	// 10. At any width a button that asks first keeps its question in the
	// window (WL-REQ-1337): where the Progress row is stacked, and beside it.
	for _, width := range []int{390, 720, 1040} {
		p.call("Emulation.setDeviceMetricsOverride", map[string]any{"width": width, "height": 800, "deviceScaleFactor": 1, "mobile": false}, nil)
		p.open(base + "/projects/web/progress")
		p.click("button", "Plan")
		p.see("[role='group']", "Create a planning task for")
		if box := p.eval(`(({ left, right }) => left >= 0 && right <= innerWidth ? "inside" : left + " to " + right)(document.querySelector("[role='group'][aria-busy]").getBoundingClientRect())`); box != "inside" {
			t.Errorf("the question of Plan at %dpx is from %s", width, box)
		}
		p.click("button", "Cancel")
	}
	p.noErrors()
}

// layoutFaults lists what breaks WL-REQ-1761 on the open page, or is "none":
// scrolling sideways, text under 4.5:1 against what is behind it (3:1 when
// large), and a control's outline or its mark of focus under 3:1.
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
	const contrast = (behind, colour) => {
		const back = paint(behind), fore = paint([...behind, colour])
		return Math.max(back, fore) / Math.min(back, fore)
	}
	const fills = (el) => {
		const found = []
		for (let e = el; e; e = e.parentElement) found.unshift(getComputedStyle(e).backgroundColor)
		return found
	}
	const shown = (el) => {
		const box = el.getBoundingClientRect()
		return box.width >= 2 && box.height >= 2 && el.checkVisibility({ opacityProperty: true, visibilityProperty: true }) && !el.closest("[disabled], [aria-disabled=true], [aria-hidden=true]")
	}
	const texts = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT)
	while (texts.nextNode()) {
		const text = texts.currentNode.data.trim(), el = texts.currentNode.parentElement
		if (!text || !shown(el)) continue
		const style = getComputedStyle(el), size = parseFloat(style.fontSize)
		const ratio = contrast(fills(el), style.color)
		if (ratio < (size >= 24 || (size >= 18.66 && style.fontWeight >= 700) ? 3 : 4.5)) faults.push(ratio.toFixed(2) + ":1 " + text.slice(0, 40))
	}

	// An outline is measured against what the control stands on. The browser
	// draws a checkbox and a radio button, and sees to their outline. The edge
	// of a card that is a link is decoration.
	const outline = (el) => {
		const style = getComputedStyle(el)
		return parseFloat(style.borderBottomWidth) > 0 && style.borderBottomColor !== style.backgroundColor ? contrast(fills(el.parentElement), style.borderBottomColor) : 1
	}
	const marks = (el) => {
		const style = getComputedStyle(el)
		return [
			["outline", style.outlineStyle === "none" ? "none" : style.outlineColor],
			["border", style.borderBottomColor],
			...style.boxShadow.split(/,(?![^(]*\))/).map((shadow) => ["shadow", shadow.trim().split(/ (?=-?[\d.]+px)/)[0]]),
		].filter(([, colour]) => colour !== "none").map(([part, colour]) => part + "|" + colour)
	}
	const named = (el) => el.tagName.toLowerCase() + " " + (el.getAttribute("aria-label") || el.textContent.trim() || el.name || el.id).slice(0, 40)
	for (const el of document.querySelectorAll("a[href], button, input, select, textarea, summary, [tabindex='0'], [contenteditable=true]")) {
		if (!shown(el)) continue
		const box = el.closest("[data-slot=input-group], .bn-field") ?? el
		const field = el.matches("input:not([type=checkbox], [type=radio]), select, textarea, [contenteditable=true]")
		const drawn = outline(box)
		if (drawn < 3 && (field || (drawn > 1 && el.matches("button, [data-slot=button]")))) faults.push("outline " + drawn.toFixed(2) + ":1 " + named(el))
		const rest = [...marks(el), ...marks(box)]
		el.focus({ focusVisible: true })
		// A row of tabs hands it on to the open one
		if (document.activeElement !== el) { document.activeElement.blur(); continue }
		// The mark fades in
		for (const fade of document.getAnimations()) if (fade instanceof CSSTransition) fade.finish()
		const mark = Math.max(1, ...[...marks(el), ...marks(box)].filter((mark) => !rest.includes(mark)).map((mark) => contrast(fills(box.parentElement), mark.split("|")[1])))
		if (mark < 3) faults.push("focus " + mark.toFixed(2) + ":1 " + named(el))
		el.blur()
	}
	return faults.join("\n") || "none"
})()`
