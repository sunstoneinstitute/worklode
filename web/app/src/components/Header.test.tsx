import { act, screen, waitFor, within } from "@testing-library/react"
import { http, HttpResponse } from "msw"
import { describe, expect, it } from "vitest"
import { server } from "@/mocks/node"
import { renderApp } from "@/test/render"

describe("current actor", () => {
  it("shows the avatar of the actor from whoami", async () => {
    server.use(http.get("/api/v1/whoami", () => HttpResponse.json({ id: "marcus", kind: "human", name: "Marcus Bell", admin: false })))
    await renderApp("/projects")
    expect(within(screen.getByRole("banner")).getByText("MB")).toBeInTheDocument()
  })
})

/** The inbox link in the header, and the same entry in the mobile menu */
async function inboxLinks(name: string) {
  const header = await within(screen.getByRole("banner")).findByRole("link", { name })
  return [header, within(screen.getByRole("navigation", { name: "Menu" })).getByRole("link", { name })]
}

describe("inbox indicator (WL-REQ-333)", () => {
  it("shows a dot, and says it, when something is waiting", async () => {
    await renderApp("/projects")
    for (const link of await inboxLinks("Inbox: something is waiting on you")) {
      expect(link).toHaveAttribute("href", "/inbox")
      expect(link.querySelector("[data-inbox-dot]")).not.toBeNull()
    }
  })

  it("shows no dot when nothing waits or the read fails", async () => {
    server.use(http.get("/api/v1/inbox/indicator", () => HttpResponse.json({ has_items: false })))
    const { unmount } = await renderApp("/projects")
    for (const link of await inboxLinks("Inbox")) expect(link.querySelector("[data-inbox-dot]")).toBeNull()
    unmount()
    server.use(http.get("/api/v1/inbox/indicator", () => HttpResponse.json({ error: "boom" }, { status: 500 })))
    await renderApp("/projects")
    for (const link of await inboxLinks("Inbox")) expect(link.querySelector("[data-inbox-dot]")).toBeNull()
  })

  it("asks once per page", async () => {
    let asked = 0
    server.use(
      http.get("/api/v1/inbox/indicator", () => {
        asked++
        return HttpResponse.json({ has_items: asked === 1 })
      }),
    )
    const { router } = await renderApp("/projects")
    await inboxLinks("Inbox: something is waiting on you")
    expect(asked).toBe(1)
    await act(() => router.navigate({ to: "/ideas" }))
    await waitFor(() => expect(asked).toBe(2))
    await inboxLinks("Inbox")
  })
})

describe("current page (WL-REQ-331)", () => {
  it.each(["/", "/inbox"])("%s is no destination, so nothing is marked", async (path) => {
    const { container } = await renderApp(path)
    expect(screen.getByRole("link", { name: "Worklode" })).toHaveAttribute("href", "/")
    expect(container.querySelectorAll("[aria-current]")).toHaveLength(0)
  })

  it("marks a destination in the bar once", async () => {
    await renderApp("/projects")
    const marked = screen.getByRole("banner").querySelectorAll("[aria-current]")
    expect([...marked].map((link) => link.textContent)).toEqual(["Projects"])
  })
})
