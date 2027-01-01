import { act, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { HttpResponse, http } from "msw"
import { afterEach, beforeEach, describe, expect, it } from "vitest"
import type { components } from "@/api/schema"
import { AIM } from "@/hooks/use-aimed"
import { db } from "@/mocks/db"
import { server } from "@/mocks/node"
import { renderApp } from "@/test/render"

const SERVER = "sunstoneinstitute/worklode#1251"
const NEW_SHA = "abcabc1".padEnd(40, "0")
const HEADS = [
  { repo: "sunstoneinstitute/worklode", number: 1251, head_sha: "d6521ef6602f20bcc1622953f097a7d30df6e74a", base_ref: "main" },
  { repo: "sunstoneinstitute/worklode-design", number: 88, head_sha: "29f6aa1338899214fbdb9ef694663050e5913b01", base_ref: "main" },
]
const change = () => db.reviews.find((r) => r.id === 3)!
/** Someone pushes to the first pull request */
const push = () => {
  change().pulls = change().pulls!.map((p) => (p.number === 1251 ? { ...p, head_sha: NEW_SHA } : p))
  db.reviewDiffs[SERVER] = { ...db.reviewDiffs[SERVER], head_sha: NEW_SHA }
}

/** Every body posted to a route, in order; the mock still answers */
function record<T>(pattern: RegExp) {
  const bodies: T[] = []
  server.events.on("request:start", ({ request }) => {
    if (request.method === "POST" && pattern.test(new URL(request.url).pathname)) void request.clone().json().then((b) => bodies.push(b as T))
  })
  return bodies
}

async function open(path = "/projects/p1/reviews/3") {
  const user = userEvent.setup()
  const app = await renderApp(path)
  await waitFor(() => expect(bar().getByRole("button", { name: "Approve" })).toBeEnabled())
  return { user, ...app }
}
const bar = () => within(screen.getByRole("region", { name: "Your verdict" }))
const sheet = async () => within(await screen.findByRole("dialog"))
/** The bar is hidden from the accessibility tree until the sheet has closed */
const decided = (text: string) => waitFor(() => bar().getByText(text))
const findings = () => within(screen.getByRole("region", { name: "Findings" }))
/** A file of the diff, found by its header, which says the name and then the folder */
const file = (path: string) => {
  const cut = path.lastIndexOf("/")
  const header = [...document.querySelectorAll<HTMLElement>(".diff-file button[aria-expanded]")].find((b) => b.textContent?.startsWith(path.slice(cut + 1) + path.slice(0, cut)))
  if (!header) throw new Error(`no file ${path}`)
  return within(header.closest<HTMLElement>(".diff-file")!)
}
const CHECK_HEADS = /if err := checkHeads/
const THREADS = "/api/v1/reviews/:id/threads"
const ROUNDS = "/api/v1/reviews/:id/rounds"
/** What the page does when its reader comes back to the tab */
const comeBack = () => act(() => void window.dispatchEvent(new Event("visibilitychange")))
/** Another person's or an agent's act */
const settle = (id: number) => Object.assign(change().threads!.find((t) => t.id === id)!, { status: "resolved", resolved_by: "actor-2", resolved_at: "2026-12-01T10:00:00Z" })

beforeEach(() => localStorage.clear())
afterEach(() => server.events.removeAllListeners())

describe("the change review page", () => {
  it("says what the change is, what the gate wants and where the pull requests are", async () => {
    await open()
    expect(await screen.findByRole("heading", { level: 1, name: "WL-61 Bind a verdict to the commits it read" })).toBeInTheDocument()
    const verdict = within(screen.getByRole("region", { name: "Verdict" }))
    expect(verdict.getByText("Changes requested")).toBeInTheDocument()
    expect(verdict.getByText(/2 change requests are open/)).toHaveTextContent("2 change requests are open. It cannot merge until it is approved.")
    expect(verdict.getByText(/It adds a migration/)).toBeInTheDocument()
    expect(verdict.getByRole("link", { name: /worklode#1251/ })).toHaveAttribute("href", "https://github.com/sunstoneinstitute/worklode/pull/1251")
    expect(verdict.getByRole("link", { name: /worklode-design#88\s*draft/ })).toHaveAttribute("href", "https://github.com/sunstoneinstitute/worklode-design/pull/88")
  })

  it("titles a change with no task by its pull request, and says an advisory verdict blocks nothing", async () => {
    await open("/projects/p1/reviews/4")
    expect(screen.getByRole("heading", { level: 1, name: "worklode#1249 Hold a verdict's commits in their own table" })).toBeInTheDocument()
    expect(screen.getByText("Needs a person")).toBeInTheDocument()
    expect(screen.getByText(/The verdict blocks nothing/)).toBeInTheDocument()
    // The summary repeats the reasons; the page lists them once
    expect(screen.getByText("Why a person must approve it too:")).toBeInTheDocument()
    expect(screen.getByText(/^Approved by worklode-reviewer\. A person must approve too\.$/)).toBeInTheDocument()
    expect(screen.getAllByText(/It adds a migration/)).toHaveLength(1)
  })

  it("says why an approved change has not merged yet", async () => {
    change().gate = { mode: "enforce", state: "approved", summary: "Approved by worklode-reviewer" }
    change().pulls![0]!.landing = "It has merge conflicts"
    await open()
    const verdict = within(screen.getByRole("region", { name: "Verdict" }))
    expect(verdict.getByText("Not merged yet:")).toBeInTheDocument()
    expect(verdict.getByText(/worklode#1251: It has merge conflicts\./)).toBeInTheDocument()
    expect(verdict.queryByText(/It merges by itself/)).not.toBeInTheDocument()
  })

  it.each(["documents", "reviews"])("is listed on the project's %s page, by its pull request when it has no task", async (page) => {
    await renderApp(`/projects/p1/${page}`)
    const open = within(await screen.findByRole("list", { name: "Open reviews" }))
    expect(open.getByRole("link", { name: "Bind a verdict to the commits it read" })).toHaveAttribute("href", "/projects/p1/reviews/3")
    const lone = open.getByRole("link", { name: "Hold a verdict's commits in their own table" })
    expect(lone).toHaveAttribute("href", "/projects/p1/reviews/4")
    expect(lone.closest("li")).toHaveTextContent("pull request sunstoneinstitute/worklode#1249")
  })

  it("lists blocking findings first and folds the settled ones", async () => {
    await open()
    const cards = findings().getAllByRole("article")
    expect(cards.map((c) => c.getAttribute("aria-label")!.replace(/ by .*/, ""))).toEqual(["Must change", "Must change", "Question", "Note", "Note", "Must change", "Note"])
    expect(findings().getByText("2 must change, 1 question, 2 notes")).toBeInTheDocument()
    expect(cards.map((c) => !!c.closest("details"))).toEqual([false, false, false, false, false, true, true])
    expect(within(cards[0]).getByText("Ada Lovelace")).toBeInTheDocument()
    expect(within(cards[1]).getByText("Two people who disagree get a random answer").tagName).toBe("STRONG")
  })

  it("goes from a finding to its line, opening the file", async () => {
    const { user } = await open()
    const rounds = file("internal/store/reviewrounds.go")
    await user.click(rounds.getByRole("button", { expanded: true }))
    expect(rounds.queryByText(CHECK_HEADS)).not.toBeInTheDocument()
    await user.click(findings().getAllByRole("button", { name: /reviewrounds\.go:66/ })[0])
    expect(rounds.getByRole("button", { name: "Comment on added line 66" })).toHaveFocus()
    // The rest of the file is still there
    expect(rounds.queryByRole("button", { name: /Show more/ })).not.toBeInTheDocument()
    // This finding's line is outside the diff, so its card is at the top of the file
    expect(rounds.getByText(/This line is not in the diff shown here/)).toBeInTheDocument()
  })

  it("starts a generated file collapsed with its line count", async () => {
    const { user } = await open()
    const lock = file("web/app/pnpm-lock.yaml")
    const header = lock.getByRole("button")
    expect(header).toHaveAttribute("aria-expanded", "false")
    expect(header).toHaveTextContent(/Generated, \d+ lines/)
    await user.click(header)
    expect(lock.getAllByRole("button", { name: /^Comment on/ }).length).toBeGreaterThan(100)
    expect(file("docs/images/gate.png").getByText(/binary file/)).toBeInTheDocument()
    expect(file("scripts/check-review.sh").getByText("Only the file mode changed.")).toBeInTheDocument()
  })
})

describe("commenting on a line", () => {
  type Thread = components["schemas"]["OpenThreadInput"]

  it("sends the line's anchor once and leaves focus on the line", async () => {
    const sent = record<Thread>(/\/threads$/)
    const { user } = await open()
    await user.click(screen.getByText(CHECK_HEADS))
    const text = screen.getByRole("textbox", { name: "Comment" })
    expect(text).toHaveFocus()
    await user.type(text, "Name the pull request.")
    await user.dblClick(screen.getByRole("button", { name: "Request a change" }))
    await waitFor(() => expect(screen.queryByRole("textbox", { name: "Comment" })).not.toBeInTheDocument())
    expect(file("internal/store/reviewrounds.go").getByText("Name the pull request.")).toBeInTheDocument()
    expect(sent).toEqual([{
      anchor: { repo: "sunstoneinstitute/worklode", path: "internal/store/reviewrounds.go", side: "additions", line: 61, anchor_text: "\t\tif err := checkHeads(ctx, tx, rev, in.Heads); err != nil {", blob_sha: expect.stringMatching(/^[0-9a-f]{7,40}$/) },
      intent: "change_request", body: "Name the pull request.",
    }])
    await waitFor(() => expect(file("internal/store/reviewrounds.go").getByRole("button", { name: "Comment on added line 61" })).toHaveFocus())
  })

  it("sends a comment once when its form moves meanwhile, and keeps what is typed next", async () => {
    const sent = record<Thread>(/\/threads$/)
    let release = () => {}
    const held = new Promise<void>((resolve) => (release = resolve))
    server.use(http.post(THREADS, async () => void (await held)))
    const { user } = await open()
    await user.click(screen.getByText(CHECK_HEADS))
    const text = () => screen.getByRole("textbox", { name: "Comment" })
    await user.type(text(), "First")
    await user.click(screen.getByRole("button", { name: "Request a change" }))
    await user.click(screen.getByRole("button", { name: "Move one line down" }))
    expect(screen.getByRole("button", { name: "Request a change" })).toBeDisabled()
    await user.clear(text())
    await user.type(text(), "Second")
    release()
    await waitFor(() => expect(screen.getByRole("button", { name: "Request a change" })).toBeEnabled())
    expect(file("internal/store/reviewrounds.go").getByText("First")).toBeInTheDocument()
    expect(text()).toHaveValue("Second")
    expect(sent).toHaveLength(1)
  })

  it("anchors to a deleted file by the blob in the diff, which the blob route cannot find", async () => {
    const sent = record<Thread>(/\/threads$/)
    const { user } = await open()
    await user.click(file("internal/store/reviewsettle.go").getByRole("button", { name: "Comment on deleted line 1" }))
    await user.type(screen.getByRole("textbox", { name: "Comment" }), "Why?")
    await user.click(screen.getByRole("button", { name: "Ask a question" }))
    await waitFor(() => expect(sent).toHaveLength(1))
    expect(sent[0]).toMatchObject({ intent: "question", anchor: { side: "deletions", line: 1, anchor_text: "package store", blob_sha: "522cc49" } })
  })

  it("moves a line at a time and by the arrow keys", async () => {
    const { user } = await open()
    const gate = file("internal/review/gate.go")
    act(() => gate.getByRole("button", { name: "Comment on added line 1" }).focus())
    // Line 2 is blank, and the server takes no comment on a blank line
    await user.keyboard("{ArrowDown}")
    expect(document.activeElement).toHaveAccessibleName("Comment on added line 3")
    await user.keyboard("{Enter}")
    expect(gate.getByText("Comment on line 3")).toBeInTheDocument()
    await user.type(screen.getByRole("textbox", { name: "Comment" }), "Sort these")
    await user.click(screen.getByRole("button", { name: "Move one line down" }))
    expect(gate.queryByText("Comment on line 3")).not.toBeInTheDocument()
    expect(screen.getByRole("textbox", { name: "Comment" })).toHaveValue("Sort these")
  })

  it("keeps the text when the server refuses it, when the form is closed, and through a reload", async () => {
    server.use(http.post(THREADS, () => HttpResponse.json({ error: "you may not comment here" }, { status: 403 })))
    const { user, unmount } = await open()
    await user.click(screen.getByText(CHECK_HEADS))
    await user.type(screen.getByRole("textbox", { name: "Comment" }), "Kept")
    await user.click(screen.getByRole("button", { name: "Add a note" }))
    expect(await screen.findByRole("alert")).toHaveTextContent("You may not comment here.")
    expect(screen.getByRole("textbox", { name: "Comment" })).toHaveValue("Kept")
    await user.click(screen.getByRole("button", { name: "Close the comment form" }))
    expect(screen.queryByRole("textbox", { name: "Comment" })).not.toBeInTheDocument()
    await user.click(screen.getByText(CHECK_HEADS))
    expect(screen.getByRole("textbox", { name: "Comment" })).toHaveValue("Kept")
    await act(() => new Promise((r) => setTimeout(r, 600)))
    unmount()
    await open()
    expect(screen.getByRole("textbox", { name: "Comment" })).toHaveValue("Kept")
    expect(screen.getByRole("textbox", { name: "Comment" })).not.toHaveFocus()
  })

  it("counts a comment as sent when only the answer was lost", async () => {
    const sent = record<Thread>(/\/threads$/)
    server.use(
      http.post(THREADS, async ({ request }) => {
        const { anchor, intent, body } = (await request.json()) as Thread
        change().threads!.push({ id: 200, review: 3, anchor, intent, status: "open", author: db.me.id, created_at: new Date().toISOString(), messages: [{ id: 200, thread: 200, seq: 1, author: db.me.id, body }] })
        return new HttpResponse("Bad Gateway", { status: 502 })
      }),
    )
    const { user } = await open()
    await user.click(screen.getByText(CHECK_HEADS))
    await user.type(screen.getByRole("textbox", { name: "Comment" }), "Once")
    await user.click(screen.getByRole("button", { name: "Add a note" }))
    await waitFor(() => expect(screen.queryByRole("textbox", { name: "Comment" })).not.toBeInTheDocument())
    expect(file("internal/store/reviewrounds.go").getByText("Once")).toBeInTheDocument()
    expect(screen.queryByRole("alert")).not.toBeInTheDocument()
    expect(sent).toHaveLength(1)
  })

  it("says when nobody knows whether a comment was sent, and keeps it and the diff on screen", async () => {
    server.use(http.post(THREADS, () => HttpResponse.error()))
    const { user } = await open()
    await user.click(screen.getByText(CHECK_HEADS))
    await user.type(screen.getByRole("textbox", { name: "Comment" }), "Maybe")
    // The page reads everything again, and by now GitHub has another diff
    db.reviewDiffs[SERVER] = { head_sha: NEW_SHA, diff: "" }
    await user.click(screen.getByRole("button", { name: "Add a note" }))
    expect(await screen.findByRole("alert")).toHaveTextContent("it is not known whether this was recorded. The page has been read again")
    expect(screen.getByRole("textbox", { name: "Comment" })).toHaveValue("Maybe")
    expect(screen.getByText(CHECK_HEADS)).toBeInTheDocument()
    expect(bar().getByRole("button", { name: "Approve" })).toBeEnabled()
  })

  it("offers the way back in when the session has ended", async () => {
    server.use(http.post(THREADS, () => HttpResponse.json({ error: "login required" }, { status: 401 })))
    const { user } = await open()
    await user.click(screen.getByText(CHECK_HEADS))
    await user.type(screen.getByRole("textbox", { name: "Comment" }), "Still here")
    await user.click(screen.getByRole("button", { name: "Add a note" }))
    await waitFor(() => expect(screen.getByRole("form", { name: "New comment" })).toHaveTextContent("Your session has ended, so nothing was recorded. Sign in"))
    expect(screen.getByRole("textbox", { name: "Comment" })).toHaveValue("Still here")
  })

  it("leaves the focus with a reader who went on to another field", async () => {
    let release = () => {}
    const held = new Promise<void>((resolve) => (release = resolve))
    server.use(http.post(THREADS, async () => void (await held)))
    const { user } = await open()
    await user.click(screen.getByText(CHECK_HEADS))
    await user.type(screen.getByRole("textbox", { name: "Comment" }), "First")
    await user.click(screen.getByRole("button", { name: "Add a note" }))
    await user.click(findings().getAllByRole("button", { name: "Reply" })[0])
    const reply = findings().getByRole("textbox", { name: "Your reply" })
    release()
    await waitFor(() => expect(screen.queryByRole("textbox", { name: "Comment" })).not.toBeInTheDocument())
    await act(() => new Promise((r) => requestAnimationFrame(r)))
    expect(reply).toHaveFocus()
  })

  it("keeps a reply whose thread somebody else settled", async () => {
    const { user, queryClient } = await open()
    await user.click(findings().getAllByRole("button", { name: "Reply" })[0])
    await user.type(findings().getByRole("textbox", { name: "Your reply" }), "Half a thought")
    settle(32)
    await act(() => queryClient.invalidateQueries({ queryKey: ["reviews"] }))
    const left = within(await screen.findByRole("region", { name: "Not sent" }))
    expect(left.getByText("Half a thought")).toBeInTheDocument()
    expect(left.getByText("The comment was settled before you sent this.")).toBeInTheDocument()
    expect(screen.getByRole("region", { name: "Not sent" })).toHaveFocus()
    await user.click(left.getByRole("button", { name: "Discard it" }))
    expect(screen.queryByText("Half a thought")).not.toBeInTheDocument()
  })

  it("replies to and resolves a thread under its line", async () => {
    const sent = record<{ body: string }>(/\/messages$/)
    const { user } = await open()
    const thread = () => within(file("internal/review/gate.go").getAllByRole("article").find((a) => a.textContent?.includes("Go walks a map"))!)
    await user.click(thread().getByRole("button", { name: "Reply" }))
    expect(thread().getByRole("textbox")).toHaveFocus()
    await user.type(thread().getByRole("textbox"), "Agreed")
    await user.click(thread().getByRole("button", { name: "Send reply" }))
    await waitFor(() => expect(thread().getByRole("button", { name: "Reply" })).toHaveFocus())
    expect(thread().getByText("Agreed")).toBeInTheDocument()
    expect(sent).toEqual([{ body: "Agreed" }])
    await user.click(thread().getByRole("button", { name: "Resolve" }))
    expect(await findings().findByText("1 must change, 1 question, 2 notes")).toBeInTheDocument()
    expect(findings().getByText("3 settled")).toBeInTheDocument()
    expect(document.body).not.toHaveFocus()
  })
})

describe("the verdict", () => {
  type Round = components["schemas"]["ReviewRoundInput"]

  it("approves the commits on screen, listing the requests it settles, once", async () => {
    const sent = record<Round>(/\/rounds$/)
    const { user } = await open()
    await user.click(bar().getByRole("button", { name: "Approve" }))
    const dialog = await sheet()
    expect(dialog.getByText("This settles 2 open requests for a change:")).toBeInTheDocument()
    expect(dialog.getByText("internal/review/gate.go:35")).toBeInTheDocument()
    expect(dialog.getByText("The error from ResolveThread is dropped")).toBeInTheDocument()
    expect(dialog.getByText("1 question is still open.")).toBeInTheDocument()
    expect(dialog.getByText(/worklode#1251 at commit/)).toHaveTextContent("d6521ef")
    await user.type(dialog.getByLabelText("Note (optional)"), "Fine by me")
    await user.dblClick(dialog.getByRole("button", { name: "Settle 2 and approve" }))
    expect(await decided("You approved this version.")).toBeInTheDocument()
    expect(sent).toEqual([{ verdict: "approved", overall_note: "Fine by me", client: "web", heads: HEADS, resolve: [32, 33] }])
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument())
    expect(bar().getByRole("button", { name: "Approve" })).toHaveFocus()
  })

  it("requests changes with a note, and settles nothing", async () => {
    const sent = record<Round>(/\/rounds$/)
    const { user } = await open()
    await user.click(bar().getByRole("button", { name: "Request changes" }))
    const dialog = await sheet()
    await user.type(dialog.getByLabelText("Note (optional)"), "See the two findings")
    await user.click(dialog.getByRole("button", { name: "Request changes" }))
    expect(await decided("You requested changes on this version.")).toBeInTheDocument()
    expect(sent).toEqual([{ verdict: "changes_requested", overall_note: "See the two findings", client: "web", heads: HEADS }])
  })

  it("keeps the note on a 409, and sends the new commits once they are loaded", async () => {
    const sent = record<Round>(/\/rounds$/)
    const { user } = await open()
    push()
    await user.click(bar().getByRole("button", { name: "Request changes" }))
    let dialog = await sheet()
    await user.type(dialog.getByLabelText("Note (optional)"), "Kept through it")
    await user.click(dialog.getByRole("button", { name: "Request changes" }))
    expect(await dialog.findByText(/This change has moved since you opened it\. Nothing was sent, and your note is kept\./)).toBeInTheDocument()
    expect(dialog.getByLabelText("Note (optional)")).toHaveValue("Kept through it")
    expect(dialog.queryByRole("button", { name: "Request changes" })).not.toBeInTheDocument()
    // The diff on screen is still the one that was read
    expect(screen.getAllByText("d6521ef").length).toBeGreaterThan(0)
    expect(screen.queryByText("abcabc1")).not.toBeInTheDocument()

    await user.click(dialog.getByRole("button", { name: "Load the new version" }))
    expect((await screen.findAllByText("abcabc1")).length).toBeGreaterThan(0)
    if (!screen.queryByRole("dialog")) {
      await waitFor(() => expect(bar().getByRole("button", { name: "Request changes" })).toBeEnabled())
      await user.click(bar().getByRole("button", { name: "Request changes" }))
    }
    dialog = await sheet()
    expect(dialog.getByLabelText("Note (optional)")).toHaveValue("Kept through it")
    await user.click(await dialog.findByRole("button", { name: "Request changes" }))
    await waitFor(() => expect(sent).toHaveLength(2))
    expect(sent[1].heads).toEqual([{ ...HEADS[0], head_sha: NEW_SHA }, HEADS[1]])
    expect(sent[1].overall_note).toBe("Kept through it")
  })

  it("takes no second tap of the one that opened the sheet for an approval", async () => {
    const sent = record<Round>(/\/rounds$/)
    AIM.ms = 300
    try {
      const { user } = await open()
      await user.click(bar().getByRole("button", { name: "Approve" }))
      const approve = (await sheet()).getByRole("button", { name: "Settle 2 and approve" })
      await user.click(approve)
      await act(() => new Promise((r) => setTimeout(r, 350)))
      expect(sent).toHaveLength(0)
      await user.click(approve)
      await waitFor(() => expect(sent).toHaveLength(1))
      await decided("You approved this version.")
    } finally {
      AIM.ms = 0
    }
  })

  it("says in the corner that a verdict was refused after its sheet was closed", async () => {
    let release = () => {}
    const held = new Promise<void>((resolve) => (release = resolve))
    server.use(
      http.post(ROUNDS, async () => {
        await held
        return HttpResponse.json({ error: "you wrote this change" }, { status: 403 })
      }),
    )
    const { user } = await open()
    await user.click(bar().getByRole("button", { name: "Approve" }))
    const dialog = await sheet()
    await user.click(dialog.getByRole("button", { name: /and approve/ }))
    await user.click(dialog.getByRole("button", { name: "Close" }))
    release()
    expect(await screen.findByText("“Approve this change” was refused")).toBeInTheDocument()
    expect(screen.getByText("You wrote this change.")).toBeInTheDocument()
  })

  it("learns of new commits by itself, and keeps the diff that is being read", async () => {
    const { user } = await open()
    push()
    comeBack()
    expect(await bar().findByText(/This change has moved since you opened it/)).toBeInTheDocument()
    expect(bar().queryByRole("button", { name: "Approve" })).not.toBeInTheDocument()
    expect(screen.queryByText("abcabc1")).not.toBeInTheDocument()
    await user.click(bar().getByRole("button", { name: "Load the new version" }))
    expect((await screen.findAllByText("abcabc1")).length).toBeGreaterThan(0)
    expect(await bar().findByRole("button", { name: "Approve" })).toBeInTheDocument()
  })

  it("holds the verdict when a refetch finds new commits", async () => {
    const { user, queryClient } = await open()
    push()
    await act(() => queryClient.invalidateQueries({ queryKey: ["reviews"] }))
    expect(await bar().findByText(/This change has moved since you opened it/)).toBeInTheDocument()
    expect(bar().queryByRole("button", { name: "Approve" })).not.toBeInTheDocument()
    expect(screen.queryByText("abcabc1")).not.toBeInTheDocument()
    await user.click(bar().getByRole("button", { name: "Load the new version" }))
    expect((await screen.findAllByText("abcabc1")).length).toBeGreaterThan(0)
    expect(await bar().findByRole("button", { name: "Approve" })).toBeInTheDocument()
  })

  it("holds the verdict while the diff is newer than the pull request it knows", async () => {
    db.reviewDiffs[SERVER] = { ...db.reviewDiffs[SERVER], head_sha: NEW_SHA }
    const user = userEvent.setup()
    await renderApp("/projects/p1/reviews/3")
    expect(await screen.findByText("GitHub has newer commits than this page knows of.")).toBeInTheDocument()
    expect(bar().queryByRole("button", { name: "Approve" })).not.toBeInTheDocument()
    push()
    await user.click(bar().getByRole("button", { name: "Load the new version" }))
    await waitFor(() => expect(bar().getByRole("button", { name: "Approve" })).toBeEnabled())
  })

  it("says why the server refused, and lets the person try again", async () => {
    server.use(http.post(ROUNDS, () => HttpResponse.json({ error: "self-approval: actor-1 holds the lease of task WL-61" }, { status: 403 }), { once: true }))
    const { user } = await open()
    await user.click(bar().getByRole("button", { name: "Approve" }))
    const dialog = await sheet()
    await user.click(dialog.getByRole("button", { name: /and approve/ }))
    expect(await dialog.findByRole("alert")).toHaveTextContent("Self-approval: actor-1 holds the lease of task WL-61.")
    await user.click(dialog.getByRole("button", { name: /and approve/ }))
    expect(await decided("You approved this version.")).toBeInTheDocument()
  })
})

describe("what cannot be shown", () => {
  it("works without a diff GitHub would not give, and points to it", async () => {
    delete db.reviewDiffs[SERVER]
    await open()
    expect(await screen.findByText("GitHub could not be read, so this diff is not shown.")).toBeInTheDocument()
    expect(screen.getByRole("link", { name: "GitHub" })).toHaveAttribute("href", expect.stringContaining("https://github.com/sunstoneinstitute/worklode/pull/1251"))
    expect(screen.getByText("ProjectReviews.tsx")).toBeInTheDocument()
    expect(findings().getAllByRole("button", { name: "Reply" })).toHaveLength(5)
  })

  it("says when a diff is too large", async () => {
    server.use(http.get("/api/v1/reviews/:id/diff", () => HttpResponse.json({ error: "the diff is too large" }, { status: 413 })))
    await open()
    expect(screen.getAllByText(/This diff is too large to show here/)).toHaveLength(2)
    expect(screen.queryByRole("button", { name: "Try again" })).not.toBeInTheDocument()
  })

  it("shows the server's words when the review may not be read", async () => {
    server.use(http.get("/api/v1/reviews/:id", () => HttpResponse.json({ error: "task.read is not granted" }, { status: 403 })))
    await renderApp("/projects/p1/reviews/3")
    expect(await screen.findByRole("alert")).toHaveTextContent("task.read is not granted")
  })

  it("has nothing to approve without a pull request", async () => {
    Object.assign(change(), { pulls: [], threads: [], rounds: [], gate: { mode: "enforce", state: "missing", summary: "No open pull request" } })
    await renderApp("/projects/p1/reviews/3")
    expect(await screen.findByText(/This change has no open pull request/)).toBeInTheDocument()
    expect(screen.queryByText(/^No open pull request/)).not.toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "Approve" })).not.toBeInTheDocument()
  })

  it("shows a pull request that opens while the page is up, and then holds still", async () => {
    const pulls = change().pulls
    change().pulls = []
    const { queryClient } = await renderApp("/projects/p1/reviews/3")
    await screen.findByText(/This change has no open pull request/)
    change().pulls = pulls
    await act(() => queryClient.invalidateQueries({ queryKey: ["reviews"] }))
    await waitFor(() => expect(bar().getByRole("button", { name: "Approve" })).toBeEnabled())
    push()
    await act(() => queryClient.invalidateQueries({ queryKey: ["reviews"] }))
    expect(await bar().findByText(/This change has moved since you opened it/)).toBeInTheDocument()
  })

  it("only reads once the review is closed", async () => {
    Object.assign(change(), { state: "closed", closed_at: "2026-12-01T10:00:00Z" })
    await renderApp("/projects/p1/reviews/3")
    expect(await screen.findByText(/This review is closed/)).toBeInTheDocument()
    expect(screen.queryByText(/Why a person must approve/)).not.toBeInTheDocument()
    expect(await screen.findByText(CHECK_HEADS)).toBeInTheDocument()
    expect(screen.queryByRole("button", { name: /^(Approve|Request changes|Reply|Resolve)$/ })).not.toBeInTheDocument()
  })

  it("shows what was typed when the review closes before it was sent", async () => {
    const { user, queryClient } = await open()
    await user.click(screen.getByText(CHECK_HEADS))
    await user.type(screen.getByRole("textbox", { name: "Comment" }), "A comment")
    await user.click(bar().getByRole("button", { name: "Approve" }))
    const dialog = await sheet()
    await user.type(dialog.getByLabelText("Note (optional)"), "A note")
    await user.click(dialog.getByRole("button", { name: "Close" }))
    Object.assign(change(), { state: "closed", closed_at: "2026-12-01T10:00:00Z" })
    await act(() => queryClient.invalidateQueries({ queryKey: ["reviews"] }))
    const left = within(await screen.findByRole("region", { name: "Not sent" }))
    expect(left.getByRole("heading", { name: "Not sent before the review closed" })).toBeInTheDocument()
    expect(left.getByText("A comment")).toBeInTheDocument()
    expect(left.getByText("A note")).toBeInTheDocument()
    await user.click(left.getAllByRole("button", { name: "Discard it" })[0])
    await user.click(left.getByRole("button", { name: "Discard it" }))
    expect(screen.queryByRole("region", { name: "Not sent" })).not.toBeInTheDocument()
  })
})
