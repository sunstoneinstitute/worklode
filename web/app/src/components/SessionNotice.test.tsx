import { act, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { HttpResponse, http } from "msw"
import { toast } from "sonner"
import { afterEach, beforeEach, expect, it, vi } from "vitest"
import { browser, pageSession } from "@/api/session"
import { db } from "@/mocks/db"
import { server } from "@/mocks/node"
import { approvals } from "@/mocks/pages/approvals"
import { renderApp } from "@/test/render"

const TYPED = "The numbers in part two do not add up"
const reload = vi.spyOn(browser, "reload").mockImplementation(() => {})
beforeEach(() => void reload.mockClear())
afterEach(() => {
  toast.dismiss()
  localStorage.clear()
  sessionStorage.clear()
})

const nobody = () => server.use(http.all("/api/v1/*", () => HttpResponse.json({ error: "unauthorized" }, { status: 401 })))
const corner = () => within(screen.getByRole("region", { name: /Notifications/ }))

/** A page where only the approvals could not be read, because the session was over */
async function readTooLate() {
  const page = await renderApp("/projects")
  nobody()
  await act(() => page.router.navigate({ to: "/reviews" }))
  await screen.findByText(/^Couldn't load the approvals/)
  await corner().findByText("Your session has ended")
  return page
}

it("reads what could not be read without a session as soon as the reader comes back signed in", async () => {
  await readTooLate()
  server.resetHandlers()
  window.dispatchEvent(new Event("focus"))
  expect(await screen.findByText("Launch plan")).toBeInTheDocument()
  await waitFor(() => expect(corner().queryByText("Your session has ended")).not.toBeInTheDocument())
})

it("asks now and then whether there is a session again, for a page that was in sight all along", async () => {
  vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"], shouldAdvanceTime: true })
  try {
    await readTooLate()
    let asked = 0
    server.use(
      http.get("/api/v1/whoami", () => {
        asked++
        return HttpResponse.json({ error: "unauthorized" }, { status: 401 })
      }),
    )
    act(() => void vi.advanceTimersByTime(10_000))
    await waitFor(() => expect(asked).toBe(1))
    server.resetHandlers()
    act(() => void vi.advanceTimersByTime(10_000))
    expect(await screen.findByText("Launch plan")).toBeInTheDocument()
  } finally {
    vi.useRealTimers()
  }
})

/** Mona has typed a reason on Reviews when somebody else signs in in another tab */
async function typedByMona() {
  const page = await renderApp("/reviews")
  const user = userEvent.setup()
  const row = within((await screen.findByText("Launch plan")).closest("li")!)
  await user.click(row.getByRole("button", { name: "Request changes" }))
  await user.type(row.getByRole("textbox"), TYPED)
  localStorage.setItem("worklode:v1:draft:actor-1:idea", "{}")
  localStorage.setItem("worklode:v1:draft:zoe:idea", "{}")
  sessionStorage.setItem("worklode:v1:progress-open:p1", "[2]")
  db.me = { id: "zoe", kind: "human", name: "Zoe Newcomer", admin: false }
  return { ...page, user, row }
}

/** `drafts` is whose the browser still has: Zoe can have one in the tab where she signed in, until a 401 deletes them all */
function expectStartedOver(drafts: string[]) {
  expect(reload).toHaveBeenCalledTimes(1)
  expect(Object.keys(localStorage).filter((key) => key.includes(":draft:"))).toEqual(drafts)
  expect(sessionStorage.getItem("worklode:v1:progress-open:p1")).toBeNull()
  // Nothing of hers shows on the page that is on its way out
  expect(document.body).not.toHaveTextContent(/Zoe|\bZN\b/)
}

it("loads the page again when somebody else is signed in, and tells them why", async () => {
  const { unmount } = await typedByMona()
  window.dispatchEvent(new Event("focus"))
  await waitFor(() => expect(reload).toHaveBeenCalled())
  expectStartedOver(["worklode:v1:draft:zoe:idea"])

  unmount()
  pageSession.reset()
  // Another tab of Mona's can have written her draft once more
  localStorage.setItem("worklode:v1:draft:actor-1:idea", "{}")
  await renderApp("/reviews")
  const note = (await corner().findByText("You are signed in as Zoe Newcomer now")).closest("li")!
  expect(note).toHaveTextContent("This page was open for somebody else, so it was loaded again. Text that was typed on it and not sent is gone.")
  expect(Object.keys(localStorage).filter((key) => key.includes(":draft:"))).toEqual(["worklode:v1:draft:zoe:idea"])
  expect(sessionStorage).toHaveLength(0)
})

it("records nothing under the new name when the button is pressed before the page has noticed", async () => {
  const { user, row } = await typedByMona()
  await user.click(row.getByRole("button", { name: "Request changes" }))
  await waitFor(() => expect(reload).toHaveBeenCalled())
  expectStartedOver([])
  expect(approvals.rows[0]).toMatchObject({ state: "awaiting" })
  expect(approvals.rows[0].decision_note).toBeUndefined()
})

it.each([{}, [], "ok"])("does not take an answer that names nobody for somebody else: %j", async (said) => {
  const { row } = await typedByMona()
  let asked = 0
  server.use(
    http.get("/api/v1/whoami", () => {
      asked++
      return HttpResponse.json(said)
    }),
  )
  window.dispatchEvent(new Event("focus"))
  await waitFor(() => expect(asked).toBe(1))
  await act(() => new Promise((done) => setTimeout(done, 50)))
  expect(reload).not.toHaveBeenCalled()
  expect(row.getByRole("textbox")).toHaveValue(TYPED)
  expect(localStorage.getItem("worklode:v1:draft:actor-1:idea")).toBe("{}")
  expect(corner().queryByText("Your session has ended")).toBeNull()
})
