import { screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { describe, expect, it } from "vitest"
import { planning } from "@/mocks/pages/planning"
import { renderApp } from "@/test/render"

const path = "/projects/p1/deliverables/new"

describe("/projects/$projectId/deliverables/new", () => {
  it("declares a deliverable and goes back to the list, which shows it", async () => {
    const user = userEvent.setup()
    const { router } = await renderApp(path)
    expect(await screen.findByRole("heading", { level: 1, name: "Declare a deliverable in Worklode" })).toBeInTheDocument()
    await user.type(await screen.findByLabelText("Name"), " Methods report ")
    await user.type(screen.getByLabelText("Description"), "How we counted.")
    await user.type(screen.getByLabelText("URL (optional)"), "https://example.org/methods")
    await user.click(screen.getByLabelText("Identify by label (address minted at build time)"))
    expect(screen.getByLabelText("Milestone")).toHaveTextContent("No milestone")
    await user.click(screen.getByLabelText("Milestone"))
    await user.click(await screen.findByRole("option", { name: "Publication" }))
    await user.click(screen.getByRole("button", { name: "Declare deliverable" }))
    await waitFor(() => expect(router.state.location.pathname).toBe("/projects/p1/deliverables"))
    expect(await screen.findByRole("list", { name: "Deliverables of Publication" })).toHaveTextContent("Methods report")
    expect(planning.deliverables.at(-1)).toMatchObject({
      name: "Methods report",
      description: "How we counted.",
      url: "https://example.org/methods",
      artifact: "",
      label: "worklode.deliverable=WL/methods-report",
      milestone: "WL-MILE-2",
    })
  })

  it("shows the description as it will read, and keeps the text", async () => {
    const user = userEvent.setup()
    await renderApp(path)
    await user.type(await screen.findByLabelText("Description"), "How we counted.")
    await user.click(screen.getByRole("tab", { name: "Preview" }))
    expect(await screen.findByLabelText("Preview", { selector: "[contenteditable]" })).toHaveTextContent("How we counted.")
    await user.click(screen.getByRole("tab", { name: "Write" }))
    expect(screen.getByLabelText("Description")).toHaveValue("How we counted.")
  })

  it("asks for a name, and puts the server's refusal under its field", async () => {
    const user = userEvent.setup()
    await renderApp(path)
    await user.click(await screen.findByRole("button", { name: "Declare deliverable" }))
    expect(screen.getByLabelText("Name")).toHaveAccessibleDescription("A name is required.")

    await user.type(screen.getByLabelText("Name"), "Both")
    await user.type(screen.getByLabelText("Artifact address (optional)"), "gs://a/b")
    await user.click(screen.getByLabelText("Identify by label (address minted at build time)"))
    await user.click(screen.getByRole("button", { name: "Declare deliverable" }))
    await waitFor(() => expect(screen.getByLabelText("Artifact address (optional)")).toHaveAccessibleDescription(/not both\.$/))
    expect(screen.getByLabelText("Name")).toHaveValue("Both")
  })

  it("asks before leaving with something typed", async () => {
    const user = userEvent.setup()
    const { router } = await renderApp(path)
    await user.type(await screen.findByLabelText("Name"), "Half")
    await user.click(screen.getByRole("button", { name: "Cancel" }))
    await user.click(await screen.findByRole("button", { name: "Discard" }))
    await waitFor(() => expect(router.state.location.pathname).toBe("/projects/p1/deliverables"))
  })

  it("shows Page not found for an unknown project", async () => {
    await renderApp("/projects/nosuch/deliverables/new")
    await waitFor(() => expect(screen.getByText("Page not found")).toBeInTheDocument())
  })
})
