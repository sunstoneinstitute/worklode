import { describe, expect, it } from "vitest"
import type { ReviewThread } from "@/api/queries"
import { collapsedReason, commentRow, covers, findRow, headsOf, placeThreads, rowLine, sortThreads, verdictOf } from "./change"
import { type DiffFile, parseDiff } from "./diff"

const diff = (path: string, body: string, counts: string) => parseDiff(`diff --git a/${path} b/${path}
--- a/${path}
+++ b/${path}
@@ ${counts} @@
${body}
`)[0]

const file: DiffFile = diff("x.go", " package x\n-old line\n+new line\n \n+\treturn err\n }\n+\treturn err", "-1,4 +1,6")
const pull = { repo: "o/r", number: 1, head_sha: "a", base_ref: "main" }

describe("findRow", () => {
  it("goes to the numbered line of the anchor's side", () => {
    expect(findRow(file, { side: "additions", line: 2, text: "new line" })).toBe(3)
    expect(findRow(file, { side: "deletions", line: 2, text: "old line" })).toBe(2)
  })
  it("follows the text to its new line, unless it is there twice", () => {
    expect(findRow(file, { side: "additions", line: 40, text: "new line" })).toBe(3)
    expect(findRow(file, { side: "additions", line: 40, text: "\treturn err" })).toBeNull()
    expect(findRow(file, { side: "additions", line: 4, text: "return err" })).toBe(5)
  })
  it("finds nothing when the line now reads otherwise", () => {
    expect(findRow(file, { side: "additions", line: 2, text: "gone" })).toBeNull()
  })
})

describe("rows a comment can go on", () => {
  it("skips the heading and blank lines", () => {
    expect(rowLine(file.rows[0])).toBeNull()
    expect(rowLine(file.rows[4])).toBeNull()
    expect(rowLine(file.rows[2])).toEqual({ side: "deletions", line: 2, text: "old line" })
    expect(commentRow(file.rows, 3, 1)).toBe(5)
    expect(commentRow(file.rows, 1, -1)).toBeNull()
  })
})

describe("placeThreads", () => {
  const thread = (id: number, anchor: ReviewThread["anchor"]): ReviewThread => ({ id, anchor })
  it("prefers the pull request that has the line, and leaves out what no diff has", () => {
    const other = diff("x.go", "+something", "-0,0 +1")
    const places = placeThreads(
      [
        thread(1, { repo: "o/r", path: "x.go", side: "additions", line: 2, anchor_text: "new line" }),
        thread(2, { repo: "o/r", path: "x.go", side: "additions", line: 9, anchor_text: "gone" }),
        thread(3, { repo: "o/r", path: "y.go", side: "additions", line: 1, anchor_text: "x" }),
        thread(4, { repo: "o/other", path: "x.go", side: "additions", line: 2, anchor_text: "new line" }),
      ],
      [
        { key: "o/r#1", repo: "o/r", files: [other] },
        { key: "o/r#2", repo: "o/r", files: [file] },
      ],
    )
    expect(Object.fromEntries(places)).toEqual({ 1: { pull: "o/r#2", path: "x.go", row: 3 }, 2: { pull: "o/r#1", path: "x.go", row: null } })
  })
})

describe("heads", () => {
  it("covers a change only at the same commit and base branch", () => {
    expect(covers([pull], [pull])).toBe(true)
    expect(covers([pull], [{ ...pull, head_sha: "b" }])).toBe(false)
    expect(covers([pull], [{ ...pull, base_ref: "next" }])).toBe(false)
    expect(covers([pull], [pull, { ...pull, number: 2 }])).toBe(false)
    expect(covers(undefined, [pull])).toBe(false)
  })
  it("names nothing but the head in a verdict", () => {
    expect(headsOf([{ ...pull, title: "T", url: "u", author: "a", draft: true }])).toEqual([pull])
  })
  it("reads the caller's verdict on these commits only", () => {
    const rounds = [
      { actor: "me", verdict: "approved", heads: [pull] },
      { actor: "you", verdict: "approved", heads: [pull] },
      { actor: "me", verdict: "changes_requested", heads: [{ ...pull, head_sha: "b" }] },
    ]
    expect(verdictOf(rounds, "me", [pull])).toBe("approved")
    expect(verdictOf(rounds, "me", [{ ...pull, head_sha: "c" }])).toBeUndefined()
  })
})

it("sorts threads by what they ask, settled ones apart", () => {
  const sorted = sortThreads([
    { id: 1, intent: "note", status: "open" },
    { id: 2, intent: "change_request", status: "open" },
    { id: 3, intent: "question", status: "open" },
    { id: 4, intent: "change_request", status: "resolved" },
    { id: 5, intent: "note", status: "obsolete" },
  ])
  expect([sorted.blocking, sorted.questions, sorted.notes, sorted.settled].map((ts) => ts.map((t) => t.id))).toEqual([[2], [3], [1], [4, 5]])
})

it("starts a generated or long file collapsed", () => {
  const lines = (n: number) => Array.from({ length: n }, (_, i) => `+l${i}`).join("\n")
  expect(collapsedReason(diff("a.go", lines(400), "-0,0 +1,400"))).toBe("")
  expect(collapsedReason(diff("a.go", lines(401), "-0,0 +1,401"))).toBe("Large")
  expect(collapsedReason(diff("go.sum", lines(1), "-0,0 +1"))).toBe("Generated")
})
