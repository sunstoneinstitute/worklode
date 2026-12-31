import { act, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { HttpResponse, http } from "msw"
import { describe, expect, it } from "vitest"
import { takeAway } from "@/mocks/as-read"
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
    // The reviewer is their own lane, so it is said once
    expect(plan).not.toHaveTextContent("Lane")
    expect(plan).toHaveTextContent("Waiting for Mona Reviewer")
    expect(within(plan).getByRole("link", { name: "Worklode" })).toHaveAttribute("href", "/projects/p1")
    expect(within(plan).getByRole("link", { name: "History of Launch plan, version 1" })).toHaveAttribute("href", "/approvals/1")
    expect(own).toHaveTextContent("This is your own work. Your decision is recorded as a self-review.")
    // It names nobody, so it waits for the document's owner
    expect(own).toHaveTextContent("Waiting for Stig Bakken")

    // A pull request is reviewed on GitHub, and is the one kind that names a task
    const [pr] = await rows("Assigned to nobody")
    expect(within(pr).getByRole("link", { name: "Let the legend wrap" })).toHaveAttribute("href", "https://github.com/acme/site/pull/7")
    expect(within(pr).getByRole("link", { name: "WL-1" })).toHaveAttribute("href", "/tasks/WL-1")
    expect(pr).not.toHaveTextContent("Version")
    expect(within(impact).getAllByRole("button").map((b) => b.textContent)).toEqual(["Confirm decision holds", "Reopen"])
  })

  it("says in words that somebody asked for a sign-off by hand", async () => {
    const own = approvals.rows.find((a) => a.entity_id === "acme/site#7")
    const asked = { ...own, created_by: "ada", required_role: "editors" }
    // Such a row had no lane of its own once
    const task = { ...asked, entity_kind: "task", entity_id: "WL-1", entity_ref: "WL-1" }
    const lanes = [{ ...asked, lane: "by-hand" }, { ...asked, lane: "" }, { ...asked, lane: "by-hand/role:editors" }, { ...task, lane: "" }, { ...task, lane: "by-hand/person:bob" }]
    approvals.rows = [...lanes, { ...asked, lane: "prod" }, { ...own }].map((a, i) => ({ ...a, id: 101 + i }))
    await renderApp("/reviews")
    const all = await rows("Assigned to nobody")
    const [named, unasked] = all.slice(-2)
    expect(all).toHaveLength(7)
    for (const row of all.slice(0, -2)) {
      expect(row).toHaveTextContent("Added by hand")
      expect(row).not.toHaveTextContent(/Lane|by-hand/)
    }
    expect(named).toHaveTextContent("Lane prod")
    expect(unasked).not.toHaveTextContent(/Lane|Added by hand/)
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
    const task = (await rows("Waiting on you"))[1]
    expect(task).toHaveTextContent("As it was on 2026-12-13 10:15 with acme/pipeline#12 at 068c7fc")
    expect(task).not.toHaveTextContent("068c7fc0")
    expect(within(task).getByTitle(pair)).toBeInTheDocument()
    expect(within(task).getByRole("link", { name: "History of Draw the legend, as it was on 2026-12-13 10:15" })).toBeInTheDocument()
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
    const [plan, , own] = await rows("Waiting on you")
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

  it("a deliverable and an impact review are not decided over an answer that came in first either", async () => {
    const user = userEvent.setup()
    Object.assign(approvals.rows[2], { decide: { allowed: true }, waiting_on: "you" })
    await renderApp("/reviews")
    const rowOf = async (name: string) => within((await screen.findByRole("link", { name })).closest("li")!)
    const theirs = { resolving_actor: "ada", resolving_actor_name: "Ada Lovelace", resolved_at: "2026-10-20T10:00:00Z" }

    const report = await rowOf("Launch report")
    await user.click(report.getByRole("button", { name: "Approve" }))
    Object.assign(approvals.rows[2], theirs, { state: "changes_requested", decision_note: "Cite the source." })
    await user.click(report.getByRole("button", { name: "Confirm" }))
    expect(await screen.findByText("Nothing was recorded, because Ada Lovelace asked for changes to Launch report after you read it: “Cite the source.”", { exact: false })).toBeInTheDocument()

    const impact = await rowOf("Read the new column")
    await user.click(impact.getByRole("button", { name: "Confirm decision holds" }))
    Object.assign(approvals.rows[4], theirs, { state: "changes_requested", decision_note: "The header breaks." })
    await user.click(impact.getByRole("button", { name: "Confirm" }))
    expect(await screen.findByText("Nothing was recorded, because Ada Lovelace said after you read it that the approval of acme/site#8 no longer holds: “The header breaks.”", { exact: false })).toBeInTheDocument()
    for (const row of [approvals.rows[2], approvals.rows[4]]) expect(row).toMatchObject({ ...theirs, state: "changes_requested" })
  })

  it("keeps the reason and the words when nobody is asked for an approval any more, and its row goes", async () => {
    const user = userEvent.setup()
    await renderApp("/reviews")
    const impact = within((await screen.findByRole("link", { name: "Read the new column" })).closest("li")!)
    await user.click(impact.getByRole("button", { name: "Reopen" }))
    await user.type(impact.getByRole("textbox"), "The header breaks")
    // The last ones in the queue: the page says that there are none
    const rows = approvals.rows.splice(0)
    takeAway(rows[4], "acme/site#8", { by: "ada", review_kind: "impact", state: "changes_requested", why: "Table 2 is wrong now." })
    await user.click(impact.getByRole("button", { name: "Reopen" }))
    expect(await screen.findByText("No approvals are waiting.")).toBeInTheDocument()
    const says = "Nothing was recorded, because Ada Lovelace said after you read it that the approval of acme/site#8 no longer holds, so nobody has to answer this question any more: “Table 2 is wrong now.”"
    expect(await screen.findByText(says, { exact: false })).toBeInTheDocument()
    expect(screen.getByRole("region", { name: "What you wrote under “Reopen: Read the new column”" })).toHaveTextContent("The header breaks")
  })

  it("names versions as people say them, and shows the newest one", async () => {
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
      await user.click(within(within(row).getByRole("group", { name: `Approve Glacier dataset, version ${version}` })).getByRole("button", { name: "Confirm" }))
    }
    // That is the version on screen from now on, and a second one is news
    await within(row).findByRole("button", { name: "Approve" })
    dataset.subject_revision = "v2"
    await act(() => queryClient.invalidateQueries({ queryKey: ["approvals"] }))
    await waitFor(() => expect(row).toHaveTextContent("Version 2"))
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

  it("shows the note an impact review's answer is about, and takes no answer to one that somebody changed", async () => {
    const user = userEvent.setup()
    const { queryClient } = await renderApp("/reviews")
    const row = (await rows("Waiting on you"))[1]
    expect(row).toHaveTextContent("What the change means here: The column is ignored here. Look at the header.")
    approvals.rows[4].note = "Two columns are read here."
    await act(() => queryClient.invalidateQueries({ queryKey: ["approvals"] }))
    await waitFor(() => expect(row).toHaveTextContent("Two columns are read here."))
    const holds = async () => {
      await user.click(within(row).getByRole("button", { name: "Confirm decision holds" }))
      await user.click(within(row).getByRole("button", { name: "Confirm" }))
    }
    await holds()
    expect(await within(row).findByRole("alert")).toHaveTextContent("Nothing was decided, because somebody wrote or changed the note on what this change means after you read it. The page now has the newest version.")
    expect(approvals.rows[4].state).toBe("awaiting")
    await holds()
    await waitFor(() => expect(approvals.rows[4].state).toBe("approved"))
  })

  it("takes an answer to an impact review's first note when it comes in after the page was opened", async () => {
    const user = userEvent.setup()
    const { note, decide } = approvals.rows[4]
    Object.assign(approvals.rows[4], { note: undefined, decide: { allowed: false, reason: "Nobody has written yet what this change means." } })
    const { queryClient } = await renderApp("/reviews")
    const row = (await rows("Waiting on you"))[1]
    expect(row).toHaveTextContent("Nobody has written yet what this change means.")
    expect(row).not.toHaveTextContent("What the change means here")
    Object.assign(approvals.rows[4], { note, decide })
    await act(() => queryClient.invalidateQueries({ queryKey: ["approvals"] }))
    await waitFor(() => expect(row).toHaveTextContent("The column is ignored here."))
    await user.click(within(row).getByRole("button", { name: "Confirm decision holds" }))
    await user.click(within(row).getByRole("button", { name: "Confirm" }))
    await waitFor(() => expect(approvals.rows[4].state).toBe("approved"))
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
