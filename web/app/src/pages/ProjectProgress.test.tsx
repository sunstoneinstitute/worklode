import { act, fireEvent, screen, waitFor, within } from "@testing-library/react"
import { HttpResponse, http } from "msw"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import type { ProgressSpec } from "@/api/progress"
import { server } from "@/mocks/node"
import { mockSpec, moveMockSpec, progressDb } from "@/mocks/pages/progress"
import { renderApp } from "@/test/render"

const base = "/api/v1/projects/p1/progress"

/** Stands in for the browser's EventSource, which jsdom has not got */
class FakeEventSource extends EventTarget {
  static opened: FakeEventSource[] = []
  static get last() {
    return FakeEventSource.opened.at(-1)!
  }
  closed = false
  onopen?: () => void
  onerror?: () => void
  readonly url: string
  constructor(url: string) {
    super()
    this.url = url
    FakeEventSource.opened.push(this)
    queueMicrotask(() => act(() => this.onopen?.()))
  }
  close() {
    this.closed = true
  }
  frame(frame: object) {
    this.dispatchEvent(new MessageEvent("progress", { data: JSON.stringify(frame) }))
  }
}

let requests: { method: string; path: string; body?: unknown }[] = []
const reads = (path: string) => requests.filter((request) => request.method === "GET" && request.path === path).length

beforeEach(() => {
  FakeEventSource.opened = []
  vi.stubGlobal("EventSource", FakeEventSource)
  requests = []
  server.events.on("request:start", async ({ request }) => {
    const entry: (typeof requests)[number] = { method: request.method, path: new URL(request.url).pathname }
    requests.push(entry)
    if (request.method === "POST") entry.body = JSON.parse((await request.clone().text()) || "null")
  })
})

afterEach(() => {
  server.events.removeAllListeners()
  vi.unstubAllGlobals()
  setHidden(false)
  sessionStorage.clear()
})

function setHidden(hidden: boolean) {
  Object.defineProperty(document, "hidden", { configurable: true, value: hidden })
  document.dispatchEvent(new Event("visibilitychange"))
}

async function openPage(hash = "") {
  const result = await renderApp(`/projects/p1/progress${hash}`)
  await screen.findByRole("heading", { name: "Progress" })
  await waitFor(() => expect(FakeEventSource.opened).toHaveLength(1))
  return result
}

const row = (ref: string) => screen.getByRole("link", { name: ref }).closest("li")!
const chevron = (ref: string) => screen.getByRole("button", { name: `Plans and requirements of ${ref}` })
const group = (name: string) => screen.getByRole("region", { name: new RegExp(`^${name}`) })
const posted = () => requests.filter((request) => request.method === "POST").map(({ path, body }) => ({ path, body }))

/** Someone else changed something: the frame that says so. The mock data is changed first. */
function elsewhere(frame: object) {
  act(() => FakeEventSource.last.frame(frame))
}

async function press(name: string, confirm: string, where: HTMLElement) {
  fireEvent.click(within(where).getByRole("button", { name }))
  const question = screen.getByRole("group", { name: confirm })
  expect(posted()).toEqual([])
  fireEvent.click(within(question).getByRole("button", { name: "Confirm" }))
  await waitFor(() => expect(posted()).toHaveLength(1))
}

