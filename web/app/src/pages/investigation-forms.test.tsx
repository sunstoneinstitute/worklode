import { act, fireEvent, screen, waitFor, within } from "@testing-library/react"
import type { QueryClient } from "@tanstack/react-query"
import userEvent, { type UserEvent } from "@testing-library/user-event"
import { HttpResponse, http } from "msw"
import { afterEach, beforeEach, describe, expect, it } from "vitest"
import { server } from "@/mocks/node"
import { seedExampleProject } from "@/mocks/pages/stage"
import { actAs } from "@/mocks/people"
import { renderApp } from "@/test/render"

// What holds for every form between an idea and a closed project: it sends
// once, and what is typed in it stays while the page reads itself again.

beforeEach(() => seedExampleProject())
afterEach(() => {
  server.events.removeAllListeners()
  localStorage.clear()
})

interface Form {
  path: string
  /** Who fills it in; the signed-in example person when left out */
  as?: string
  form: string
  /** Opens the form: a button, or a line that folds out */
  open?: string
  pick?: Record<string, string>
  choose?: string
  type: Record<string, string>
  send: string
}

const forms: Form[] = [
  { path: "/ideas/idea_000000000002/intake", form: "Gate 2", choose: "No, stop here", type: { "Why (optional)": "Nobody asks this." }, send: "Stop this idea for good" },
  { path: "/ideas/idea_000000000005/intake", as: "marit", form: "Editor decision", type: { Note: "Rent matters." }, send: "Approve this version" },
  { path: "/ideas/idea_000000000005/intake", as: "marit", form: "Editor decision", type: { Note: "Too wide." }, send: "Send it back" },
  { path: "/projects/pfas/crew", as: "ingerid", form: "Hand off the lead", open: "Hand the lead to someone else", pick: { "Who takes over the lead?": "Tomas Lind" }, type: {}, send: "Ask them" },
  { path: "/projects/pfas/crew", as: "ingerid", form: "Add someone to the Crew", pick: { Person: "Ada Lovelace" }, type: {}, send: "Add to the Crew" },
  { path: "/projects/pfas/crew", as: "ingerid", form: "Invite someone", open: "Invite someone who has never signed in", type: { Name: "Kari Dahl", Email: "kari@example.org" }, send: "Invite them" },
  { path: "/projects/pfas", as: "ingerid", form: "Go back to an earlier stage", type: { "Why does the project go back?": "The data changed." }, send: "Go back to Research" },
  { path: "/projects/pfas/deliverables", as: "tomas", form: "Add a sign-off", open: "Add a sign-off", pick: { Deliverable: "Dataset / data product" }, type: { Name: "legal", Role: "lawyers" }, send: "Add the sign-off" },
  { path: "/projects/p1/milestones", form: "WL-MILE-2 — Publication", type: { "Deliverable id": "WL-DEL-1" }, send: "Add reference" },
]

async function fill(user: UserEvent, f: Form) {
  if (f.as) actAs(f.as)
  const { queryClient } = await renderApp(f.path)
  if (f.open) await user.click((await screen.findAllByText(f.open, { selector: "summary, button" }))[0])
  const form = within(await screen.findByRole(/^\w+-MILE/.test(f.form) ? "region" : "form", { name: f.form }))
  for (const [label, option] of Object.entries(f.pick ?? {})) {
    await user.click(form.getByLabelText(label))
    await user.click(screen.getByRole("option", { name: option }))
  }
  if (f.choose) await user.click(form.getByLabelText(new RegExp(`^${f.choose}`)))
  for (const [label, text] of Object.entries(f.type)) await user.type(form.getByLabelText(label), text)
  return { form, queryClient }
}

describe("a form that is sent by two quick clicks", () => {
  it.each(forms)("$path: $form, $send", async (f) => {
    const user = userEvent.setup()
    const { form, queryClient } = await fill(user, f)
    const sent: string[] = []
    server.events.on("request:start", ({ request }) => {
      if (request.method !== "GET") sent.push(`${request.method} ${new URL(request.url).pathname}`)
    })
    const button = form.getByRole("button", { name: f.send })
    fireEvent.click(button)
    fireEvent.click(button)
    await waitFor(() => expect(sent).not.toEqual([]))
    await waitFor(() => expect(queryClient.isMutating() + queryClient.isFetching()).toBe(0))
    expect(sent).toHaveLength(1)
  })
})

async function readAgain(queryClient: QueryClient) {
  await waitFor(() => expect(queryClient.isFetching()).toBe(0))
  await act(() => queryClient.refetchQueries({ type: "active" }))
  // The page has been told
  await act(async () => {})
}

/** From now on every read fails, until the handlers are reset */
const breakReads = () => server.use(http.get("/api/v1/*", () => HttpResponse.json({ error: "the server is restarting" }, { status: 500 })))

const failing = (queryClient: QueryClient) => queryClient.getQueryCache().findAll({ type: "active" }).filter((q) => q.state.status === "error").length

describe("a page that is read again, first without success", () => {
  const written: Form[] = [
    ...forms.filter((f) => Object.keys(f.type).length),
    { path: "/ideas/idea_000000000005/intake", as: "ingerid", form: "Change the project plan", open: "Change the plan", type: { "Project name": " in the Alps" }, send: "" },
    { path: "/ideas/idea_000000000005/intake", as: "ingerid", form: "Add a source", open: "Add source", type: { Title: "Glacier atlas" }, send: "" },
    { path: "/projects/pfas", as: "tomas", form: "New version of Dataset / data product", open: "Submit a new version", type: { "What changed?": "Two wells more." }, send: "" },
  ]
  it.each(written)("$path keeps what is typed in: $form", async (f) => {
    const { form, queryClient } = await fill(userEvent.setup(), f)
    const boxes = Object.entries(f.type).map(([label, text]) => ({ box: form.getByLabelText(label), text }))
    // The task list and the summary beside the project's path are not part of it
    const missing = () => screen.queryAllByText(/(Couldn't load|could not be read)(?! (the project summary|tasks)\.)/).map((e) => e.textContent)
    const keeps = () => {
      for (const { box, text } of boxes) {
        expect(box).toBeInTheDocument()
        expect((box as HTMLInputElement).value).toContain(text)
      }
      expect(missing()).toEqual(before)
    }
    await waitFor(() => expect(queryClient.isFetching()).toBe(0))
    // The mocks know no cockpit for the example project
    const before = missing()
    const failed = failing(queryClient)
    expect(failed).toBeLessThanOrEqual(1)
    breakReads()
    await readAgain(queryClient)
    expect(failing(queryClient)).toBeGreaterThan(failed)
    keeps()
    server.resetHandlers()
    await readAgain(queryClient)
    expect(failing(queryClient)).toBe(failed)
    keeps()
  })

  it("/intake keeps its groups and the question that is open", async () => {
    const { queryClient } = await renderApp("/intake")
    await userEvent.click((await screen.findAllByRole("button", { name: "Adopt" }))[0])
    const question = screen.getByRole("group", { name: "Adopt it and take it through Selection" })
    await waitFor(() => expect(queryClient.isFetching()).toBe(0))
    breakReads()
    await readAgain(queryClient)
    expect(question).toBeInTheDocument()
    expect(screen.queryByText(/Couldn't load/)).not.toBeInTheDocument()
    server.resetHandlers()
    await readAgain(queryClient)
    expect(question).toBeInTheDocument()
  })
})
