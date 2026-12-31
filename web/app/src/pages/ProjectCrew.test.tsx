import { screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { http, HttpResponse } from "msw"
import { describe, expect, it } from "vitest"
import type { components } from "@/api/schema"
import { db } from "@/mocks/db"
import { server } from "@/mocks/node"
import { renderApp } from "@/test/render"

describe("/projects/$projectId/crew", () => {
  it("shows the lead with a Lead badge and no Remove", async () => {
    await renderApp("/projects/p1/crew")
    const lead = await screen.findByRole("row", { name: /Stig Bakken/ })
    expect(within(lead).getByText("Lead")).toBeInTheDocument()
    expect(within(lead).queryByRole("button", { name: "Remove" })).not.toBeInTheDocument()
    const member = screen.getByRole("row", { name: /Ada Lovelace/ })
    expect(within(member).getByText("member")).toBeInTheDocument()
    expect(within(member).getByRole("button", { name: "Remove" })).toBeInTheDocument()
  })

  it("adds a member and shows them after the refetch", async () => {
    const user = userEvent.setup()
    let posted: components["schemas"]["AddCrewMemberInput"] | undefined
    server.events.on("request:start", async ({ request }) => {
      if (request.method === "POST") posted = await request.clone().json()
    })
    await renderApp("/projects/p1/crew")
    await screen.findByRole("row", { name: /Ada Lovelace/ })

    await user.click(screen.getByRole("combobox", { name: "Person" }))
    // Only people not already on the Crew are offered
    expect(screen.queryByRole("option", { name: "Ada Lovelace" })).not.toBeInTheDocument()
    await user.click(screen.getByRole("option", { name: "Bob" }))
    await user.type(screen.getByRole("textbox", { name: "Role" }), "editor")
    await user.click(screen.getByRole("button", { name: "Add" }))

    const bob = await screen.findByRole("row", { name: /Bob/ })
    expect(within(bob).getByText("editor")).toBeInTheDocument()
    expect(posted).toEqual({ actor: "bob", role: "editor", lead: false })
    server.events.removeAllListeners()
  })

  it("shows the server's message when a removal is refused", async () => {
    const user = userEvent.setup()
    const message = "actor ada still owns open work on project p1: task WL-7 (Fix it)"
    server.use(
      http.delete("/api/v1/projects/:id/participants/:actor", () =>
        HttpResponse.json({ error: message }, { status: 422 }),
      ),
    )
    await renderApp("/projects/p1/crew")
    const ada = await screen.findByRole("row", { name: /Ada Lovelace/ })
    await user.click(within(ada).getByRole("button", { name: "Remove" }))
    await user.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Yes" }))

    expect(await screen.findByRole("alert")).toHaveTextContent(message)
    expect(screen.getByRole("row", { name: /Ada Lovelace/ })).toBeInTheDocument()
  })

  it("says No Crew yet for an empty roster", async () => {
    await renderApp("/projects/p2/crew")
    expect(await screen.findByText("No Crew yet")).toBeInTheDocument()
  })

  it("requests a lead handoff, shows the pending banner, and cancels it", async () => {
    const user = userEvent.setup()
    await renderApp("/projects/p1/crew")
    await screen.findByRole("row", { name: /Ada Lovelace/ })

    const form = screen.getByRole("form", { name: "Hand off lead" })
    await user.click(within(form).getByRole("combobox", { name: "New lead" }))
    // Only Crew members other than the lead are offered
    expect(screen.queryByRole("option", { name: "Stig Bakken" })).not.toBeInTheDocument()
    await user.click(screen.getByRole("option", { name: "Ada Lovelace" }))
    await user.click(within(form).getByRole("button", { name: "Request" }))

    const banner = await screen.findByRole("region", { name: "Pending lead handoff" })
    expect(banner).toHaveTextContent("Ada Lovelace is to take over as lead from Stig Bakken")
    expect(banner).toHaveTextContent("Waiting for Stig Bakken and Ada Lovelace to accept.")
    expect(screen.queryByRole("form", { name: "Hand off lead" })).not.toBeInTheDocument()

    await user.click(within(banner).getByRole("button", { name: "Cancel handoff" }))
    expect(await screen.findByRole("form", { name: "Hand off lead" })).toBeInTheDocument()
    expect(screen.queryByRole("region", { name: "Pending lead handoff" })).not.toBeInTheDocument()
  })

  it("lists the acceptances and authorizations already recorded", async () => {
    server.use(
      http.get("/api/v1/projects/:id/participants", () =>
        HttpResponse.json({
          participants: [
            { actor: "stig", display_name: "Stig Bakken", roles: ["owner"], lead: true },
            { actor: "ada", display_name: "Ada Lovelace", roles: ["member"], lead: false },
          ],
          lead_handoff: {
            id: 7,
            project: "p1",
            from: "stig",
            to: "ada",
            state: "pending",
            incoming_accepted_at: "2026-10-29T10:00:00Z",
            editor_authorized_by: "bob",
            requested_at: "2026-10-28T10:00:00Z",
          },
        }),
      ),
    )
    await renderApp("/projects/p1/crew")
    const banner = await screen.findByRole("region", { name: "Pending lead handoff" })
    expect(banner).toHaveTextContent("Ada Lovelace accepted")
    await waitFor(() => expect(banner).toHaveTextContent("Bob authorised it as editor"))
    expect(banner).toHaveTextContent("Waiting for Stig Bakken to accept or a science lead to authorise it too.")
  })

  /** The page as `me` finds it, with a handoff from Stig to Ada waiting */
  async function openHandoff(me: string, answered: Partial<(typeof db.leadHandoffs)[string]> = {}) {
    db.me = { ...db.me, id: me }
    db.leadHandoffs.p1 = { id: 7, project: "p1", from: "stig", to: "ada", state: "pending", requested_at: "2026-10-28T10:00:00Z", ...answered }
    await renderApp("/projects/p1/crew")
    return within(await screen.findByRole("region", { name: "Pending lead handoff" }))
  }

  it("lets the outgoing lead accept, and then waits for the other one", async () => {
    const user = userEvent.setup()
    let posted: unknown
    server.events.on("request:start", async ({ request }) => {
      if (request.method === "POST") posted = await request.clone().json()
    })
    const banner = await openHandoff("stig")
    await user.click(banner.getByRole("button", { name: "Accept" }))
    // Nothing is sent before the second step, which names the act
    const step = banner.getByRole("group", { name: "Accept that Ada Lovelace takes over as lead" })
    expect(posted).toBeUndefined()
    await user.click(within(step).getByRole("button", { name: "Confirm" }))

    expect(await banner.findByText("Stig Bakken accepted.")).toBeInTheDocument()
    expect(banner.getByText("Waiting for Ada Lovelace to accept.")).toBeInTheDocument()
    expect(posted).toEqual({ handoff: 7 })
    const button = banner.getByRole("button", { name: "Accept" })
    expect(button).toHaveAttribute("aria-disabled", "true")
    expect(button).toHaveAccessibleDescription("You have already accepted this handoff.")
    await waitFor(() => expect(button).toHaveFocus())
    expect(within(screen.getByRole("row", { name: /Stig Bakken/ })).getByText("Lead")).toBeInTheDocument()
    server.events.removeAllListeners()
  })

  it("moves the lead when the last answer comes, says so, and takes the focus there", async () => {
    const user = userEvent.setup()
    const banner = await openHandoff("ada", { outgoing_accepted_at: "2026-10-29T10:00:00Z" })
    await user.click(banner.getByRole("button", { name: "Accept" }))
    await user.click(within(banner.getByRole("group", { name: "Accept that Ada Lovelace takes over as lead now" })).getByRole("button", { name: "Confirm" }))

    const outcome = await screen.findByText("Ada Lovelace is the lead now.")
    await waitFor(() => expect(outcome).toHaveFocus())
    expect(within(screen.getByRole("row", { name: /Ada Lovelace/ })).getByText("Lead")).toBeInTheDocument()
    expect(within(screen.getByRole("row", { name: /Stig Bakken/ })).queryByText("Lead")).not.toBeInTheDocument()
    expect(screen.queryByRole("region", { name: "Pending lead handoff" })).not.toBeInTheDocument()
  })

  it("lets a science lead authorise for an unavailable lead", async () => {
    const user = userEvent.setup()
    db.participants.p1.push({ actor: "bob", display_name: "Bob", roles: ["science-lead"], lead: false })
    const banner = await openHandoff("bob")
    expect(banner.getByText(/If Stig Bakken is unavailable, an editor and a science lead can authorise it instead\./)).toBeInTheDocument()
    expect(banner.getByRole("button", { name: "Accept" })).toHaveAttribute("aria-disabled", "true")
    await user.click(banner.getByRole("button", { name: "Authorise" }))
    await user.click(banner.getByRole("button", { name: "Confirm" }))

    expect(await banner.findByText("Bob authorised it as science lead.")).toBeInTheDocument()
    expect(banner.getByText("Waiting for Ada Lovelace to accept, and for Stig Bakken to accept or an editor to authorise it too.")).toBeInTheDocument()
  })

  it("tells everybody else whose answer is missing, and why theirs is not wanted", async () => {
    const banner = await openHandoff("bob")
    expect(banner.getByText(/Waiting for Stig Bakken and Ada Lovelace to accept\./)).toBeInTheDocument()
    expect(banner.getByRole("button", { name: "Accept" })).toHaveAccessibleDescription("Only the current lead and the next one can accept this handoff.")
    expect(banner.getByRole("button", { name: "Authorise" })).toHaveAccessibleDescription(
      "Only an editor and a science lead on this project's Crew can stand in for the current lead.",
    )
  })

  it("shows the refusal when the handoff was replaced after the page was read", async () => {
    const user = userEvent.setup()
    const banner = await openHandoff("stig")
    db.leadHandoffs.p1 = { ...db.leadHandoffs.p1, id: 8 }
    const message = "this handoff is over and a newer one is under way; read that one before you answer it"
    server.use(http.post("/api/v1/projects/:id/lead-handoff/accept", () => HttpResponse.json({ error: message }, { status: 409 })))
    await user.click(banner.getByRole("button", { name: "Accept" }))
    await user.click(banner.getByRole("button", { name: "Confirm" }))

    expect(await banner.findByRole("alert")).toHaveTextContent("This handoff is over and a newer one is under way; read that one before you answer it.")
    expect(within(screen.getByRole("row", { name: /Stig Bakken/ })).getByText("Lead")).toBeInTheDocument()
  })
})
