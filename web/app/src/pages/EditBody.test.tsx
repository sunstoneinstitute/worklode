import { act, cleanup, fireEvent, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { HttpResponse, http } from "msw"
import { beforeAll, beforeEach, describe, expect, test, vi } from "vitest"
import { browser } from "@/api/session"
import type { components } from "@/api/schema"
import { db } from "@/mocks/db"
import { server } from "@/mocks/node"
import { renderApp } from "@/test/render"

// userEvent.type puts the caret at the start of the editor, so typed text
// comes first

// ProseMirror measures text and BlockNote's side menu hit-tests the pointer,
// neither of which jsdom lays out
beforeAll(() => {
  for (const proto of [Range.prototype, Text.prototype]) {
    Object.assign(proto, { getClientRects: () => [], getBoundingClientRect: () => new DOMRect() })
  }
  Object.assign(document, { elementFromPoint: () => null, elementsFromPoint: () => [] })
})

beforeEach(() => {
  localStorage.clear()
  db.projects.push({ id: "web", key: "WEB", name: "Web", horizon: "standing", repos: [] })
  db.rules.push({ id: 7, ref: "WEB-REQ-7", project: "web", heading: "Seven", kind: "requirement", status: "draft", body: "v1 text\n" })
  db.docs.push({ id: 89, ref: "WEB-SPEC-89", project: "web", kind: "spec", number: 89, title: "Web spec", status: "draft", body: "spec text\n" })
  db.tasks.push({ id: "WEB-9", project: "web", kind: "feature", title: "Ninth task", state: "ready", priority: "medium", body: "task text\n" })
})

const rule = () => db.rules.find((r) => r.id === 7)!
const body = () => screen.findByRole("textbox", { name: "Body" })

async function typeAndSave(text: string) {
  await userEvent.type(await body(), text)
  await userEvent.click(screen.getByRole("button", { name: "Save" }))
}

test("a moved body shows both texts and re-saves against the new hash", async () => {
  await renderApp("/projects/web/rule/7/edit")
  await waitFor(async () => expect(await body()).toHaveAttribute("contenteditable", "true"))
  rule().body = "agent wrote this\n" // rewritten in place under the editor, version unchanged
  await typeAndSave("mine")
  const view = await screen.findByRole("region", { name: "Newer stored text" })
  expect(view).toHaveTextContent("agent wrote this")
  await userEvent.click(screen.getByRole("button", { name: "Keep mine" }))
  // The server has the text before the page has its answer
  await waitFor(() => expect(screen.queryByRole("region", { name: "Newer stored text" })).not.toBeInTheDocument())
  expect(rule().body).toContain("mine")
})

test("Save sends blocks, the loaded hash and the lock session; the next save uses the saved hash", async () => {
  const sent: components["schemas"]["EditRuleInput"][] = []
  server.events.on("request:start", async ({ request }) => {
    if (request.method === "PUT" && request.url.includes("/api/v1/rules/")) sent.push(await request.clone().json())
  })
  await renderApp("/projects/web/rule/7/edit")
  await waitFor(async () => expect(await body()).toHaveAttribute("contenteditable", "true"))
  await typeAndSave(" one")
  await waitFor(() => expect(rule().body).toBe(" onev1 text\n"))
  await typeAndSave(" two")
  await waitFor(() => expect(rule().body).toBe(" two onev1 text\n"))
  server.events.removeAllListeners()
  expect(sent[0]).toEqual(
    expect.objectContaining({
      heading: "Seven",
      blocks: expect.arrayContaining([expect.objectContaining({ type: "paragraph" })]),
      if_body_sha256: await sha("v1 text\n"),
      lock_session: db.locks.get("rule:7")?.session,
    }),
  )
  expect(sent[0]).not.toHaveProperty("body")
  expect(sent[1].if_body_sha256).toBe(await sha(" onev1 text\n"))
})

test("Take theirs reloads the stored text into the editor", async () => {
  await renderApp("/projects/web/rule/7/edit")
  await waitFor(async () => expect(await body()).toHaveAttribute("contenteditable", "true"))
  rule().body = "agent wrote this\n"
  await typeAndSave("mine")
  await screen.findByRole("region", { name: "Newer stored text" })
  rule().body = "agent wrote more\n" // the reload reads the server, not the conflict's copy
  await userEvent.click(screen.getByRole("button", { name: "Take theirs" }))
  await waitFor(() => expect(screen.queryByRole("region", { name: "Newer stored text" })).not.toBeInTheDocument())
  expect(await body()).toHaveTextContent("agent wrote more")
  expect(await body()).not.toHaveTextContent("mine")
  await typeAndSave("!")
  await waitFor(() => expect(rule().body).toBe("!agent wrote more\n"))
})

test("a save refused for the lock goes to the lost-lock path", async () => {
  server.use(
    http.put("/api/v1/rules/:id", () => {
      const lock: components["schemas"]["BodyLock"] = { kind: "rule", subject_id: "7", holder: "u2" }
      return HttpResponse.json(lock, { status: 409 })
    }),
  )
  await renderApp("/projects/web/rule/7/edit")
  await waitFor(async () => expect(await body()).toHaveAttribute("contenteditable", "true"))
  await typeAndSave(" lost")
  expect(await screen.findByRole("status")).toHaveTextContent(/no longer hold the lock/i)
  expect(await screen.findByRole("region", { name: "Your unsaved changes" })).toHaveTextContent("lostv1 text")
  expect(screen.queryByRole("region", { name: "Newer stored text" })).not.toBeInTheDocument()
})

const draftKey = () => Object.keys(localStorage).find((k) => k.includes(":body:rule:7"))

test("a lost lock keeps the unsaved blocks read-only until retaken", async () => {
  const sent: components["schemas"]["EditRuleInput"][] = []
  server.events.on("request:start", async ({ request }) => {
    if (request.method === "PUT" && request.url.includes("/api/v1/rules/")) sent.push(await request.clone().json())
  })
  await renderApp("/projects/web/rule/7/edit")
  await waitFor(async () => expect(await body()).toHaveAttribute("contenteditable", "true"))
  await userEvent.type(await body(), "mine ")
  db.locks.end("rule:7", { reason: "unlocked", by: "u2" })
  await userEvent.click(screen.getByRole("button", { name: "Save" }))
  const kept = await screen.findByRole("region", { name: "Your unsaved changes" })
  expect(kept).toHaveTextContent("mine v1 text")
  expect(screen.getByRole("button", { name: "Bold" })).toBeDisabled()
  expect(screen.getByRole("status")).toHaveTextContent(/no longer hold the lock/i)
  expect(JSON.parse(localStorage.getItem(draftKey()!)!).values.sha).toBe(await sha("v1 text\n"))
  await userEvent.click(screen.getByRole("button", { name: "Take the lock again" }))
  await waitFor(async () => expect(await body()).toHaveAttribute("contenteditable", "true"))
  expect(await body()).toHaveTextContent("mine v1 text")
  await userEvent.click(screen.getByRole("button", { name: "Save" }))
  await waitFor(() => expect(rule().body).toBe("mine v1 text\n"))
  server.events.removeAllListeners()
  expect(sent.at(-1)?.if_body_sha256).toBe(await sha("v1 text\n"))
  expect(draftKey()).toBeUndefined()
})

describe("a text somebody else has locked", () => {
  const held = (can_unlock: boolean) => {
    db.crew.push({ actor: "u2", display_name: "Bea Ortiz" })
    db.locks.set("rule:7", { holder: "u2", can_unlock })
  }

  test("says so until they leave, and then edits the text they saved", async () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] })
    try {
      held(false)
      await renderApp("/projects/web/rule/7/edit")
      await userEvent.click(await screen.findByRole("button", { name: "Read only" }))
      expect(screen.getByRole("status")).toHaveTextContent("Read only: someone else is editing this.")
      rule().body = "Bea wrote this\n"
      db.locks.delete("rule:7")
      await vi.advanceTimersByTimeAsync(10_000)
      await waitFor(() => expect(screen.getByRole("status")).toHaveTextContent("Nobody is editing this any more."))
      await userEvent.click(screen.getByRole("button", { name: "Edit it" }))
      await waitFor(async () => expect(await body()).toHaveAttribute("contenteditable", "true"))
      expect(await body()).toHaveTextContent("Bea wrote this")
      expect(screen.queryByText(/is editing this|Nobody is editing/)).not.toBeInTheDocument()
      await typeAndSave("Me too. ")
      await waitFor(() => expect(rule().body).toBe("Me too. Bea wrote this\n"))
    } finally {
      vi.useRealTimers()
    }
  })

  test("is free at once for whoever unlocks it", async () => {
    held(true)
    await renderApp("/projects/web/rule/7/edit")
    await userEvent.click(await screen.findByRole("button", { name: "Unlock" }))
    await userEvent.click(screen.getByRole("button", { name: "Unlock" }))
    await screen.findByRole("dialog", { name: "Unlocked." })
    await userEvent.click(screen.getByRole("button", { name: "OK" }))
    expect(screen.getByRole("status")).toHaveTextContent("Nobody is editing this any more.")
  })
})

