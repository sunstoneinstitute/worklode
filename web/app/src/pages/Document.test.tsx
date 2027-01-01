import { act, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { http, HttpResponse } from "msw"
import { beforeAll, describe, expect, test, vi } from "vitest"
import { charToPos } from "@/editor/threads"
import { shaOf } from "@/mocks/as-read"
import { db } from "@/mocks/db"
import { server } from "@/mocks/node"
import { cut, docPages, openCandidate, openDrafts } from "@/mocks/pages/document"
import { answered, expectNoNotice, findNotice, look, onOurClock } from "@/test/notice"
import { renderApp } from "@/test/render"

const SPEC = "/projects/p1/spec/4"
const PLAN = "/projects/p1/plan/7"
const title = (name: string) => screen.findByRole("heading", { level: 1, name })
const part = (name: string) => screen.findByRole("region", { name })

// ProseMirror measures text, which jsdom does not lay out
beforeAll(() => {
  for (const proto of [Range.prototype, Text.prototype]) {
    Object.assign(proto, { getClientRects: () => [], getBoundingClientRect: () => new DOMRect() })
  }
  Object.assign(document, { elementFromPoint: () => null, elementsFromPoint: () => [] })
})

async function confirm(button: string, act: string) {
  await userEvent.click(await screen.findByRole("button", { name: button }))
  await userEvent.click(within(screen.getByRole("group", { name: act })).getByRole("button", { name: "Confirm" }))
}

test("an accepted spec shows its facts, its relations and its versions", async () => {
  await renderApp(SPEC)
  const header = within((await title("Icon set")).closest("header")!)
  for (const chip of ["accepted", "WL-SPEC-4", "version 2"]) expect(header.getByText(chip)).toBeInTheDocument()
  const fact = (label: string) => header.getByText(label).parentElement
  expect(fact("Created")).toHaveTextContent("by bob")
  expect(fact("Owner")).toHaveTextContent("ada")
  expect(fact("Issued")).toHaveTextContent("2026-10-02")
  expect(header.getByRole("link", { name: "WL-1" })).toHaveAttribute("href", "/tasks/WL-1")
  expect(screen.queryByRole("link", { name: "Edit" })).not.toBeInTheDocument()
  expect(document.title).toBe("WL-SPEC-4 Icon set · Worklode")

  expect(await part("Review")).toHaveTextContent("No reviewers assigned. No approvals open.")
  // Home and the Overview link here (WL-REQ-1998)
  expect(await part("Review")).toHaveAttribute("id", "review")

  await userEvent.click(screen.getByText("Table of contents"))
  const contents = within(screen.getByText("Table of contents").closest("details")!).getAllByRole("row")
  expect(contents[2]).toHaveTextContent("2 One font#sec-2version 2published")
  expect(contents[3]).toHaveTextContent("2.1 Sizes#sec-2.1version 2draft")
  expect(within(contents[2]).getByRole("link")).toHaveAttribute("href", "#sec-2")

  const notes = await part("Notes")
  expect(within(notes).getByRole("link", { name: "#sec-1" })).toHaveAttribute("href", "#sec-1")
  expect(within(notes).getByRole("link", { name: "WL-2" })).toHaveAttribute("href", "/tasks/WL-2")
  expect(notes).toHaveTextContent("Stig Bakken")
  expect(notes).toHaveTextContent("Say why.")

  await userEvent.click(screen.getByText("Relations"))
  const out = within(await part("Out of this document")).getAllByRole("listitem")
  expect(out[0]).toHaveTextContent("#sec-1requiresWL-SPEC-3#sec-2 Launch plan")
  expect(out[1]).toHaveTextContent("referencesthe brand book")
  expect(within(out[1]).queryByRole("link")).not.toBeInTheDocument()
  expect(within(await part("Into this document")).getByRole("link", { name: "WL-PLAN-5 Launch rollout" })).toHaveAttribute("href", "/projects/p1/plan/5")

  await userEvent.click(screen.getByText("Versions"))
  expect(screen.getByRole("link", { name: "Icons" })).toHaveAttribute("href", `${SPEC}/1`)
  const rows = within(screen.getByText("Versions").closest("details")!).getAllByRole("row")
  expect(rows[1]).toHaveTextContent(/yes$/)
  expect(rows[2]).not.toHaveTextContent("yes")
  expect(within(rows[2]).getByRole("link", { name: "1 to 2: what changed" })).toHaveAttribute("href", `${SPEC}/2?from=1`)
})

test("each section shows its rule, the amendments in force and what is still a draft", async () => {
  await renderApp(SPEC)
  const section = (await screen.findByRole("heading", { name: "2. One font" })).parentElement!
  expect(section).toHaveAttribute("id", "rule-11")
  expect(within(section).getByRole("link", { name: "WL-RULE-11" })).toHaveAttribute("href", "/projects/p1/rule/11")
  expect(within(section).getByRole("link", { name: "Edit WL-RULE-11" })).toHaveAttribute("href", "/projects/p1/rule/11/edit")
  expect(section).toHaveTextContent("invariant")
  expect(section).toHaveTextContent("Version 3 of WL-RULE-11 is a draft and is not shown here.")
  expect(section).toHaveTextContent("WL-REQ-13 will amend this section once it is accepted.")
  const amendment = within(section).getByRole("group", { name: "Amended by WL-REQ-10" })
  expect(amendment).toHaveTextContent("Amended by WL-REQ-10 (WL-SPEC-3#sec-4)")
  expect(amendment).toHaveTextContent("Print is differentA printed page may use drawings.")
  expect(screen.getByRole("heading", { name: "2.1 Sizes" })).toHaveAttribute("id", "sec-2.1")
})

test("a section that shows a user story names its kind in words", async () => {
  docPages[0].text!.sections![2].rule = { ref: "WL-US-14", path: "/projects/p1/rule/14", kind: "userstory", status: "accepted" }
  await renderApp(SPEC)
  const link = await screen.findByRole("link", { name: "WL-US-14" })
  expect(link).toHaveAttribute("href", "/projects/p1/rule/14")
  expect(link.parentElement).toHaveTextContent("user story")
})

test("the stored source leaves the amendments out and has its own address", async () => {
  const { router } = await renderApp(SPEC)
  const which = within(await screen.findByRole("navigation", { name: "Which text" }))
  expect(which.getByText("With amendments")).toHaveAttribute("aria-current", "true")
  await userEvent.click(which.getByRole("link", { name: "Stored source" }))
  await waitFor(() => expect(screen.queryByRole("group", { name: /Amended by/ })).not.toBeInTheDocument())
  expect(router.state.location.href).toBe(`${SPEC}?body=source`)
  // The current view stays a link, so the focus stays on it
  expect(which.getByRole("link", { name: "Stored source" })).toHaveAttribute("aria-current", "true")
  expect(which.getByRole("link", { name: "Stored source" })).toHaveFocus()
  expect(which.getByText("With amendments")).not.toHaveAttribute("aria-current")
  expect(await screen.findByText(/Every page draws its icons/)).toBeInTheDocument()
})

test("amendments that cannot be read are said so", async () => {
  Object.assign(docPages[0].text!, { folded: false, fold_failed: true })
  await renderApp(SPEC)
  expect(await screen.findByText("The amendments could not be read, so this is the stored text without them.")).toBeInTheDocument()
})

test("a link to a section or to a rule lands on it, also in a long document", async () => {
  const landed: string[] = []
  const spy = vi.spyOn(Element.prototype, "scrollIntoView").mockImplementation(function (this: Element) {
    landed.push(this.id)
  })
  const body = Array.from({ length: 20 }, (_, i) => `## ${i + 1}. Part {#sec-${i + 1}}\n\nText ${i + 1}.\n`).join("\n")
  docPages[0].text = { folded: true, sections: cut(body).map((s, i) => ({ ...s, rule: { ref: `WL-REQ-${100 + i}`, path: `/projects/p1/rule/${100 + i}` } })) }
  docPages[0].contents = [{ rule: "WL-REQ-119", anchor: "sec-20" }]
  const { router } = await renderApp(`${SPEC}#sec-18`)
  expect(await screen.findByText("Text 20.")).toBeInTheDocument()
  expect(new Set(landed)).toEqual(new Set(["sec-18"]))
  await act(() => router.navigate({ to: ".", hash: "rule-119" } as never))
  await waitFor(() => expect(landed.at(-1)).toBe("rule-119"))
  expect(screen.queryByText(/does not arrange/)).not.toBeInTheDocument()
  spy.mockRestore()
})

test("a link to a rule the document does not arrange says where it is", async () => {
  vi.spyOn(window, "scrollTo").mockImplementation(() => {})
  await renderApp(`${SPEC}#rule-99`)
  expect(await screen.findByText(/This document does not arrange rule 99/)).toHaveTextContent("See WL-RULE-99.")
  expect(screen.getByRole("link", { name: "WL-RULE-99" })).toHaveAttribute("href", "/WL-RULE-99")
})

test("a spec with an open candidate opens on what it changes", async () => {
  openCandidate()
  const { router } = await renderApp(SPEC)
  const body = await part("Body")
  await waitFor(() => expect(body.querySelector("ins.bn-inserted")).toHaveTextContent("32"))
  expect(body).toHaveTextContent("This shows what the candidate, version 3, changes in version 2, the last accepted one.")
  expect(body).toHaveTextContent("1 of 3 sections changed.")
  expect(within(within(body).getByRole("list", { name: "Changed sections" })).getByRole("link", { name: "2.1 Sizes (WL-REQ-12)" })).toHaveAttribute("href", "#sec-2.1")
  expect(screen.getByRole("region", { name: "Comments" })).toHaveTextContent("To comment on the text, show it without the changes.")
  const which = within(screen.getByRole("navigation", { name: "Which text" }))
  expect(which.getByText("Changes")).toHaveAttribute("aria-current", "true")
  await userEvent.click(which.getByRole("link", { name: "With amendments" }))
  expect(await screen.findByRole("group", { name: "Amended by WL-REQ-10" })).toBeInTheDocument()
  expect(body.querySelector("ins")).toBeNull()
  expect(router.state.location.href).toBe(`${SPEC}?body=text`)
  await userEvent.click(which.getByRole("link", { name: "Changes" }))
  await waitFor(() => expect(body.querySelector("ins")).not.toBeNull())
  expect(router.state.location.href).toBe(SPEC)
})

test("a server can open a spec on the accepted text, one link away from the candidate", async () => {
  openCandidate({ onRequest: true })
  const { router } = await renderApp(SPEC)
  expect(await screen.findByRole("group", { name: "Amended by WL-REQ-10" })).toBeInTheDocument()
  const body = await part("Body")
  expect(body.querySelector("ins")).toBeNull()
  expect(await screen.findByText("A candidate revision is open")).toBeInTheDocument()
  const which = within(screen.getByRole("navigation", { name: "Which text" }))
  expect(which.getByText("With amendments")).toHaveAttribute("aria-current", "true")
  await userEvent.click(which.getByRole("link", { name: "Candidate" }))
  await waitFor(() => expect(body.querySelector("ins.bn-inserted")).toHaveTextContent("32"))
  expect(body).toHaveTextContent("This shows what the candidate, version 3, changes in version 2, the last accepted one.")
  expect(router.state.location.href).toBe(`${SPEC}?view=revision`)
  await userEvent.click(which.getByRole("link", { name: "With amendments" }))
  expect(await screen.findByRole("group", { name: "Amended by WL-REQ-10" })).toBeInTheDocument()
  expect(router.state.location.href).toBe(SPEC)
})

test("a version nobody accepted is compared with the last accepted one", async () => {
  Object.assign(docPages[0], { status: "draft", compare: { from: 1, to: 2 } })
  await renderApp(SPEC)
  const body = await part("Body")
  await waitFor(() => expect(body.querySelector("del.bn-deleted")).toHaveTextContent("Three"))
  expect(body).toHaveTextContent("This shows what version 2 changes in version 1, the last accepted one.")
})

test("a link to a rule lands on it among the changes, where it can be edited", async () => {
  openCandidate()
  const landed: string[] = []
  vi.spyOn(Element.prototype, "scrollIntoView").mockImplementation(function (this: Element) {
    landed.push(this.id)
  })
  await renderApp(`${SPEC}#rule-11`)
  await waitFor(() => expect(landed.at(-1)).toBe("rule-11"))
  const heading = within(document.getElementById("rule-11")!)
  expect(heading.getByRole("heading", { name: "2. One font (WL-RULE-11)" })).toHaveAttribute("id", "sec-2")
  expect(heading.getByRole("link", { name: "Edit WL-RULE-11" })).toHaveAttribute("href", "/projects/p1/rule/11/edit")
  expect(screen.queryByText(/does not arrange/)).not.toBeInTheDocument()
  vi.restoreAllMocks()
})

const which = async () => within(await screen.findByRole("navigation", { name: "Which text" }))
const section = (id: string) => document.getElementById(id)!

test("someone who wrote a draft opens on the drafts, each marked and named", async () => {
  openDrafts({ view: "drafts" })
  const { router } = await renderApp(SPEC)
  expect(await screen.findByText(/Every page must draw/)).toBeInTheDocument()
  expect((await which()).getByText("Drafts")).toHaveAttribute("aria-current", "true")
  expect(screen.getByRole("heading", { name: "2. One font draft v3" })).toHaveAttribute("id", "sec-2")
  const drafted = within(section("rule-11"))
  expect(await drafted.findByRole("link", { name: "Draft v3 of WL-RULE-11, written by Bob and Ada Lovelace" })).toHaveAttribute("href", "/projects/p1/rule/11")
  expect(section("rule-11")).toHaveTextContent("draft by Bob and Ada Lovelace")
  expect(section("rule-11")).not.toHaveTextContent("is not shown here")
  expect(within(section("sec-1").parentElement!).queryByRole("link", { name: /^Draft/ })).not.toBeInTheDocument()
  expect(await part("Comments")).toHaveTextContent("To comment on the text, show it without the drafts.")

  await userEvent.click((await which()).getByRole("link", { name: "Changes" }))
  const body = await part("Body")
  await waitFor(() => expect(body.querySelector("ins.bn-inserted")).toHaveTextContent("must draw"))
  expect(router.state.location.href).toBe(`${SPEC}?view=changes`)
  expect(body).toHaveTextContent("This shows what the drafts change in the published text.")
  expect(body).toHaveTextContent("2 of 3 sections changed.")
  expect(within(section("rule-12")).getByRole("link", { name: "Edit WL-REQ-12" })).toHaveAttribute("href", "/projects/p1/rule/12/edit")
  expect(screen.queryByRole("button", { name: /^Accept/ })).not.toBeInTheDocument()

  await userEvent.click((await which()).getByRole("link", { name: "Published" }))
  expect(await screen.findByText(/Every page draws/)).toBeInTheDocument()
  expect(router.state.location.href).toBe(`${SPEC}?view=published`)
  expect(section("rule-11")).toHaveTextContent("Version 3 of WL-RULE-11 is a draft by Bob and Ada Lovelace and is not shown here.")
  await userEvent.click((await which()).getByRole("link", { name: "Drafts" }))
  await userEvent.click((await which()).getByRole("link", { name: "Published" }))
  expect(await screen.findByText(/Every page draws/)).toBeInTheDocument()
})

test("anyone else opens on the published text, told of the drafts", async () => {
  openDrafts()
  const { router } = await renderApp(SPEC)
  const notice = within(await screen.findByRole("group", { name: "Draft changes" }))
  expect(notice.getByText("2 rules in this spec have draft changes")).toBeInTheDocument()
  expect(notice.getAllByRole("link").map((link) => [link.textContent, link.getAttribute("href")])).toEqual([["2 One font", "#rule-11"], ["2.1 Sizes", "#rule-12"]])
  expect(await screen.findByText(/Every page draws/)).toBeInTheDocument()
  expect(screen.queryByRole("button", { name: /^Accept/ })).not.toBeInTheDocument()
  await userEvent.click(notice.getByRole("button", { name: "Show the drafts" }))
  expect(await screen.findByText(/Every page must draw/)).toBeInTheDocument()
  expect(router.state.location.href).toBe(`${SPEC}?view=drafts`)
  expect(screen.queryByRole("group", { name: "Draft changes" })).not.toBeInTheDocument()
})

test.each(["?view=drafts", "?view=changes", "?view=revision", "?view=nonsense"])("a spec with no drafts shows its text at %s", async (search) => {
  await renderApp(SPEC + search)
  expect(await screen.findByText(/Every page draws/)).toBeInTheDocument()
  expect((await which()).queryByText("Drafts")).not.toBeInTheDocument()
  expect(screen.queryByRole("group", { name: "Draft changes" })).not.toBeInTheDocument()
})

test("a candidate revision and drafts of rules are two different views", async () => {
  openCandidate()
  openDrafts()
  await renderApp(SPEC)
  const body = await part("Body")
  await waitFor(() => expect(body.querySelector("ins.bn-inserted")).toHaveTextContent("32"))
  expect(body).not.toHaveTextContent("must draw")
  expect((await which()).getByText("Candidate")).toHaveAttribute("aria-current", "true")
  expect(within(body).getByRole("group", { name: "Draft changes" })).toBeInTheDocument()
  await userEvent.click((await which()).getByRole("link", { name: "Changes" }))
  await waitFor(() => expect([...body.querySelectorAll("ins.bn-inserted")].map((el) => el.textContent)).toEqual([expect.stringContaining("must draw"), expect.stringContaining("28")]))
  await userEvent.click((await which()).getByRole("link", { name: "Published" }))
  expect(await screen.findByText(/Every page draws/)).toBeInTheDocument()
  expect(section("rule-11")).toHaveTextContent("Version 3 of WL-RULE-11 is a draft")
})

test("the owner of every draft accepts them all at once", async () => {
  openDrafts({ view: "drafts", owns: ["WL-RULE-11", "WL-REQ-12"] })
  const sent: unknown[] = []
  server.events.on("request:start", async ({ request }) => {
    if (request.url.endsWith("/docs/2/rules/accept")) sent.push(await request.clone().json())
  })
  await renderApp(SPEC)
  await confirm("Accept 2 drafts", "Accept 2 drafts of rules in WL-SPEC-4")
  const done = await screen.findByText("Accepted 2 drafts. WL-SPEC-4 is now version 3.")
  server.events.removeAllListeners()
  expect(sent).toEqual([{ rules: [{ rule: "WL-RULE-11", version: 3, sha256: "a1" }, { rule: "WL-REQ-12", version: 2, sha256: "b1" }] }])
  await waitFor(() => expect(done).toHaveFocus())
  expect(screen.getByText("version 3")).toBeInTheDocument()
  expect((await which()).queryByText("Drafts")).not.toBeInTheDocument()
})

test("the line about an accept takes the focus once, not again when the page is read again", async () => {
  openDrafts({ view: "drafts" })
  const { queryClient } = await renderApp(SPEC)
  await confirm("Accept 1 draft", "Accept 1 draft of rules in WL-SPEC-4")
  const line = await screen.findByText(/^Accepted 1 draft/)
  await waitFor(() => expect(line).toHaveFocus())
  const link = (await which()).getByRole("link", { name: "Changes" })
  link.focus()
  docPages[0].title = "Icon sets"
  await act(() => queryClient.refetchQueries({ queryKey: ["docs", "page"] }))
  await title("Icon sets")
  expect(line).toBeInTheDocument()
  expect(link).toHaveFocus()
})

test("a server that fails without a word may have accepted, and the page says so", async () => {
  server.use(http.post("/api/v1/docs/:id/accept", () => new HttpResponse(null, { status: 503, headers: { "Content-Length": "0" } })))
  await renderApp(PLAN)
  await confirm("Accept", "Accept WL-PLAN-7")
  expect(await screen.findByRole("alert")).toHaveTextContent("The server could not finish this (error 503), so it is not known whether it was recorded. The page has been read again, so look there before you try again.")
  expect(screen.getByRole("button", { name: "Accept" })).toBeEnabled()
})

test("the owner of some drafts accepts those and sees whose the others are", async () => {
  openDrafts({ view: "drafts" })
  await renderApp(SPEC)
  const others = within(await screen.findByRole("list", { name: "For others to accept" })).getAllByRole("listitem")
  expect(others.map((item) => item.textContent)).toEqual(["2.1 Sizes (owner stig)"])
  await confirm("Accept 1 draft", "Accept 1 draft of rules in WL-SPEC-4")
  expect(await screen.findByText("Accepted 1 draft. WL-SPEC-4 is now version 3.")).toBeInTheDocument()
  expect(screen.getByRole("button", { name: "Accept drafts" })).toHaveAttribute("aria-disabled", "true")
  // The message goes with the view it was about
  await userEvent.click((await which()).getByRole("link", { name: "Published" }))
  expect(await screen.findByText(/Every page draws/)).toBeInTheDocument()
  expect(screen.queryByText(/^Accepted 1 draft/)).not.toBeInTheDocument()
})

test("someone who owns none of the drafts reads why they cannot accept", async () => {
  openDrafts({ view: "drafts", owns: [] })
  await renderApp(SPEC)
  const button = await screen.findByRole("button", { name: "Accept drafts", description: "Only a rule's owner accepts its draft, and you own none of these rules." })
  expect(button).toHaveAttribute("aria-disabled", "true")
  expect(within(screen.getByRole("list", { name: "For others to accept" })).getAllByRole("listitem")).toHaveLength(2)
})

test("a draft someone changed since is not accepted, and the page names the rule", async () => {
  openDrafts({ view: "drafts", owns: ["WL-RULE-11", "WL-REQ-12"] })
  await renderApp(SPEC)
  await screen.findByRole("button", { name: "Accept 2 drafts" })
  Object.assign(docPages[0].drafts!.rules![1], { sha256: "b2" })
  await confirm("Accept 2 drafts", "Accept 2 drafts of rules in WL-SPEC-4")
  const alert = await screen.findByRole("alert")
  expect(alert).toHaveTextContent("Nothing was accepted, because someone changed this rule after the page showed you the text. The page now has the newest version.")
  expect(within(alert).getByRole("link", { name: "2.1 Sizes" })).toHaveAttribute("href", "#rule-12")
  await confirm("Accept 2 drafts", "Accept 2 drafts of rules in WL-SPEC-4")
  expect(await screen.findByText("Accepted 2 drafts. WL-SPEC-4 is now version 3.")).toBeInTheDocument()
  expect(screen.queryByRole("alert")).not.toBeInTheDocument()
})

test("the owner accepts the open candidate revision", async () => {
  openCandidate()
  await renderApp(SPEC)
  expect(await screen.findByText("A candidate revision is open")).toBeInTheDocument()
  await confirm("Accept revision", "Accept the candidate revision of WL-SPEC-4")
  await waitFor(() => expect(screen.queryByText("A candidate revision is open")).not.toBeInTheDocument())
  expect(screen.getByText("version 3")).toBeInTheDocument()
})

test("the owner accepts a draft plan and publishes its draft tasks", async () => {
  await renderApp(PLAN)
  expect(await screen.findByRole("link", { name: "Edit" })).toHaveAttribute("href", `${PLAN}/edit`)
  await confirm("Accept", "Accept WL-PLAN-7")
  await confirm("Publish 2 draft tasks", "Publish 2 draft tasks of WL-PLAN-7")
  await waitFor(() => expect(screen.queryByRole("button", { name: /Publish/ })).not.toBeInTheDocument())
  expect(screen.queryByRole("button", { name: "Accept" })).not.toBeInTheDocument()
})

/** What someone else does to the plan behind its open page */
function editPlan(was: string, now: string) {
  const plan = docPages[1]
  plan.body = plan.body!.replace(was, now)
  plan.text = JSON.parse(JSON.stringify(plan.text).replace(was, now))
}
const NEWEST = "The page now has the newest version."

test("a plan someone changed since is not accepted, and the page shows its new text", async () => {
  await renderApp(PLAN)
  expect(await screen.findByText("Cake, then speeches.")).toBeInTheDocument()
  editPlan("Cake, then speeches.", "Speeches, no cake.")
  await confirm("Accept", "Accept WL-PLAN-7")
  expect(await screen.findByRole("alert")).toHaveTextContent(`Nothing was accepted, because someone changed WL-PLAN-7 after you read it. ${NEWEST}`)
  expect(screen.getByText("Speeches, no cake.")).toBeInTheDocument()
  expect(docPages[1].status).toBe("draft")
  await confirm("Accept", "Accept WL-PLAN-7")
  await waitFor(() => expect(screen.queryByRole("button", { name: "Accept" })).not.toBeInTheDocument())
  expect(screen.queryByRole("alert")).not.toBeInTheDocument()
})

test("a candidate revision someone changed since does not land, and the page compares with the new one", async () => {
  openCandidate()
  await renderApp(SPEC)
  const body = await part("Body")
  await waitFor(() => expect(body.querySelector("ins.bn-inserted")).toHaveTextContent("32"))
  docPages[0].body = docPages[0].body!.replace("Every page draws", "Every page now draws")
  await confirm("Accept revision", "Accept the candidate revision of WL-SPEC-4")
  expect(await screen.findByRole("alert")).toHaveTextContent(`Nothing was accepted, because someone changed WL-SPEC-4 after you read it. ${NEWEST}`)
  await waitFor(() => expect(body).toHaveTextContent("Every page now draws"))
  await confirm("Accept revision", "Accept the candidate revision of WL-SPEC-4")
  await waitFor(() => expect(screen.queryByText("A candidate revision is open")).not.toBeInTheDocument())
})

/** Makes the spec a draft one, whose rules `owns` its viewer may accept */
function draftSpec(rules = docPages[0].drafts?.rules) {
  openDrafts()
  if (rules) docPages[0].drafts!.rules = rules
  Object.assign(docPages[0], { status: "draft", accept: { allowed: true } })
}

test("accepting a draft spec names the newer drafts it takes along and leads to them", async () => {
  draftSpec()
  const { router } = await renderApp(SPEC)
  const review = await part("Review")
  expect(review).toHaveTextContent("Accepting this spec also accepts the newer drafts of WL-RULE-11 and WL-REQ-12. Show the drafts")
  await userEvent.click(within(review).getByRole("link", { name: "Show the drafts" }))
  expect(await screen.findByText(/Every page must draw/)).toBeInTheDocument()
  expect(router.state.location.href).toBe(`${SPEC}?view=drafts#rule-11`)
  expect(within(review).queryByRole("link", { name: "Show the drafts" })).not.toBeInTheDocument()

  // Someone rewrites one of them behind the page
  Object.assign(docPages[0].drafts!.rules![1], { sha256: "b2" })
  await confirm("Accept", "Accept WL-SPEC-4 and the newer drafts of WL-RULE-11 and WL-REQ-12")
  expect(await screen.findByRole("alert")).toHaveTextContent(`Nothing was accepted, because someone changed WL-SPEC-4 after you read it. ${NEWEST}`)
  expect(docPages[0].status).toBe("draft")
  await confirm("Accept", "Accept WL-SPEC-4 and the newer drafts of WL-RULE-11 and WL-REQ-12")
  await waitFor(() => expect(within(review).queryByRole("button", { name: "Accept" })).not.toBeInTheDocument())
  expect(review).not.toHaveTextContent("also accepts")
})

test("a draft spec that takes more than five newer drafts along counts them", async () => {
  openDrafts()
  const [draft] = docPages[0].drafts!.rules!
  draftSpec([...Array(6).keys()].map((n) => ({ ...draft, rule: `WL-REQ-${20 + n}` })))
  await renderApp(SPEC)
  expect(await part("Review")).toHaveTextContent("Accepting this spec also accepts the newer drafts of 6 rules. Show the drafts")
  await confirm("Accept", "Accept WL-SPEC-4 and the newer drafts of 6 rules")
  await waitFor(() => expect(docPages[0].status).toBe("accepted"))
})

test("a candidate names the newer drafts it takes along, also of a rule the spec does not arrange yet", async () => {
  openDrafts()
  openCandidate()
  docPages[0].candidate!.accept = { allowed: true, drafts: ["WL-REQ-12", "WL-REQ-30"] }
  await renderApp(SPEC)
  const line = await screen.findByText(/^Accepting the revision also accepts/)
  expect(line).toHaveTextContent("Accepting the revision also accepts the newer drafts of WL-REQ-12 and WL-REQ-30. See WL-REQ-30. Show the drafts")
  expect(within(line).getByRole("link", { name: "Show the drafts" })).toHaveAttribute("href", `${SPEC}?view=drafts#rule-12`)
  expect(within(line).getByRole("link", { name: "WL-REQ-30" })).toHaveAttribute("href", "/rules/WL-REQ-30")
  await confirm("Accept revision", "Accept the candidate revision of WL-SPEC-4 and the newer drafts of WL-REQ-12 and WL-REQ-30")
  await waitFor(() => expect(screen.queryByText("A candidate revision is open")).not.toBeInTheDocument())
})

test("a refusal does not say the page has the newest version when it could not be read again", async () => {
  const unread = "The page could not load the newest version. Load the page again to see it."
  const fail = () => server.use(http.get("/api/v1/docs/page", () => new HttpResponse(null, { status: 503 })))
  const first = await renderApp(PLAN)
  expect(await screen.findByText("Cake, then speeches.")).toBeInTheDocument()
  editPlan("Cake, then speeches.", "Speeches, no cake.")
  fail()
  await confirm("Accept", "Accept WL-PLAN-7")
  expect(await screen.findByRole("alert")).toHaveTextContent(`Nothing was accepted, because someone changed WL-PLAN-7 after you read it. ${unread}`)
  first.unmount()

  server.resetHandlers()
  openDrafts({ view: "drafts" })
  await renderApp(SPEC)
  await screen.findByRole("button", { name: "Accept 1 draft" })
  Object.assign(docPages[0].drafts!.rules![0], { sha256: "a2" })
  fail()
  await confirm("Accept 1 draft", "Accept 1 draft of rules in WL-SPEC-4")
  const alert = await screen.findByRole("alert")
  expect(alert).toHaveTextContent(`after the page showed you the text. ${unread}`)
  expect(alert).not.toHaveTextContent(NEWEST)
})

test("a plan's draft tasks are published only as the page lists them", async () => {
  await renderApp(PLAN)
  const listed = () => within(screen.getByRole("list", { name: "Draft tasks" })).getAllByRole("listitem").map((li) => li.textContent)
  await screen.findByRole("button", { name: "Publish 2 draft tasks" })
  expect(listed()).toEqual(["WL-8 Order the cake", "WL-9 Write the speech"])
  expect(screen.getByRole("link", { name: "WL-8" })).toHaveAttribute("href", "/tasks/WL-8")
  const CHANGED = `Nothing was published, because the draft tasks of WL-PLAN-7 changed after you read them. ${NEWEST}`

  docPages[1].publish!.tasks![0].title = "Bake the cake"
  await confirm("Publish 2 draft tasks", "Publish 2 draft tasks of WL-PLAN-7")
  expect(await screen.findByRole("alert")).toHaveTextContent(CHANGED)
  expect(listed()).toEqual(["WL-8 Bake the cake", "WL-9 Write the speech"])

  docPages[1].publish!.tasks!.push({ id: "WL-10", title: "Book the hall", state: "draft" })
  await confirm("Publish 2 draft tasks", "Publish 2 draft tasks of WL-PLAN-7")
  await waitFor(() => expect(listed()).toHaveLength(3))
  expect(screen.getByRole("alert")).toHaveTextContent(CHANGED)
  await confirm("Publish 3 draft tasks", "Publish 3 draft tasks of WL-PLAN-7")
  await waitFor(() => expect(screen.queryByRole("button", { name: /Publish/ })).not.toBeInTheDocument())
})

test("an act the viewer may not make is disabled with the server's reason", async () => {
  docPages[1].accept = { allowed: false, reason: "only ada, who owns it, may accept" }
  await renderApp(PLAN)
  expect(await screen.findByRole("button", { name: "Accept", description: "Only ada, who owns it, may accept." })).toHaveAttribute("aria-disabled", "true")
})

test("a refusal shows the server's reason and changes nothing", async () => {
  server.use(http.post("/api/v1/docs/:id/accept", () => HttpResponse.json({ error: "a reviewer asked for changes" }, { status: 409 })))
  await renderApp(PLAN)
  await confirm("Accept", "Accept WL-PLAN-7")
  expect(await screen.findByRole("alert")).toHaveTextContent("A reviewer asked for changes.")
  expect(screen.getByRole("button", { name: "Accept" })).toBeEnabled()
})

test("a reviewer decides an approval where the document is read", async () => {
  await renderApp(PLAN)
  const reviewers = within(await screen.findByRole("list", { name: "Reviewers" }))
  expect(reviewers.getByText("bob").closest("li")).toHaveTextContent("bob approved")
  expect(reviewers.getByText("stig").closest("li")).toHaveTextContent("stig awaiting")
  const approval = within(await screen.findByRole("list", { name: "Approvals" })).getByRole("listitem")
  expect(approval).toHaveTextContent("Approval 31 of Launch party, version 1")
  expect(within(approval).getByRole("link", { name: "Approval 31" })).toHaveAttribute("href", "/approvals/31")
  expect(approval).toHaveTextContent("Waiting for Stig")
  const sent: unknown[] = []
  server.events.on("request:start", async ({ request }) => {
    if (request.url.endsWith("/api/v1/approvals/31/decide")) sent.push(await request.clone().json())
  })
  await userEvent.click(within(approval).getByRole("button", { name: "Request changes" }))
  await userEvent.type(within(approval).getByLabelText("What has to change?"), "Name the cake.")
  const read = shaOf(docPages[1].body)
  editPlan("Cake, then speeches.", "Speeches, no cake.")
  await userEvent.click(within(approval).getByRole("button", { name: "Request changes" }))
  // Nothing is decided on a text they did not read, and their words stay
  expect(await within(approval).findByRole("alert")).toHaveTextContent(`Nothing was decided, because someone changed WL-PLAN-7 after you read it. ${NEWEST}`)
  expect(within(approval).getByLabelText("What has to change?")).toHaveValue("Name the cake.")
  await userEvent.click(within(approval).getByRole("button", { name: "Request changes" }))
  // The page then says so, with the reason, to whoever has to act on it
  const answer = within(await screen.findByRole("list", { name: "What reviewers answered" })).getByRole("listitem")
  expect(answer).toHaveTextContent(/^Stig Bakken asked for changes to version 1 .*Name the cake\.$/)
  expect(within(answer).getByRole("link", { name: "version 1" })).toHaveAttribute("href", "/approvals/31")
  expect(reviewers.getByText("Stig Bakken").closest("li")).toHaveTextContent("Stig Bakken changes requested")
  expect(screen.queryByRole("list", { name: "Approvals" })).not.toBeInTheDocument()
  expect(screen.queryByText("No approvals open.")).not.toBeInTheDocument()
  server.events.removeAllListeners()
  const decision = { verdict: "request_changes", note: "Name the cake.", revision: "1", decision_sha256: shaOf("none yet") }
  expect(sent).toEqual([{ ...decision, text_sha256: read }, { ...decision, text_sha256: shaOf(docPages[1].body) }])
})

test("takes back that nobody knows about a decision once the page, read again, no longer waits for it", async () => {
  const { queryClient } = await renderApp(PLAN)
  const approval = within(await screen.findByRole("list", { name: "Approvals" })).getByRole("listitem")
  await userEvent.click(within(approval).getByRole("button", { name: "Request changes" }))
  await userEvent.type(within(approval).getByLabelText("What has to change?"), "Name the cake.")
  // Recorded, but neither the answer nor any read after it reaches the page
  server.use(http.all("/api/v1/*", () => HttpResponse.error()))
  await userEvent.click(within(approval).getByRole("button", { name: "Request changes" }))
  expect(await within(approval).findByRole("alert")).toHaveTextContent("it is not known whether this was recorded")
  const decided = { ...docPages[1].approvals![0], state: "changes_requested", resolving_actor: db.me.id, decision_note: "Name the cake.", resolved_at: "2026-10-04T12:00:00Z" }
  docPages[1].approvals = []
  server.resetHandlers()
  server.use(http.get("/api/v1/approvals/31", () => HttpResponse.json(decided)))
  await act(() => queryClient.refetchQueries({ queryKey: ["docs"] }))
  expect(await screen.findByText("No approvals open.")).toBeInTheDocument()
  const corner = within(screen.getByRole("region", { name: /Notifications/ }))
  await waitFor(() => expect(corner.getByText(/^Asked for changes to/)).toBeInTheDocument())
  await waitFor(() => expect(corner.queryByText(/No clear answer/)).not.toBeInTheDocument())
})

test("says for which version each reviewer answered, and who was never asked", async () => {
  docPages[1].version = 2
  docPages[1].approvals = []
  docPages[1].reviews = [
    { reviewer: "ada", state: "approved", version: "1", older: true, approval: 28, by: "ada", at: "2026-10-04T12:00:00Z" },
    { reviewer: "bob", state: "rejected", version: "2", approval: 32, by: "bob", at: "2026-10-04T12:00:00Z", note: "We do not do parties." },
    { reviewer: "stig" },
    { state: "changes_requested", version: "1", older: true, approval: 27, by: "ada", at: "2026-10-04T12:00:00Z", note: "Name the cake." },
  ]
  await renderApp(PLAN)
  const reviewers = within(await screen.findByRole("list", { name: "Reviewers" })).getAllByRole("listitem")
  expect(reviewers.map((item) => item.textContent)).toEqual([expect.stringMatching(/approved on version 1$/), expect.stringMatching(/rejected$/), expect.stringMatching(/not asked yet$/)])
  const answers = within(screen.getByRole("list", { name: "What reviewers answered" })).getAllByRole("listitem")
  expect(answers.map((item) => item.textContent)).toEqual([expect.stringMatching(/rejected version 2 .*We do not do parties\.$/), expect.stringMatching(/asked for changes to version 1 .*Name the cake\.$/)])
  expect(screen.getByText("No approvals open.")).toBeInTheDocument()
})

test("an approval with no version chosen has nothing to decide", async () => {
  docPages[1].approvals![0].subject_revision = ""
  await renderApp(PLAN)
  expect(await screen.findByText("No version has been chosen for review yet.")).toBeInTheDocument()
  expect(screen.queryByRole("button", { name: "Approve" })).not.toBeInTheDocument()
})

type Tiptap = { view: { state: { doc: Parameters<typeof charToPos>[0] } }; commands: { setTextSelection: (r: { from: number; to: number }) => void } }

/** Selects characters of a section's text, as a drag would */
function select(name: string, from: number, to: number) {
  const { editor } = screen.getByRole("document", { name }) as unknown as { editor: Tiptap }
  const { doc } = editor.view.state
  act(() => void editor.commands.setTextSelection({ from: charToPos(doc, from, false)!, to: charToPos(doc, to, true)! }))
}

test("a selection in one section comments on that section's bytes in the document", async () => {
  const sent: unknown[] = []
  server.use(
    http.post("/api/v1/docs/2/threads", async ({ request }) => {
      sent.push(await request.json())
      return HttpResponse.json({ error: "stop here" }, { status: 400 })
    }),
  )
  await renderApp(SPEC)
  await screen.findByText(/Every page draws/)
  select("Text of 2. One font", 0, 10)
  const form = within(await screen.findByRole("form", { name: "New comment" }))
  await userEvent.type(form.getByLabelText("Comment"), "every one?")
  expect(screen.getByRole("button", { name: "Comment on the selection" })).toBeInTheDocument()
  await userEvent.click(form.getByRole("button", { name: "Comment" }))
  await waitFor(() => expect(sent).toHaveLength(1))
  const start = docPages[0].body!.indexOf("Every page")
  expect(sent[0]).toMatchObject({ anchor: { doc: 2, version: 2, byte_start: start, byte_end: start + 10, quote: "Every page" } })
})

test("a comment being written stays while its writer looks at the drafts", async () => {
  openDrafts()
  await renderApp(SPEC)
  await screen.findByText(/Every page draws/)
  select("Text of 2. One font", 0, 10)
  await userEvent.type(within(await screen.findByRole("form", { name: "New comment" })).getByLabelText("Comment"), "every one?")
  await userEvent.click((await which()).getByRole("link", { name: "Drafts" }))
  expect(await screen.findByText(/Every page must draw/)).toBeInTheDocument()
  const form = screen.getByRole("form", { name: "New comment" })
  expect(form).toHaveTextContent("On this text:Every page")
  expect(within(form).getByLabelText("Comment")).toHaveValue("every one?")
})

// WL-REQ-1997
describe("when somebody changes the document behind its open page", () => {
  onOurClock()
  const PAGE = "/api/v1/docs/page"
  const reload = (notice: Awaited<ReturnType<typeof findNotice>>) => userEvent.click(notice.getByRole("button", { name: "Reload" }))

  test("the page says so, keeps its text, and shows the new one on Reload", async () => {
    await renderApp(PLAN)
    expect(await screen.findByText("Cake, then speeches.")).toBeInTheDocument()
    await look(PAGE)
    await expectNoNotice()
    editPlan("Cake, then speeches.", "Speeches, no cake.")
    await look(PAGE)
    const notice = await findNotice("WL-PLAN-7")
    expect(screen.getByText("Cake, then speeches.")).toBeInTheDocument()
    await reload(notice)
    expect(await screen.findByText("Speeches, no cake.")).toBeInTheDocument()
    await expectNoNotice()
    await look(PAGE)
    await expectNoNotice()
    // What the reader accepts now is the text they reloaded
    await confirm("Accept", "Accept WL-PLAN-7")
    await waitFor(() => expect(screen.queryByRole("button", { name: "Accept" })).not.toBeInTheDocument())
  })

  test("it looks at once when the reader comes back to the tab, and not while they are away", async () => {
    let asked = 0
    server.events.on("request:start", ({ request }) => void (new URL(request.url).pathname === PAGE && asked++))
    await renderApp(PLAN)
    await title("Launch party")
    const hidden = vi.spyOn(document, "visibilityState", "get").mockReturnValue("hidden")
    act(() => void window.dispatchEvent(new Event("visibilitychange")))
    act(() => void vi.advanceTimersByTime(90_000))
    await act(() => new Promise((done) => setTimeout(done, 50)))
    expect(asked).toBe(1)
    editPlan("Cake, then speeches.", "Speeches, no cake.")
    hidden.mockRestore()
    await answered(PAGE, () => void window.dispatchEvent(new Event("visibilitychange")))
    await findNotice("WL-PLAN-7")
    expect(asked).toBe(2)
    server.events.removeAllListeners()
  })

  test("a comment being written survives Reload", async () => {
    await renderApp(SPEC)
    await screen.findByText(/Every page draws/)
    select("Text of 2. One font", 0, 10)
    await userEvent.type(within(await screen.findByRole("form", { name: "New comment" })).getByLabelText("Comment"), "every one?")
    docPages[0].version = 3
    docPages[0].text = JSON.parse(JSON.stringify(docPages[0].text).replace("Every page draws", "Every page now draws"))
    await look(PAGE)
    await reload(await findNotice("WL-SPEC-4"))
    expect(await screen.findByText(/Every page now draws/)).toBeInTheDocument()
    const form = screen.getByRole("form", { name: "New comment" })
    expect(form).toHaveTextContent("On this text of version 2:Every page")
    expect(within(form).getByLabelText("Comment")).toHaveValue("every one?")
  })

  test("a dismissed notice comes back only when it changes again", async () => {
    await renderApp(PLAN)
    await title("Launch party")
    docPages[1].title = "Launch picnic"
    await look(PAGE)
    await userEvent.click((await findNotice("WL-PLAN-7")).getByRole("button", { name: "Close toast" }))
    await expectNoNotice()
    await look(PAGE)
    await expectNoNotice()
    docPages[1].title = "Launch dinner"
    await look(PAGE)
    const line = () => screen.getByText("WL-PLAN-7 has changed since you opened it.")
    await findNotice("WL-PLAN-7")
    const first = line()
    await look(PAGE)
    expect(line()).toBe(first)
    // A notice that still stands is said again for the next change
    docPages[1].title = "Launch lunch"
    await look(PAGE)
    await waitFor(() => expect(line()).not.toBe(first))
  })

  /** Holds something back until it is let go */
  function gate() {
    let open = () => {}
    const opened = new Promise<void>((done) => (open = done))
    return { open: () => open(), opened }
  }

  test("what the reader does on the page is no news while it is under way", async () => {
    await renderApp(PLAN)
    await title("Launch party")
    const answer = gate()
    server.use(
      http.post("/api/v1/docs/:id/accept", async () => {
        Object.assign(docPages[1], { status: "accepted", accept: undefined })
        await answer.opened
        return HttpResponse.json({})
      }),
    )
    await confirm("Accept", "Accept WL-PLAN-7")
    await waitFor(() => expect(docPages[1].status).toBe("accepted"))
    await look(PAGE)
    await expectNoNotice()
    answer.open()
    expect(await screen.findByText("accepted", { selector: "header *" })).toBeInTheDocument()
    await look(PAGE)
    await expectNoNotice()
  })

  test("an answer from before the reader's accept that arrives after it is no news", async () => {
    await renderApp(PLAN)
    await title("Launch party")
    const late = gate()
    const before = structuredClone(docPages[1])
    server.use(http.get(PAGE, async () => late.opened.then(() => HttpResponse.json({ ...before, view: "published" })), { once: true }))
    act(() => void vi.advanceTimersByTime(30_000))
    await confirm("Accept", "Accept WL-PLAN-7")
    expect(await screen.findByText("accepted", { selector: "header *" })).toBeInTheDocument()
    await answered(PAGE, late.open)
    await expectNoNotice()
    await look(PAGE)
    await expectNoNotice()
  })

  test("a check that fails shows nothing, and the next one tries again", async () => {
    await renderApp(PLAN)
    await title("Launch party")
    docPages[1].title = "Launch picnic"
    server.use(http.get(PAGE, () => new HttpResponse(null, { status: 503 }), { once: true }))
    await look(PAGE)
    await expectNoNotice()
    expect(screen.getByRole("heading", { level: 1, name: "Launch party" })).toBeInTheDocument()
    await look(PAGE)
    await findNotice("WL-PLAN-7")
  })

  test.each<[string, () => void, () => unknown]>([
    ["an opened candidate", () => {}, openCandidate],
    ["a changed candidate", openCandidate, () => (docPages[0].candidate!.accept = { allowed: true, drafts: ["WL-REQ-30"], sha256: "c2" })],
    ["a discarded candidate", openCandidate, () => Object.assign(docPages[0], { candidate: undefined, compare: undefined })],
    ["a new draft of a rule", () => {}, openDrafts],
    ["a changed draft of a rule", openDrafts, () => (docPages[0].drafts!.rules![1].sha256 = "b2")],
    ["a changed status", () => {}, () => (docPages[0].status = "superseded")],
    ["an amendment that came into force", () => {}, () => (docPages[0].text!.sections![0].amendments = docPages[0].text!.sections![1].amendments)],
  ])("%s counts", async (_, before, change) => {
    before()
    await renderApp(SPEC)
    await title("Icon set")
    await look(PAGE)
    await expectNoNotice()
    change()
    // The mock's own hash of a candidate does not cover what this test changes in it
    if (docPages[0].candidate?.accept?.sha256) docPages[0].body = docPages[0].body!.replace("16 and 24", "16 and 20")
    await look(PAGE)
    await findNotice("WL-SPEC-4")
  })

  test("approvals, notes, relations and times do not count", async () => {
    await renderApp(PLAN)
    await title("Launch party")
    Object.assign(docPages[1], { approvals: [], reviewers_awaiting: [], notes: docPages[0].notes, relations: docPages[0].relations, updated_at: "2026-11-01T09:00:00Z" })
    await look(PAGE)
    await expectNoNotice()
  })

  test("the view that shows what the drafts change reads its texts again on Reload", async () => {
    openDrafts()
    await renderApp(`${SPEC}?view=changes`)
    const body = await part("Body")
    await waitFor(() => expect(body.querySelector("ins.bn-inserted")).toHaveTextContent("must draw"))
    docPages[0].version = 3
    docPages[0].body = docPages[0].body!.replace("not on the site", "and on the site")
    await look(PAGE)
    await reload(await findNotice("WL-SPEC-4"))
    await waitFor(() => expect(body).toHaveTextContent("Icons in the web app, and on the site."))
    expect((await which()).getByText("Changes")).toHaveAttribute("aria-current", "true")
  })
})

/** Opens a second spec, and then the first one, so that a link between them has both at hand */
async function openBoth() {
  docPages.push({ ...docPages[0], id: 5, ref: "WL-SPEC-5", title: "Colour set", path: "/projects/p1/spec/5", drafts: undefined })
  const app = await renderApp("/projects/p1/spec/5")
  await title("Colour set")
  await act(() => app.router.navigate({ to: SPEC as never }))
  await title("Icon set")
  return app
}

test("a comment typed on one spec does not follow the reader to the next", async () => {
  const { router } = await openBoth()
  await screen.findByText(/Every page draws/)
  select("Text of 2. One font", 0, 10)
  await userEvent.type(within(await screen.findByRole("form", { name: "New comment" })).getByLabelText("Comment"), "every one?")
  await act(() => router.navigate({ to: "/projects/p1/spec/5" as never }))
  await title("Colour set")
  expect(screen.queryByRole("form", { name: "New comment" })).not.toBeInTheDocument()
  expect(screen.queryByDisplayValue("every one?")).not.toBeInTheDocument()
})

test("what came of an accept stands on the spec it was about", async () => {
  openDrafts()
  const { router } = await openBoth()
  await userEvent.click(await screen.findByRole("button", { name: "Show the drafts" }))
  await act(() => router.navigate({ to: "/projects/p1/spec/5" as never, search: { view: "drafts" } as never }))
  await title("Colour set")
  await act(() => router.navigate({ to: SPEC as never, search: { view: "drafts" } as never }))
  await confirm("Accept 1 draft", "Accept 1 draft of rules in WL-SPEC-4")
  expect(await screen.findByText(/^Accepted 1 draft/)).toBeInTheDocument()
  await act(() => router.navigate({ to: "/projects/p1/spec/5" as never, search: { view: "drafts" } as never }))
  await title("Colour set")
  expect(screen.queryByText(/^Accepted 1 draft/)).not.toBeInTheDocument()
})

test("two documents without a number have a list of comments each", async () => {
  for (const [id, body] of [[40, "on the first"], [41, "on the second"]] as const) {
    docPages.push({ ...docPages[1], id, ref: undefined, title: `Notes ${id}`, accept: undefined, edit_path: undefined, approvals: undefined, path: `/docs/${id}` })
    db.threads.push({ id, anchor: { doc: id, version: 1 }, intent: "note", status: "open", author: "ada", messages: [{ id, author: "ada", body }] })
  }
  const { router } = await renderApp("/docs/40")
  expect(await screen.findByText("on the first")).toBeInTheDocument()
  await act(() => router.navigate({ to: "/docs/41" as never }))
  expect(await screen.findByText("on the second")).toBeInTheDocument()
  expect(screen.queryByText("on the first")).not.toBeInTheDocument()
})

test("an open thread on a rule is marked where the document shows that rule", async () => {
  const section = docPages[0].text!.sections![1]
  const anchor = { rule: 11, version: 1, byte_start: 1, byte_end: 11, quote: "Every page", doc_anchor: "sec-2" }
  section.body_start = docPages[0].body!.indexOf("Every page") - 1
  const thread = (id: number, quote: string) => ({ id, anchor: { ...anchor, quote }, intent: "note", status: "open", author: "ada", messages: [{ id, author: "ada", body: "a remark" }] })
  server.use(http.get("/api/v1/docs/:id/threads", () => HttpResponse.json([thread(1, "Every page"), thread(2, "Other text")])))
  await renderApp(SPEC)
  await waitFor(() => expect(document.querySelector(".bn-thread-mark")).toHaveTextContent("Every page"))
  expect(document.querySelectorAll(".bn-thread-mark")).toHaveLength(1)
})

test("a comment on a section names it and links to it", async () => {
  const thread = (id: number, doc_anchor: string) => ({ id, anchor: { rule: 12, version: 1, doc_anchor }, intent: "note", status: "open", author: "ada", messages: [{ id, author: "ada", body: "a remark" }] })
  server.use(http.get("/api/v1/docs/:id/threads", () => HttpResponse.json([thread(1, "sec-2.1"), thread(2, "sec-9")])))
  await renderApp(SPEC)
  const [known, gone] = await within(await part("Comments")).findAllByRole("listitem")
  expect(within(known).getByRole("link", { name: "2.1 Sizes" })).toHaveAttribute("href", "#sec-2.1")
  expect(known).not.toHaveTextContent("sec-2.1")
  expect(gone).toHaveTextContent("Section sec-9")
})

test("a deleted document says who deleted it and why, and takes no comments", async () => {
  docPages.push({ ...docPages[1], id: 40, status: "draft", accept: undefined, edit_path: undefined, approvals: undefined, path: "/docs/40", tombstone: { deleted_at: "2026-10-03T12:00:00Z", deleted_by: "stig", justification: "Held elsewhere." } })
  await renderApp("/docs/40")
  await title("Launch party")
  expect(screen.getByText(/deleted this document/)).toHaveTextContent("stig deleted this document on 2026-10-03 12:00. Reason: Held elsewhere.")
  expect(screen.queryByRole("region", { name: "Comments" })).not.toBeInTheDocument()
  await userEvent.click(screen.getByText("Versions"))
  expect(screen.getByRole("link", { name: "1" })).toHaveAttribute("href", "/docs/versions/40/1")
})

test("a viewer who is not signed in cannot comment", async () => {
  db.me = { ...db.me, id: "" }
  await renderApp(SPEC)
  expect(await part("Comments")).toHaveTextContent("Sign in to comment.")
})

test.each(["/projects/p1/spec/99", "/projects/p1/spec/x", "/projects/p1/plan/0", "/projects/p1/plan/00", "/docs/99"])("%s is not found", async (path) => {
  await renderApp(path)
  expect(await screen.findByRole("heading", { name: /not found/i })).toBeInTheDocument()
})
