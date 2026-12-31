import { screen, within } from "@testing-library/react"
import { http, HttpResponse } from "msw"
import { describe, expect, it } from "vitest"
import { AgentsAtWork } from "@/components/AgentsAtWork"
import { server } from "@/mocks/node"
import { emptyCockpit, fullCockpit } from "@/mocks/pages/projectcockpit"
import { renderWithRouter } from "@/test/render"

const ago = (minutes: number) => new Date(Date.now() - minutes * 60_000).toISOString()

describe("AgentsAtWork (WL-REQ-336)", () => {
  it("names the task, the delegate, who it works for and what runs", async () => {
    await renderWithRouter(<AgentsAtWork projectId="p1" />)
    const list = await screen.findByRole("list", { name: "Tasks agents are on" })
    const row = within(list).getByRole("listitem")
    expect(within(row).getByRole("link", { name: "WL-1" })).toHaveAttribute("href", "/tasks/WL-1")
    expect(row).toHaveTextContent("Draft launch copy")
    expect(row).toHaveTextContent("Claimed by Agent One, on behalf of Stig Bakken")
    expect(row).toHaveTextContent("Claude Code 2.1.112 · started 3h ago · last seen 4m ago")
    expect(within(row).getByText("running")).toBeInTheDocument()
  })

  it("names a person who runs sessions, and an agent that holds a task without an owner or a session", async () => {
    const session = { task: "WL-8", task_title: "Fix the map", task_url: "/tasks/WL-8", actor: { id: "ada", name: "Ada Lovelace" }, started_at: ago(50), last_seen_at: ago(1) }
    server.use(
      http.get("/api/v1/projects/p1/cockpit", () =>
        HttpResponse.json({
          ...emptyCockpit("p1", "Worklode", "WL"),
          work: {
            ...fullCockpit().work,
            in_progress: [],
            in_review: [{ id: "WL-9", title: "Trim the intro", state: "in_review", url: "/tasks/WL-9", delegate: { id: "agent-one", name: "Agent One" } }],
          },
          agent_sessions: [
            { ...session, agent: "codex", agent_version: "0.63.2" },
            { ...session, agent: "home-grown" },
          ],
        }),
      ),
    )
    await renderWithRouter(<AgentsAtWork projectId="p1" />)
    const [first, second, ...rest] = within(await screen.findByRole("list", { name: "Tasks agents are on" })).getAllByRole("listitem")
    expect(rest).toHaveLength(0)
    expect(first).toHaveTextContent("Codex 0.63.2, run by Ada Lovelace · started 50m ago")
    expect(first).toHaveTextContent("home-grown, run by Ada Lovelace")
    expect(first).toHaveTextContent("2 running")
    expect(second).toHaveTextContent("Claimed by Agent One, assigned to nobody")
    expect(second).not.toHaveTextContent("running")
  })

  it("shows nothing while no agent is on anything", async () => {
    const { queryClient } = await renderWithRouter(<AgentsAtWork projectId="p2" />)
    await expect.poll(() => queryClient.getQueryState(["tasks", "cockpit", "p2"])?.status).toBe("success")
    expect(screen.queryByRole("region", { name: "Agents" })).not.toBeInTheDocument()
  })
})
