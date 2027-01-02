import { act, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { focusManager } from "@tanstack/react-query"
import { http, HttpResponse } from "msw"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import type { ActivityRow } from "@/api/task"
import { db } from "@/mocks/db"
import { server } from "@/mocks/node"
import { taskDb, taskPage } from "@/mocks/pages/task"
import { renderApp } from "@/test/render"

/** jsdom has no EventSource. This one records each connection, for a test to feed. */
class FakeEventSource extends EventTarget {
  static CLOSED = 2
  static opened: FakeEventSource[] = []
  readyState = 1
  onopen: (() => void) | null = null
  onerror: (() => void) | null = null
  url: string
  constructor(url: string) {
    super()
    this.url = url
    FakeEventSource.opened.push(this)
  }
  close() {
    this.readyState = 2
  }
  send(row: ActivityRow) {
    this.dispatchEvent(new MessageEvent("activity", { data: JSON.stringify(row) }))
  }
  fail(readyState: number) {
    this.readyState = readyState
    this.onerror?.()
  }
}

beforeEach(() => {
  FakeEventSource.opened = []
  vi.stubGlobal("EventSource", FakeEventSource)
})
afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
})

/** A section's `<details>`, by its heading */
async function section(name: string) {
  return (await screen.findByRole("heading", { level: 2, name })).closest("details")!
}

async function open(name: string) {
  const details = await section(name)
  await userEvent.click(details.querySelector("summary")!)
  await waitFor(() => expect(details).toHaveAttribute("open"))
  return details
}

const row = (id: number): ActivityRow => ({ id, at: "2026-10-20T10:00:00Z", event: "tool_result", summary: `call ${id};`, session: "0198f3a2-aaaa-bbbb-cccc-1234567890ab" })
const calls = (log: HTMLElement) => within(log).getAllByRole("listitem").map((li) => /(call \d+);/.exec(li.textContent!)?.[1])

