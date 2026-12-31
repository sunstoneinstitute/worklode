import { fireEvent, render, screen, waitFor } from "@testing-library/react"
import { describe, expect, it, vi } from "vitest"
import { AppLink } from "@/components/view/app-link"
import { Chip } from "@/components/view/chip"
import { Page } from "@/components/view/page"
import { Time, formatAge, formatTime } from "@/components/view/time"
import { TwoStepButton } from "@/components/view/two-step-button"
import { isAppPath } from "@/lib/app-paths"
import { renderWithRouter } from "@/test/render"

describe("isAppPath", () => {
  it.each([
    ["/projects", true],
    ["/projects/p1/", true],
    ["/projects/p1/tasks?q=x#top", true],
    ["/projects/p1/nope", false],
    ["/blob/abc", false],
    ["//evil.example/projects", false],
    ["https://evil.example/projects", false],
    ["/", true],
    ["/?a=1", true],
  ])("%s is %s", (href, want) => expect(isAppPath(href)).toBe(want))
})

describe("AppLink", () => {
  it("navigates inside the app on a path the SPA owns, keeping search and hash", async () => {
    const { router } = await renderWithRouter(<AppLink href="/projects/p1/tasks?q=x#top">Tasks</AppLink>)
    fireEvent.click(screen.getByRole("link", { name: "Tasks" }))
    await waitFor(() => expect(router.state.location.pathname).toBe("/projects/p1/tasks"))
    expect(router.state.location.search).toEqual({ q: "x" })
    expect(router.state.location.hash).toBe("top")
  })

  it("is a plain link everywhere else", async () => {
    await renderWithRouter(<AppLink href="/blob/abc">File</AppLink>)
    expect(screen.getByRole("link", { name: "File" })).toHaveAttribute("href", "/blob/abc")
  })
})

describe("AppLink to the open page", () => {
  it("is marked current only when the caller says so (WL-REQ-331)", async () => {
    await renderWithRouter(
      <>
        <AppLink href="/projects">Mention</AppLink>
        <AppLink href="/projects" aria-current="page">
          Destination
        </AppLink>
      </>,
      { path: "/projects" },
    )
    expect(screen.getByRole("link", { name: "Mention" })).not.toHaveAttribute("aria-current")
    expect(screen.getByRole("link", { name: "Destination" })).toHaveAttribute("aria-current", "page")
  })
})

describe("time", () => {
  it("formats in UTC and in the coarsest legible unit", () => {
    expect(formatTime("2026-03-04T05:06:07Z")).toBe("2026-03-04 05:06")
    const now = Date.parse("2026-03-04T05:06:07Z")
    expect(formatAge("2026-03-04T05:05:50Z", now)).toBe("just now")
    expect(formatAge("2026-03-04T04:00:00Z", now)).toBe("1h ago")
    expect(formatAge("2026-02-20T05:06:07Z", now)).toBe("12d ago")
  })

  it("shows nothing for the server's zero time", () => {
    const { container } = render(<Time value="0001-01-01T00:00:00Z" />)
    expect(container).toBeEmptyDOMElement()
  })
})

describe("Chip", () => {
  it("shows a long name whole on hover, beside its own hover text (WL-REQ-335)", () => {
    const name = "Rheinufer".repeat(12)
    render(
      <>
        <Chip title="The owner">{name}</Chip>
        <Chip title="A state">ready</Chip>
      </>,
    )
    expect(screen.getByTitle(`${name} · The owner`)).toHaveTextContent(name)
    expect(screen.getByTitle("A state")).toHaveTextContent("ready")
  })
})

describe("Page", () => {
  it("names the browser tab and restores it", () => {
    const { unmount } = render(<Page title="Milestones">body</Page>)
    expect(document.title).toBe("Milestones · Worklode")
    unmount()
    expect(document.title).toBe("Worklode")
  })
})

describe("TwoStepButton (WL-REQ-1337)", () => {
  it("writes only after Confirm, and Escape restores it", async () => {
    const write = vi.fn(async () => {})
    render(<TwoStepButton confirm="Accept WL-REQ-12" onConfirm={write}>Accept</TwoStepButton>)
    fireEvent.click(screen.getByRole("button", { name: "Accept" }))
    expect(screen.getByRole("group", { name: "Accept WL-REQ-12" })).toBeInTheDocument()
    fireEvent.keyDown(document, { key: "Escape" })
    expect(screen.getByRole("button", { name: "Accept" })).toHaveFocus()
    expect(write).not.toHaveBeenCalled()

    fireEvent.click(screen.getByRole("button", { name: "Accept" }))
    fireEvent.click(screen.getByRole("button", { name: "Confirm" }))
    expect(await screen.findByRole("button", { name: "Accept" })).toBeInTheDocument()
    expect(write).toHaveBeenCalledOnce()
  })

  it("shows the server's reason when the write is refused", async () => {
    render(<TwoStepButton confirm="Accept it" onConfirm={() => Promise.reject(new Error("not the owner"))}>Accept</TwoStepButton>)
    fireEvent.click(screen.getByRole("button", { name: "Accept" }))
    fireEvent.click(screen.getByRole("button", { name: "Confirm" }))
    expect(await screen.findByRole("alert")).toHaveTextContent("Not the owner.")
  })

  it("stays visible with its reason when the viewer may not use it", () => {
    render(<TwoStepButton confirm="Accept it" onConfirm={async () => {}} disabledReason="only the owner accepts">Accept</TwoStepButton>)
    const button = screen.getByRole("button", { name: "Accept", description: "Only the owner accepts." })
    expect(button).toHaveAttribute("aria-disabled", "true")
    expect(screen.getByTitle("only the owner accepts")).toContainElement(button)
    button.focus()
    expect(button).toHaveFocus()
    fireEvent.click(button)
    expect(screen.queryByRole("group")).not.toBeInTheDocument()
  })

  it("prints no reason of its own when the page already says it", () => {
    render(
      <>
        <TwoStepButton confirm="Accept it" onConfirm={async () => {}} disabledReason="Only the owner accepts" reasonId="why">Accept</TwoStepButton>
        <p id="why">You cannot accept it.</p>
      </>,
    )
    expect(screen.getByRole("button", { name: "Accept" })).toHaveAccessibleDescription("You cannot accept it.")
    expect(screen.queryByText(/owner accepts/)).not.toBeInTheDocument()
  })
})
