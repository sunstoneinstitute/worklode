import { screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { http, HttpResponse } from "msw"
import { describe, expect, it } from "vitest"
import { candidates } from "@/mocks/candidates"
import { db } from "@/mocks/db"
import { server } from "@/mocks/node"
import { actAs } from "@/mocks/people"
import { renderApp } from "@/test/render"

async function group(name: string) {
  return within(await screen.findByRole("region", { name }))
}

function row(title: string) {
  return within(screen.getByRole("link", { name: title }).closest("li")!)
}

describe("/intake", () => {
  it("groups every shared idea by where it stands, with what it waits for and on whom", async () => {
    await renderApp("/intake")
    const adoptable = await group("Waiting for someone to adopt")
    expect(adoptable.getByRole("link", { name: "Which school buildings have mould?" })).toHaveAttribute("href", "/ideas/idea_000000000004/intake")
    const selection = await group("In Selection")
    expect(selection.getByText("You answer Gate 2: is it worth a project?")).toBeInTheDocument()
    const editorial = await group("In Editorial Evaluation")
    expect(editorial.getByText("Waiting for an Editor and the Science Lead to approve it")).toBeInTheDocument()
    expect(screen.queryByText("Bob's secret")).not.toBeInTheDocument()
  })

  it("reads the ideas that ended only when somebody opens them", async () => {
    const user = userEvent.setup()
    const asked: string[] = []
    server.events.on("request:start", ({ request }) => {
      if (request.url.includes("/api/v1/intake")) asked.push(new URL(request.url).search)
    })
    await renderApp("/intake")
    await group("In Selection")
    expect(asked).toEqual([""])
    expect(screen.queryByRole("link", { name: "Do city bikes replace car trips?" })).not.toBeInTheDocument()

    await user.click(screen.getByRole("heading", { name: "Stopped" }))
    expect(await screen.findByText("It was stopped: The trip data has no way to tell which trips replaced a car.")).toBeInTheDocument()
    await user.click(screen.getByRole("heading", { name: "Became projects" }))
    expect(row("Forever chemicals in Norwegian tap water").getByRole("link", { name: "Open the project" })).toHaveAttribute("href", "/projects/pfas")
    expect(asked).toEqual(["", "?ended=true"])
  })

  it("names the person an idea waits for when that is someone else", async () => {
    actAs("marit")
    await renderApp("/intake")
    const selection = await group("In Selection")
    expect(await selection.findByText("Sam Vik answers Gate 2: is it worth a project?")).toBeInTheDocument()
    expect(selection.queryByText("Your turn")).not.toBeInTheDocument()
    // Marit is an Editor, so the open sign-off is hers
    expect((await group("In Editorial Evaluation")).getByText("Your turn")).toBeInTheDocument()
  })

  it("marks no sign-off as the reader's own when they wrote the idea", async () => {
    actAs("tomas")
    db.me.groups = ["editors"]
    await renderApp("/intake")
    expect((await group("In Editorial Evaluation")).queryByText("Your turn")).not.toBeInTheDocument()
  })

  it("adopts an idea after asking, and moves it without a reload", async () => {
    const user = userEvent.setup()
    await renderApp("/intake")
    const adoptable = await group("Waiting for someone to adopt")
    await user.click(adoptable.getByRole("button", { name: "Adopt" }))
    await user.click(adoptable.getByRole("button", { name: "Confirm" }))

    const selection = await group("In Selection")
    expect(await selection.findByRole("link", { name: "Which school buildings have mould?" })).toBeInTheDocument()
    expect(selection.getByText("You start Selection next")).toBeInTheDocument()
    expect(candidates.get("WL-5")?.task.assignee).toBe("actor-1")
    expect(screen.getByText("Every shared idea has someone who takes it further.")).toBeInTheDocument()
  })

  it("says why adopting was refused", async () => {
    const user = userEvent.setup()
    server.use(http.post("/api/v1/tasks/:id/assign", () => HttpResponse.json({ error: "this idea was adopted a moment ago" }, { status: 409 })))
    await renderApp("/intake")
    const adoptable = await group("Waiting for someone to adopt")
    await user.click(adoptable.getByRole("button", { name: "Adopt" }))
    await user.click(adoptable.getByRole("button", { name: "Confirm" }))
    expect(await adoptable.findByRole("alert")).toHaveTextContent("this idea was adopted a moment ago")
  })

  it("says how to start when nothing has been shared", async () => {
    db.ideas.length = 0
    await renderApp("/intake")
    expect(await screen.findByText(/No shared idea is open right now/)).toBeInTheDocument()
    expect(screen.getByRole("link", { name: "Write one down" })).toHaveAttribute("href", "/ideas/new")
  })

  it("offers to try again when the list cannot be read", async () => {
    const user = userEvent.setup()
    server.use(http.get("/api/v1/intake", () => HttpResponse.json({ error: "boom" }, { status: 500 }), { once: true }))
    await renderApp("/intake")
    expect(await screen.findByText("Couldn't load the shared ideas.")).toBeInTheDocument()
    await user.click(screen.getByRole("button", { name: "Retry" }))
    await waitFor(() => expect(screen.queryByRole("alert")).not.toBeInTheDocument())
    expect(await group("In Selection")).toBeTruthy()
  })
})