describe("the task page (WL-REQ-1755)", () => {
  it("shows who the task is, who holds it and its text, with every other section closed", async () => {
    await renderApp("/projects/p1/feature/1")
    expect(await screen.findByRole("heading", { level: 1, name: "WL-1: Draft launch copy" })).toBeInTheDocument()
    const main = screen.getByRole("main")
    for (const text of ["in progress", "high", "feature"]) expect(within(main).getAllByText(text)[0]).toBeInTheDocument()
    expect(within(main).getByRole("link", { name: "p1" })).toHaveAttribute("href", "/projects/p1")
    expect(within(main).getByRole("link", { name: "ms_1" })).toHaveAttribute("href", "/projects/p1/milestones")
    expect(within(main).getByText("Milestone").parentElement).toHaveTextContent("ms_1 Launch")
    expect(within(main).getByRole("link", { name: "WL-PLAN-5" })).toHaveAttribute("href", "/projects/p1/plan/5")
    expect(within(main).getByText("Claimed by").closest("li")).toHaveTextContent("Claimed by stig until 2026-10-20 12:00 in /home/stig/worklode/.worktrees/WL-1")
    expect(within(main).getByRole("link", { name: "Edit" })).toHaveAttribute("href", "/projects/p1/feature/1/edit")
    expect(within(main).queryByRole("button", { name: "Publish" })).not.toBeInTheDocument()
    expect(await screen.findByText("Write the copy for the launch page.")).toBeInTheDocument()

    const pr = within(main).getByRole("link", { name: "#12" }).closest("li")!
    expect(pr).toHaveTextContent("Launch copyopenCI running")
    expect(within(main).getByRole("link", { name: "#9" }).closest("details")).not.toHaveAttribute("open")
    for (const name of ["Prerequisites", "Agent sessions", "Activity", "Links to other tasks and rules", "Timeline"]) expect(await section(name)).not.toHaveAttribute("open")
  })

  it("leaves out what a plain task does not have", async () => {
    await renderApp("/projects/p1/chore/2")
    await screen.findByRole("heading", { level: 1, name: "WL-2: Audit icon set" })
    const main = screen.getByRole("main")
    expect(within(main).getByText("This task has no description.")).toBeInTheDocument()
    expect(within(main).getAllByRole("heading", { level: 2 }).map((h) => h.textContent)).toEqual(["Links to other tasks and rules", "Timeline"])
    expect(FakeEventSource.opened).toHaveLength(0)
  })

  it("draws the prerequisites a level at a time, and leads a later mention to its card", async () => {
    await renderApp("/projects/p1/feature/1")
    const prerequisites = await open("Prerequisites")
    expect(prerequisites).toHaveTextContent("3 open prerequisite tasks, 2 direct. Ready to start next: WL-2, WL-8.")
    const parent = document.getElementById("prerequisite-WL-7") as HTMLDetailsElement
    expect(parent).not.toHaveAttribute("open")
    expect(parent.querySelector("summary")).toHaveTextContent("1 level · 2 tasks below")
    await userEvent.click(parent.querySelector("summary")!)
    await userEvent.click(within(parent).getByTitle("WL-2: Audit icon set"))
    expect(document.getElementById("prerequisite-WL-2")).toHaveFocus()
    expect(within(prerequisites).getByText("Full list, nearest first").closest("details")).toHaveTextContent("needed by WL-1 (build), WL-7 (build)")
  })

  it("marks the prerequisites that open onto a level of their own, and only those", async () => {
    await renderApp("/projects/p1/feature/1")
    const prerequisites = await open("Prerequisites")
    const marked = within(prerequisites).getAllByRole("img", { name: "Opens the level below." }).map((mark) => mark.closest("[id^=prerequisite-]")!.id)
    expect(marked).toEqual(["prerequisite-WL-7"])
  })

  it("names the task itself where its prerequisites loop back to it", async () => {
    const loops = taskDb.tasks["WL-1"]!
    const back = (title?: string) => ({ id: "WL-1", title, ref: true, cycle: true, kinds: "build" })
    loops.prerequisites = { remaining: 1, direct: 1, cycle: ["WL-7"], tree: [{ id: "WL-7", title: "Agree the tone of voice", state: "blocked", levels: 1, children: [back("Write the launch copy"), back()] }], list: [] }
    await renderApp("/projects/p1/feature/1")
    const links = within(await open("Prerequisites")).getAllByText("WL-1", { exact: false, selector: "a[title]" })
    expect(links.map((link) => link.title)).toEqual(["WL-1: Write the launch copy", "WL-1"])
  })

  it("names every kind of link the task has, and no other", async () => {
    await renderApp("/projects/p1/feature/1")
    const edges = await open("Links to other tasks and rules")
    const of = (label: string) => within(edges).getByText(label).nextElementSibling!
    expect(of("Blocked by")).toHaveTextContent("WL-7 Agree the tone of voice blocked (for build)")
    expect(within(edges).queryByText("Blocks")).not.toBeInTheDocument()
    expect(within(edges).getByText("Subtasks")).toHaveTextContent("1 of 1 closed")
    expect(of("Follows the rules")).toHaveTextContent("WL-REQ-10 Launch copy is reviewed accepted (at version 1; the rule is now at version 2)")
    expect(within(edges).getByRole("link", { name: "WL-9" })).toHaveAttribute("href", "/tasks/WL-9")
  })

  it("says that a task is deleted, by whom and why", async () => {
    taskDb.tasks["WL-2"] = taskPage({ id: "WL-2", tombstone: { deleted_at: "2026-10-05T08:00:00Z", deleted_by: "ada", justification: "filed twice" }, state: "draft" })
    await renderApp("/projects/p1/chore/2")
    expect((await screen.findByText("deleted")).closest("li")).toHaveTextContent("Deleted 2026-10-05 08:00 by ada. It can be restored from the deleted items. Reason: filed twice")
    // The server refuses to publish it, so it is not offered
    expect(screen.queryByRole("button", { name: "Publish" })).not.toBeInTheDocument()
  })

  it("shows the posed decisions with their answers", async () => {
    taskDb.tasks["WL-2"] = taskPage({
      id: "WL-2",
      decisions: [
        { id: 1, task: "WL-2", key: "Q1", position: 1, question: "Which font?", response_type: "single_select", options: [{ label: "Inter" }, { label: "Lato", description: "wider" }], answer: { picked: ["Lato"], notes: "Reads better small" }, decided_by: "stig", decided_at: "2026-10-03T09:00:00Z" },
        { id: 2, task: "WL-2", key: "Q2", position: 2, question: "Dark icons too?", response_type: "yes_no" },
      ],
    })
    await renderApp("/projects/p1/chore/2")
    const decisions = await open("Decisions")
    expect(decisions.querySelector("summary")).toHaveTextContent("2, 1 open")
    await waitFor(() => expect(decisions).toHaveTextContent("Answer: Lato. Reads better small Stig Bakken 2026-10-03 09:00"))
    expect(within(decisions).getByText("Not answered yet.")).toBeInTheDocument()
  })
})

