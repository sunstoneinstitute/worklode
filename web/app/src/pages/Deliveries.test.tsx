import { fireEvent, screen, waitFor, within } from "@testing-library/react"
import { http, HttpResponse } from "msw"
import { describe, expect, it } from "vitest"
import { server } from "@/mocks/node"
import { renderApp } from "@/test/render"

const row = async (name: RegExp) => within(await screen.findByRole("row", { name }))

describe("/deliveries", () => {
  it("shows what was reported about each deliverable, where it is and what its review waits for", async () => {
    await renderApp("/deliveries")
    const table = await row(/Station table/)
    expect(table.getByRole("link", { name: "Station table" })).toHaveAttribute("href", "/projects/p2/deliverables#DP-DEL-1")
    expect(table.getByText("For Stations mapped")).toBeInTheDocument()
    expect(table.getByRole("link", { name: "Data platform" })).toHaveAttribute("href", "/projects/p2")
    expect(table.getByText("updated")).toBeInTheDocument()
    // The newest report's address wins over the declared one
    expect(table.getByRole("link", { name: "https://example.org/stations/4" })).toHaveAttribute("href", "https://example.org/stations/4")
    expect(table.getByText("Version 4")).toBeInTheDocument()
    expect(table.getByText("gs://dp/stations.csv")).toBeInTheDocument()
    expect(table.getByText("1 of 3 approved")).toBeInTheDocument()
    expect(table.getByText("Waiting for Ada Lovelace, editors")).toBeInTheDocument()
    expect(table.queryByText("User-reported")).not.toBeInTheDocument()
    expect(screen.getByRole("status")).toHaveTextContent("3 deliverables")
  })

  it("says when nothing is reported yet, and when a person reported it", async () => {
    await renderApp("/deliveries")
    const post = await row(/Launch post/)
    expect(post.getByText("declared")).toBeInTheDocument()
    expect(post.getByText("Waiting for a first report")).toBeInTheDocument()
    expect(post.getByText("No address")).toBeInTheDocument()
    expect(post.getByText("No review required")).toBeInTheDocument()
    expect((await row(/Icon set/)).getByText("User-reported")).toBeInTheDocument()
  })

  it("filters by project and state, in the URL", async () => {
    const { router } = await renderApp("/deliveries?project=p1")
    await waitFor(() => expect(screen.getByRole("status")).toHaveTextContent("2 deliverables"))
    fireEvent.click(screen.getByRole("combobox", { name: "State" }))
    fireEvent.click(await screen.findByRole("option", { name: "Removed" }))
    await waitFor(() => expect(screen.getByRole("status")).toHaveTextContent("1 deliverable"))
    expect(router.state.location.search).toEqual({ project: "p1", state: "removed" })
    fireEvent.click(screen.getByRole("combobox", { name: "State" }))
    fireEvent.click(await screen.findByRole("option", { name: "Failed" }))
    expect(await screen.findByText("No deliverables match.")).toBeInTheDocument()
  })

  it("says so when nothing is declared anywhere, and offers a retry when it cannot load", async () => {
    server.use(http.get("/api/v1/deliverables", () => HttpResponse.json({ deliveries: [], states: [] })))
    const { unmount } = await renderApp("/deliveries")
    expect(await screen.findByText("No project has declared a deliverable yet.")).toBeInTheDocument()
    unmount()
    server.use(http.get("/api/v1/deliverables", () => HttpResponse.json({ error: "no" }, { status: 403 })))
    await renderApp("/deliveries")
    expect(await screen.findByRole("button", { name: /try again|retry/i })).toBeInTheDocument()
  })

  it("is reached from Projects and is no destination of the bar", async () => {
    await renderApp("/projects")
    expect(await screen.findByRole("link", { name: "Every project's deliverables" })).toHaveAttribute("href", "/deliveries")
    expect(within(screen.getByRole("navigation", { name: "Primary" })).queryByRole("link", { name: "Deliveries" })).not.toBeInTheDocument()
  })
})