describe("/projects/$projectId/progress: what it shows (WL-REQ-1334, WL-REQ-1336)", () => {
  it("shows the rally, the four counts, the bar of requirements and its legend, with no percentage", async () => {
    await openPage()
    await waitFor(() => expect(document.title).toBe("Worklode: Progress · Worklode"))
    const band = screen.getByRole("region", { name: "Rally" })
    expect(within(band).getByRole("link", { name: "WL-90" })).toHaveAttribute("href", "/tasks/WL-90")
    expect(band).toHaveTextContent("October rally")
    expect(band).toHaveTextContent("2 of 5 tasks landed")
    expect(screen.getAllByRole("term").map((term) => `${term.textContent} ${term.nextElementSibling?.textContent}`)).toEqual([
      "Active 1",
      "Needs planning 1",
      "No execution record 1",
      "Built 0",
    ])
    expect(screen.getByRole("img", { name: "Built: 1 requirement, In progress: 2 requirements, Accepted, no execution record: 1 requirement, Unplanned: 1 requirement" })).toBeInTheDocument()
    expect(screen.getByTitle("In progress: 2 requirements")).toBeInTheDocument()
    for (const legend of [
      "Built 1 all tasks of a plan for it have landed",
      "In progress 2 work on a plan for it is under way",
      "Accepted, not started 0 a plan for it is accepted, and no task has started",
      "Accepted, no execution record 1 a plan for it is accepted, but has no tasks that would show the work",
      "Plan awaiting acceptance 0 the plans for it are still drafts",
      "Unplanned 1 no plan covers it",
    ])
      expect(screen.getAllByRole("listitem").map((item) => item.textContent)).toContain(legend)
    expect(document.body.textContent).not.toContain("%")
  })

  it("groups the specs in the server's order and leaves an empty group out", async () => {
    await openPage()
    const headings = within(screen.getByRole("main")).getAllByRole("heading", { level: 2 })
    expect(headings.map((heading) => heading.textContent)).toEqual(["Requirements", "Active 1", "Needs planning 1", "No execution record 1"])
    expect(group("Active")).toHaveTextContent("Accepted plans have open tasks.")
    expect(group("Needs planning")).toHaveTextContent("Somebody has to write or accept a plan.")
    expect(group("No execution record")).toHaveTextContent("A plan is accepted but has no tasks. The work may be done all the same.")
  })

  it("lists the specs with nothing to build last, and counts them nowhere", async () => {
    const terms: ProgressSpec = { doc: 12, ref: "WL-SPEC-12", title: "Terms", group: "no_requirements", next: { kind: "none", text: "no requirements" }, sections: [], plans: [], acts: [] }
    progressDb.progress.groups!.at(-1)!.specs = [terms]
    await openPage()
    const headings = within(screen.getByRole("main")).getAllByRole("heading", { level: 2 })
    expect(headings.at(-1)).toHaveTextContent("No requirements 1")
    expect(group("No requirements")).toContainElement(row("WL-SPEC-12"))
    expect(group("No requirements")).toHaveTextContent("The figures above count requirements, so they leave these out.")
    expect(screen.getAllByRole("term").map((term) => term.nextElementSibling?.textContent)).toEqual(["1", "1", "1", "0"])
  })

  it("offers Plan on a spec that has sections and no rule yet", async () => {
    const outline: ProgressSpec = { doc: 13, ref: "WL-SPEC-13", title: "Outline", group: "no_requirements", next: { kind: "unplanned", text: "3 sections unplanned" }, unplanned_sections: 3, sections: [], plans: [], acts: [{ act: "plan" }, { act: "rally" }] }
    progressDb.progress.groups!.at(-1)!.specs = [outline]
    await openPage()
    expect(group("No requirements")).toContainElement(row("WL-SPEC-13"))
    expect(row("WL-SPEC-13")).toHaveTextContent("3 sections unplanned")
    expect(within(row("WL-SPEC-13")).getByRole("button", { name: "Plan" })).toBeEnabled()
  })

  it("shows a spec's link, title, cells, next act, open work and planning task", async () => {
    await openPage()
    const icons = row("WL-SPEC-4")
    expect(within(icons).getByRole("link", { name: "WL-SPEC-4" })).toHaveAttribute("href", "/WL-SPEC-4")
    expect(within(icons).getByRole("link", { name: "WL-SPEC-4" })).toHaveAttribute("title", "WL-SPEC-4 · Icon set")
    expect(icons).toHaveTextContent("2 open tasks in WL-PLAN-5")
    expect(icons).toHaveTextContent("1 your turn · 1 failing")
    const cells = within(within(icons).getByRole("group", { name: "Requirements of WL-SPEC-4" })).getAllByRole("button")
    expect(cells.map((cell) => cell.getAttribute("aria-label"))).toEqual([
      "WL-REQ-11 Icons · Built · WL-PLAN-5",
      "WL-REQ-12 Sizes · In progress · WL-PLAN-5, WL-PLAN-8",
      "WL-REQ-13 Colours · In progress · WL-PLAN-5",
    ])
    expect(within(row("WL-SPEC-6")).getByRole("link", { name: "Planning: WL-30" })).toHaveAttribute("href", "/tasks/WL-30")
  })

  it("opens a row on its plans and requirements, by its button or by a click beside them", async () => {
    await openPage()
    expect(chevron("WL-SPEC-4")).toHaveAttribute("aria-expanded", "false")
    fireEvent.click(chevron("WL-SPEC-4"))
    expect(chevron("WL-SPEC-4")).toHaveAttribute("aria-expanded", "true")
    const [first, second] = within(screen.getByRole("list", { name: "Plans covering WL-SPEC-4" })).getAllByRole("listitem")
    expect(first).toHaveTextContent("Draw the icons")
    expect(first).toHaveTextContent("after WL-PLAN-4")
    expect(first).toHaveTextContent("In progress")
    expect(first).toHaveTextContent("1 landed · 2 open")
    expect(within(first).getByRole("link", { name: "WL-PLAN-5" })).toHaveAttribute("title", "WL-PLAN-5 · Draw the icons")
    expect(within(within(first).getByRole("group", { name: "Tasks of WL-PLAN-5" })).getAllByRole("button").map((cell) => cell.getAttribute("aria-label"))).toEqual([
      "WL-21 · Outline icons · merged",
      "WL-22 · Filled icons · in_review",
      "WL-23 · Two-tone icons · ready",
    ])
    expect(second).toHaveTextContent("Plan awaiting acceptance")
    const table = within(row("WL-SPEC-4")).getByRole("table")
    expect(within(table).getAllByRole("columnheader").map((head) => head.textContent)).toEqual(["Requirement", "Heading", "State", "Plans"])
    expect(within(table).getByRole("row", { name: "WL-REQ-12 Sizes In progress WL-PLAN-5, WL-PLAN-8" })).toBeInTheDocument()
    expect(within(table).getByRole("link", { name: "WL-REQ-12" })).toHaveAttribute("href", "/projects/p1/rule/12")

    fireEvent.click(screen.getByText("Launch plan"))
    expect(row("WL-SPEC-3")).toHaveTextContent("No plan covers this spec.")
    fireEvent.click(screen.getByText("Launch plan"))
    expect(row("WL-SPEC-3")).not.toHaveTextContent("No plan covers this spec.")

    fireEvent.click(chevron("WL-SPEC-6"))
    expect(screen.getByRole("list", { name: "Plans covering WL-SPEC-6" })).toHaveTextContent("no tasks minted")
  })

  it("keeps the rows open for the browser tab", async () => {
    const { unmount } = await openPage()
    fireEvent.click(chevron("WL-SPEC-4"))
    unmount()
    FakeEventSource.opened = []
    await openPage()
    expect(chevron("WL-SPEC-4")).toHaveAttribute("aria-expanded", "true")
    expect(chevron("WL-SPEC-3")).toHaveAttribute("aria-expanded", "false")
  })

  it("opens the row and focuses the plan a link names", async () => {
    await openPage("#p-WL-SPEC-4-WL-PLAN-8")
    expect(chevron("WL-SPEC-4")).toHaveAttribute("aria-expanded", "true")
    expect(document.getElementById("p-WL-SPEC-4-WL-PLAN-8")).toContainElement(document.activeElement as HTMLElement)
  })

  it("says so when nothing is current, and is not found without a spec", async () => {
    progressDb.progress = { project: "p1", event_cursor: 0, counts: {}, bar: [], groups: [{ key: "active", specs: null }] }
    const { unmount } = await openPage()
    expect(screen.getByText("No active rally")).toBeInTheDocument()
    expect(screen.getByText("No spec holds a requirement.")).toBeInTheDocument()
    expect(screen.getByText("No spec in this project is current.")).toBeInTheDocument()
    unmount()
    server.use(http.get("/api/v1/projects/p1", () => HttpResponse.json({ id: "p1", key: "WL", name: "Worklode", has_specs: false })))
    await renderApp("/projects/p1/progress")
    expect(await screen.findByText(/page not found/i)).toBeInTheDocument()
  })
})

