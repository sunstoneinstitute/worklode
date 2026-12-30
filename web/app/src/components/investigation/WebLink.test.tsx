import { render, screen } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, describe, expect, it, vi } from "vitest"
import { WebLink } from "./WebLink"

afterEach(() => vi.restoreAllMocks())

/** The page shown inside another page, where a new tab opens or is refused */
function framed(tab: Partial<Window> | null) {
  vi.spyOn(window, "top", "get").mockReturnValue({} as Window)
  return vi.spyOn(window, "open").mockReturnValue(tab as Window | null)
}

describe("WebLink", () => {
  it("opens in a new tab, so nothing typed on the page is lost", () => {
    render(<WebLink href="https://nve.no/stations">Station register</WebLink>)
    const link = screen.getByRole("link", { name: "Station register" })
    expect(link).toHaveAttribute("target", "_blank")
    expect(link).toHaveAttribute("rel", "noreferrer")
  })

  it("leaves text that is no web address as text", () => {
    render(<WebLink href="javascript:alert(1)">Station register</WebLink>)
    expect(screen.queryByRole("link")).not.toBeInTheDocument()
    expect(screen.getByText("Station register")).toBeInTheDocument()
  })

  it("shows the address to copy where a frame may not open one", async () => {
    framed(null)
    render(<WebLink href="https://nve.no/stations">Station register</WebLink>)
    await userEvent.setup().click(screen.getByRole("link"))
    expect(screen.getByRole("status")).toHaveTextContent("Links cannot be opened from here. Copy the address instead: https://nve.no/stations")
  })

  it("opens it from a frame that may, without a way back to this page", async () => {
    const tab = { opener: window, location: { href: "" } } as unknown as Window
    const open = framed(tab)
    render(<WebLink href="https://nve.no/stations">Station register</WebLink>)
    await userEvent.setup().click(screen.getByRole("link"))
    expect(open).toHaveBeenCalledTimes(1)
    expect(tab).toMatchObject({ opener: null, location: { href: "https://nve.no/stations" } })
    expect(screen.queryByRole("status")).not.toBeInTheDocument()
  })
})
