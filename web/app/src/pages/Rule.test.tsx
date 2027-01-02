import { act, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { http, HttpResponse } from "msw"
import { describe, expect, test, vi } from "vitest"
import { charToPos } from "@/editor/threads"
import { db } from "@/mocks/db"
import { server } from "@/mocks/node"
import { rulePages } from "@/mocks/pages/rule"
import { expectNoNotice, findNotice, look, onOurClock } from "@/test/notice"
import { renderApp } from "@/test/render"

const RULE = "/projects/p1/rule/11"
const heading = (name: string) => screen.findByRole("heading", { level: 1, name })
const part = (name: string) => screen.findByRole("region", { name })

test("a draft rule shows its facts, text and links", async () => {
  await renderApp(`${RULE}?view=draft`)
  await heading("WL-RULE-11: One icon font")
  const header = within(screen.getByRole("heading", { level: 1 }).closest("header")!)
  for (const chip of ["draft", "invariant", "version 2", "design"]) expect(header.getByText(chip)).toBeInTheDocument()
  expect(header.getByText("owner actor-1")).toBeInTheDocument()
  expect(header.getByRole("link", { name: "Edit" })).toHaveAttribute("href", `${RULE}/edit`)
  expect(document.title).toBe("WL-RULE-11: One icon font · Worklode")

  expect(within(await part("Text")).getByLabelText("Body")).toHaveTextContent("A page never loads an icon as an image.")
  expect(within(await part("Part of")).getByRole("link", { name: "WL-SPEC-4, section 2" })).toHaveAttribute("href", "/WL-SPEC-4#sec-2")
  expect(await part("Part of")).toHaveTextContent("heading level 2")
  const governs = await part("Tasks it governs")
  expect(within(governs).getByRole("link", { name: "WL-2" })).toHaveAttribute("href", "/tasks/WL-2")
  expect(governs).toHaveTextContent("Audit icon setreadyfrom its plan, at version 1")
  const edges = await part("Links to other rules")
  const [out, back] = within(edges).getAllByRole("listitem")
  expect(out).toHaveTextContent("This rule refines WL-REQ-10 Launch copy is reviewed (linked by hand)")
  expect(back).toHaveTextContent("WL-REQ-13 Copy needs two reviews supersedes this rule (read from the text)")
  const versions = within(await part("Versions")).getAllByRole("row")
  expect(versions[1]).toHaveTextContent("2One icon font2026-10-05 10:30no")
  expect(versions[2]).toHaveTextContent("1One icon set2026-09-01 09:00yes")
  expect(within(versions[2]).getByRole("link", { name: "One icon set" })).toHaveAttribute("href", `${RULE}/1`)
})

test("a user story names its kind in words and keeps its own ref", async () => {
  db.rules.push({ id: 14, ref: "WL-US-14", project: "p1", heading: "Sign in from a phone", kind: "userstory", status: "accepted" })
  await renderApp("/projects/p1/rule/14")
  await heading("WL-US-14: Sign in from a phone")
  expect(within(screen.getByRole("heading", { level: 1 }).closest("header")!).getByText("user story")).toBeInTheDocument()
})

const marks = (within: Element) => [...within.querySelectorAll("ins, del")].map((el) => `${el.tagName} ${el.textContent}`)

test("a draft of an accepted rule opens on its changes, and Draft shows its text alone", async () => {
  const { router } = await renderApp(RULE)
  const text = await part("Text")
  await within(text).findByLabelText("Body")
  expect(marks(text)).toEqual(["DEL set", "INS font", "INS A page never loads an icon as an image."])
  expect(marks(screen.getByRole("heading", { level: 1 }))).toEqual(["DEL One icon set", "INS One icon font"])
  expect(document.title).toBe("WL-RULE-11: One icon font · Worklode")
  expect(text).toHaveTextContent("Draft v2 against accepted v1")
  const show = within(within(text).getByRole("group", { name: "Show" }))
  expect(await part("Comments")).toHaveTextContent("To comment on the text, show it without the changes.")
  expect(show.getByRole("button", { name: "Changes" })).toHaveAttribute("aria-pressed", "true")

  await userEvent.click(show.getByRole("button", { name: "Draft" }))
  await heading("WL-RULE-11: One icon font")
  expect(router.state.location.searchStr).toBe("?view=draft")
  expect(within(text).getByLabelText("Body")).toHaveTextContent("Every icon comes from one font.")
  expect(marks(text)).toEqual([])
  expect(await part("Comments")).toHaveTextContent("Select text in the body to comment on it.")
  await userEvent.click(show.getByRole("button", { name: "Changes" }))
  await waitFor(() => expect(marks(text)).toHaveLength(3))
  expect(router.state.location.searchStr).toBe("")
})

test("a first draft and an accepted rule have nothing to compare", async () => {
  rulePages.older[11] = []
  const { router } = await renderApp(RULE)
  expect(within(await part("Text")).getByLabelText("Body")).toHaveTextContent("Every icon comes from one font.")
  expect(screen.queryByRole("group", { name: "Show" })).not.toBeInTheDocument()
  await router.navigate({ to: "/projects/p1/rule/10" as never })
  await heading("WL-REQ-10: Launch copy is reviewed")
  expect(screen.queryByRole("group", { name: "Show" })).not.toBeInTheDocument()
})

test.each(["withdrawn", "superseded"])("a %s rule shows its own text, not what a draft would change", async (status) => {
  db.rules.find((r) => r.id === 11)!.status = status
  await renderApp(RULE)
  const text = await part("Text")
  expect(await within(text).findByLabelText("Body")).toHaveTextContent("Every icon comes from one font.")
  await heading("WL-RULE-11: One icon font")
  expect(marks(text)).toEqual([])
  expect(text).not.toHaveTextContent("Draft")
  expect(screen.queryByRole("group", { name: "Show" })).not.toBeInTheDocument()
})

test("a version says whether it was accepted, or that nothing recorded it", async () => {
  Object.assign(rulePages.older[11][0], { accepted: false, accepted_unrecorded: true })
  await renderApp(RULE)
  const versions = within(await part("Versions")).getAllByRole("row")
  expect(versions[1]).toHaveTextContent("2One icon font2026-10-05 10:30no")
  expect(versions[2]).toHaveTextContent("1One icon set2026-09-01 09:00not recorded")
})

test("any two versions compare, the older one first", async () => {
  rulePages.details[11].version = 3
  rulePages.older[11].unshift({ version: 2, heading: "One icon set", body: "Every icon comes from one shared set.\n", created_at: "2026-09-02T09:00:00Z", accepted: false })
  const { router } = await renderApp(`${RULE}/1`)
  await userEvent.click(within(await part("Versions")).getByRole("link", { name: "1 to 2: what changed" }))
  await waitFor(() => expect(router.state.location.href).toBe(`${RULE}/2?view=1`))
  const text = await part("Text")
  await waitFor(() => expect(marks(text)).toEqual(["INS shared "]))
  expect(text).toHaveTextContent("This shows what changed from version 1 to version 2.")
  await userEvent.click(within(text).getByRole("link", { name: "Show version 2 alone" }))
  await waitFor(() => expect(marks(text)).toEqual([]))
  expect(router.state.location.href).toBe(`${RULE}/2`)
})

test("a comparison that cannot be made shows the new text and says so", async () => {
  await renderApp(`${RULE}?view=9`)
  const text = await part("Text")
  expect(await within(text).findByText("The changes could not be shown. This is the new text.")).toBeInTheDocument()
  expect(within(text).getByLabelText("Body")).toHaveTextContent("Every icon comes from one font.")
  expect(marks(text)).toEqual([])
})

test("a superseded plan is listed apart from the ones that cover the rule", async () => {
  await renderApp(RULE)
  const covered = await part("Covered by")
  expect(within(covered).getByRole("link", { name: "WL-PLAN-5" })).toHaveAttribute("href", "/WL-PLAN-5")
  const closed = within(covered).getByText("Superseded and withdrawn plans").closest("details")!
  expect(within(closed).getByText("WL-PLAN-6")).toBeInTheDocument()
  expect(closed).not.toHaveAttribute("open")
})

test("a reference to a rule opens its page inside the app", async () => {
  const { router } = await renderApp(RULE)
  await userEvent.click(within(await part("Links to other rules")).getByRole("link", { name: "WL-REQ-10" }))
  await heading("WL-REQ-10: Launch copy is reviewed")
  expect(router.state.location.pathname).toBe("/projects/p1/rule/10")
})

test("the owner accepts a draft in two steps", async () => {
  await renderApp(RULE)
  await userEvent.click(await screen.findByRole("button", { name: "Accept" }))
  await userEvent.click(within(screen.getByRole("group", { name: "Accept WL-RULE-11 v2" })).getByRole("button", { name: "Confirm" }))
  expect(await screen.findByText("accepted", { selector: "header *" })).toBeInTheDocument()
  await waitFor(() => expect(screen.queryByRole("button", { name: /Accept/ })).not.toBeInTheDocument())
})

test("a draft someone rewrote since is not accepted, and the page shows its new text", async () => {
  await renderApp(`${RULE}?view=draft`)
  expect(await screen.findByText("A page never loads an icon as an image.")).toBeInTheDocument()
  // In place: the version stays
  rulePages.details[11].body = "A page may load an icon as an image.\n"
  const accept = async (button: string, act: string) => {
    await userEvent.click(screen.getByRole("button", { name: button }))
    await userEvent.click(within(screen.getByRole("group", { name: act })).getByRole("button", { name: "Confirm" }))
  }
  await accept("Accept", "Accept WL-RULE-11 v2")
  expect(await screen.findByRole("alert")).toHaveTextContent("Nothing was accepted, because someone changed WL-RULE-11 after you read it. The page now has the newest version.")
  expect(screen.getByText("A page may load an icon as an image.")).toBeInTheDocument()
  expect(screen.getByText("draft", { selector: "header *" })).toBeInTheDocument()
  await accept("Accept as substantive", "Accept WL-RULE-11 v2 as substantive")
  expect(await screen.findByText("accepted", { selector: "header *" })).toBeInTheDocument()
})

test("accepting as substantive says so, and a refusal shows the server's reason", async () => {
  let sent: unknown
  server.use(
    http.post("/api/v1/rules/:id/accept", async ({ request }) => {
      sent = await request.json()
      return HttpResponse.json({ error: "the rule changed since you opened it" }, { status: 409 })
    }),
  )
  await renderApp(RULE)
  await userEvent.click(await screen.findByRole("button", { name: "Accept as substantive" }))
  await userEvent.click(within(screen.getByRole("group", { name: "Accept WL-RULE-11 v2 as substantive" })).getByRole("button", { name: "Confirm" }))
  expect(await screen.findByRole("alert")).toHaveTextContent("The rule changed since you opened it.")
  expect(sent).toEqual({ substantive: true, version: 2, sha256: expect.any(String) })
})

test("a first draft has nothing to accept as substantive", async () => {
  rulePages.details[11] = { version: 1, owner: "actor-1" }
  await renderApp(RULE)
  expect(await screen.findByRole("button", { name: "Accept" })).toBeEnabled()
  expect(screen.queryByRole("button", { name: "Accept as substantive" })).not.toBeInTheDocument()
})

test("someone who may not accept sees who can, and no button", async () => {
  rulePages.details[11].owner = "ada"
  await renderApp(RULE)
  expect(await screen.findByText("Only ada, who owns it, can accept this draft.")).toBeInTheDocument()
  expect(screen.queryByRole("button", { name: /Accept/ })).not.toBeInTheDocument()
})

test("a viewer who is not signed in sees the buttons disabled and cannot comment", async () => {
  db.me = { ...db.me, id: "" }
  await renderApp(RULE)
  expect(await screen.findByRole("button", { name: "Accept", description: "Sign in to accept." })).toHaveAttribute("aria-disabled", "true")
  expect(screen.getByRole("button", { name: "Accept as substantive", description: "Sign in to accept." })).toHaveAttribute("aria-disabled", "true")
  expect(await part("Comments")).toHaveTextContent("Sign in to comment.")
})

test("an older version says so, links back and takes no writes", async () => {
  await renderApp(`${RULE}/1`)
  await heading("WL-RULE-11: One icon set")
  expect(screen.getByText(/This is version 1/)).toHaveTextContent("The current version is 2. Back to the current version")
  expect(screen.getByRole("link", { name: "Back to the current version" })).toHaveAttribute("href", RULE)
  expect(within(await part("Text")).getByLabelText("Body")).toHaveTextContent("Every icon comes from one set.")
  expect(screen.queryByRole("link", { name: "Edit" })).not.toBeInTheDocument()
  expect(screen.queryByRole("button", { name: /Accept/ })).not.toBeInTheDocument()
  expect(screen.queryByRole("region", { name: "Comments" })).not.toBeInTheDocument()
})

test("the newest version under its own number is the current page", async () => {
  await renderApp(`${RULE}/2`)
  expect(await screen.findByRole("button", { name: "Accept" })).toBeInTheDocument()
  expect(screen.queryByText(/This is version/)).not.toBeInTheDocument()
})

test("a rule with nothing attached says so in each part", async () => {
  await renderApp("/projects/p1/rule/10")
  await heading("WL-REQ-10: Launch copy is reviewed")
  for (const text of ["This rule has no text.", "No document has this rule yet.", "No plan covers this rule.", "No task follows this rule yet.", "No links to other rules."]) {
    expect(screen.getByText(text)).toBeInTheDocument()
  }
  expect(screen.queryByRole("button", { name: /Accept/ })).not.toBeInTheDocument()
})

test.each(["/projects/p1/rule/99", "/projects/p1/rule/0", "/projects/p1/rule/x", `${RULE}/9`, `${RULE}/x`])("%s is not found", async (path) => {
  await renderApp(path)
  expect(await screen.findByRole("heading", { name: /not found/i })).toBeInTheDocument()
})

// WL-REQ-1997
describe("when somebody changes the rule behind its open page", () => {
  onOurClock()
  const READ = "/api/v1/rules/WL-RULE-11"
  const NEW = "A page may load an icon as an image."
  const rewrite = (body = NEW) => void (rulePages.details[11].body = `${body}\n`)

  test("the page says so, keeps its text, and shows the new one on Reload with the comment being written", async () => {
    await renderApp(`${RULE}?view=draft`)
    const text = within(await part("Text"))
    const view = (await text.findByLabelText("Body")) as unknown as {
      editor: { view: { state: { doc: Parameters<typeof charToPos>[0] } }; commands: { setTextSelection: (r: { from: number; to: number }) => void } }
    }
    const { doc } = view.editor.view.state
    act(() => void view.editor.commands.setTextSelection({ from: charToPos(doc, 0, false)!, to: charToPos(doc, 10, true)! }))
    await userEvent.type(within(await screen.findByRole("form", { name: "New comment" })).getByLabelText("Comment"), "every one?")

    rewrite()
    await look(READ)
    const notice = await findNotice("WL-RULE-11")
    expect(text.getByText("A page never loads an icon as an image.")).toBeInTheDocument()
    await userEvent.click(notice.getByRole("button", { name: "Reload" }))
    expect(await text.findByText(NEW)).toBeInTheDocument()
    expect(within(screen.getByRole("form", { name: "New comment" })).getByLabelText("Comment")).toHaveValue("every one?")
    await expectNoNotice()
  })

  test("a dismissed notice comes back only when it changes again", async () => {
    await renderApp(RULE)
    await part("Text")
    rewrite()
    await look(READ)
    await userEvent.click((await findNotice("WL-RULE-11")).getByRole("button", { name: "Close toast" }))
    await expectNoNotice()
    await look(READ)
    await expectNoNotice()
    rewrite("Icons come from anywhere.")
    await look(READ)
    await findNotice("WL-RULE-11")
  })

  test("the reader's own accept is no news", async () => {
    await renderApp(RULE)
    await userEvent.click(await screen.findByRole("button", { name: "Accept" }))
    await userEvent.click(within(screen.getByRole("group", { name: "Accept WL-RULE-11 v2" })).getByRole("button", { name: "Confirm" }))
    await expectNoNotice()
    expect(await screen.findByText("accepted", { selector: "header *" })).toBeInTheDocument()
    await look(READ)
    await expectNoNotice()
  })

  test("a check that fails shows nothing, and links to tasks or plans do not count", async () => {
    await renderApp(RULE)
    await part("Text")
    Object.assign(rulePages.details[11], { governed_tasks: [], covered_by: [] })
    await look(READ)
    await expectNoNotice()
    rewrite()
    server.use(http.get(READ, () => new HttpResponse(null, { status: 503 }), { once: true }))
    await look(READ)
    await expectNoNotice()
    await look(READ)
    await findNotice("WL-RULE-11")
  })

  test("the page of one numbered version does not look", async () => {
    await renderApp(`${RULE}/1`)
    await part("Text")
    let asked = 0
    server.events.on("request:start", () => void asked++)
    act(() => void vi.advanceTimersByTime(60_000))
    await act(() => new Promise((done) => setTimeout(done, 50)))
    server.events.removeAllListeners()
    expect(asked).toBe(0)
  })
})