test("an existing draft opens before the server's blocks, and Discard draft goes back to them", async () => {
  await renderApp("/projects/web/rule/7/edit")
  await waitFor(async () => expect(await body()).toHaveAttribute("contenteditable", "true"))
  await userEvent.type(await body(), "draft ")
  window.dispatchEvent(new Event("pagehide")) // writes the draft before the release
  expect(draftKey()).toBeDefined()
  cleanup()
  await renderApp("/projects/web/rule/7/edit")
  expect(await body()).toHaveTextContent("draft v1 text")
  expect(await screen.findByRole("status")).toHaveTextContent(/draft restored/i)
  await userEvent.click(screen.getByRole("button", { name: "Discard draft" }))
  await waitFor(async () => expect(await body()).not.toHaveTextContent("draft"))
  expect(draftKey()).toBeUndefined()
})

test("a plan that gets too long says so before it is saved, and takes it back", async () => {
  db.planBudget = { soft: 10, hard: 20 }
  db.docs.push({ id: 90, ref: "WEB-PLAN-90", project: "web", kind: "plan", number: 90, title: "Web plan", status: "draft", body: "plan text\n" })
  const saves: string[] = []
  server.events.on("request:start", ({ request }) => {
    if (request.method === "PUT" && request.url.endsWith("/body")) saves.push(request.url)
  })
  await renderApp("/projects/web/plan/90/edit")
  await waitFor(async () => expect(await body()).toHaveAttribute("contenteditable", "true"))
  expect(screen.queryByText(/This plan is/)).not.toBeInTheDocument()

  await userEvent.type(await body(), "twenty characters ok")
  expect(await screen.findByText(/This plan is getting long: over 10 tokens/, undefined, { timeout: 3000 })).toHaveTextContent("It has about 17 now.")
  await userEvent.type(await body(), "twenty characters ok")
  expect(await screen.findByText(/This plan is too long to save: the limit is 20 tokens/, undefined, { timeout: 3000 })).toHaveTextContent("It has about 28 now.")
  expect(await body()).toHaveAttribute("contenteditable", "true")
  expect(saves).toEqual([])

  await userEvent.type(await body(), "{Backspace>45/}")
  await waitFor(() => expect(screen.queryByText(/This plan is/)).not.toBeInTheDocument(), { timeout: 3000 })
})

