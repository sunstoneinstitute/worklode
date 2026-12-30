import { screen, within } from "@testing-library/react"
import { http, HttpResponse } from "msw"
import { describe, expect, it } from "vitest"
import { DecisionRail } from "@/components/DecisionRail"
import { server } from "@/mocks/node"
import { emptyCockpit } from "@/mocks/pages/projectcockpit"
import { renderWithRouter } from "@/test/render"

describe("DecisionRail (WL-REQ-339)", () => {
  it("shows the one next decision: its title, who decides and what it rests on", async () => {
    await renderWithRouter(<DecisionRail projectId="p1" />)
    const card = await screen.findByRole("region", { name: "Next decision" })
    expect(card).toHaveTextContent("Launch with or without the animation?")
    expect(card).toHaveTextContent("Stig Bakken decides")
    expect(card).toHaveTextContent("What it rests onThe load-time test on slow phones.")
  })

  it("reads a keyword somebody typed as words", async () => {
    server.use(http.get("/api/v1/projects/p1/cockpit", () => HttpResponse.json({ ...emptyCockpit("p1", "Worklode", "WL"), next_decision: { title: "Launch?", readiness: "needs-input" } })))
    await renderWithRouter(<DecisionRail projectId="p1" />)
    expect(await screen.findByText("Needs input")).toBeInTheDocument()
  })

  it("shows only the highest-signal exception, with its evidence", async () => {
    await renderWithRouter(<DecisionRail projectId="p1" />)
    const card = await screen.findByRole("region", { name: "Unblock first" })
    expect(within(card).getByRole("link", { name: "Audit icon set" })).toHaveAttribute("href", "/tasks/WL-2")
    expect(card).toHaveTextContent("Declared")
    expect(card).toHaveTextContent("WL-2 is ready and not claimed. It has held up 2 tasks for 7 days.")
    const held = within(within(card).getByRole("list", { name: "Tasks it holds up" })).getAllByRole("listitem")
    expect(held.map((task) => task.textContent)).toEqual([
      "Publish the icon setWL-4 · high priority",
      "Print the posterWL-5 · low priority · waits for WL-4",
    ])
    expect(within(held[0]).getByRole("link", { name: "Publish the icon set" })).toHaveAttribute("href", "/tasks/WL-4")
    expect(screen.queryByText("Pick a photographer")).not.toBeInTheDocument()
  })

  it("states the policy and budget are not configured, and the spend per currency", async () => {
    const totals = [
      { currency: "EUR", cost_amount: "0.001000", overhead: { cost_amount: "0" } },
      { currency: "USD", cost_amount: "41.237000", unpriced_tokens: 1_640_000, overhead: { cost_amount: "3.500000" } },
    ]
    server.use(http.get("/api/v1/projects/p1/cockpit", () => HttpResponse.json({ ...emptyCockpit("p1", "Worklode", "WL"), cost: { days: [], totals } })))
    await renderWithRouter(<DecisionRail projectId="p1" />)
    const card = within(await screen.findByRole("region", { name: "Agent limits and spend" }))
    const lines = card.getAllByRole("term").map((term) => `${term.textContent}: ${term.nextElementSibling?.textContent}`)
    expect(lines).toEqual([
      "Policy: not configured",
      "Budget: not configured",
      "Agent spend, 30 days: EUR <0.01",
      "of which outside any task: EUR 0.00",
      "Agent spend, 30 days: USD 41.24",
      "of which outside any task: USD 3.50",
    ])
    expect(card.getByText(/leaves out 1\.6M tokens/)).toBeInTheDocument()
  })

  it("omits the cards with nothing behind them, and says when no spend was recorded", async () => {
    await renderWithRouter(<DecisionRail projectId="p2" />)
    const rail = within(screen.getByRole("complementary", { name: "Decisions and exceptions" }))
    const card = await rail.findByRole("region", { name: "Agent limits and spend" })
    expect(card).toHaveTextContent("Agent spend, 30 daysnone recorded")
    expect(rail.getAllByRole("region")).toHaveLength(1)
  })
})
