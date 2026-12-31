import { screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { HttpResponse, http } from "msw"
import { expect, it } from "vitest"
import { decisions } from "@/mocks/pages/decisions"
import { server } from "@/mocks/node"
import { renderApp } from "@/test/render"

const url = "/projects/p1/decisions"
// A question's options are a list of their own, inside its row
const list = async (name: string) => [...(await screen.findByRole("list", { name })).children] as HTMLElement[]
const answerOf = (key: string) => decisions.rows.find((d) => d.key === key)?.answer

/** Opens the page and the form of one of a task's open questions, by its key */
async function open(task: string, key: string) {
  const user = userEvent.setup()
  await renderApp(url)
  const row = within(await screen.findByRole("list", { name: `Questions of ${task}` })).getByText(key, { selector: ".font-mono" }).closest("li")!
  await user.click(within(row).getByRole("button", { name: "Answer" }))
  return { user, row: within(row) }
}

it("lists open questions under their task, first, then what was answered", async () => {
  await renderApp(url)
  const [date, cities, print] = await list("Questions of WL-1")
  expect(screen.getAllByRole("heading", { level: 2 }).map((h) => h.textContent)).toEqual(["Open5", "Answered2", "Never answered"])
  const task = screen.getByRole("heading", { name: "WL-1 Choose the launch date" }).parentElement!
  expect(within(task).getByRole("link", { name: "WL-1" })).toHaveAttribute("href", "/tasks/WL-1")
  expect(task).toHaveTextContent("Who decides Stig Bakken")
  expect(task).toHaveTextContent("Holds up WL-2")
  expect(date).toHaveTextContent("Which week suits WL-2?")
  expect(within(date).getByRole("link", { name: "WL-2" })).toHaveAttribute("href", "/tasks/WL-2")
  expect(date).toHaveTextContent("Week 40: after the talk")
  expect(cities).toHaveTextContent("Choose 1 to 2.")
  expect(print).toHaveTextContent("Group print")
  expect(screen.getByRole("heading", { name: "WL-3 Choose the units" }).parentElement).toHaveTextContent("Who decides whoever in the crew answers first")

  const [colour, sure] = await list("Answered")
  expect(colour).toHaveTextContent("WL-5/colour")
  expect(within(colour).getByRole("link", { name: "Pick a colour" })).toHaveAttribute("href", "/tasks/WL-5")
  expect(colour).toHaveTextContent("Answer Blue")
  expect(colour).toHaveTextContent("Reason It reads better in print.")
  expect(colour).toHaveTextContent("Not chosen Green")
  expect(colour).toHaveTextContent("Decided by Ada Lovelace")
  expect(sure).toHaveTextContent("Answer Not sure")
  expect(within(colour).queryByRole("button")).toBeNull()
})

it("keeps the act on a question the viewer may not answer, disabled, with the reason", async () => {
  await renderApp(url)
  const [headline] = await list("Questions of WL-4")
  const button = within(headline).getByRole("button", { name: "Answer" })
  expect(button).toBeDisabled()
  expect(button).toHaveAccessibleDescription("WL-4 is assigned to Ada Lovelace, who decides.")
})

it("asks for a choice and its reason, sends both, and moves the question", async () => {
  const { user, row } = await open("WL-1", "date")
  await user.click(row.getByRole("button", { name: "Record answer" }))
  expect(row.getByRole("alert")).toHaveTextContent("Choose an option.")
  await user.click(row.getByRole("radio", { name: "Week 40: after the talk" }))
  await user.click(row.getByRole("button", { name: "Record answer" }))
  expect(row.getByRole("alert")).toHaveTextContent("Give a reason.")
  await user.type(row.getByLabelText("Reason"), "The hall is free")
  await user.click(row.getByRole("button", { name: "Record answer" }))
  await waitFor(async () => expect(await list("Answered")).toHaveLength(3))
  expect(answerOf("date")).toEqual({ picked: ["Week 40"], notes: "The hall is free" })
  // Focus stays in the lists, not at the top of the document
  await waitFor(() => expect(screen.getByRole("list", { name: "Answered" }).closest("[tabindex]")).toHaveFocus())
})

it("takes as many options as the question allows", async () => {
  const { user, row } = await open("WL-1", "cities")
  for (const city of ["Oslo", "Bergen", "Basel"]) await user.click(row.getByRole("checkbox", { name: city }))
  await user.click(row.getByRole("button", { name: "Record answer" }))
  expect(row.getByRole("alert")).toHaveTextContent("Choose 1 to 2.")
  expect(answerOf("cities")).toBeUndefined()
  await user.click(row.getByRole("checkbox", { name: "Oslo" }))
  await user.click(row.getByRole("button", { name: "Record answer" }))
  await waitFor(() => expect(answerOf("cities")).toEqual({ picked: ["Bergen", "Basel"] }))
})

it("answers a yes-or-no question, and Escape closes the form", async () => {
  const { user, row } = await open("WL-1", "print")
  expect(row.getByRole("radio", { name: "Yes" })).toHaveFocus()
  await user.keyboard("{Escape}")
  expect(row.getByRole("button", { name: "Answer" })).toHaveFocus()
  await user.click(row.getByRole("button", { name: "Answer" }))
  await user.click(row.getByRole("radio", { name: "Not sure" }))
  await user.click(row.getByRole("button", { name: "Record answer" }))
  await waitFor(() => expect(answerOf("print")).toEqual({ value: "unsure" }))
})

it("says beside a question to accept a plan that an answer does not accept it, with the way to the plan", async () => {
  const question = decisions.rows.find((d) => d.key === "unit")!
  question.accepts = { text: "WL-PLAN-7", url: "/projects/p1/plan/7" }
  await renderApp(url)
  const [unit] = await list("Questions of WL-3")
  expect(unit).toHaveTextContent("An answer here does not accept the plan. Accept it on the page of WL-PLAN-7.")
  expect(within(unit).getByRole("link", { name: "WL-PLAN-7" })).toHaveAttribute("href", "/projects/p1/plan/7")
  expect(screen.getAllByText(/does not accept the plan/)).toHaveLength(1)
})

it("takes an option or words of the viewer's own, and says what else an answer does", async () => {
  const { user, row } = await open("WL-3", "unit")
  expect(row.getByText(/WL-3 is then assigned to you\. This is the last question, so it also closes WL-3\./)).toBeInTheDocument()
  await user.click(row.getByRole("radio", { name: "Grams" }))
  await user.click(row.getByRole("radio", { name: "Something else" }))
  await user.type(row.getByLabelText("Your answer"), "Both, side by side")
  await user.click(row.getByRole("button", { name: "Record answer" }))
  await waitFor(() => expect(answerOf("unit")).toEqual({ freetext: "Both, side by side" }))
})

it("shows a refusal beside the form and keeps what was written", async () => {
  server.use(http.post("/api/v1/tasks/:id/decisions/:key/decide", () => HttpResponse.json({ error: "task WL-1 is blocked" }, { status: 422 })))
  const { user, row } = await open("WL-1", "print")
  await user.click(row.getByRole("radio", { name: "Yes" }))
  await user.click(row.getByRole("button", { name: "Record answer" }))
  expect(await row.findByText("Task WL-1 is blocked.")).toBeInTheDocument()
  expect(row.getByRole("radio", { name: "Yes" })).toBeChecked()
})

it("does not record an answer to a question that was reworded since, and keeps the choice", async () => {
  const { user, row } = await open("WL-1", "date")
  await user.click(row.getByRole("radio", { name: "Week 40: after the talk" }))
  await user.type(row.getByLabelText("Reason"), "The hall is free")
  const question = decisions.rows.find((d) => d.key === "date")!
  question.options = [{ label: "Week 40", description: "before the talk" }, { label: "Week 42" }]
  await user.click(row.getByRole("button", { name: "Record answer" }))
  expect(await row.findByRole("alert")).toHaveTextContent("Nothing was recorded, because someone changed the question after you read it. The page now has the newest version.")
  expect(answerOf("date")).toBeUndefined()
  expect(row.getByRole("radio", { name: "Week 40: before the talk" })).toBeChecked()
  expect(row.getByRole("radio", { name: "Week 42" })).toBeInTheDocument()
  await user.click(row.getByRole("button", { name: "Record answer" }))
  await waitFor(() => expect(answerOf("date")).toEqual({ picked: ["Week 40"], notes: "The hall is free" }))
})

it("draws the background only once it is opened", async () => {
  const user = userEvent.setup()
  await renderApp(url)
  const [date] = await list("Questions of WL-1")
  expect(within(date).queryByText("Two talks clash.")).toBeNull()
  await user.click(within(date).getByText("Background"))
  expect(await within(date).findByText("Two talks clash.")).toBeInTheDocument()
})

it("says so in a project without questions, and when all are answered", async () => {
  decisions.rows = decisions.rows.filter((d) => d.status === "answered")
  const { unmount } = await renderApp(url)
  expect(await screen.findByText("Every question is answered.")).toBeInTheDocument()
  unmount()
  await renderApp("/projects/p2/decisions")
  expect(await screen.findByText("No task in this project asks for a decision.")).toBeInTheDocument()
})