describe("by user story (WL-REQ-1844)", () => {
  const story = (name: string) => chevron(name).closest("li")!

  it("lists each user story in its group, and the requirements outside every one of them last", async () => {
    await openPage("?by=userstory")
    const headings = screen.getAllByRole("heading", { level: 2 }).map((heading) => heading.textContent)
    expect(headings.slice(-3)).toEqual(["Active 1", "Needs planning 1", "No user story "])
    const active = within(group("Active"))
    expect(active.getByRole("link", { name: "WL-US-21" })).toHaveAttribute("href", "/projects/p1/rule/21")
    expect(active.getByText("Tell icons apart at a glance")).toBeInTheDocument()
    expect(within(group("Needs planning")).getByText("No requirement builds it.")).toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "Rally" })).not.toBeInTheDocument()

    const rest = story("Requirements outside every user story")
    expect(group("No user story")).toContainElement(rest)
    fireEvent.click(within(rest).getByRole("button", { name: "Plans and requirements of Requirements outside every user story" }))
    expect(within(rest).getByRole("link", { name: "WL-REQ-14" })).toHaveAttribute("href", "/projects/p1/rule/14")
    fireEvent.click(chevron("WL-US-22"))
    expect(within(story("WL-US-22")).getByText("No requirement builds this user story.")).toBeInTheDocument()
  })

  it("switches between the two views in the address, and keeps what was open in each", async () => {
    const { router } = await openPage()
    const rows = within(screen.getByRole("navigation", { name: "Rows" }))
    expect(rows.getByRole("link", { name: "By spec" })).toHaveAttribute("aria-current", "true")
    fireEvent.click(chevron("WL-SPEC-4"))
    fireEvent.click(rows.getByRole("link", { name: "By user story" }))
    expect(await screen.findByRole("link", { name: "WL-US-21" })).toBeInTheDocument()
    expect(router.state.location.searchStr).toBe("?by=userstory")
    expect(rows.getByRole("link", { name: "By user story" })).toHaveAttribute("aria-current", "true")
    expect(rows.getByRole("link", { name: "By spec" })).not.toHaveAttribute("aria-current")
    expect(screen.queryByRole("link", { name: "WL-SPEC-4" })).not.toBeInTheDocument()
    fireEvent.click(rows.getByRole("link", { name: "By spec" }))
    expect(await screen.findByRole("link", { name: "WL-SPEC-4" })).toBeInTheDocument()
    expect(chevron("WL-SPEC-4")).toHaveAttribute("aria-expanded", "true")
    expect(router.state.location.searchStr).toBe("")
  })

  it("follows the events of the view it shows, and reads that view again for each", async () => {
    await openPage()
    fireEvent.click(screen.getByRole("link", { name: "By user story" }))
    await screen.findByRole("link", { name: "WL-US-21" })
    await waitFor(() => expect(FakeEventSource.opened).toHaveLength(2))
    expect(FakeEventSource.opened[0].closed).toBe(true)
    expect(FakeEventSource.last.url).toBe(`${base}/events?after=40`)
    const before = reads(base)
    mockSpec(2).next = { kind: "in_progress", text: "1 open task in WL-PLAN-5" }
    elsewhere({ specs: [2] })
    expect(await screen.findByText("1 open task in WL-PLAN-5.")).toBeInTheDocument()
    expect(reads(base)).toBe(before + 1)
    expect(reads(`${base}/spec/2`)).toBe(0)
  })

  it("accepts a plan from a user story, and keeps the view in the link to a plan", async () => {
    mockSpec(2).plans![1].acts = [{ act: "accept" }]
    const { router } = await openPage("?by=userstory")
    fireEvent.click(screen.getByRole("button", { name: /Sizes · In progress/ }))
    const tip = await screen.findByRole("dialog", { name: /Sizes · In progress/ })
    fireEvent.click(within(tip).getByRole("link", { name: "Go to WL-PLAN-8" }))
    await waitFor(() => expect(router.state.location.href).toBe("/projects/p1/progress?by=userstory#p-WL-US-21-WL-PLAN-8"))
    expect(chevron("WL-US-21")).toHaveAttribute("aria-expanded", "true")
    const line = document.getElementById("p-WL-US-21-WL-PLAN-8")!
    await press("Accept", "Accept WL-PLAN-8", line)
    expect(posted()).toEqual([{ path: `${base}/accept`, body: { doc: 8 } }])
    await waitFor(() => expect(within(line).queryByRole("button", { name: "Accept" })).not.toBeInTheDocument())
  })

  it("says so when the project has no accepted user story", async () => {
    server.use(http.get(base, () => HttpResponse.json({ project: "p1", event_cursor: 0, counts: {}, bar: [], groups: [] })))
    await openPage("?by=userstory")
    expect(screen.getByText("No user story in this project is accepted.")).toBeInTheDocument()
  })
})

