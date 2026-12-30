import { act, cleanup, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { HttpResponse, http } from "msw"
import { beforeAll, beforeEach, describe, expect, test, vi } from "vitest"
import { browser } from "@/api/queries"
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
  await waitFor(() => expect(rule().body).toContain("mine"))
  expect(screen.queryByRole("region", { name: "Newer stored text" })).not.toBeInTheDocument()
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
  await waitFor(() => expect(draftKey()).toBeUndefined())
})

test("text typed while a save runs stays unsaved, in the editor and in the draft, and saves next", async () => {
  let answer = () => {}
  const held = new Promise<void>((resolve) => (answer = resolve))
  server.use(
    http.put("/api/v1/rules/:id", async () => {
      await held
      return undefined // the stock handler answers
    }),
  )
  await renderApp("/projects/web/rule/7/edit")
  await waitFor(async () => expect(await body()).toHaveAttribute("contenteditable", "true"))
  await typeAndSave("one ")
  await userEvent.type(await body(), "two ")
  answer()
  await waitFor(() => expect(rule().body).toBe("one v1 text\n"))
  const save = await screen.findByRole("button", { name: "Save" })
  await waitFor(() => expect(save).toBeEnabled())
  const draft = JSON.parse(localStorage.getItem(draftKey()!)!).values
  expect(draft.blocks).toContain("two one v1 text")
  expect(draft.sha).toBe(await sha("one v1 text\n"))
  await userEvent.click(save)
  await waitFor(() => expect(rule().body).toBe("two one v1 text\n"))
  await waitFor(() => expect(draftKey()).toBeUndefined())
})

test("edits are kept in the browser while they are made", async () => {
  await renderApp("/projects/web/rule/7/edit")
  await waitFor(async () => expect(await body()).toHaveAttribute("contenteditable", "true"))
  await userEvent.type(await body(), "kept ")
  await waitFor(() => expect(localStorage.getItem(draftKey()!)).toContain("kept v1 text"), { timeout: 3000 })
})

test("a refused save says why, keeps the text and the draft, and goes to the block", async () => {
  server.use(
    http.put("/api/v1/rules/:id", async ({ request }) => {
      const { blocks } = (await request.json()) as { blocks: { id: string }[] }
      const refused = { reason: "changed", path: [0], block_id: blocks[0].id, block_type: "paragraph", message: "It can't be stored.", excerpt: "bad v1" }
      const answer: components["schemas"]["BodyRefusal"] = { error: "The save was refused", refused }
      return HttpResponse.json(answer, { status: 422 })
    }),
  )
  await renderApp("/projects/web/rule/7/edit")
  await waitFor(async () => expect(await body()).toHaveAttribute("contenteditable", "true"))
  await typeAndSave("bad ")
  const note = await screen.findByRole("alert")
  expect(note).toHaveTextContent("Not saved. It can't be stored. Your text is still here. It starts with “bad v1”.")
  expect(await body()).toHaveTextContent("bad v1 text")
  expect(localStorage.getItem(draftKey()!)).toContain("bad v1 text")
  await userEvent.click(within(note).getByRole("button", { name: "Go to it" }))
  expect(getSelection()?.anchorNode?.parentElement?.closest("[data-id]")).toHaveTextContent("bad v1 text")
})