describe("the task's address (WL-RULE-1306)", () => {
  it.each([
    ["its id alone", "/tasks/WL-1"],
    ["another kind", "/projects/p1/bug/1"],
    ["no kind", "/projects/p1/task/1"],
  ])("moves from %s to its own", async (_, path) => {
    const { router } = await renderApp(path)
    await waitFor(() => expect(router.state.location.pathname).toBe("/projects/p1/feature/1"))
    expect(await screen.findByRole("heading", { level: 1, name: "WL-1: Draft launch copy" })).toBeInTheDocument()
  })

  it("lets a link to another task leave the page, and Back return to it", async () => {
    taskDb.tasks["WL-9"] = taskPage({ id: "WL-9", title: "Next task", path: "/projects/p1/bug/9", kind: "bug" })
    const { router } = await renderApp("/projects/p1/feature/1")
    const edges = await open("Links to other tasks and rules")
    await userEvent.click(within(edges).getByRole("link", { name: "WL-9" }))
    expect(await screen.findByRole("heading", { level: 1, name: /Next task/ })).toBeInTheDocument()
    await waitFor(() => expect(router.state.location.pathname).toBe("/projects/p1/bug/9"))
    act(() => router.history.back())
    expect(await screen.findByRole("heading", { level: 1, name: /^WL-1:/ })).toBeInTheDocument()
    expect(router.state.location.pathname).toBe("/projects/p1/feature/1")
  })

  it("stays on a page whose task has no address under its project", async () => {
    taskDb.tasks["OLD-4"] = taskPage({ id: "OLD-4", title: "Kept from before", path: "/tasks/OLD-4", edit_path: undefined })
    const { router } = await renderApp("/tasks/OLD-4")
    expect(await screen.findByRole("heading", { level: 1, name: "OLD-4: Kept from before" })).toBeInTheDocument()
    expect(router.state.location.pathname).toBe("/tasks/OLD-4")
    expect(screen.queryByRole("link", { name: "Edit" })).not.toBeInTheDocument()
  })

  it.each(["/tasks/WL-99", "/projects/p1/bug/99", "/projects/p1/bug/none"])("%s is not found", async (path) => {
    await renderApp(path)
    expect(await screen.findByText("Page not found")).toBeInTheDocument()
  })
})