describe("cells (WL-REQ-1782)", () => {
  it("shows a cell's text on hover after a moment, and never takes the pointer", async () => {
    await openPage()
    const cell = screen.getByRole("button", { name: /Icons · Built/ })
    fireEvent.pointerEnter(cell, { pointerType: "mouse" })
    expect(screen.queryByRole("tooltip")).not.toBeInTheDocument()
    const tip = await screen.findByRole("tooltip")
    expect(tip).toHaveTextContent("WL-REQ-11 Icons · Built · WL-PLAN-5")
    expect(tip).toHaveClass("pointer-events-none")
    expect(within(tip).queryByRole("link")).not.toBeInTheDocument()
    fireEvent.pointerLeave(cell)
    await waitFor(() => expect(screen.queryByRole("tooltip")).not.toBeInTheDocument())
  })

  it("is one tab stop that the arrow keys move along", async () => {
    await openPage()
    const cells = within(screen.getByRole("group", { name: "Requirements of WL-SPEC-4" })).getAllByRole("button")
    expect(cells.map((cell) => cell.tabIndex)).toEqual([0, -1, -1])
    act(() => cells[0].focus())
    fireEvent.keyDown(cells[0], { key: "ArrowRight" })
    expect(cells[1]).toHaveFocus()
    expect(cells.map((cell) => cell.tabIndex)).toEqual([-1, 0, -1])
    fireEvent.keyDown(cells[1], { key: "End" })
    expect(cells[2]).toHaveFocus()
    fireEvent.keyDown(cells[2], { key: "ArrowRight" })
    expect(cells[2]).toHaveFocus()
  })

  it("pins on a click, with a link to the requirement and one to each plan that opens the row at that plan", async () => {
    const { router } = await openPage()
    fireEvent.click(screen.getByRole("button", { name: /Sizes · In progress/ }))
    const tip = await screen.findByRole("dialog", { name: /Sizes · In progress/ })
    expect(within(tip).getAllByRole("link").map((link) => link.textContent)).toEqual(["Open WL-REQ-12", "Go to WL-PLAN-5", "Go to WL-PLAN-8"])
    expect(chevron("WL-SPEC-4")).toHaveAttribute("aria-expanded", "false")
    fireEvent.click(within(tip).getByRole("link", { name: "Go to WL-PLAN-8" }))
    expect(chevron("WL-SPEC-4")).toHaveAttribute("aria-expanded", "true")
    await waitFor(() => expect(router.state.location.hash).toBe("p-WL-SPEC-4-WL-PLAN-8"))
  })

  it("offers a task's merge in its pinned text, and says why when it may not", async () => {
    await openPage()
    fireEvent.click(chevron("WL-SPEC-4"))
    fireEvent.click(screen.getByRole("button", { name: /^WL-22/ }))
    const tip = await screen.findByRole("dialog", { name: /^WL-22/ })
    expect(within(tip).getByRole("link", { name: "Open WL-22" })).toHaveAttribute("href", "/tasks/WL-22")
    expect(within(tip).getByRole("link", { name: "PR #7" })).toHaveAttribute("href", "https://github.com/sunstoneinstitute/worklode/pull/7")

    // The first Escape takes the question back and leaves the text open
    fireEvent.click(within(tip).getByRole("button", { name: "Merge" }))
    fireEvent.keyDown(document.activeElement!, { key: "Escape" })
    expect(within(tip).getByRole("button", { name: "Merge" })).toBeInTheDocument()

    server.use(http.post(`${base}/merge`, () => HttpResponse.json({ op: "op-1", queued: true })))
    await press("Merge", "Merge PR #7", tip)
    expect(posted()).toEqual([{ path: `${base}/merge`, body: { task: "WL-22", pr: { repo: "sunstoneinstitute/worklode", number: 7 } } }])

    mockSpec(2).plans![0].tasks![1].merge = { repo: "sunstoneinstitute/worklode", number: 7, queue: true, reason: "checks have not passed" }
    elsewhere({ specs: [2], task: "WL-22" })
    expect(await within(tip).findByRole("button", { name: "Queue for merge", description: "checks have not passed" })).toHaveAttribute("aria-disabled", "true")
  })
})