test("a rule is not measured, since it has no limit", async () => {
  const asked: string[] = []
  server.events.on("request:start", ({ request }) => {
    if (request.url.includes("/measure")) asked.push(request.url)
  })
  db.planBudget = { soft: 0, hard: 1 }
  await renderApp("/projects/web/rule/7/edit")
  await waitFor(async () => expect(await body()).toHaveAttribute("contenteditable", "true"))
  await typeAndSave("more")
  await waitFor(() => expect(rule().body).toBe("morev1 text\n"))
  expect(asked).toEqual([])
})

test("leaving with unsaved changes asks first", async () => {
  const { router } = await renderApp("/projects/web/rule/7/edit")
  await waitFor(async () => expect(await body()).toHaveAttribute("contenteditable", "true"))
  await userEvent.type(await body(), " unsaved")
  // The blocked navigation never settles, so it is not awaited
  act(() => void router.navigate({ to: "/projects" }))
  expect(await screen.findByRole("dialog", { name: "You have unsaved changes." })).toBeInTheDocument()
  expect(router.state.location.pathname).toBe("/projects/web/rule/7/edit")
})

test("/projects/web/spec/89/edit opens the document editor", async () => {
  await renderApp("/projects/web/spec/89/edit")
  expect(await screen.findByRole("heading", { name: "WEB-SPEC-89: Web spec" })).toBeInTheDocument()
  expect(await body()).toHaveTextContent("spec text")
})

