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
    const [plan, own] = await rows("Waiting on you")
    expect(screen.getAllByRole("heading", { level: 2 }).map((h) => h.textContent)).toEqual(["Waiting on you2", "Assigned to nobody2", "Assigned to someone else2"])
    expect(document.title).toContain("Reviews")

    expect(within(plan).getByRole("link", { name: "Launch plan" })).toHaveAttribute("href", "/projects/p1/spec/3")
    expect(plan).toHaveTextContent("document WL-SPEC-3")
    expect(plan).toHaveTextContent("Version 1")
    // The reviewer is their own lane, so it is said once
    expect(plan).not.toHaveTextContent("Lane")
    expect(plan).toHaveTextContent("Waiting for Mona Reviewer")
    expect(within(plan).getByRole("link", { name: "Worklode" })).toHaveAttribute("href", "/projects/p1")
    expect(within(plan).getByRole("link", { name: "History of Launch plan, version 1" })).toHaveAttribute("href", "/approvals/1")
    expect(own).toHaveTextContent("This is your own work. Your decision is recorded as a self-review.")
    // It names nobody, so it waits for the document's owner
    expect(own).toHaveTextContent("Waiting for Stig Bakken")

    // A pull request is reviewed on GitHub, and is the one kind that names a task
    const [pr, impact] = await rows("Assigned to nobody")
    expect(within(pr).getByRole("link", { name: "Let the legend wrap" })).toHaveAttribute("href", "https://github.com/acme/site/pull/7")
    expect(within(pr).getByRole("link", { name: "WL-1" })).toHaveAttribute("href", "/tasks/WL-1")
    expect(pr).not.toHaveTextContent("Version")
    expect(within(impact).getAllByRole("button").map((b) => b.textContent)).toEqual(["Confirm decision holds", "Reopen"])
  })

  it("says the moment a task's version stands for as a time, with the exact one on hover", async () => {
    const moment = "2026-12-13T10:15:30.12472Z"
    Object.assign(approvals.rows[0], { entity_kind: "task", entity_id: "WL-1", entity_ref: "WL-1", title: "Draw the legend", url: "/tasks/WL-1", subject_revision: moment })
    await renderApp("/reviews")
    const [task] = await rows("Waiting on you")
    expect(task).toHaveTextContent("As it was on 2026-12-13")
    expect(task).not.toHaveTextContent(moment)
    expect(within(task).getByText(/^2026-12-13/)).toHaveAttribute("title", moment)
    expect(within(task).getByRole("link", { name: /^History of Draw the legend, as it was on 2026-12-13/ })).toBeInTheDocument()
  })

  it("says in words which version an impact review asks about, with the whole of it on hover", async () => {
    const pair = "2026-12-13T10:15:30.12472Z+acme/pipeline#12@068c7fc03eb53958c936a9f2bb446b888524a515"
    Object.assign(approvals.rows[4], { entity_kind: "task", entity_id: "WL-1", entity_ref: "WL-1", title: "Draw the legend", url: "/tasks/WL-1", subject_revision: pair })
    await renderApp("/reviews")
    const task = (await rows("Assigned to nobody"))[1]
    expect(task).toHaveTextContent("As it was on 2026-12-13 10:15 with acme/pipeline#12 at 068c7fc")
    expect(task).not.toHaveTextContent("068c7fc0")
    expect(within(task).getByTitle(pair)).toBeInTheDocument()
    expect(within(task).getByRole("link", { name: "History of Draw the legend, as it was on 2026-12-13 10:15" })).toBeInTheDocument()
  })

  it("keeps a decision the viewer may not make on the page, disabled, with the reason", async () => {
    await renderApp("/reviews")
    const [report, dataset] = await rows("Assigned to someone else")
    expect(report).toHaveTextContent("Waiting for anyone in editors")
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

  it("leaves the reader where they went on to when the row they decided leaves", async () => {
    const user = userEvent.setup()
    let release = () => {}
    const wait = new Promise<void>((resolve) => (release = resolve))
    server.use(
      http.post("/api/v1/approvals/:id/decide", async () => {
        await wait
      }),
    )
    await renderApp("/reviews")
    const [plan, own] = await rows("Waiting on you")
    await user.click(within(plan).getByRole("button", { name: "Approve" }))
    await user.click(within(plan).getByRole("button", { name: "Confirm" }))
    await user.click(within(own).getByRole("button", { name: "Request changes" }))
    const box = within(own).getByRole("textbox")
    await user.type(box, "Say ")
    release()
    await waitFor(() => expect(plan).not.toBeInTheDocument())
    await act(async () => {})
    expect(box).toHaveFocus()
    await user.keyboard("who pays.")
    expect(box).toHaveValue("Say who pays.")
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

  it.each([
    { act: "Approve", first: { state: "rejected", decision_note: "Out of scope" }, says: "rejected WL-SPEC-3 after you read it: “Out of scope”." },
    { act: "Request changes", first: { state: "changes_requested", decision_note: "Cite the source" }, says: "asked for changes to WL-SPEC-3 after you read it: “Cite the source”." },
    { act: "Reject", first: { state: "approved" }, says: "approved WL-SPEC-3 after you read it." },
  ])("$act after another reviewer: nothing is replaced, the corner says who decided what, and the page keeps the words typed here", async ({ act, first, says }) => {
    const user = userEvent.setup()
    await renderApp("/reviews")
    const [plan] = await rows("Waiting on you")
    await user.click(within(plan).getByRole("button", { name: act }))
    if (act !== "Approve") await user.type(within(plan).getByRole("textbox"), "My own reason")
    const theirs = Object.assign(approvals.rows[0], first, { resolving_actor_name: "Ada Lovelace" })
    await user.click(within(plan).getByRole("button", { name: act === "Approve" ? "Confirm" : act }))
    const note = (await screen.findByText(`Nothing was recorded, because Ada Lovelace ${says}`, { exact: false })).closest("li")!
    expect(note).toHaveTextContent("was refused")
    if (act !== "Approve") expect(screen.getByRole("region", { name: `What you wrote under “${act}: Launch plan, version 1”` })).toHaveTextContent("My own reason")
    await waitFor(() => expect(screen.queryByRole("link", { name: "Launch plan" })).toBeNull())
    expect(approvals.rows[0]).toMatchObject({ ...first, resolving_actor_name: theirs.resolving_actor_name })
  })

  it("names the version it decides on, and sends that one when a newer came in", async () => {
    const user = userEvent.setup()
    const sent: unknown[] = []
    server.events.on("request:start", ({ request }) => {
      if (request.url.endsWith("/decide")) void request.clone().json().then((body) => sent.push(body))
    })
    const { queryClient } = await renderApp("/reviews")
    const [plan] = await rows("Waiting on you")
    approvals.rows[0].subject_revision = "2"
    await act(() => queryClient.invalidateQueries({ queryKey: ["approvals"] }))
    await waitFor(() => expect(plan).toHaveTextContent("Version 2"))
    const approve = async (version: number) => {
      await user.click(within(plan).getByRole("button", { name: "Approve" }))
      await user.click(within(within(plan).getByRole("group", { name: `Approve Launch plan, version ${version}` })).getByRole("button", { name: "Confirm" }))
    }
    await approve(1)
    expect(await within(plan).findByRole("alert")).toHaveTextContent("Nothing was decided, because the version under review changed after you read it. The page now has the newest version.")
    expect(approvals.rows[0].state).toBe("awaiting")
    await waitFor(() => expect(within(plan).getByRole("button", { name: "Approve" })).toHaveFocus())
    await approve(2)
    await waitFor(() => expect(approvals.rows[0].state).toBe("approved"))
    expect(sent).toMatchObject([{ verdict: "approve", revision: "1" }, { verdict: "approve", revision: "2" }])
    server.events.removeAllListeners()
  })

  it("decides on the first version when it comes in after the page was opened", async () => {
    const user = userEvent.setup()
    const { queryClient } = await renderApp("/reviews")
    const row = (await rows("Assigned to someone else")).find((r) => within(r).queryByRole("link", { name: "Glacier dataset" }))!
    expect(row).toHaveTextContent("No version has been chosen for review yet.")
    const dataset = approvals.rows[3]
    Object.assign(dataset, { subject_revision: "v1", decide: { allowed: true } })
    await act(() => queryClient.invalidateQueries({ queryKey: ["approvals"] }))
    const approve = async (version: number) => {
      await user.click(await within(row).findByRole("button", { name: "Approve" }))
      await user.click(within(within(row).getByRole("group", { name: `Approve Glacier dataset, version v${version}` })).getByRole("button", { name: "Confirm" }))
    }
    // That is the version on screen from now on, and a second one is news
    await within(row).findByRole("button", { name: "Approve" })
    dataset.subject_revision = "v2"
    await act(() => queryClient.invalidateQueries({ queryKey: ["approvals"] }))
    await waitFor(() => expect(row).toHaveTextContent("Version v2"))
    await approve(1)
    expect(await within(row).findByRole("alert")).toHaveTextContent("Nothing was decided, because the version under review changed after you read it.")
    await approve(2)
    await waitFor(() => expect(dataset.state).toBe("approved"))
  })

  it("keeps the reason being written when the version moves on", async () => {
    const user = userEvent.setup()
    const { queryClient } = await renderApp("/reviews")
    const [plan] = await rows("Waiting on you")
    await user.click(within(plan).getByRole("button", { name: "Request changes" }))
    await user.type(within(plan).getByRole("textbox"), "Say who pays.")
    approvals.rows[0].subject_revision = "2"
    await act(() => queryClient.invalidateQueries({ queryKey: ["approvals"] }))
    await user.click(within(plan).getByRole("button", { name: "Request changes" }))
    expect(await within(plan).findByRole("alert")).toHaveTextContent("Nothing was decided, because the version under review changed after you read it.")
    expect(approvals.rows[0].state).toBe("awaiting")
    expect(within(plan).getByRole("textbox")).toHaveValue("Say who pays.")
    await user.click(within(plan).getByRole("button", { name: "Request changes" }))
    await waitFor(() => expect(approvals.rows[0]).toMatchObject({ state: "changes_requested", decision_note: "Say who pays." }))
  })

  it("decides a pull request at the commit its row had, though the queue was read again since", async () => {
    const user = userEvent.setup()
    const { queryClient } = await renderApp("/reviews")
    const [pr] = await rows("Assigned to nobody")
    expect(pr).toHaveTextContent("Commit 27cf0e6")
    approvals.rows[1].subject_revision = "b".repeat(40)
    // As the window's focus does when its reader comes back from GitHub
    await act(() => queryClient.refetchQueries({ queryKey: ["approvals"] }))
    await waitFor(() => expect(pr).toHaveTextContent("Commit bbbbbbb"))
    const approve = async () => {
      await user.click(within(pr).getByRole("button", { name: "Approve" }))
      await user.click(within(pr).getByRole("button", { name: "Confirm" }))
    }
    await approve()
    expect(await within(pr).findByRole("alert")).toHaveTextContent("Nothing was decided, because acme/site#7 got new commits after you read it. The page now has the newest version.")
    expect(approvals.rows[1].state).toBe("awaiting")
    await approve()
    await waitFor(() => expect(approvals.rows[1].state).toBe("approved"))
  })

  it("takes what the queue reads as it opens, not the copy it opens on", async () => {
    const user = userEvent.setup()
    const { router, queryClient } = await renderApp("/reviews")
    await rows("Assigned to nobody")
    await act(() => router.navigate({ to: "/inbox" }))
    approvals.rows[1].subject_revision = "b".repeat(40)
    void queryClient.invalidateQueries({ refetchType: "none" })
    await act(() => router.navigate({ to: "/reviews" }))
    const [pr] = await rows("Assigned to nobody")
    await waitFor(() => expect(pr).toHaveTextContent("Commit bbbbbbb"))
    await user.click(within(pr).getByRole("button", { name: "Approve" }))
    await user.click(within(pr).getByRole("button", { name: "Confirm" }))
    await waitFor(() => expect(approvals.rows[1].state).toBe("approved"))
  })

  it("decides a document as it was when its row was read, and keeps the note", async () => {
    const user = userEvent.setup()
    await renderApp("/reviews")
    const [plan] = await rows("Waiting on you")
    await user.click(within(plan).getByRole("button", { name: "Reject" }))
    await user.type(within(plan).getByRole("textbox", { name: "Why is this rejected?" }), "Not ours")
    approvals.rows[0].text_sha256 = "another"
    await user.click(within(plan).getByRole("button", { name: "Reject" }))
    expect(await within(plan).findByRole("alert")).toHaveTextContent("Nothing was decided, because someone changed WL-SPEC-3 after you read it. The page now has the newest version.")
    expect(approvals.rows[0].state).toBe("awaiting")
    await user.click(within(plan).getByRole("button", { name: "Reject" }))
    await waitFor(() => expect(approvals.rows[0]).toMatchObject({ state: "rejected", decision_note: "Not ours" }))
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
