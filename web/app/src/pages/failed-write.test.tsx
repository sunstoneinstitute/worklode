import { act, fireEvent, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { onlineManager } from "@tanstack/react-query"
import { HttpResponse, getResponse, http } from "msw"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { browser } from "@/api/session"
import { handlers } from "@/mocks/all"
import { db } from "@/mocks/db"
import { server } from "@/mocks/node"
import { approvals } from "@/mocks/pages/approvals"
import { decisions } from "@/mocks/pages/decisions"
import { deleted } from "@/mocks/pages/deleted"
import { renderApp } from "@/test/render"

const TYPED = "The numbers in part two do not add up"

const corner = () => within(screen.getByRole("region", { name: /Notifications/ }))
const toast = async (title: string | RegExp) => (await corner().findByText(title)).closest("li")!
const rowOf = async (text: string) => within((await screen.findByText(text)).closest("li")!)

let user = userEvent.setup()
beforeEach(() => {
  user = userEvent.setup()
})

interface Act {
  name: string
  path: string
  route: string
  /** Does the act, up to the click that sends it */
  press: () => Promise<void>
  /** What the server does when it records the act */
  record: () => void
  /** The typed text's box, when the act has one */
  box?: string
}

/** Writes a reason on Reviews and sends it */
async function decide(button: string, box: string) {
  const row = await rowOf("Launch plan")
  await user.click(row.getByRole("button", { name: button }))
  await user.type(row.getByRole("textbox", { name: box }), TYPED)
  await user.click(row.getByRole("button", { name: button }))
}

const askForChanges: Act = {
  name: "Request changes: Launch plan, version 1",
  path: "/reviews",
  route: "/api/v1/approvals/:id/decide",
  press: () => decide("Request changes", "What has to change?"),
  record: () => void Object.assign(approvals.rows[0], { state: "changes_requested" }),
  box: "What has to change?",
}
const restore: Act = {
  name: "Restore WL-90",
  path: "/projects/p1/deleted",
  route: "/api/v1/tasks/:id/undelete",
  press: async () => {
    const row = await rowOf("WL-90")
    await user.click(row.getByRole("button", { name: "Restore" }))
    await user.click(row.getByRole("button", { name: "Confirm" }))
  },
  record: () => void (deleted.tasks = deleted.tasks.filter(({ id }) => id !== "WL-90")),
}
const reject: Act = {
  ...askForChanges,
  name: "Reject: Launch plan, version 1",
  press: () => decide("Reject", "Why is this rejected?"),
  record: () => void Object.assign(approvals.rows[0], { state: "rejected" }),
  box: "Why is this rejected?",
}

const answerUnit: Act = {
  name: "Answer “Which unit leads?”",
  path: "/projects/p1/decisions",
  route: "/api/v1/tasks/:id/decisions/:key/decide",
  press: async () => {
    const row = await rowOf("Which unit leads?")
    await user.click(row.getByRole("button", { name: "Answer" }))
    await user.click(row.getByRole("radio", { name: "Something else" }))
    await user.type(row.getByRole("textbox", { name: "Your answer" }), TYPED)
    await user.click(row.getByRole("button", { name: "Record answer" }))
  },
  record: () => {},
  box: "Your answer",
}

const lost = [
  { how: "the connection drops", answer: () => HttpResponse.error() },
  { how: "a proxy answers 502", answer: () => new HttpResponse("<h1>Bad Gateway</h1>", { status: 502, headers: { "Content-Type": "text/html" } }) },
]

describe("a write whose answer is lost", () => {
  for (const one of [askForChanges, reject, restore]) {
    for (const { how, answer } of lost) {
      it(`“${one.name}”, recorded: the page shows how things stand, and nothing says refused when ${how}`, async () => {
        server.use(
          http.post(one.route, () => {
            one.record()
            return answer()
          }),
        )
        await renderApp(one.path)
        await one.press()
        const note = await toast(`No clear answer to “${one.name}”`)
        expect(note).toHaveTextContent(/it is not known whether (this|it) was recorded\. The page has been read again, so look there before you try again\./)
        expect(document.body).not.toHaveTextContent(/refused/)
        if (one.box) expect(within(note).getByRole("textbox", { name: "What you wrote:" })).toHaveValue(TYPED)
      })
    }

    it(`“${one.name}”, not recorded: the control says so, and the same button works again`, async () => {
      server.use(http.post(one.route, () => HttpResponse.error(), { once: true }))
      const { queryClient } = await renderApp(one.path)
      await one.press()
      expect(await screen.findByRole("alert")).toHaveTextContent("The server did not answer, so it is not known whether this was recorded. The page has been read again")
      expect(document.body).not.toHaveTextContent(/refused/)
      await waitFor(() => expect(queryClient.isMutating() + queryClient.isFetching()).toBe(0))
      if (one.box) {
        const box = screen.getByRole("textbox", { name: one.box })
        expect(box).toHaveValue(TYPED)
        await user.click(within(box.closest("form")!).getByRole("button", { name: /^(Request changes|Reject)$/ }))
        await waitFor(() => expect(approvals.rows[0].decision_note).toBe(TYPED))
      } else {
        await one.press()
        await waitFor(() => expect(deleted.tasks.map(({ id }) => id)).not.toContain("WL-90"))
      }
    })
  }

  it.each([
    { act: askForChanges, send: "Request changes", stands: () => approvals.rows[0].decision_note },
    { act: answerUnit, send: "Record answer", stands: () => decisions.rows[3].answer?.freetext },
  ])("“$act.name”, recorded but the page not read again: pressed again it is done, not refused", async ({ act: one, send, stands }) => {
    await renderApp(one.path)
    await rowOf(one.path === "/reviews" ? "Launch plan" : "Which unit leads?")
    server.use(
      http.get("/api/v1/*", () => HttpResponse.error()),
      http.post(
        one.route,
        async ({ request }) => {
          await getResponse(handlers, request)
          return HttpResponse.error()
        },
        { once: true },
      ),
    )
    await one.press()
    expect(await screen.findByRole("alert")).toHaveTextContent("The page could not be read again either")
    expect(stands()).toBe(TYPED)
    server.resetHandlers()
    const box = screen.getByRole("textbox", { name: one.box })
    expect(box).toHaveValue(TYPED)
    await user.click(within(box.closest("form")!).getByRole("button", { name: send }))
    await waitFor(() => expect(box).not.toBeInTheDocument())
    expect(document.body).not.toHaveTextContent(/refused|nothing was recorded|already/i)
    expect(stands()).toBe(TYPED)
  })

  it("says so when the page could not be read again either", async () => {
    await renderApp("/projects/p1/deleted")
    await rowOf("WL-90")
    server.use(http.all("/api/v1/*", () => HttpResponse.error()))
    await restore.press()
    expect(await screen.findByRole("alert")).toHaveTextContent("The page could not be read again either, so it may show how things stood before.")
  })

  it("tells whoever sends a new idea to look for it first", async () => {
    server.use(http.post("/api/v1/ideas", () => HttpResponse.error()))
    await renderApp("/ideas/new")
    await user.type(screen.getByLabelText("Title"), TYPED)
    await user.click(screen.getByRole("button", { name: "Submit" }))
    expect(await toast("No clear answer when trying to save the idea")).toHaveTextContent("Look for the idea before you send it again, or it may be there twice.")
    expect(screen.getByLabelText("Title")).toHaveValue(TYPED)
  })

  it("does not wait for the browser to be online", async () => {
    server.use(http.post(restore.route, () => HttpResponse.error()))
    await renderApp(restore.path)
    await rowOf("WL-90")
    onlineManager.setOnline(false)
    await restore.press()
    expect(await screen.findByRole("alert")).toHaveTextContent("The server did not answer")
    onlineManager.setOnline(true)
  })
})

describe("a write after the session has ended", () => {
  const assign = vi.spyOn(browser, "assign").mockImplementation(() => {})
  beforeEach(() => void assign.mockClear())
  afterEach(() => window.history.replaceState(null, "", "/"))

  const unauthorized = () => HttpResponse.json({ error: "unauthorized" }, { status: 401 })
  const idea = { path: "/ideas/new", button: "Submit", stored: () => db.ideas }
  const task = { path: "/projects/p1/feature/1/edit", button: "Save", stored: () => db.tasks }

  function expectSignIn(place: HTMLElement, path: string) {
    const link = within(place).getByRole("link", { name: "Sign in" })
    expect(link).toHaveAttribute("href", `/auth/login?next=${encodeURIComponent(path)}`)
    // This page stays open, with what was typed on it
    expect(link).toHaveAttribute("target", "_blank")
  }

  it.each([askForChanges, restore])("“$name” says that nothing was recorded, offers the way in, and works afterwards", async (one) => {
    window.history.replaceState(null, "", one.path)
    await renderApp(one.path)
    await screen.findAllByRole("listitem")
    server.use(http.all("/api/v1/*", unauthorized))
    await one.press()
    const said = await screen.findByRole("alert")
    expect(said).toHaveTextContent("Your session has ended, so nothing was recorded. Sign in (opens in a new tab), then try again here.")
    expectSignIn(said, one.path)
    expectSignIn(await toast("Your session has ended"), one.path)
    expect(document.body).not.toHaveTextContent(/refused|unauthorized/i)
    // Neither the failed write nor the reads after it lead away from the page
    expect(assign).not.toHaveBeenCalled()

    // The reader has signed in in the other tab
    server.resetHandlers()
    if (one.box) {
      const box = screen.getByRole("textbox", { name: one.box })
      expect(box).toHaveValue(TYPED)
      await user.click(within(box.closest("form")!).getByRole("button", { name: "Request changes" }))
      await waitFor(() => expect(approvals.rows[0].decision_note).toBe(TYPED))
    } else {
      await user.click(screen.getAllByRole("button", { name: "Restore" })[0])
      await user.click(screen.getByRole("button", { name: "Confirm" }))
      await waitFor(() => expect(deleted.tasks.map(({ id }) => id)).not.toContain("WL-90"))
    }
    await waitFor(() => expect(corner().queryByText("Your session has ended")).not.toBeInTheDocument())
  })

  it.each([idea, task])("the form at $path keeps what was typed", async ({ path, button, stored }) => {
    window.history.replaceState(null, "", path)
    await renderApp(path)
    const title = await screen.findByLabelText("Title")
    await user.clear(title)
    await user.type(title, TYPED)
    server.use(http.all("/api/v1/*", unauthorized))
    await user.click(screen.getByRole("button", { name: button }))
    expectSignIn((await screen.findByText(/Your session has ended, so nothing was recorded\./)).parentElement!, path)
    expect(title).toHaveValue(TYPED)
    expect(document.body).not.toHaveTextContent(/unauthorized/i)
    expect(assign).not.toHaveBeenCalled()

    server.resetHandlers()
    await user.click(screen.getByRole("button", { name: button }))
    await waitFor(() => expect(stored().map((row) => row.title)).toContain(TYPED))
  })

  it("a page that is read again stays as well, and says that the session has ended", async () => {
    window.history.replaceState(null, "", "/reviews")
    const { queryClient } = await renderApp("/reviews")
    const row = await rowOf("Launch plan")
    await user.click(row.getByRole("button", { name: "Request changes" }))
    await user.type(row.getByRole("textbox"), TYPED)
    server.use(http.all("/api/v1/*", unauthorized))
    await act(() => queryClient.invalidateQueries())
    expectSignIn(await toast("Your session has ended"), "/reviews")
    expect(row.getByRole("textbox")).toHaveValue(TYPED)
    expect(assign).not.toHaveBeenCalled()

    // Back from the tab where the reader signed in
    server.resetHandlers()
    document.dispatchEvent(new Event("visibilitychange"))
    await waitFor(() => expect(corner().queryByText("Your session has ended")).not.toBeInTheDocument())
    expect(row.getByRole("textbox")).toHaveValue(TYPED)
  })
})

describe("typed text when somebody else was first", () => {
  const answered = () => void Object.assign(decisions.rows[3], { status: "answered", answer: { picked: ["Grams"] }, decide: undefined })
  const decided = () => void Object.assign(approvals.rows[0], { state: "rejected" })

  async function write(path: string, text: string, button: string, name: string) {
    const page = await renderApp(path)
    const row = await rowOf(text)
    await user.click(row.getByRole("button", { name: button }))
    if (button === "Answer") await user.click(row.getByRole("radio", { name: "Something else" }))
    await user.type(row.getByRole("textbox", { name }), TYPED)
    return { ...page, row }
  }

  it.each([
    { page: "Reviews", path: "/reviews", text: "Launch plan", button: "Request changes", box: "What has to change?", send: "Request changes", route: "/api/v1/approvals/:id/decide", error: "this approval has already been decided", first: decided },
    { page: "Decisions", path: "/projects/p1/decisions", text: "Which unit leads?", button: "Answer", box: "Your answer", send: "Record answer", route: "/api/v1/tasks/:id/decisions/:key/decide", error: "Ada Lovelace already answered this question, and an answer is final: “Grams”. To ask again, add a new question", first: answered },
  ])("$page keeps it with the reason, to copy, until the reader dismisses it", async ({ path, text, button, box, send, route, error, first }) => {
    const { row } = await write(path, text, button, box)
    server.use(
      http.post(route, () => {
        first()
        return HttpResponse.json({ error }, { status: 409 })
      }),
    )
    await user.click(row.getByRole("button", { name: send }))
    const note = await toast(/was refused$/)
    expect(note).toHaveTextContent(new RegExp(error, "i"))
    expect(within(note).getByRole("textbox", { name: "What you wrote:" })).toHaveValue(TYPED)
    await user.click(within(note).getByRole("button", { name: "Copy" }))
    expect(await navigator.clipboard.readText()).toBe(TYPED)

    // Another act takes back a refusal, but not the reader's own words
    await user.click(screen.getAllByRole("button", { name: button })[0])
    expect(within(note).getByRole("textbox")).toHaveValue(TYPED)
    await user.click(within(note).getByRole("button", { name: "Close toast" }))
    await waitFor(() => expect(note).not.toBeInTheDocument())
  })

  it("keeps it when the form goes while they are still writing, but not when they cancel", async () => {
    const { queryClient, row } = await write("/reviews", "Launch plan", "Request changes", "What has to change?")
    decided()
    await act(() => queryClient.invalidateQueries())
    const note = await toast("“Request changes: Launch plan, version 1” was not sent")
    expect(note).toHaveTextContent("It is no longer open here. Somebody else may have been first.")
    expect(within(note).getByRole("textbox")).toHaveValue(TYPED)
    expect(row.queryByRole("textbox")).not.toBeInTheDocument()
    await user.click(within(note).getByRole("button", { name: "Close toast" }))
    await waitFor(() => expect(note).not.toBeInTheDocument())

    const next = within(screen.getAllByRole("button", { name: "Request changes" })[0].closest("li")!)
    await user.click(next.getByRole("button", { name: "Request changes" }))
    await user.type(next.getByRole("textbox"), "Never mind")
    await user.click(next.getByRole("button", { name: "Cancel" }))
    expect(next.queryByRole("textbox")).not.toBeInTheDocument()
    expect(corner().queryByText(/was not sent$/)).not.toBeInTheDocument()
  })
})

describe("a person who could not be added to the Crew", () => {
  async function fill() {
    const page = await renderApp("/projects/p1/crew")
    await screen.findByRole("row", { name: /Ada Lovelace/ })
    await user.click(screen.getByRole("combobox", { name: "Person" }))
    await user.click(screen.getByRole("option", { name: "Bob" }))
    await user.type(screen.getByRole("textbox", { name: "Role" }), "editor")
    await user.click(screen.getByRole("checkbox", { name: "Lead" }))
    return page
  }

  it.each([
    { what: "a refusal", answer: () => HttpResponse.json({ error: "this project already has a lead" }, { status: 422 }), says: "This project already has a lead." },
    { what: "a proxy's 502", answer: lost[1].answer, says: "The server could not finish this (error 502), so it is not known whether it was recorded." },
    { what: "no connection", answer: lost[0].answer, says: "The server did not answer, so it is not known whether this was recorded." },
  ])("stays chosen after $what, with the reason, and is sent once", async ({ answer, says }) => {
    const { queryClient } = await fill()
    let sent = 0
    server.use(
      http.post("/api/v1/projects/:id/participants", () => {
        sent++
        return answer()
      }),
    )
    const add = screen.getByRole("button", { name: "Add" })
    fireEvent.click(add)
    fireEvent.click(add)
    expect(await screen.findByRole("alert")).toHaveTextContent(says)
    await waitFor(() => expect(queryClient.isMutating() + queryClient.isFetching()).toBe(0))
    expect(sent).toBe(1)
    expect(screen.getByRole("alert")).toHaveTextContent(says)
    expect(screen.getByRole("combobox", { name: "Person" })).toHaveTextContent("Bob")
    expect(screen.getByRole("textbox", { name: "Role" })).toHaveValue("editor")
    expect(screen.getByRole("checkbox", { name: "Lead" })).toBeChecked()
  })

  it("is shown in the Crew when only the answer was lost", async () => {
    await fill()
    server.use(
      http.post("/api/v1/projects/:id/participants", () => {
        db.participants.p1.push({ actor: "bob", display_name: "Bob", roles: ["editor"], lead: false })
        return HttpResponse.error()
      }),
    )
    await user.click(screen.getByRole("button", { name: "Add" }))
    expect(await screen.findByRole("row", { name: /Bob/ })).toBeInTheDocument()
    expect(screen.getByRole("combobox", { name: "Person" })).toHaveTextContent("Person")
    expect(screen.getByRole("button", { name: "Add" })).toBeDisabled()
  })
})

it("a task that could not be created comes with the server's reason", async () => {
  server.use(http.post("/api/v1/tasks", () => HttpResponse.json({ error: "project p1 is archived" }, { status: 409 })))
  await renderApp("/projects/p1/tasks")
  const box = await screen.findByRole("textbox", { name: "New task title" })
  await user.type(box, TYPED)
  await user.click(screen.getByRole("button", { name: "Add task" }))
  expect(await toast("Couldn't create the task")).toHaveTextContent("Project p1 is archived.")
  expect(box).toHaveValue(TYPED)
})