describe("the task form (WL-REQ-1892)", () => {
  const task = () => db.tasks.find((t) => t.id === "WEB-9")!
  type Sent = components["schemas"]["EditTaskInput"]

  function captureSaves() {
    const sent: Sent[] = []
    server.events.on("request:start", async ({ request }) => {
      if (request.method === "PATCH") sent.push(await request.clone().json())
    })
    return sent
  }

  beforeEach(() => {
    vi.spyOn(browser, "assign").mockImplementation(() => {})
    return () => {
      server.events.removeAllListeners()
      vi.restoreAllMocks()
    }
  })

  test("/projects/web/feature/9/edit saves the body under the lock, with the other fields", async () => {
    const sent = captureSaves()
    await renderApp("/projects/web/feature/9/edit")
    expect(await screen.findByRole("heading", { name: "WEB-9: Ninth task" })).toBeInTheDocument()
    await waitFor(async () => expect(await body()).toHaveAttribute("contenteditable", "true"))
    await userEvent.type(screen.getByLabelText("Title"), "!")
    await typeAndSave(" more")
    await waitFor(() => expect(task().body).toBe(" moretask text\n"))
    expect(task().title).toBe("Ninth task!")
    expect(browser.assign).toHaveBeenCalledWith("/projects/web/feature/9")
    expect(sent[0]).toMatchObject({ if_body_sha256: await sha("task text\n"), lock_session: expect.any(String) })
    expect(sent[0]).not.toHaveProperty("kind")
  })

  test("a title-only save carries no body and no lock session", async () => {
    const sent = captureSaves()
    await renderApp("/projects/web/feature/9/edit")
    await waitFor(async () => expect(await body()).toHaveAttribute("contenteditable", "true"))
    await userEvent.type(screen.getByLabelText("Title"), "!")
    await userEvent.click(screen.getByRole("button", { name: "Save" }))
    await waitFor(() => expect(task().title).toBe("Ninth task!"))
    expect(sent[0]).not.toHaveProperty("blocks")
    expect(sent[0]).not.toHaveProperty("lock_session")
  })

  test("a save sends only what its writer changed, so it puts nothing older back", async () => {
    const sent = captureSaves()
    await renderApp("/projects/web/feature/9/edit")
    fireEvent.change(await screen.findByLabelText("Due"), { target: { value: "2027-01-31" } })
    Object.assign(task(), { title: "Another title", priority: "critical", due: "" })
    await userEvent.click(screen.getByRole("button", { name: "Save" }))
    await waitFor(() => expect(browser.assign).toHaveBeenCalledWith("/projects/web/feature/9"))
    expect(sent).toEqual([{ due: "2027-01-31" }])
    expect(task()).toMatchObject({ title: "Another title", priority: "critical", due: "2027-01-31" })
  })

  test("a save with nothing changed leaves without a write", async () => {
    const sent = captureSaves()
    await renderApp("/projects/web/feature/9/edit")
    await userEvent.click(await screen.findByRole("button", { name: "Save" }))
    await waitFor(() => expect(browser.assign).toHaveBeenCalledWith("/projects/web/feature/9"))
    expect(sent).toEqual([])
  })

  test("a title someone else changed meanwhile is not replaced until its writer has seen it", async () => {
    await renderApp("/projects/web/feature/9/edit")
    const title = await screen.findByLabelText("Title")
    await userEvent.type(title, "!")
    task().title = "Another title"
    const save = () => userEvent.click(screen.getByRole("button", { name: "Save" }))
    await save()
    expect(
      await screen.findByText("Nothing was saved, because someone changed the title to “Another title” after you read it. What you typed is still here. Saving it again replaces theirs."),
    ).toBeInTheDocument()
    expect(task().title).toBe("Another title")
    expect(title).toHaveValue("Ninth task!")
    expect(await screen.findByRole("heading", { name: "WEB-9: Another title" })).toBeInTheDocument()
    expect(browser.assign).not.toHaveBeenCalled()
    // The box says what is stored, the first title included
    await userEvent.type(title, "{Backspace}")
    await save()
    await waitFor(() => expect(task().title).toBe("Ninth task"))
  })

  test("a change undone on a page that is still open after its save is put back", async () => {
    await renderApp("/projects/web/feature/9/edit")
    const title = await screen.findByLabelText("Title")
    await userEvent.type(title, "X")
    await userEvent.click(screen.getByRole("button", { name: "Save" }))
    await waitFor(() => expect(browser.assign).toHaveBeenCalledTimes(1))
    expect(task().title).toBe("Ninth taskX")
    await userEvent.type(title, "{Backspace}")
    await userEvent.click(screen.getByRole("button", { name: "Save" }))
    await waitFor(() => expect(browser.assign).toHaveBeenCalledTimes(2))
    expect(task().title).toBe("Ninth task")
  })

  describe("undoing a change after the answer to its save got lost", () => {
    const press = () => userEvent.click(screen.getByRole("button", { name: "Save" }))
    const title = () => screen.getByLabelText("Title")

    /** Changes the title and the due date and saves them, with no answer; `record` says what the server did before that */
    async function saveUnanswered(record: Partial<ReturnType<typeof task>>) {
      task().due = ""
      const page = await renderApp("/projects/web/feature/9/edit")
      await userEvent.type(await screen.findByLabelText("Title"), "X")
      fireEvent.change(screen.getByLabelText("Due"), { target: { value: "2027-01-31" } })
      server.use(
        http.patch(
          "/api/v1/tasks/:id",
          () => {
            Object.assign(task(), record)
            return HttpResponse.error()
          },
          { once: true },
        ),
      )
      await press()
      expect(await screen.findByText(/Saving it again does no harm\./)).toBeInTheDocument()
      return page
    }

    async function undo() {
      await userEvent.type(title(), "{Backspace}")
      fireEvent.change(screen.getByLabelText("Due"), { target: { value: "" } })
    }

    for (const { did, record } of [
      { did: "recorded", record: { title: "Ninth taskX", due: "2027-01-31" } },
      { did: "not recorded", record: {} },
    ]) {
      test(`${did}: the next save puts it back`, async () => {
        await saveUnanswered(record)
        await undo()
        await press()
        await waitFor(() => expect(browser.assign).toHaveBeenCalledWith("/projects/web/feature/9"))
        expect(task()).toMatchObject({ title: "Ninth task", due: "", priority: "medium" })
      })
    }

    test("leaving still asks, because the server may hold the change", async () => {
      const { router } = await saveUnanswered({ title: "Ninth taskX", due: "2027-01-31" })
      await undo()
      act(() => void router.navigate({ to: "/projects" }))
      expect(await screen.findByRole("dialog", { name: "You have unsaved changes." })).toBeInTheDocument()
    })

    test("someone else's title is still not replaced unseen", async () => {
      await saveUnanswered({ title: "Ninth taskX" })
      task().title = "Another title"
      await undo()
      await press()
      expect(await screen.findByText(/^Nothing was saved, because someone changed the title to “Another title” after you read it\./)).toBeInTheDocument()
      expect(task().title).toBe("Another title")
    })
  })

  test("when someone else holds the lock only the body is read-only, with the holder named", async () => {
    const sent = captureSaves()
    server.use(http.post("/api/v1/locks/:kind/:id", () => HttpResponse.json({ kind: "task", subject_id: "WEB-9", holder: "ada" }, { status: 409 })))
    await renderApp("/projects/web/feature/9/edit")
    await userEvent.click(await screen.findByRole("button", { name: "Read only" }))
    expect(await screen.findByRole("status")).toHaveTextContent("Read only: Ada Lovelace is editing this text.")
    expect(await body()).toHaveAttribute("contenteditable", "false")
    await userEvent.type(screen.getByLabelText("Title"), "!")
    await userEvent.click(screen.getByRole("button", { name: "Save" }))
    await waitFor(() => expect(task().title).toBe("Ninth task!"))
    expect(sent[0]).not.toHaveProperty("blocks")
  })

  test("a 409 shows the newer text and keeps the other values; Take theirs loads it", async () => {
    const newer = "newer text\n"
    await renderApp("/projects/web/feature/9/edit")
    await waitFor(async () => expect(await body()).toHaveAttribute("contenteditable", "true"))
    task().body = newer
    await userEvent.type(screen.getByLabelText("Title"), "!")
    await typeAndSave(" mine")
    const pane = await screen.findByRole("region", { name: "Newer stored text" })
    expect(pane).toHaveTextContent("newer text")
    expect(screen.getByLabelText("Title")).toHaveValue("Ninth task!")
    await userEvent.click(within(pane).getByRole("button", { name: "Take theirs" }))
    await waitFor(async () => expect(await body()).toHaveTextContent("newer text"))
    expect(screen.queryByRole("region", { name: "Newer stored text" })).not.toBeInTheDocument()
    expect(screen.getByLabelText("Title")).toHaveValue("Ninth task!")
  })

  const taskDraft = () => Object.keys(localStorage).find((k) => k.includes(":task:WEB-9"))

  test("a save deletes the draft, and leaving does not write it back", async () => {
    vi.mocked(browser.assign).mockImplementation(() => void window.dispatchEvent(new Event("pagehide")))
    await renderApp("/projects/web/feature/9/edit")
    await waitFor(async () => expect(await body()).toHaveAttribute("contenteditable", "true"))
    await typeAndSave(" more")
    await waitFor(() => expect(browser.assign).toHaveBeenCalled())
    expect(taskDraft()).toBeUndefined()
  })

  test("Take theirs leaves nothing unsaved when only the body differed", async () => {
    await renderApp("/projects/web/feature/9/edit")
    await waitFor(async () => expect(await body()).toHaveAttribute("contenteditable", "true"))
    task().body = "newer text\n"
    await typeAndSave(" mine")
    const pane = await screen.findByRole("region", { name: "Newer stored text" })
    await userEvent.click(within(pane).getByRole("button", { name: "Take theirs" }))
    await waitFor(async () => expect(await body()).toHaveTextContent("newer text"))
    expect(taskDraft()).toBeUndefined()
    await userEvent.click(screen.getByRole("button", { name: "Cancel" }))
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument()
    expect(browser.assign).toHaveBeenCalled()
  })

  test("Take theirs keeps a changed title unsaved", async () => {
    await renderApp("/projects/web/feature/9/edit")
    await waitFor(async () => expect(await body()).toHaveAttribute("contenteditable", "true"))
    task().body = "newer text\n"
    await userEvent.type(screen.getByLabelText("Title"), "!")
    await typeAndSave(" mine")
    const pane = await screen.findByRole("region", { name: "Newer stored text" })
    await userEvent.click(within(pane).getByRole("button", { name: "Take theirs" }))
    await userEvent.click(screen.getByRole("button", { name: "Cancel" }))
    expect(await screen.findByRole("dialog")).toHaveTextContent("You have unsaved changes.")
  })

  test("a locked kind shows as text with the server's reason", async () => {
    server.use(
      http.get("/api/v1/tasks/:id", async ({ request }) => {
        const blocks = new URL(request.url).searchParams.has("as") ? { blocks: [], body_sha256: "x" } : {}
        return HttpResponse.json({ ...task(), ...blocks, field_access: { kind: "kind cannot change once set" } })
      }),
    )
    await renderApp("/projects/web/feature/9/edit")
    expect(await screen.findByText("kind cannot change once set")).toBeInTheDocument()
    expect(screen.getByText("Feature")).toBeInTheDocument()
    expect(screen.queryByRole("combobox", { name: "Kind" })).not.toBeInTheDocument()
  })
})

test("a kind that names neither a document nor a task is not found", async () => {
  await renderApp("/projects/web/widget/9/edit")
  expect(await screen.findByRole("heading", { name: "Page not found" })).toBeInTheDocument()
})

async function sha(text: string) {
  const { sha256Hex } = await import("@/editor/bytes")
  return sha256Hex(text)
}

test("the rule page reads the text again after a save", async () => {
  const { router } = await renderApp("/projects/web/rule/7")
  expect(await screen.findByText("v1 text")).toBeInTheDocument()
  await act(() => router.navigate({ to: "/projects/$projectId/rule/$n/edit", params: { projectId: "web", n: "7" } }))
  await waitFor(async () => expect(await body()).toHaveAttribute("contenteditable", "true"))
  await typeAndSave("new ")
  await waitFor(() => expect(rule().body).toBe("new v1 text\n"))
  await act(async () => router.history.back())
  await waitFor(() => expect(screen.getByRole("region", { name: "Text" })).toHaveTextContent("new v1 text"))
})
