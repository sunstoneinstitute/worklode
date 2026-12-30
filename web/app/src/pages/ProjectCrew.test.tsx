import { screen, within } from "@testing-library/react"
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
    const message = "actor ada still owns open work on project p1: task WL-7 (Fix it): invalid input"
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
    expect(banner).toHaveTextContent("Stig Bakken → Ada Lovelace")
    expect(banner).toHaveTextContent("No acceptances recorded yet")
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
    expect(banner).toHaveTextContent("Editor bob authorized")
  })

  it("lets both leads accept, and moves the lead with the second acceptance", async () => {
    const user = userEvent.setup()
    db.leadHandoffs.p1 = {
      id: 1,
      project: "p1",
      from: "stig",
      to: "ada",
      state: "pending",
      incoming_accepted_at: "2026-10-29T10:00:00Z",
      requested_at: "2026-10-28T10:00:00Z",
    }
    db.me.id = "stig"
    await renderApp("/projects/p1/crew")
    const banner = await screen.findByRole("region", { name: "Pending lead handoff" })
    expect(banner).toHaveTextContent("The lead moves once Stig Bakken accepts here.")
    expect(within(banner).queryByRole("button", { name: /Stand in/ })).not.toBeInTheDocument()

    await user.click(within(banner).getByRole("button", { name: "Hand the lead to Ada Lovelace" }))
    const ada = await screen.findByRole("row", { name: /Ada Lovelace.*Lead/ })
    expect(within(ada).queryByRole("button", { name: "Remove" })).not.toBeInTheDocument()
    expect(screen.queryByRole("region", { name: "Pending lead handoff" })).not.toBeInTheDocument()
  })

  it("offers each person only the step that is theirs, and shows a refusal", async () => {
    const user = userEvent.setup()
    db.leadHandoffs.p1 = { id: 1, project: "p1", from: "stig", to: "ada", state: "pending", requested_at: "2026-10-28T10:00:00Z" }
    db.participants.p1.push({ actor: "bob", display_name: "Bob", roles: ["editor"], lead: false })
    db.me.id = "bob"
    server.use(
      http.post("/api/v1/projects/:id/lead-handoff/authorize", () =>
        HttpResponse.json({ error: "this project is closed" }, { status: 409 }),
      ),
    )
    await renderApp("/projects/p1/crew")
    const banner = await screen.findByRole("region", { name: "Pending lead handoff" })
    expect(within(banner).queryByRole("button", { name: /Hand the lead|Take over/ })).not.toBeInTheDocument()
    await user.click(within(banner).getByRole("button", { name: "Stand in for Stig Bakken" }))
    expect(await within(banner).findByRole("alert")).toHaveTextContent("this project is closed")
  })

  it("lists the invited, the contributors and the Crew's history", async () => {
    db.invitations.p1 = [
      { id: 3, display_name: "Dr. Eva Ng", role: "domain-expert", invited_at: "2026-10-28T10:00:00Z" },
      { id: 4, display_name: "Ada", role: "member", invited_at: "2026-10-20T10:00:00Z", linked_actor: "ada" },
    ]
    await renderApp("/projects/p1/crew")
    const invited = await screen.findByRole("region", { name: "Invited" })
    expect(within(invited).getAllByRole("listitem")).toHaveLength(1)
    expect(invited).toHaveTextContent("Dr. Eva Ng (domain-expert)")
    expect(await screen.findByRole("region", { name: "Contributors" })).toHaveTextContent("Stig Bakken, 1 task")
    expect(await screen.findByRole("region", { name: "Crew history" })).toHaveTextContent(
      "2026-10-20 Stig Bakken added Ada Lovelace (member)",
    )
  })
})
