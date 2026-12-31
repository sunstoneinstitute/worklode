import { act, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { HttpResponse, http } from "msw"
import { describe, expect, it } from "vitest"
import { approvals } from "@/mocks/pages/approvals"
import { server } from "@/mocks/node"
import { renderApp } from "@/test/render"

async function rows(group: string) {
  return within(await screen.findByRole("list", { name: group })).getAllByRole("listitem")
}

describe("/reviews", () => {
  it("lists what waits in three groups, oldest first, with what each is about", async () => {
    await renderApp("/reviews")
    const [plan, impact, own] = await rows("Waiting on you")
    expect(screen.getAllByRole("heading", { level: 2 }).map((h) => h.textContent)).toEqual(["Waiting on you3", "Assigned to nobody1", "Assigned to someone else2"])
    expect(document.title).toContain("Reviews")

    expect(within(plan).getByRole("link", { name: "Launch plan" })).toHaveAttribute("href", "/projects/p1/spec/3")
    expect(plan).toHaveTextContent("document WL-SPEC-3")
    expect(plan).toHaveTextContent("Version 1")
    expect(plan).toHaveTextContent("Lane actor-1")
    expect(plan).toHaveTextContent("Waiting for Mona Reviewer")
    expect(within(plan).getByRole("link", { name: "Worklode" })).toHaveAttribute("href", "/projects/p1")
    expect(within(plan).getByRole("link", { name: "History of Launch plan, version 1" })).toHaveAttribute("href", "/approvals/1")
    expect(own).toHaveTextContent("This is your own work. Your decision is recorded as a self-review.")

    // A pull request is reviewed on GitHub, and is the one kind that names a task
    const [pr] = await rows("Assigned to nobody")
    expect(within(pr).getByRole("link", { name: "Let the legend wrap" })).toHaveAttribute("href", "https://github.com/acme/site/pull/7")
    expect(within(pr).getByRole("link", { name: "WL-1" })).toHaveAttribute("href", "/tasks/WL-1")
    expect(pr).not.toHaveTextContent("Version")
    expect(within(impact).getAllByRole("button").map((b) => b.textContent)).toEqual(["Confirm decision holds", "Reopen"])
  })

  it("keeps a decision the viewer may not make on the page, disabled, with the reason", async () => {
    await renderApp("/reviews")
    const [report, dataset] = await rows("Assigned to someone else")
    expect(report).toHaveTextContent("Waiting for an Editor")
    // Once, for all of its buttons
    expect(within(report).getAllByText("Deciding this approval needs a role you do not hold.")).toHaveLength(1)
    for (const button of within(report).getAllByRole("button")) {
      expect(button).toHaveAttribute("aria-disabled", "true")
      expect(button).toHaveAccessibleDescription("Deciding this approval needs a role you do not hold.")
    }
    // Nothing to decide on yet, so there are no buttons at all
    expect(dataset).toHaveTextContent("No version has been chosen for review yet.")
    expect(within(dataset).queryByRole("button")).toBeNull()
  })

  it("approves after a confirm, and the row leaves", async () => {
    const user = userEvent.setup()
    await renderApp("/reviews")
    const [plan] = await rows("Waiting on you")
    await user.click(within(plan).getByRole("button", { name: "Approve" }))
    expect(approvals.rows[0].state).toBe("awaiting")
    await user.click(within(within(plan).getByRole("group", { name: "Approve Launch plan, version 1" })).getByRole("button", { name: "Confirm" }))
    expect(await screen.findByText("Approved Launch plan, version 1")).toBeInTheDocument()
    expect(approvals.rows[0].state).toBe("approved")
    expect(screen.queryByRole("link", { name: "Launch plan" })).toBeNull()
    // Focus stays in the queue, not at the top of the document
    await waitFor(() => expect(screen.getByRole("list", { name: "Waiting on you" }).closest("[tabindex]")).toHaveFocus())
  })

  it("asks why before changes are requested, and shows the server's words when nothing was written", async () => {
    const user = userEvent.setup()
    await renderApp("/reviews")
    const [plan] = await rows("Waiting on you")
    await user.click(within(plan).getByRole("button", { name: "Request changes" }))
    const why = within(plan).getByRole("textbox", { name: "What has to change?" })
    expect(why).toHaveFocus()
    await user.click(within(plan).getByRole("button", { name: "Request changes" }))
    expect(await within(plan).findByRole("alert")).toHaveTextContent("Say why in a note: the author needs it to know what to do next.")
    expect(why).toBeInvalid()

    await user.click(within(plan).getByRole("button", { name: "Cancel" }))
    expect(within(plan).getByRole("button", { name: "Request changes" })).toHaveFocus()
    await user.click(within(plan).getByRole("button", { name: "Reject" }))
    await user.type(within(plan).getByRole("textbox", { name: "Why is this rejected?" }), "Not ours to launch")
    await user.click(within(plan).getByRole("button", { name: "Reject" }))
    await waitFor(() => expect(approvals.rows[0]).toMatchObject({ state: "rejected", decision_note: "Not ours to launch" }))
  })

  it("says so when somebody else decided first, and reads the queue again", async () => {
    const user = userEvent.setup()
    await renderApp("/reviews")
    const [plan] = await rows("Waiting on you")
    await user.click(within(plan).getByRole("button", { name: "Approve" }))
    approvals.rows[0].state = "rejected"
    await user.click(within(plan).getByRole("button", { name: "Confirm" }))
    expect(await screen.findByText("this approval has already been decided")).toBeInTheDocument()
    await waitFor(() => expect(screen.queryByRole("link", { name: "Launch plan" })).toBeNull())
  })

  it("names versions as people say them, and only tells those who decide that one moved on", async () => {
    const [plan, , report, dataset] = approvals.rows
    Object.assign(plan, { entity_kind: "task", entity_id: "IDEA-3", title: "Do clinics help?", url: "/ideas/idea_3/intake", subject_revision: "ev17", required_role: "editors", required_actor: "", required_actor_name: "" })
    Object.assign(report, { subject_revision: "v2" })
    Object.assign(dataset, { review_kind: "impact", subject_revision: "v1+DP-DEL-2@v3" })
    const { queryClient } = await renderApp("/reviews")
    const [idea] = await rows("Waiting on you")
    expect(idea).toHaveTextContent("Version latest (ev17)")
    expect(idea).toHaveTextContent("Waiting for an Editor")
    expect(within(idea).getByRole("link", { name: "Do clinics help?" })).toHaveAttribute("href", "/ideas/idea_3/intake")
    expect(within(idea).getByRole("group", { name: "Decide “Do clinics help?”, the latest version" })).toBeInTheDocument()
    const others = await rows("Assigned to someone else")
    const mine = (name: string) => others.find((r) => within(r).queryByRole("link", { name }))!
    expect(mine("Launch report")).toHaveTextContent("Version 2")
    expect(within(mine("Launch report")).getByRole("group", { name: "Decide Launch report, version 2" })).toBeInTheDocument()
    expect(mine("Glacier dataset")).toHaveTextContent("Version 1, built on DP-DEL-2, which is now at version 3")

    report.subject_revision = "v3"
    await act(() => queryClient.invalidateQueries({ queryKey: ["approvals"] }))
    await waitFor(() => expect(mine("Launch report")).toHaveTextContent("Version 3"))
    expect(within(mine("Launch report")).queryByRole("alert")).toBeNull()
  })

  it("holds a decision when the version moved on, until the viewer has read it", async () => {
    const user = userEvent.setup()
    const { queryClient } = await renderApp("/reviews")
    const [plan] = await rows("Waiting on you")
    await user.click(within(plan).getByRole("button", { name: "Approve" }))
    approvals.rows[0].subject_revision = "2"
    await act(() => queryClient.invalidateQueries({ queryKey: ["approvals"] }))
    expect(await within(plan).findByRole("alert")).toHaveTextContent("A newer version came in while you had this open. Open it and read what changed before you decide.")
    expect(within(plan).queryByRole("button", { name: "Confirm" })).toBeNull()
    expect(within(plan).getByRole("button", { name: /^Approve/ })).toHaveAccessibleDescription(/^A newer version came in/)
    expect(within(plan).getByRole("button", { name: /^Approve/ })).toHaveAttribute("aria-disabled", "true")

    const sent: unknown[] = []
    server.events.on("request:start", ({ request }) => {
      if (request.url.endsWith("/decide")) void request.clone().json().then((body) => sent.push(body))
    })
    await user.click(within(plan).getByRole("button", { name: "I have read the new version" }))
    expect(plan).toContainElement(document.activeElement as HTMLElement)
    await user.click(within(plan).getByRole("button", { name: "Approve" }))
    await user.click(within(within(plan).getByRole("group", { name: "Approve Launch plan, version 2" })).getByRole("button", { name: "Confirm" }))
    await waitFor(() => expect(sent).toEqual([{ verdict: "approve", revision: "2" }]))
    server.events.removeAllListeners()
  })

  it("keeps the focus on the row when an approval was refused because the version moved on", async () => {
    const user = userEvent.setup()
    await renderApp("/reviews")
    const [plan] = await rows("Waiting on you")
    await user.click(within(plan).getByRole("button", { name: "Approve" }))
    server.use(
      http.post("/api/v1/approvals/:id/decide", () => {
        approvals.rows[0].subject_revision = "2"
        return HttpResponse.json({ error: "this changed since you opened it: read the current version, then decide" }, { status: 409 })
      }),
    )
    await user.click(within(plan).getByRole("button", { name: "Confirm" }))
    expect(await within(plan).findByRole("alert")).toHaveTextContent("A newer version came in while you had this open.")
    await waitFor(() => expect(within(plan).getByRole("button", { name: "Approve" })).toHaveFocus())
    // Once read, the refusal of the older version is no longer news
    await user.click(within(plan).getByRole("button", { name: "I have read the new version" }))
    expect(within(plan).queryByRole("alert")).toBeNull()
  })

  it("keeps the reason being written when the version moves on, and sends it only after reading", async () => {
    const user = userEvent.setup()
    const { queryClient } = await renderApp("/reviews")
    const [plan] = await rows("Waiting on you")
    await user.click(within(plan).getByRole("button", { name: "Request changes" }))
    await user.type(within(plan).getByRole("textbox"), "Say who pays.")
    approvals.rows[0].subject_revision = "2"
    await act(() => queryClient.invalidateQueries({ queryKey: ["approvals"] }))
    await within(plan).findByRole("alert")
    await user.click(within(plan).getByRole("button", { name: "Request changes" }))
    expect(await within(plan).findByText("Read the new version first, then decide.")).toBeInTheDocument()
    expect(approvals.rows[0].state).toBe("awaiting")
    await user.click(within(plan).getByRole("button", { name: "I have read the new version" }))
    expect(within(plan).getByRole("textbox")).toHaveValue("Say who pays.")
    await user.click(within(plan).getByRole("button", { name: "Request changes" }))
    await waitFor(() => expect(approvals.rows[0].state).toBe("changes_requested"))
  })

  it("says so when nothing waits, and offers a retry when the queue cannot be read", async () => {
    approvals.rows = []
    const { unmount } = await renderApp("/reviews")
    expect(await screen.findByText("No approvals are waiting.")).toBeInTheDocument()
    unmount()
    server.use(http.get("/api/v1/approvals", () => HttpResponse.json({ error: "boom" }, { status: 500 })))
    await renderApp("/reviews")
    expect(await screen.findByText("Couldn't load the approvals.")).toBeInTheDocument()
  })
})
