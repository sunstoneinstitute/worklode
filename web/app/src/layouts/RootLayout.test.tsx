import { fireEvent, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, describe, expect, it } from "vitest"
import { renderApp } from "@/test/render"

const menuOpen = () => document.documentElement.classList.contains("mobile-menu-open")
const menu = () => within(document.querySelector<HTMLElement>("[data-mobile-menu]")!)

describe("skip link", () => {
  it("is the first stop, and moves past the header to the page", async () => {
    const user = userEvent.setup()
    const { router } = await renderApp("/projects")
    await user.tab()
    const skip = screen.getByRole("link", { name: "Skip to content" })
    expect(skip).toHaveFocus()
    expect(skip).toHaveAttribute("href", "#main-content")
    await user.keyboard("{Enter}")
    expect(screen.getByRole("main")).toHaveFocus()
    expect(screen.getByRole("main")).toHaveAttribute("id", "main-content")
    expect(router.state.location.hash).toBe("")
  })
})

it("names the tab of a page that is not there", async () => {
  await renderApp("/nope")
  expect(document.title).toBe("Page not found · Worklode")
})

describe("mobile menu", () => {
  afterEach(() => document.documentElement.classList.remove("mobile-menu-open"))

  it("opens and closes from the header button", async () => {
    const user = userEvent.setup()
    await renderApp("/projects")

    const toggle = screen.getByRole("button", { name: "Open menu" })
    expect(toggle).toHaveAttribute("aria-expanded", "false")
    await user.click(toggle)
    expect(menuOpen()).toBe(true)
    expect(screen.getByRole("button", { name: "Close menu" })).toHaveAttribute("aria-expanded", "true")

    await user.click(screen.getByRole("button", { name: "Close menu" }))
    expect(menuOpen()).toBe(false)
  })

  it("closes on Escape", async () => {
    const user = userEvent.setup()
    await renderApp("/projects")
    await user.click(screen.getByRole("button", { name: "Open menu" }))
    await user.keyboard("{Escape}")
    expect(menuOpen()).toBe(false)
  })

  it("closes when a menu link navigates", async () => {
    const user = userEvent.setup()
    const { router } = await renderApp("/nope")
    await user.click(screen.getByRole("button", { name: "Open menu" }))
    await user.click(menu().getByRole("link", { name: "Projects" }))
    expect(router.state.location.pathname).toBe("/projects")
    expect(menuOpen()).toBe(false)
  })

  it("closes when the link is for the page already showing", async () => {
    const user = userEvent.setup()
    await renderApp("/projects")
    await user.click(screen.getByRole("button", { name: "Open menu" }))
    await user.click(menu().getByRole("link", { name: "Projects" }))
    expect(menuOpen()).toBe(false)
  })
})

describe("jump box (WL-REQ-1246)", () => {
  afterEach(() => document.querySelector("dialog")?.close())

  const options = () => screen.queryAllByRole("option").map((o) => o.textContent?.replace(/\s+/g, " ").trim())

  it("opens on the shortcut and lists the projects, then a project's tasks", async () => {
    await renderApp("/projects")
    fireEvent.keyDown(document.body, { key: "k", ctrlKey: true })
    expect(screen.getByRole("dialog", { name: "Jump to a reference" })).toBeInTheDocument()
    await waitFor(() => expect(options()).toEqual(["WL Worklode", "DP Data platform"]))

    const input = screen.getByRole("combobox", { name: "Reference" })
    fireEvent.input(input, { target: { value: "d" } })
    await waitFor(() => expect(options()).toEqual(["DP Data platform"]))
    fireEvent.keyDown(input, { key: "Enter" })
    expect(input).toHaveValue("DP-")
    await waitFor(() => expect(options()).toEqual(["DP-1 ready Load the glacier data"]))
  })
})
