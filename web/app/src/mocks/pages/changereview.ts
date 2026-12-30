import { HttpResponse, delay, http } from "msw"
import type { components } from "@/api/schema"
import { parseDiff } from "@/review/diff"
import { type ReviewThread, db } from "../db"
import type { Ok } from "../typed"

const LATENCY_MS = import.meta.env.MODE === "test" ? 0 : 150

const reviewOf = (id: unknown) => db.reviews.find((r) => String(r.id) === id)
const threadOf = (id: unknown, tid: unknown) => reviewOf(id)?.threads?.find((t) => String(t.id) === tid)
const refuse = (status: number, error: string) => HttpResponse.json({ error }, { status })

/** The reads and writes of a change review, refusing what the server refuses */
export const handlers = [
  http.get("/api/v1/reviews/:id/diff", async ({ params, request }) => {
    await delay(LATENCY_MS)
    if (!reviewOf(params.id)) return refuse(404, "not found")
    const query = new URL(request.url).searchParams
    const [repo, number] = [query.get("repo") ?? "", Number(query.get("number"))]
    const diff = db.reviewDiffs[`${repo}#${number}`]
    if (!diff) return refuse(502, "github could not be read: 502 Bad Gateway")
    const body: Ok<"/api/v1/reviews/{id}/diff", "get"> = { repo, number, ...diff }
    return HttpResponse.json(body)
  }),

  // As the server does: the first repository of the change that has the path
  http.get("/api/v1/reviews/:id/blob", async ({ params, request }) => {
    await delay(LATENCY_MS)
    const path = new URL(request.url).searchParams.get("path")
    for (const pull of reviewOf(params.id)?.pulls ?? []) {
      const file = parseDiff(db.reviewDiffs[`${pull.repo}#${pull.number}`]?.diff ?? "").find((f) => f.path === path && f.status !== "deleted")
      if (!file?.newBlob) continue
      const body: Ok<"/api/v1/reviews/{id}/blob", "get"> = { repo: pull.repo, sha: file.newBlob.padEnd(40, "0") }
      return HttpResponse.json(body)
    }
    return refuse(404, `${path} not found`)
  }),

  http.post("/api/v1/reviews/:id/threads", async ({ params, request }) => {
    await delay(LATENCY_MS)
    const review = reviewOf(params.id)
    if (!review) return refuse(404, "not found")
    const input = (await request.json()) as components["schemas"]["OpenThreadInput"]
    const a = input.anchor ?? {}
    if (!a.repo || !a.path || !a.side || !a.line || !a.anchor_text || !a.blob_sha || !input.body) {
      return refuse(422, "a change thread anchors to a repo, path, side (additions or deletions), line, anchor_text and blob_sha")
    }
    const id = Math.max(100, ...db.reviews.flatMap((r) => r.threads ?? []).map((t) => t.id ?? 0)) + 1
    const now = new Date().toISOString()
    const thread: ReviewThread = {
      id, review: review.id, anchor: a, intent: input.intent, status: "open", author: db.me.id, created_at: now,
      messages: [{ id, thread: id, seq: 1, author: db.me.id, role: "reviewer", body: input.body, created_at: now }],
    }
    review.threads = [...(review.threads ?? []), thread]
    return HttpResponse.json(thread, { status: 201 })
  }),

  http.post("/api/v1/reviews/:id/threads/:tid/messages", async ({ params, request }) => {
    await delay(LATENCY_MS)
    const thread = threadOf(params.id, params.tid)
    if (!thread) return refuse(404, "not found")
    const input = (await request.json()) as components["schemas"]["ThreadReplyInput"]
    const seq = (thread.messages?.length ?? 0) + 1
    const message = { id: 1000 * (thread.id ?? 0) + seq, thread: thread.id, seq, author: db.me.id, role: "reviewer", body: input.body, created_at: new Date().toISOString() }
    thread.messages = [...(thread.messages ?? []), message]
    return HttpResponse.json(message, { status: 201 })
  }),

  http.post("/api/v1/reviews/:id/threads/:tid/resolve", async ({ params }) => {
    await delay(LATENCY_MS)
    const thread = threadOf(params.id, params.tid)
    if (!thread) return refuse(404, "not found")
    Object.assign(thread, { status: "resolved", resolved_by: db.me.id, resolved_at: new Date().toISOString() })
    return HttpResponse.json(thread)
  }),

  // 409 when a head has moved, 422 when an approval leaves a change request open
  http.post("/api/v1/reviews/:id/rounds", async ({ params, request }) => {
    await delay(LATENCY_MS)
    const review = reviewOf(params.id)
    if (!review) return refuse(404, "not found")
    const input = (await request.json()) as components["schemas"]["ReviewRoundInput"]
    const heads = (list: components["schemas"]["ReviewHead"][] = []) => list.map((h) => [h.repo, h.number, h.head_sha, h.base_ref].join(" ")).sort().join("\n")
    if (heads(input.heads) !== heads(review.pulls)) return refuse(409, "a pull request of this change has moved; read it again")
    const blocking = (review.threads ?? []).filter((t) => t.status === "open" && t.intent === "change_request")
    const left = blocking.filter((t) => !input.resolve?.includes(t.id ?? 0))
    if (input.verdict === "approved" && left.length) return refuse(422, `review ${review.id} cannot be approved while change_request threads ${left.map((t) => t.id).join(", ")} are open`)
    const now = new Date().toISOString()
    for (const t of blocking) if (!left.includes(t)) Object.assign(t, { status: "resolved", resolved_by: db.me.id, resolved_at: now })
    review.round = (review.round ?? 0) + 1
    review.rounds = [...(review.rounds ?? []), { review: review.id, round: review.round, actor: db.me.id, client: input.client, base_ref: review.base_ref, verdict: input.verdict, overall_note: input.overall_note, submitted_at: now, heads: input.heads }]
    review.state = input.verdict
    const approved = input.verdict === "approved"
    review.gate = { mode: review.gate?.mode, state: approved ? "approved" : "rejected", summary: `${db.me.id} ${approved ? "approved" : "requested changes on"} these commits.` }
    return HttpResponse.json(review, { status: 201 })
  }),
]