describe("the acts (WL-REQ-1337, WL-REQ-1783)", () => {
  it.each([
    { button: "Accept", confirm: "Accept WL-SPEC-3", path: `${base}/accept` },
    { button: "Plan", confirm: "Create a planning task for WL-SPEC-3", path: `${base}/plan` },
    { button: "Rally", confirm: "Add WL-SPEC-3 to the rally", path: `${base}/rally/add` },
  ])("$button asks, then posts the spec", async ({ button, confirm, path }) => {
    await openPage()
    await press(button, confirm, row("WL-SPEC-3"))
    expect(posted()).toEqual([{ path, body: { doc: 1 } }])
  })

  it("reads the row again after a write instead of applying it", async () => {
    await openPage()
    await press("Plan", "Create a planning task for WL-SPEC-3", row("WL-SPEC-3"))
    expect(await within(row("WL-SPEC-3")).findByRole("link", { name: "Planning: WL-99" })).toBeInTheDocument()
    expect(within(row("WL-SPEC-3")).queryByRole("button", { name: "Plan" })).not.toBeInTheDocument()
    expect(reads(`${base}/spec/1`)).toBeGreaterThan(0)
    // The button that had the focus is gone, so the row keeps it
    expect(chevron("WL-SPEC-3")).toHaveFocus()
  })

  it("accepts a plan with its own id, and draws one the viewer may not accept disabled with the reason", async () => {
    mockSpec(2).plans![0].acts = [{ act: "accept" }]
    await openPage()
    fireEvent.click(chevron("WL-SPEC-4"))
    expect(screen.getByRole("button", { name: "Accept", description: "WL-PLAN-8 is owned by ada." })).toHaveAttribute("aria-disabled", "true")
    expect(screen.getByTitle("WL-PLAN-8 is owned by ada")).toBeInTheDocument()
    await press("Accept", "Accept WL-PLAN-5", document.getElementById("p-WL-SPEC-4-WL-PLAN-5")!)
    expect(posted()).toEqual([{ path: `${base}/accept`, body: { doc: 5 } }])
  })

  it.each([
    { what: "spec", ref: "WL-SPEC-3", doc: 1, target: () => mockSpec(1), spec: 1 },
    { what: "plan", ref: "WL-PLAN-5", doc: 5, target: () => mockSpec(2).plans![0], spec: 2 },
  ])("refuses to accept a $what that changed after the page was loaded, and accepts it on the next try", async ({ ref, doc, target, spec }) => {
    target().acts = [{ act: "accept", version: 1, sha256: "first" }]
    await openPage()
    if (ref === "WL-PLAN-5") fireEvent.click(chevron("WL-SPEC-4"))
    const where = () => screen.getByRole("link", { name: ref }).closest("li")!
    // The live feed brings the row up to date, but its reader has not read the new text
    target().acts = [{ act: "accept", version: 1, sha256: "second" }, { act: "review" }]
    elsewhere({ specs: [spec] })
    await waitFor(() => expect(within(where()).getAllByRole("button", { name: "Review" }).length).toBeGreaterThan(0))
    await press("Accept", `Accept ${ref}`, where())
    expect(posted()).toEqual([{ path: `${base}/accept`, body: { doc, version: 1, sha256: "first" } }])
    expect(await within(where()).findByRole("alert")).toHaveTextContent(`Nothing was accepted, because someone changed ${ref} after you read it. The page now has the newest version.`)

    fireEvent.click(within(where()).getByRole("button", { name: "Accept" }))
    fireEvent.click(screen.getByRole("button", { name: "Confirm" }))
    await waitFor(() => expect(posted().at(-1)).toEqual({ path: `${base}/accept`, body: { doc, version: 1, sha256: "second" } }))
    await waitFor(() => expect(within(where()).queryByRole("button", { name: "Accept" })).not.toBeInTheDocument())
  })

  it("requests a review and links to it", async () => {
    server.use(http.post("/api/v1/reviews", () => HttpResponse.json({ id: 12 }, { status: 201 })))
    await openPage()
    await press("Review", "Request review for WL-SPEC-4", row("WL-SPEC-4"))
    expect(posted()).toEqual([{ path: "/api/v1/reviews", body: { doc: 2 } }])
    expect(await screen.findByRole("link", { name: "review 12" })).toHaveAttribute("href", "/projects/p1/reviews/12")
  })

  it("shows the server's reason in the row, also when the button goes away", async () => {
    server.use(
      http.post(`${base}/accept`, () => {
        mockSpec(1).acts = [{ act: "rally" }]
        return HttpResponse.json({ error: "WL-SPEC-3 is already accepted" }, { status: 409 })
      }),
    )
    await openPage()
    await press("Accept", "Accept WL-SPEC-3", row("WL-SPEC-3"))
    await waitFor(() => expect(within(row("WL-SPEC-3")).queryByRole("button", { name: "Accept" })).not.toBeInTheDocument())
    expect(within(row("WL-SPEC-3")).getByRole("alert")).toHaveTextContent("WL-SPEC-3 is already accepted.")
    fireEvent.click(within(row("WL-SPEC-3")).getByRole("button", { name: "Dismiss this message" }))
    expect(screen.queryByRole("alert")).not.toBeInTheDocument()
  })

  it("reads the row again when the answer to a write is lost, and says that nobody knows", async () => {
    server.use(
      http.post(`${base}/accept`, () => {
        mockSpec(1).acts = [{ act: "rally" }]
        return HttpResponse.error()
      }),
    )
    await openPage()
    await press("Accept", "Accept WL-SPEC-3", row("WL-SPEC-3"))
    await waitFor(() => expect(within(row("WL-SPEC-3")).queryByRole("button", { name: "Accept" })).not.toBeInTheDocument())
    expect(await within(row("WL-SPEC-3")).findByRole("alert")).toHaveTextContent("it is not known whether this was recorded. The page has been read again")
  })

  it("says why a review cannot open, with a link to where that changes", async () => {
    await openPage()
    fireEvent.click(chevron("WL-SPEC-6"))
    const plan = within(document.getElementById("p-WL-SPEC-6-WL-PLAN-9")!)
    expect(plan.getByRole("button", { name: "Review", description: "No reviewers" })).toHaveAttribute("aria-disabled", "true")
    expect(plan.getByRole("link", { name: "No reviewers" })).toHaveAttribute("href", "/WL-PLAN-9")
    expect(plan.getByRole("link", { name: "No reviewers" })).toHaveAttribute("title", "WL-PLAN-9 has no reviewers yet")
  })

  it("builds a rally at the bottom of the page: add, refused confirm, discard", async () => {
    await openPage()
    expect(screen.queryByRole("region", { name: "Draft rally" })).not.toBeInTheDocument()
    await press("Rally", "Add WL-SPEC-4 to the rally", row("WL-SPEC-4"))
    expect(await screen.findByText("Added 2 tasks to the rally.")).toBeInTheDocument()
    const footer = await screen.findByRole("region", { name: "Draft rally" })
    expect(footer).toHaveTextContent("Rally: 2 tasks from 1 spec")

    fireEvent.click(within(footer).getByRole("button", { name: "Confirm Rally" }))
    fireEvent.click(within(screen.getByRole("group", { name: "Publish this rally" })).getByRole("button", { name: "Confirm" }))
    expect(await within(footer).findByRole("alert")).toHaveTextContent("WL-90 is already active; finish or abandon it first")

    fireEvent.click(within(footer).getByRole("button", { name: "Discard" }))
    fireEvent.click(within(screen.getByRole("group", { name: "Discard this rally" })).getByRole("button", { name: "Confirm" }))
    await waitFor(() => expect(screen.queryByRole("region", { name: "Draft rally" })).not.toBeInTheDocument())
    expect(posted().map(({ path }) => path)).toEqual([`${base}/rally/add`, `${base}/rally/confirm`, `${base}/rally/discard`])
  })
})