test.each([
  ["the same", {}, { kind: "rule", result: "same" }],
  ["different", { blocks: [{ type: "paragraph", content: [{ type: "text", text: "less", styles: {} }] }] }, { kind: "rule", result: "different", block_type: "paragraph" }],
])("a save compares the stored text with what is shown and reports it: %s", async (_name, stored, report) => {
  const reports: unknown[] = []
  server.use(
    http.put("/api/v1/rules/:id", async ({ request }) => {
      const { blocks } = (await request.json()) as { blocks: components["schemas"]["EditorBlock"][] }
      return HttpResponse.json({ body: "x\n", body_sha256: "next", blocks, ...stored })
    }),
    http.post("/api/v1/editor-checks", async ({ request }) => {
      reports.push(await request.json())
      return new HttpResponse(null, { status: 204 })
    }),
  )
  await renderApp("/projects/web/rule/7/edit")
  await waitFor(async () => expect(await body()).toHaveAttribute("contenteditable", "true"))
  await typeAndSave("more ")
  await waitFor(() => expect(reports).toEqual([report]))
  if (report.result === "same") {
    await waitFor(() => expect(draftKey()).toBeUndefined())
    expect(screen.queryByRole("alert")).not.toBeInTheDocument()
  } else {
    expect(await screen.findByRole("alert")).toHaveTextContent("what was stored reads differently")
    expect(await body()).toHaveTextContent("more v1 text")
    expect(localStorage.getItem(draftKey()!)).toContain("more v1 text")
    expect(screen.getByRole("button", { name: "Save" })).toBeEnabled()
  }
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
    await waitFor(() => expect(browser.assign).toHaveBeenCalledWith("/projects/web/feature/9"))
    expect(sent[0]).toMatchObject({ if_body_sha256: await sha("task text\n"), lock_session: expect.any(String) })
    expect(sent[0]).not.toHaveProperty("kind")
  })

  test("text typed while a save runs stays unsaved on the page, and the next save has it", async () => {
    let answer = () => {}
    const held = new Promise<void>((resolve) => (answer = resolve))
    server.use(
      http.patch("/api/v1/tasks/:id", async () => {
        await held
        return undefined // the stock handler answers
      }),
    )
    await renderApp("/projects/web/feature/9/edit")
    await waitFor(async () => expect(await body()).toHaveAttribute("contenteditable", "true"))
    await userEvent.type(await body(), "one ")
    await userEvent.keyboard("{Control>}s{/Control}")
    await userEvent.type(await body(), "two")
    answer()
    await waitFor(() => expect(task().body).toBe("one task text\n"))
    const save = await screen.findByRole("button", { name: "Save" })
    await waitFor(() => expect(save).toBeEnabled())
    expect(browser.assign).not.toHaveBeenCalled()
    expect(await body()).toHaveTextContent("one task texttwo")
    await userEvent.click(save)
    await waitFor(() => expect(task().body).toBe("one task texttwo\n"))
    await waitFor(() => expect(browser.assign).toHaveBeenCalled())
  })

  test("a save that ends after the form was left takes nobody away", async () => {
    let answer = () => {}
    const held = new Promise<void>((resolve) => (answer = resolve))
    server.use(
      http.patch("/api/v1/tasks/:id", async () => {
        await held
        return undefined // the stock handler answers
      }),
    )
    const checked = new Promise<void>((resolve) =>
      server.events.on("response:mocked", ({ request }) => {
        if (request.url.includes("/editor-checks")) resolve()
      }),
    )
    const { unmount } = await renderApp("/projects/web/feature/9/edit")
    await waitFor(async () => expect(await body()).toHaveAttribute("contenteditable", "true"))
    await typeAndSave("one ")
    unmount()
    answer()
    await checked
    await new Promise((resolve) => setTimeout(resolve))
    expect(task().body).toBe("one task text\n")
    expect(browser.assign).not.toHaveBeenCalled()
  })

  test("a refused body is said by the form, and stays", async () => {
    const refused = { reason: "changed", path: [], message: "It can't be stored." }
    server.use(http.patch("/api/v1/tasks/:id", () => HttpResponse.json({ error: "refused", refused }, { status: 422 })))
    await renderApp("/projects/web/feature/9/edit")
    await waitFor(async () => expect(await body()).toHaveAttribute("contenteditable", "true"))
    await userEvent.type(await body(), "bad ")
    await userEvent.keyboard("{Control>}s{/Control}")
    expect(await screen.findByRole("alert")).toHaveTextContent("Not saved. It can't be stored. Your text is still here.")
    expect(await body()).toHaveTextContent("bad task text")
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
