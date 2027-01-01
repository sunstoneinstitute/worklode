import { fireEvent, screen, within } from "@testing-library/react"
import { http, HttpResponse } from "msw"
import { describe, expect, it } from "vitest"
import type { components } from "@/api/schema"
import { server } from "@/mocks/node"
import { emptyCockpit } from "@/mocks/pages/projectcockpit"
import { renderApp } from "@/test/render"

type WaitingDocument = components["schemas"]["WaitingDocument"]

const TITLE = "Waiting for your decision"

/** `count` documents, the first submitted the longest ago */
const waiting = (count: number): WaitingDocument[] =>
  Array.from({ length: count }, (_, i) => ({
    ref: `WL-PLAN-${i + 1}`,
    title: `Plan ${i + 1}`,
    kind: "plan",
    url: `/projects/p1/plan/${i + 1}#review`,
    project: "p1",
    project_name: "Worklode",
    submitted_by: { id: "ada", name: "Ada Lovelace" },
    submitted_at: new Date(Date.now() - (count - i) * 86_400_000).toISOString(),
    needs_reviewer: false,
  }))

const PAGES = [
  {
    page: "Home",
    path: "/",
    after: () => screen.findByRole("region", { name: "Projects" }),
    serve: (waiting_documents?: WaitingDocument[]) =>
      server.use(
        http.get("/api/v1/home", () =>
          HttpResponse.json({
            mode: "actor",
            cards: [{ project: "p1", name: "Worklode", key: "WL", role: "", signal: "", in_progress: 0, in_review: 0, blocked: 0, crew: [], crew_more: 0 }],
            brief: { cutoff: 9, can_review: true, truncated: false, shown: 1, groups: [] },
            waiting_documents,
          }),
        ),
      ),
  },
  {
    page: "the project Overview",
    path: "/projects/p1",
    after: () => screen.findByText("Project Summary"),
    serve: (waiting_documents?: WaitingDocument[]) =>
      server.use(http.get("/api/v1/projects/p1/cockpit", () => HttpResponse.json({ ...emptyCockpit("p1", "Worklode", "WL"), waiting_documents }))),
  },
]

describe.each(PAGES)("documents waiting for a decision on $page (WL-REQ-1998)", ({ page, path, after, serve }) => {
  it("shows no section when nothing waits", async () => {
    serve()
    await renderApp(path)
    await after()
    await screen.findByRole(page === "Home" ? "region" : "complementary", { name: page === "Home" ? "Morning Brief" : "Decisions and exceptions" })
    expect(screen.queryByText(TITLE)).not.toBeInTheDocument()
  })

  it("puts one document first, as one link to where it is decided", async () => {
    serve(waiting(1))
    await renderApp(path)
    const section = await screen.findByRole("region", { name: TITLE })
    expect(within(section).getByRole("heading", { level: 2 })).toHaveTextContent(`${TITLE}1`)
    const link = within(section).getByRole("link")
    expect(link).toHaveAttribute("href", "/projects/p1/plan/1#review")
    for (const fact of ["WL-PLAN-1", "Plan 1", "plan", "Submitted by Ada Lovelace 1d ago"]) expect(link).toHaveTextContent(fact)
    expect(/Worklode/.test(link.textContent ?? "")).toBe(page === "Home")
    expect(link).not.toHaveTextContent("Needs a reviewer")
    expect(within(section).queryByRole("button")).not.toBeInTheDocument()
    expect(section.compareDocumentPosition(await after())).toBe(Node.DOCUMENT_POSITION_FOLLOWING)
    expect(screen.getByRole("main").querySelector("section")).toBe(section)
  })

  it("shows the five oldest of seven and opens the rest", async () => {
    serve(waiting(7))
    await renderApp(path)
    const section = await screen.findByRole("region", { name: TITLE })
    expect(within(section).getByRole("heading", { level: 2 })).toHaveTextContent(`${TITLE}7`)
    const rest = within(section).getByText("2 more documents")
    const fold = rest.closest("details")!
    const shown = within(section).getAllByRole("link").filter((link) => !fold.contains(link))
    expect(shown.map((link) => link.getAttribute("href"))).toEqual([1, 2, 3, 4, 5].map((n) => `/projects/p1/plan/${n}#review`))
    expect(fold.open).toBe(false)
    fireEvent.click(rest)
    expect(fold.open).toBe(true)
    expect(within(fold).getAllByRole("link")).toHaveLength(2)
  })

  it("says that a document needs a reviewer, and names no submitter it does not know", async () => {
    const [first, second] = waiting(2)
    serve([{ ...first, needs_reviewer: true }, { ...second, submitted_by: undefined }])
    await renderApp(path)
    const section = await screen.findByRole("region", { name: TITLE })
    const [own, unknown] = within(section).getAllByRole("link")
    expect(own).toHaveTextContent("Needs a reviewer")
    expect(own).toHaveTextContent("Submitted by Ada Lovelace 2d ago")
    expect(unknown).toHaveTextContent("Asked 1d ago")
    expect(unknown).not.toHaveTextContent("Submitted")
  })
})
