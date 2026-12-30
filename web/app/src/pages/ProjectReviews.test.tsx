import { screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { HttpResponse, http } from "msw"
import { expect, it } from "vitest"
import { db } from "@/mocks/db"
import { server } from "@/mocks/node"
import { renderApp } from "@/test/render"

const list = async (name: string) => within(await screen.findByRole("list", { name })).getAllByRole("listitem")

it("lists this project's approvals, the viewer's own first, and its reviews", async () => {
  db.reviews.push({
    ...db.reviews[0], id: 9, subject: "change", doc: undefined, task: "WL-1", subject_ref: "WL-1", subject_title: "Draft launch copy", subject_url: "/tasks/WL-1",
    state: "closed", round: 2, closed_at: "2026-10-09T10:00:00Z", reviewers: [], reviewer_names: undefined,
  })
  await renderApp("/projects/p1/reviews")
  const waiting = await list("Waiting for a decision")
  expect(waiting).toHaveLength(4)
  expect(waiting[0]).toHaveTextContent("Launch plan")
  // Every row is this project's, so none of them says so
  expect(within(waiting[0]).queryByRole("link", { name: "Worklode" })).toBeNull()

  const [open] = await list("Open reviews")
  expect(within(open).getByRole("link", { name: "Launch plan" })).toHaveAttribute("href", "/projects/p1/reviews/1")
  expect(within(open).getByRole("link", { name: "WL-SPEC-3" })).toHaveAttribute("href", "/projects/p1/spec/3")
  expect(open).toHaveTextContent("Reviewers Stig Bakken")
  expect(open).toHaveTextContent("by Ada Lovelace")
  expect(screen.queryByText("Glacier schema")).toBeNull()

  await userEvent.setup().click(screen.getByRole("heading", { name: "Closed reviews" }))
  const [closed] = await list("Closed reviews")
  expect(closed).toHaveTextContent("change for task WL-1")
  expect(closed).toHaveTextContent("Round 2")
  expect(closed).toHaveTextContent("Reviewers none")
})

it("names a review of a pull request with no task after it, and links to GitHub", async () => {
  db.reviews.splice(0, db.reviews.length, {
    ...db.reviews[0], id: 9, subject: "change", doc: undefined, pr_repo: "acme/widgets", pr_number: 7,
    subject_ref: "acme/widgets#7", subject_title: "Fix the widget", subject_url: "https://github.com/acme/widgets/pull/7",
  })
  await renderApp("/projects/p1/reviews")
  const [open] = await list("Open reviews")
  expect(open).toHaveTextContent("pull request acme/widgets#7")
  expect(within(open).getByRole("link", { name: "acme/widgets#7" })).toHaveAttribute("href", "https://github.com/acme/widgets/pull/7")
})

it("keeps the focus in the list when a decided approval leaves it", async () => {
  const user = userEvent.setup()
  await renderApp("/projects/p1/reviews")
  const [plan] = await list("Waiting for a decision")
  await user.click(within(plan).getByRole("button", { name: "Approve" }))
  await user.click(within(plan).getByRole("button", { name: "Confirm" }))
  await waitFor(() => expect(screen.getByRole("list", { name: "Waiting for a decision" }).closest("[tabindex]")).toHaveFocus())
  expect(await list("Waiting for a decision")).toHaveLength(3)
})

it("says so when nothing waits and no review is open", async () => {
  db.reviews.length = 0
  server.use(http.get("/api/v1/approvals", () => HttpResponse.json({ approvals: [] })))
  await renderApp("/projects/p1/reviews")
  expect(await screen.findByText("Nothing in this project waits for a decision.")).toBeInTheDocument()
  expect(await screen.findByText("No open reviews.")).toBeInTheDocument()
  expect(screen.queryByText("Closed reviews")).toBeNull()
})

it("offers a retry for the part that did not load, and shows the other", async () => {
  server.use(http.get("/api/v1/reviews", () => HttpResponse.json({ error: "boom" }, { status: 500 })))
  await renderApp("/projects/p1/reviews")
  expect(await list("Waiting for a decision")).toHaveLength(4)
  expect(await screen.findByText("Couldn't load the reviews.")).toBeInTheDocument()
})