describe("Publish (WL-REQ-1337)", () => {
  it("moves a draft to ready in two steps, and the page reads the task again", async () => {
    await renderApp("/projects/p1/chore/6")
    await userEvent.click(await screen.findByRole("button", { name: "Publish" }))
    expect(screen.getByRole("group", { name: "Publish WL-6" })).toBeInTheDocument()
    await userEvent.click(screen.getByRole("button", { name: "Confirm" }))
    await waitFor(() => expect(screen.queryByRole("button", { name: "Publish" })).not.toBeInTheDocument())
    expect(screen.getByText("ready")).toBeInTheDocument()
  })

  it("does not publish a task someone changed since, and shows its new title and text", async () => {
    const says = (text: string) => [{ id: "b", type: "paragraph", content: [{ type: "text", text }] }]
    Object.assign(taskDb.tasks["WL-6"], { blocks: says("Write one post.") })
    await renderApp("/projects/p1/chore/6")
    expect(await screen.findByText("Write one post.")).toBeInTheDocument()
    const publish = async () => {
      await userEvent.click(await screen.findByRole("button", { name: "Publish" }))
      await userEvent.click(screen.getByRole("button", { name: "Confirm" }))
    }

    Object.assign(taskDb.tasks["WL-6"], { title: "Plan three posts", blocks: says("Write three posts.") })
    await publish()
    expect(await screen.findByRole("alert")).toHaveTextContent("Nothing was published, because someone changed WL-6 after you read it. The page now has the newest version.")
    expect(screen.getByRole("heading", { level: 1, name: "WL-6: Plan three posts" })).toBeInTheDocument()
    expect(await screen.findByText("Write three posts.")).toBeInTheDocument()
    expect(taskDb.tasks["WL-6"].state).toBe("draft")

    await publish()
    await waitFor(() => expect(taskDb.tasks["WL-6"].state).toBe("ready"))
    await waitFor(() => expect(screen.queryByRole("button", { name: "Publish" })).not.toBeInTheDocument())
  })

  it("keeps the draft a reader has read when they come back to it, and reads any other task again", async () => {
    const back = async (path: string, id: string) => {
      const { unmount } = await renderApp(path)
      await screen.findByRole("heading", { level: 1, name: new RegExp(id) })
      Object.assign(taskDb.tasks[id], { title: "Another title" })
      vi.useFakeTimers({ toFake: ["Date"], now: Date.now() + 60_000 })
      const reads = vi.fn()
      server.events.on("request:start", ({ request }) => void (request.url.endsWith("/page?as=blocks&reading=true") && reads()))
      act(() => {
        focusManager.setFocused(false)
        focusManager.setFocused(true)
      })
      await act(() => new Promise((done) => setTimeout(done, 50)))
      const read = reads.mock.calls.length
      focusManager.setFocused(undefined)
      server.events.removeAllListeners()
      vi.useRealTimers()
      unmount()
      return read
    }
    expect(await back("/projects/p1/chore/2", "WL-2")).toBe(1)
    expect(await back("/projects/p1/chore/6", "WL-6")).toBe(0)
  })

  it("is drawn disabled, with the reason, for a viewer who is not signed in", async () => {
    db.me = { ...db.me, id: "" }
    await renderApp("/projects/p1/chore/6")
    expect(await screen.findByRole("button", { name: "Publish", description: "Sign in to publish." })).toHaveAttribute("aria-disabled", "true")
  })

  it("shows the server's reason when it refuses", async () => {
    server.use(http.post("/api/v1/projects/:id/tasks/publish", () => HttpResponse.json({ error: "WL-6 is ready, not draft" }, { status: 409 })))
    await renderApp("/projects/p1/chore/6")
    await userEvent.click(await screen.findByRole("button", { name: "Publish" }))
    await userEvent.click(screen.getByRole("button", { name: "Confirm" }))
    expect(await screen.findByRole("alert")).toHaveTextContent("WL-6 is ready, not draft")
  })
})

