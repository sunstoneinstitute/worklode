import { screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { describe, expect, it } from "vitest"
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

  it("is not found for an approval that does not exist", async () => {
    await renderApp("/approvals/999")
    expect(await screen.findByText(/not found/i)).toBeInTheDocument()
  })
})
