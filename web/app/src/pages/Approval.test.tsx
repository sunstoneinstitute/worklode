import { act, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { HttpResponse, http } from "msw"
import { describe, expect, it } from "vitest"
import { server } from "@/mocks/node"
import { approvals } from "@/mocks/pages/approvals"
import { renderApp } from "@/test/render"

const section = async (name: string) => screen.findByRole("region", { name })

describe("/approvals/$approvalId", () => {
  it("shows a decision with who made it, when, where and under which exception, and the ones before it", async () => {
    await renderApp("/approvals/7")
    expect(await screen.findByRole("heading", { level: 1, name: "Icon set" })).toBeInTheDocument()
    expect(screen.getByRole("link", { name: "Open the document" })).toHaveAttribute("href", "/projects/p1/spec/4")
    const decision = await section("Decision")
    expect(decision).toHaveTextContent("Decided by Ada Lovelace")
    expect(decision).toHaveTextContent("2026-10-09 14:00")
    expect(decision).toHaveTextContent("on GitHub")
    expect(decision).toHaveTextContent("Self-reviewed by Ada Lovelace under the review flow solo@1.")
    expect(within(decision).queryByRole("button")).toBeNull()

    const [first, second] = within(await section("Decision history")).getAllByRole("listitem")
    expect(first).toHaveTextContent("Version 1changes requested")
    expect(first).toHaveTextContent("Decided by Stig Bakken")
    expect(first).toHaveTextContent("Two icons mean the same thing.")
    expect(within(first).getByRole("link")).toHaveAttribute("href", "/approvals/8")
    expect(within(first).getByRole("link")).not.toHaveAttribute("aria-current")
    expect(within(second).getByRole("link")).toHaveAttribute("aria-current", "page")
    expect(await section("What it builds on")).toHaveTextContent("No specs, plans or rules are recorded for it.")
  })

  it("says why changes were requested, and why the viewer cannot decide it again", async () => {
    await renderApp("/approvals/8")
    const decision = await section("Decision")
    expect(decision).toHaveTextContent("Two icons mean the same thing.")
    expect(decision).toHaveTextContent("You authored this change, so you cannot decide it.")
  })

  it("sends an ordinary review to the queue, and links its versions and references", async () => {
    await renderApp("/approvals/2")
    const decision = await section("Decision")
    expect(decision).toHaveTextContent("Not decided yet.")
    expect(within(decision).getByRole("link", { name: "Reviews" })).toHaveAttribute("href", "/reviews")
    expect(within(decision).queryByRole("button")).toBeNull()
    expect(screen.getByRole("link", { name: "Read the pull request on GitHub" })).toHaveAttribute("href", "https://github.com/acme/site/pull/7")
    expect(screen.getByRole("link", { name: "Compare with the version decided before" })).toHaveAttribute("href", expect.stringContaining("/compare/aaa111..."))
    const [known, gone] = within(await section("What it builds on")).getAllByRole("listitem")
    expect(known).toHaveTextContent("document Launch plan WL-SPEC-3 at version 3")
    expect(within(known).getByRole("link", { name: "Launch plan" })).toHaveAttribute("href", "/projects/p1/spec/3")
    expect(gone).toHaveTextContent("pull request acme/gone#1 at version abc")
    expect(within(gone).queryByRole("link")).toBeNull()
  })

  it("tells the sign-off somebody added by hand from the pull request's own review", async () => {
    const user = userEvent.setup()
    const pr = approvals.rows[1]
    approvals.rows.push({ ...pr, id: 20, state: "approved" })
    Object.assign(pr, { lane: "by-hand", created_by: "ada", created_by_name: "Ada Lovelace", withdraw: { allowed: true } })
    server.use(http.post("*/api/v1/approvals/2/withdraw", () => HttpResponse.json({ approval: 2 })))
    await renderApp("/approvals/2")
    const [own, added] = within(await section("Decision history")).getAllByRole("listitem")
    expect(own).not.toHaveTextContent("Added by hand")
    expect(added).toHaveTextContent("Added by hand")
    expect(document.body).not.toHaveTextContent("by-hand")

    await user.click(screen.getByRole("button", { name: "Withdraw this sign-off" }))
    await user.type(screen.getByRole("textbox", { name: "Why is this sign-off no longer needed?" }), "Asked twice.")
    await user.click(screen.getByRole("button", { name: "Withdraw it" }))
    expect(await screen.findByText("Withdrew the sign-off of Let the legend wrap")).toBeInTheDocument()
  })

  it("offers the author's own decision where the flow permits it", async () => {
    const user = userEvent.setup()
    await renderApp("/approvals/6")
    const decision = await section("Decision")
    expect(decision).toHaveTextContent("This is your own work. Your decision is recorded as a self-review.")
    await user.click(within(decision).getByRole("button", { name: "Approve" }))
    await user.click(within(decision).getByRole("button", { name: "Confirm" }))
    await waitFor(() => expect(decision).toHaveTextContent("Decided by Mona Reviewer"))
    expect(within(decision).queryByRole("button")).toBeNull()
  })

  it("says what an impact review is about, keeps its note, and reopens with a reason", async () => {
    const user = userEvent.setup()
    await renderApp("/approvals/5")
    expect(await screen.findByText(/Opened because/)).toHaveTextContent("Opened because pull request Rename the column acme/pipeline#12 changed, now at version 068c7fc0")
    const note = await section("Impact note")
    const box = within(note).getByRole("textbox", { name: "What does the upstream change mean here?" })
    expect(box).toHaveValue("The column is ignored here.\nLook at the header.")
    await user.clear(box)
    await user.click(within(note).getByRole("button", { name: "Save note" }))
    expect(await within(note).findByRole("alert")).toHaveTextContent("An impact note needs text.")
    await user.type(box, "Nothing to do")
    await user.click(within(note).getByRole("button", { name: "Save note" }))
    await waitFor(() => expect(within(note).getByText("Nothing to do", { selector: "blockquote" })).toBeInTheDocument())

    const decision = await section("Decision")
    await user.click(within(decision).getByRole("button", { name: "Reopen" }))
    await user.type(within(decision).getByRole("textbox", { name: "Why does the decision no longer hold?" }), "The header breaks")
    await user.click(within(decision).getByRole("button", { name: "Reopen" }))
    await waitFor(() => expect(approvals.rows[4]).toMatchObject({ state: "changes_requested", decision_note: "The header breaks" }))
  })

  it("takes no answer to an impact note that somebody changed, shows the new one, and lets the reader decide again", async () => {
    const user = userEvent.setup()
    await renderApp("/approvals/5")
    const decision = within(await section("Decision"))
    const note = within(await section("Impact note"))
    const changed = "Nothing was decided, because somebody wrote or changed the note on what this change means after you read it. The page now has the newest version."
    const holds = async () => {
      await user.click(decision.getByRole("button", { name: "Confirm decision holds" }))
      await user.click(decision.getByRole("button", { name: "Confirm" }))
    }
    approvals.rows[4].note = "Two columns are read here."
    await holds()
    expect(await decision.findByRole("alert")).toHaveTextContent(changed)
    expect(approvals.rows[4].state).toBe("awaiting")
    expect(note.getByText("Two columns are read here.", { selector: "blockquote" })).toBeInTheDocument()

    // The other answer keeps its reason
    await user.click(decision.getByRole("button", { name: "Reopen" }))
    await user.type(decision.getByRole("textbox"), "The header breaks")
    approvals.rows[4].note = "Three columns are read here."
    await user.click(decision.getByRole("button", { name: "Reopen" }))
    expect(await decision.findByRole("alert")).toHaveTextContent(changed)
    expect(approvals.rows[4].state).toBe("awaiting")
    expect(note.getByText("Three columns are read here.", { selector: "blockquote" })).toBeInTheDocument()
    expect(decision.getByRole("textbox")).toHaveValue("The header breaks")
    await user.click(decision.getByRole("button", { name: "Cancel" }))
    await holds()
    await waitFor(() => expect(approvals.rows[4].state).toBe("approved"))
  })

  it("takes an answer to the viewer's own impact note, and none to the one that replaced it", async () => {
    const user = userEvent.setup()
    const { queryClient } = await renderApp("/approvals/5")
    const decision = within(await section("Decision"))
    const note = within(await section("Impact note"))
    await user.type(note.getByRole("textbox"), " Nothing breaks.")
    await user.click(note.getByRole("button", { name: "Save note" }))
    expect(await note.findByText(/Nothing breaks\.$/, { selector: "blockquote" })).toBeInTheDocument()
    const mine = approvals.rows[4].note
    const holds = async () => {
      await user.click(decision.getByRole("button", { name: "Confirm decision holds" }))
      await user.click(decision.getByRole("button", { name: "Confirm" }))
    }
    approvals.rows[4].note = "It does break."
    await act(() => queryClient.invalidateQueries({ queryKey: ["approvals"] }))
    expect(await note.findByText("It does break.", { selector: "blockquote" })).toBeInTheDocument()
    await holds()
    expect(await decision.findByRole("alert")).toHaveTextContent("somebody wrote or changed the note")
    expect(approvals.rows[4].state).toBe("awaiting")

    approvals.rows[4].note = mine
    await act(() => queryClient.invalidateQueries({ queryKey: ["approvals"] }))
    expect(await note.findByText(/Nothing breaks\.$/, { selector: "blockquote" })).toBeInTheDocument()
    await holds()
    await waitFor(() => expect(approvals.rows[4].state).toBe("approved"))
  })

  it("refuses an impact note about a change its writer has not read, and keeps the words", async () => {
    const user = userEvent.setup()
    const sent: unknown[] = []
    server.events.on("request:start", ({ request }) => {
      if (request.url.endsWith("/note")) void request.clone().json().then((body) => sent.push(body))
    })
    const { queryClient } = await renderApp("/approvals/5")
    const note = await section("Impact note")
    const box = within(note).getByRole("textbox")
    await user.type(box, " Still so.")
    const before = approvals.rows[4].subject_revision
    // The change moves on while they write: the server takes the old note away
    Object.assign(approvals.rows[4], { subject_revision: "c0ffee+acme/pipeline#12@beef", note: undefined })
    await act(() => queryClient.invalidateQueries({ queryKey: ["approvals"] }))
    expect(await within(note).findByText("Nobody has written what the change means here.")).toBeInTheDocument()
    // What was typed is still there, in the same box, and there is no new text to choose
    expect(box).toBeInTheDocument()
    expect(box).toHaveValue("The column is ignored here.\nLook at the header. Still so.")
    expect(within(note).getByRole("status")).toBeEmptyDOMElement()

    await user.click(within(note).getByRole("button", { name: "Save note" }))
    expect(await within(note).findByRole("alert")).toHaveTextContent("Nothing was recorded, because there was another change after you read about this one. The page now has the newest version.")
    expect(box).toHaveValue("The column is ignored here.\nLook at the header. Still so.")
    await user.click(within(note).getByRole("button", { name: "Save note" }))
    await waitFor(() => expect(within(note).getByText(/Still so\.$/, { selector: "blockquote" })).toBeInTheDocument())
    expect(sent).toMatchObject([{ revision: before }, { revision: "c0ffee+acme/pipeline#12@beef" }])
    server.events.removeAllListeners()
  })

  for (const [what, before] of [["wrote the first", undefined], ["changed the", "The old one."]] as const) {
    it(`does not replace a note unseen when somebody else ${what} note, and shows both`, async () => {
      const user = userEvent.setup()
      approvals.rows[4].note = before
      await renderApp("/approvals/5")
      const note = await section("Impact note")
      const box = within(note).getByRole("textbox")
      await user.clear(box)
      await user.type(box, "Mine.")
      approvals.rows[4].note = "Theirs."
      await user.click(within(note).getByRole("button", { name: "Save note" }))
      expect(await within(note).findByRole("alert")).toHaveTextContent(
        "Nothing was recorded, because somebody wrote or changed this note after you read it. The page now has the newest version.",
      )
      expect(approvals.rows[4].note).toBe("Theirs.")
      expect(within(note).getByText("Theirs.", { selector: "blockquote" })).toBeInTheDocument()
      expect(box).toHaveValue("Mine.")
      expect(within(note).getByRole("status")).toHaveTextContent("This was changed while you were writing. The new text is above. Saving yours replaces it.")

      await user.click(within(note).getByRole("button", { name: "Save note" }))
      expect(await within(note).findByText("Mine.", { selector: "blockquote" })).toBeInTheDocument()
      expect(within(note).queryByRole("alert")).toBeNull()
      expect(within(note).getByRole("status")).toBeEmptyDOMElement()
    })
  }

  it("keeps a note being typed when somebody else's appears, and follows theirs when nothing was typed", async () => {
    const user = userEvent.setup()
    approvals.rows[4].note = undefined
    const { queryClient } = await renderApp("/approvals/5")
    const note = await section("Impact note")
    const box = within(note).getByRole("textbox")
    approvals.rows[4].note = "Theirs."
    await act(() => queryClient.invalidateQueries({ queryKey: ["approvals"] }))
    await waitFor(() => expect(box).toHaveValue("Theirs."))
    await user.type(box, " And mine.")
    approvals.rows[4].note = "Theirs, again."
    await act(() => queryClient.invalidateQueries({ queryKey: ["approvals"] }))
    expect(await within(note).findByText("Theirs, again.")).toBeInTheDocument()
    expect(box).toBeInTheDocument()
    expect(box).toHaveValue("Theirs. And mine.")
  })

  it("says in words what an impact review of a task is about", async () => {
    const moment = "2026-12-13T10:15:30.12472Z"
    Object.assign(approvals.rows[4], { entity_kind: "task", entity_id: "WL-1", reviewed_revision: moment, subject_revision: `${moment}+acme/pipeline#12@068c7fc03eb53958c936a9f2bb446b888524a515` })
    await renderApp("/approvals/5")
    expect(await screen.findByText(/Approved before/)).toHaveTextContent("Approved before, as it was on 2026-12-13 10:15")
    expect(within(await section("Decision history")).getByRole("link", { name: "As it was on 2026-12-13 10:15 with acme/pipeline#12 at 068c7fc" })).toBeInTheDocument()
  })

  it("keeps a note being typed when somebody else saves one, and lets its writer choose", async () => {
    const user = userEvent.setup()
    const { queryClient } = await renderApp("/approvals/5")
    const note = await section("Impact note")
    const box = within(note).getByRole("textbox", { name: "What does the upstream change mean here?" })
    await user.clear(box)
    await user.type(box, "My own words")
    const arrives = async (text: string) => {
      approvals.rows[4].note = text
      await act(() => queryClient.refetchQueries({ queryKey: ["approvals"] }))
      expect(await within(note).findByText(text, { selector: "blockquote" })).toBeInTheDocument()
    }
    await arrives("Words of another")
    expect(box).toHaveValue("My own words")
    expect(box).toHaveFocus()
    expect(within(note).getByRole("status")).toHaveTextContent("This was changed while you were writing.")

    // Saving replaces it
    await user.click(within(note).getByRole("button", { name: "Save note" }))
    expect(await within(note).findByText("My own words", { selector: "blockquote" })).toBeInTheDocument()
    expect(within(note).getByRole("status")).toBeEmptyDOMElement()
    expect(box).toHaveValue("My own words")

    // The other's words are one click away
    await user.type(box, " and more")
    await arrives("Later words")
    await user.click(within(note).getByRole("button", { name: "Use the new text instead" }))
    expect(box).toHaveValue("Later words")
    expect(box).toHaveFocus()
    expect(within(note).getByRole("status")).toBeEmptyDOMElement()

    // Nothing typed since, so the box follows
    await arrives("The last words")
    expect(box).toHaveValue("The last words")
  })

  it("keeps a note with the approval it was written for", async () => {
    const user = userEvent.setup()
    delete approvals.rows[4].note
    approvals.rows.push({ ...approvals.rows[4], id: 9, title: "Read the old column" })
    const { router } = await renderApp("/approvals/9")
    await screen.findByRole("heading", { level: 1, name: "Read the old column" })
    await act(() => router.navigate({ to: "/approvals/$approvalId", params: { approvalId: "5" } }))
    await screen.findByRole("heading", { level: 1, name: "Read the new column" })
    const box = () => within(screen.getByRole("region", { name: "Impact note" })).getByRole("textbox")
    await user.type(box(), "About the new column")
    await act(() => router.navigate({ to: "/approvals/$approvalId", params: { approvalId: "9" } }))
    await screen.findByRole("heading", { level: 1, name: "Read the old column" })
    expect(box()).toHaveValue("")
  })

  it("is not found for an approval that does not exist", async () => {
    await renderApp("/approvals/999")
    expect(await screen.findByText(/not found/i)).toBeInTheDocument()
  })
})
