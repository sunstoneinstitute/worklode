import { screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { HttpResponse, http } from "msw"
import { afterEach, beforeEach, expect, test, vi } from "vitest"
import { db } from "@/mocks/db"
import { server } from "@/mocks/node"
import { approvals } from "@/mocks/pages/approvals"
import { decisions } from "@/mocks/pages/decisions"
import { deleted } from "@/mocks/pages/deleted"
import { docPages } from "@/mocks/pages/document"
import { progressDb } from "@/mocks/pages/progress"
import { taskDb } from "@/mocks/pages/task"
import { renderApp } from "@/test/render"

beforeEach(() => {
  vi.stubGlobal(
    "EventSource",
    class extends EventTarget {
      close() {}
    },
  )
})
afterEach(() => vi.unstubAllGlobals())

interface Case {
  page: string
  path: string
  /** The list row the act is in, on a page that repeats it */
  row?: string
  button: string
  /** The act in full, as the refusal names it */
  act: string
  /** Where the write goes */
  route: string
  reason: string
  /** What someone else did a moment before, after which the page no longer offers the act */
  meanwhile: () => void
  /** For an act that a form sends */
  fill?: (user: ReturnType<typeof userEvent.setup>) => Promise<void>
}

const cases: Case[] = [
  {
    page: "a rule",
    path: "/projects/p1/rule/11",
    button: "Accept",
    act: "Accept WL-RULE-11 v2",
    route: "/api/v1/rules/:id/accept",
    reason: "only a draft rule can be accepted",
    meanwhile: () => Object.assign(db.rules.find((rule) => rule.id === 11)!, { status: "accepted" }),
  },
  {
    page: "a task",
    path: "/projects/p1/chore/6",
    button: "Publish",
    act: "Publish WL-6",
    route: "/api/v1/projects/:id/tasks/publish",
    reason: "WL-6 is ready, not draft",
    meanwhile: () => Object.assign(taskDb.tasks["WL-6"], { state: "ready", display_state: "ready" }),
  },
  {
    page: "a document",
    path: "/projects/p1/plan/7",
    button: "Accept",
    act: "Accept WL-PLAN-7",
    route: "/api/v1/docs/:id/accept",
    reason: "WL-PLAN-7 is already accepted",
    meanwhile: () => Object.assign(docPages[1], { status: "accepted", accept: undefined }),
  },
  {
    page: "the reviews",
    path: "/reviews",
    row: "Launch plan",
    button: "Approve",
    act: "Approve Launch plan, version 1",
    route: "/api/v1/approvals/:id/decide",
    reason: "this approval has already been decided",
    meanwhile: () => Object.assign(approvals.rows[0], { state: "rejected" }),
  },
  {
    page: "the progress",
    path: "/projects/p1/progress",
    button: "Discard",
    act: "Discard this rally",
    route: "/api/v1/projects/:id/progress/rally/discard",
    reason: "WL-91 is not a draft",
    meanwhile: () => void (progressDb.progress.draft = undefined),
  },
  {
    page: "the deleted things",
    path: "/projects/p1/deleted",
    row: "WL-90",
    button: "Restore",
    act: "Restore WL-90",
    route: "/api/v1/tasks/:id/undelete",
    reason: "WL-90 is not deleted",
    meanwhile: () => void deleted.tasks.shift(),
  },
  {
    page: "the decisions",
    path: "/projects/p1/decisions",
    row: "Do we print it?",
    button: "Answer",
    act: "Answer WL-1/print",
    route: "/api/v1/tasks/:id/decisions/:key/decide",
    reason: "this question has already been answered",
    meanwhile: () => void (decisions.rows = decisions.rows.filter((each) => each.key !== "print")),
    fill: async (user) => {
      await user.click(screen.getByRole("radio", { name: "Yes" }))
      await user.click(screen.getByRole("button", { name: "Record answer" }))
    },
  },
]

/** Takes the act on its page, after `meanwhile` made it impossible */
async function press({ path, row, button, act, route, reason, meanwhile, fill }: Case) {
  const user = userEvent.setup()
  if (path.endsWith("progress")) progressDb.progress.draft = { id: "WL-91", title: "November rally", members: 2, landed: 0, specs: 1, acts: [{ act: "confirm" }, { act: "discard" }] }
  await renderApp(path)
  const place = row ? within((await screen.findByText(row)).closest("li")!) : screen
  await user.click(await place.findByRole("button", { name: button }))
  server.use(
    http.post(route, () => {
      meanwhile()
      return HttpResponse.json({ error: reason }, { status: 409 })
    }),
  )
  if (fill) await fill(user)
  else await user.click(within(place.getByRole("group", { name: act })).getByRole("button", { name: "Confirm" }))
  return user
}

const corner = () => screen.getByRole("region", { name: /Notifications/ })
const sentence = (reason: string) => new RegExp(`^${reason}\\.$`, "i")

test.each(cases)("a refusal stays on the page of $page when its button goes, until it is dismissed", async (one) => {
  const user = await press(one)
  // The corner is a live region, which a screen reader announces
  const said = await within(corner()).findByText(sentence(one.reason))
  expect(corner()).toHaveAttribute("aria-live", "polite")
  const note = said.closest("li")!
  expect(note).toHaveTextContent(`“${one.act}” was refused`)
  expect(screen.queryByRole("group", { name: one.act })).not.toBeInTheDocument()
  // The keyboard keeps its place in the page
  await waitFor(() => expect(document.body).not.toHaveFocus())

  await user.click(within(note).getByRole("button", { name: "Close toast" }))
  await waitFor(() => expect(screen.queryByText(sentence(one.reason))).not.toBeInTheDocument())
})

test("a refusal kept in the corner goes when the reader acts again", async () => {
  const [, , , , , restore] = cases
  const user = await press(restore)
  await within(corner()).findByText(sentence(restore.reason))
  await user.click(screen.getAllByRole("button", { name: "Restore" })[0])
  await waitFor(() => expect(screen.queryByText(sentence(restore.reason))).not.toBeInTheDocument())
})

test("a refusal kept in the corner goes with the page", async () => {
  const user = await press(cases[0])
  await within(corner()).findByText(sentence(cases[0].reason))
  await user.click(screen.getAllByRole("link", { name: "Tasks" })[0])
  await waitFor(() => expect(screen.queryByText(sentence(cases[0].reason))).not.toBeInTheDocument())
})

test("a refusal beside a button that stays is announced there and can be dismissed", async () => {
  const user = await press({ ...cases[0], meanwhile: () => {} })
  expect(await screen.findByRole("alert")).toHaveTextContent("Only a draft rule can be accepted.")
  await user.click(screen.getByRole("button", { name: "Dismiss this message" }))
  expect(screen.queryByRole("alert")).not.toBeInTheDocument()
  expect(screen.getByRole("button", { name: "Accept" })).toHaveFocus()
  expect(within(corner()).queryByRole("listitem")).not.toBeInTheDocument()
})