describe("Activity (WL-REQ-1237)", () => {
  it("follows the task from the newest row it read, each row once", async () => {
    await renderApp("/projects/p1/feature/1")
    const activity = await open("Activity")
    expect(await within(activity).findByText("Bash ok 1.2s")).toBeInTheDocument()
    await waitFor(() => expect(FakeEventSource.opened).toHaveLength(1))
    const [stream] = FakeEventSource.opened
    expect(stream.url).toBe("/api/v1/tasks/WL-1/activity/events?after=12")
    act(() => [row(12), row(13), row(14), row(13)].forEach((r) => stream.send(r)))
    await within(activity).findByText("call 14;")
    expect(calls(activity).slice(0, 3)).toEqual(["call 14", "call 13", undefined])

    // The browser reconnects by itself, and may be sent a row it has
    stream.fail(0)
    act(() => [row(14), row(15)].forEach((r) => stream.send(r)))
    await within(activity).findByText("call 15;")
    expect(calls(activity).slice(0, 4)).toEqual(["call 15", "call 14", "call 13", undefined])
    expect(FakeEventSource.opened).toHaveLength(1)
  })

  it("lists each row once, newest first, when the log is read again", async () => {
    const { queryClient } = await renderApp("/projects/p1/feature/1")
    const activity = await open("Activity")
    await waitFor(() => expect(FakeEventSource.opened).toHaveLength(1))
    act(() => [row(13), row(14)].forEach((r) => FakeEventSource.opened[0].send(r)))
    await within(activity).findByText("call 14;")
    // A page of the log that has the last row from the stream, and one that has moved past both
    for (const newest of [14, 216]) {
      taskDb.activity["WL-1"] = Array.from({ length: newest - 12 }, (_, i) => row(newest - i)).concat(taskDb.activity["WL-1"].slice(-2))
      await act(() => queryClient.refetchQueries({ queryKey: ["task-activity"] }))
      await within(activity).findByText(`call ${newest};`)
      const ids = calls(activity).flatMap((call) => (call ? [Number(call.slice(5))] : []))
      expect(ids).toEqual(Array.from({ length: ids.length }, (_, i) => newest - i))
    }
    await userEvent.click(within(activity).getByRole("button", { name: "Show older" }))
    await waitFor(() => expect(within(activity).getAllByRole("listitem")).toHaveLength(206))
    expect(calls(activity).slice(0, 204)).toEqual(Array.from({ length: 204 }, (_, i) => `call ${216 - i}`))
  })

  it("collapses a long summary", async () => {
    taskDb.tasks["WL-2"] = taskPage({ id: "WL-2", has_activity: true })
    taskDb.activity["WL-2"] = [{ ...row(1), summary: `529 ${"overloaded ".repeat(30)}` }]
    await renderApp("/projects/p1/chore/2")
    const summary = await within(await open("Activity")).findByText(/^529 .*…$/)
    expect(summary.closest("details")).not.toHaveAttribute("open")
  })

  it("opens a new stream where the last one stopped when the browser gives up", async () => {
    await renderApp("/projects/p1/feature/1")
    const activity = await open("Activity")
    await waitFor(() => expect(FakeEventSource.opened).toHaveLength(1))
    act(() => FakeEventSource.opened[0].send(row(20)))
    await within(activity).findByText("call 20;")
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] })
    FakeEventSource.opened[0].fail(FakeEventSource.CLOSED)
    vi.advanceTimersByTime(2_000)
    expect(FakeEventSource.opened.map((s) => s.url)).toEqual(["/api/v1/tasks/WL-1/activity/events?after=12", "/api/v1/tasks/WL-1/activity/events?after=20"])
  })

  it("starts at the log's beginning when it read no rows, and stops when closed", async () => {
    taskDb.activity["WL-1"] = []
    await renderApp("/projects/p1/feature/1")
    const activity = await open("Activity")
    expect(await within(activity).findByText("No activity recorded yet.")).toBeInTheDocument()
    await waitFor(() => expect(FakeEventSource.opened).toHaveLength(1))
    expect(FakeEventSource.opened[0].url).toMatch(/after=0$/)
    await userEvent.click(activity.querySelector("summary")!)
    await waitFor(() => expect(FakeEventSource.opened[0].readyState).toBe(2))
  })

  it("pages back to the first row, a page at a time", async () => {
    taskDb.activity["WL-1"] = Array.from({ length: 450 }, (_, i) => row(450 - i))
    await renderApp("/projects/p1/feature/1")
    const activity = await open("Activity")
    for (const n of [200, 400]) {
      await waitFor(() => expect(within(activity).getAllByRole("listitem")).toHaveLength(n))
      await userEvent.click(within(activity).getByRole("button", { name: "Show older" }))
    }
    await waitFor(() => expect(within(activity).getAllByRole("listitem")).toHaveLength(450))
    expect(calls(activity)).toEqual(Array.from({ length: 450 }, (_, i) => `call ${450 - i}`))
    expect(within(activity).queryByRole("button", { name: "Show older" })).not.toBeInTheDocument()
  })
})
