import { fireEvent, screen, within } from "@testing-library/react"
import { describe, expect, it } from "vitest"
import { renderApp } from "@/test/render"

describe("project navigation (WL-REQ-332)", () => {
  it("marks the current page and lists the rest under More", async () => {
    await renderApp("/projects/p1/tasks")
    const nav = await screen.findByRole("navigation", { name: "Project" })
    expect(within(nav).getByRole("link", { name: "Tasks" })).toHaveAttribute("aria-current", "page")
    expect(within(nav).getByRole("link", { name: "Overview" })).not.toHaveAttribute("aria-current")
    fireEvent.pointerDown(within(nav).getByRole("button", { name: "More project pages" }), { button: 0, ctrlKey: false })
    expect(await screen.findByRole("menuitem", { name: "Deliverables" })).toHaveAttribute("href", "/projects/p1/deliverables")
  })
})