describe("live updates (WL-REQ-1339, WL-REQ-1787, WL-REQ-1788)", () => {
  it("follows the events from the read's cursor and re-reads only what a frame names", async () => {
    await openPage()
    expect(FakeEventSource.last.url).toBe(`${base}/events?after=40`)
    mockSpec(2).title = "Icon set, second edition"
    progressDb.progress.counts = { active: 9 }
    elsewhere({ specs: [2] })
    elsewhere({ specs: [2] })
    expect(await screen.findByText("Icon set, second edition")).toBeInTheDocument()
    expect(screen.getByText("9")).toBeInTheDocument()
    expect(reads(`${base}/spec/2`)).toBe(1)
    expect(reads(`${base}/summary`)).toBe(1)
    expect(reads(`${base}/spec/1`)).toBe(0)
    expect(reads(base)).toBe(1)
  })

  it("keeps open rows, a pinned text and an asked question through an update", async () => {
    await openPage()
    fireEvent.click(chevron("WL-SPEC-4"))
    fireEvent.click(within(row("WL-SPEC-4")).getAllByRole("button", { name: "Rally" })[0])
    const question = screen.getByRole("group", { name: "Add WL-SPEC-4 to the rally" })
    mockSpec(2).title = "Icon set, second edition"
    elsewhere({ specs: [2], task: "WL-22" })
    expect(await screen.findByText("Icon set, second edition")).toBeInTheDocument()
    expect(question).toBeInTheDocument()
    expect(within(question).getByRole("button", { name: "Confirm" })).toHaveFocus()
    expect(chevron("WL-SPEC-4")).toHaveAttribute("aria-expanded", "true")

    fireEvent.pointerDown(document.body)
    fireEvent.click(screen.getByRole("button", { name: /^WL-22/ }))
    const tip = await screen.findByRole("dialog", { name: /^WL-22/ })
    mockSpec(2).plans![0].tasks![1].position = "merged"
    elsewhere({ specs: [2], task: "WL-22" })
    await waitFor(() => expect(tip).toHaveTextContent("WL-22 · Filled icons · merged"))
    expect(tip).toBeInTheDocument()
  })

  it("moves a spec to its new group only once the pointer is off the list", async () => {
    await openPage()
    const list = group("Active").parentElement!
    fireEvent.pointerEnter(list)
    moveMockSpec(1, "active")
    mockSpec(1).title = "Launch plan, agreed"
    elsewhere({ specs: [1] })
    expect(await screen.findByText("Launch plan, agreed")).toBeInTheDocument()
    expect(group("Needs planning")).toContainElement(row("WL-SPEC-3"))
    fireEvent.pointerLeave(list)
    await waitFor(() => expect(group("Active")).toContainElement(row("WL-SPEC-3")))
    // It joins the end, and the group it emptied is gone
    expect(within(group("Active")).getAllByRole("link", { name: /^WL-SPEC/ }).map((link) => link.textContent)).toEqual(["WL-SPEC-4", "WL-SPEC-3"])
    expect(screen.queryByRole("region", { name: /^Needs planning/ })).not.toBeInTheDocument()
  })

  it("adds a new spec at the end of its group and drops one that is gone", async () => {
    await openPage()
    const added: ProgressSpec = { doc: 11, ref: "WL-SPEC-11", title: "Sounds", group: "planning", sections: [], plans: [], acts: [] }
    progressDb.progress.groups![1].specs!.push(added)
    elsewhere({ specs: [11] })
    expect(await screen.findByText("Sounds")).toBeInTheDocument()
    expect(within(group("Needs planning")).getAllByRole("link", { name: /^WL-SPEC/ }).map((link) => link.textContent)).toEqual(["WL-SPEC-3", "WL-SPEC-11"])

    progressDb.progress.groups![1].specs = [added]
    elsewhere({ specs: [1] })
    await waitFor(() => expect(screen.queryByText("Launch plan")).not.toBeInTheDocument())
  })

  it("reads a spec again that a plan has stopped covering, which the frame does not name", async () => {
    await openPage()
    fireEvent.click(chevron("WL-SPEC-4"))
    expect(within(row("WL-SPEC-4")).getByRole("link", { name: "WL-PLAN-5" })).toBeInTheDocument()
    mockSpec(2).plans = mockSpec(2).plans!.filter((plan) => plan.doc !== 5)
    elsewhere({ plan: 5, specs: [1] })
    await waitFor(() => expect(within(row("WL-SPEC-4")).queryByRole("link", { name: "WL-PLAN-5" })).not.toBeInTheDocument())
  })

  it("reconnects after a drop, reading the whole page once and going on from its cursor", async () => {
    await openPage()
    fireEvent.click(chevron("WL-SPEC-4"))
    const dropped = FakeEventSource.last
    act(() => dropped.onerror?.())
    expect(dropped.closed).toBe(true)
    expect(within(screen.getByRole("region", { name: "Rally" })).getByRole("status")).toHaveTextContent("reconnecting…")
    // Changed while the page was not listening
    mockSpec(1).title = "Launch plan, agreed"
    progressDb.progress.event_cursor = 55
    expect(await screen.findByText("Launch plan, agreed")).toBeInTheDocument()
    await waitFor(() => expect(FakeEventSource.opened).toHaveLength(2))
    expect(FakeEventSource.last.url).toBe(`${base}/events?after=55`)
    await waitFor(() => expect(screen.queryByText("reconnecting…")).not.toBeInTheDocument())
    expect(reads(base)).toBe(2)
    expect(chevron("WL-SPEC-4")).toHaveAttribute("aria-expanded", "true")
  })

  it("stops and offers sign-in when the session has ended", async () => {
    await openPage()
    server.use(http.get(base, () => HttpResponse.json({ error: "sign in" }, { status: 401 })))
    act(() => FakeEventSource.last.onerror?.())
    expect(await within(screen.getByRole("main")).findByRole("link", { name: "Sign in" })).toHaveAttribute("href", expect.stringContaining("/auth/login?next="))
    expect(screen.getByText("Icon set")).toBeInTheDocument()
    expect(FakeEventSource.opened).toHaveLength(1)
  })

  it("goes on by itself once there is a session again, and catches up on what it missed", async () => {
    await openPage()
    server.use(http.all("/api/v1/*", () => HttpResponse.json({ error: "unauthorized" }, { status: 401 })))
    elsewhere({ specs: [2] })
    await screen.findByText(/Signed out/)
    expect(FakeEventSource.last.closed).toBe(true)

    mockSpec(2).title = "Icon set, second edition"
    server.resetHandlers()
    // The reader comes back from the tab where they signed in
    window.dispatchEvent(new Event("focus"))
    expect(await screen.findByText("Icon set, second edition")).toBeInTheDocument()
    await waitFor(() => expect(FakeEventSource.opened).toHaveLength(2))
    await waitFor(() => expect(screen.queryByText(/Signed out|reconnecting/)).not.toBeInTheDocument())
    expect(screen.queryByText("Your session has ended")).not.toBeInTheDocument()

    mockSpec(2).title = "Icon set, third edition"
    elsewhere({ specs: [2] })
    expect(await screen.findByText("Icon set, third edition")).toBeInTheDocument()
  })

  it("asks for nothing in a hidden tab, lets the connection go, and catches up when shown", async () => {
    await openPage()
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] })
    try {
      act(() => setHidden(true))
      const before = requests.length
      elsewhere({ specs: [2] })
      await act(() => vi.advanceTimersByTimeAsync(5_000))
      expect(FakeEventSource.last.closed).toBe(false)
      await act(() => vi.advanceTimersByTimeAsync(30_000))
      expect(FakeEventSource.last.closed).toBe(true)
      expect(requests).toHaveLength(before)
    } finally {
      vi.useRealTimers()
    }
    mockSpec(2).title = "Icon set, second edition"
    act(() => setHidden(false))
    expect(await screen.findByText("Icon set, second edition")).toBeInTheDocument()
    await waitFor(() => expect(FakeEventSource.opened).toHaveLength(2))
  })

  it("closes the connection when the page is left", async () => {
    const { unmount } = await openPage()
    unmount()
    expect(FakeEventSource.last.closed).toBe(true)
  })
})
