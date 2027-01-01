import { fireEvent, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { HttpResponse, http } from "msw"
import { afterEach, beforeEach, expect, test } from "vitest"
import { db } from "@/mocks/db"
import { server } from "@/mocks/node"
import { renderApp } from "@/test/render"

const user = userEvent.setup()
const TYPED = "WL-DEL-1"

beforeEach(() => {
  db.rules.push({ id: 7, ref: "WL-REQ-7", project: "p1", heading: "Seven", kind: "requirement", status: "draft", version: 1, body: "rule text\n", arranged_in: [{ doc: 2 }] })
  db.threads.push({ id: 1, anchor: { rule: 7, version: 1 }, intent: "note", status: "open", author: "ada", messages: [{ id: 1, author: "ada", body: "a remark" }] })
})
afterEach(() => {
  server.events.removeAllListeners()
  localStorage.clear()
})

interface Case {
  form: string
  path: string
  /** Opens the form and fills in what is not its text box */
  open?: () => Promise<void>
  /** The text box, for a form that has one */
  box?: string
  button: string
  /** What the page says when the server refuses */
  says: RegExp
}

const inRow = async (row: string, button: string) => user.click(within((await screen.findByText(row)).closest("li")!).getByRole("button", { name: button }))

const forms: Case[] = [
  { form: "a reply", path: "/projects/p1/rule/7", box: "Reply", button: "Reply", says: /Couldn't reply/ },
  { form: "closing a comment", path: "/projects/p1/rule/7", button: "Resolve", says: /Couldn't resolve/ },
  { form: "a new task", path: "/projects/p1/tasks", box: "New task title", button: "Add task", says: /Couldn't create the task/ },
  {
    form: "a new document",
    path: "/projects/p1/documents?tab=files",
    open: async () => {
      await user.click(await screen.findByRole("combobox", { name: "Category" }))
      await user.click(await screen.findByRole("option", { name: "Sources" }))
    },
    box: "New document name",
    button: "Add document",
    says: /Couldn't create the document/,
  },
  { form: "a deliverable a milestone depends on", path: "/projects/p1/milestones", box: "Add a deliverable it depends on", button: "Add", says: /out of order/i },
  { form: "a deliverable", path: "/projects/p1/deliverables/new", box: "Name", button: "Declare deliverable", says: /out of order/i },
  { form: "an idea", path: "/ideas/new", box: "Title", button: "Submit", says: /out of order/i },
  { form: "an impact note", path: "/approvals/5", box: "What does the upstream change mean here?", button: "Save note", says: /Out of order\./ },
  { form: "the reason for changes", path: "/reviews", open: () => inRow("Launch plan", "Request changes"), box: "What has to change?", button: "Request changes", says: /Out of order\./ },
  { form: "the answer to a question", path: "/projects/p1/decisions", open: () => inRow("Which unit leads?", "Answer").then(() => user.click(screen.getByRole("radio", { name: "Something else" }))), box: "Your answer", button: "Record answer", says: /Out of order\./ },
  { form: "a source of an idea", path: "/ideas/idea_000000000002/intake", open: async () => user.click(await screen.findByRole("button", { name: "Add source" })), box: "Title", button: "Add the source", says: /Out of order\. Nothing was recorded\./ },
  { form: "a decision about an idea", path: "/ideas/idea_000000000002/intake", open: async () => user.click(await screen.findByRole("radio", { name: /^Not now/ })), button: "Record the answer", says: /Out of order\. Nothing was recorded\./ },
]

test.each(forms)("$form: two clicks send it once, and a refusal keeps the text and says so", async ({ path, open, box, button, says }) => {
  let sent = 0
  let answer = () => {}
  const answered = new Promise<void>((resolve) => (answer = resolve))
  const { queryClient } = await renderApp(path)
  await open?.()
  const text = () => screen.getAllByRole("textbox", { name: box })[0]
  if (box) {
    await screen.findAllByRole("textbox", { name: box })
    await user.clear(text())
    await user.type(text(), TYPED)
  }
  server.events.on("request:start", ({ request }) => void (sent += request.method === "GET" ? 0 : 1))
  const refuse = async () => {
    await answered
    return HttpResponse.json({ error: "out of order" }, { status: 400 })
  }
  server.use(http.post("/api/v1/*", refuse), http.patch("/api/v1/*", refuse))
  const act = box ? within(text().closest("form")!).getByRole("button", { name: button }) : await screen.findByRole("button", { name: button })
  fireEvent.click(act)
  fireEvent.click(act)
  answer()
  expect(await screen.findByText(says)).toBeInTheDocument()
  // With the server's reason
  expect(screen.getAllByText(/out of order\.?/i)[0]).toBeInTheDocument()
  // The write is over once the page has read its data again
  await waitFor(() => expect(queryClient.isMutating() + queryClient.isFetching()).toBe(0))
  expect(sent).toBe(1)
  if (box) expect(text()).toHaveValue(TYPED)
})
