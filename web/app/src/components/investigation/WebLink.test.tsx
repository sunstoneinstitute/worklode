import { render, screen } from "@testing-library/react"
import { describe, expect, it } from "vitest"
import { WebLink } from "./WebLink"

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
})
