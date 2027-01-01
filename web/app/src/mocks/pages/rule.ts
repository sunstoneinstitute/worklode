import { http, HttpResponse, delay } from "msw"
import type { components } from "@/api/schema"
import { refuseChanged, shaOf } from "../as-read"
import { db } from "../db"
import { asBlocks, ruleByRef } from "../handlers"
import type { Ok } from "../typed"

// The rule page's reads and Accept (WL-REQ-1756). The rule itself is in
// db.rules; its older versions and what hangs on it are here.

const LATENCY_MS = import.meta.env.MODE === "test" ? 0 : 150

type Detail = Ok<"/api/v1/rules/{id}", "get">
type Version = { version: number; heading: string; body: string; created_at: string; accepted: boolean }

function seed() {
  return {
    /** Versions before the newest one, by rule id, newest first */
    older: {
      11: [{ version: 1, heading: "One icon set", body: "Every icon comes from one set.\n", created_at: "2026-09-01T09:00:00Z", accepted: true }],
    } as Record<number, Version[]>,
    /** What the detail answers beside the rule, by rule id */
    details: {
      11: {
        body: "Every icon comes from one font.\n\nA page never loads an icon as an image.\n",
        version: 2,
        owner: "actor-1",
        tags: ["design"],
        created_at: "2026-10-05T10:30:00Z",
        arranged_in: [{ doc: 2, doc_ref: "WL-SPEC-4", anchor: "sec-2", position: 1, depth: 2, rule_version: 1 }],
        covered_by: [
          { doc: 3, doc_ref: "WL-PLAN-5", status: "accepted" },
          { doc: 6, doc_ref: "WL-PLAN-6", status: "superseded" },
        ],
        governed_tasks: [{ id: "WL-2", title: "Audit icon set", state: "ready", source: "plan", rule_version: 1 }],
        edges: [
          { type: "refines", from: "WL-RULE-11", from_heading: "One icon font", to: "WL-REQ-10", to_heading: "Launch copy is reviewed", source: "manual" },
          { type: "supersedes", from: "WL-REQ-13", from_heading: "Copy needs two reviews", to: "WL-RULE-11", to_heading: "One icon font", source: "derived" },
        ],
      },
    } as Record<number, Partial<Detail>>,
  }
}

export const rulePages = seed()
export const reset = () => void Object.assign(rulePages, seed())

function detail(ref: string): Detail | undefined {
  const rule = ruleByRef(ref)
  if (!rule) return undefined
  const more = rulePages.details[rule.id ?? 0]
  const older = rulePages.older[rule.id ?? 0] ?? []
  const full: Detail = { version: 1, body: "", owner: "", tags: [], arranged_in: [], covered_by: [], governed_tasks: [], edges: [], ...more, ...rule }
  // A rule can be withdrawn or superseded while its newest version is a draft
  full.last_accepted_version = full.status === "accepted" ? full.version : older.find((v) => v.accepted)?.version
  if (full.status !== "draft") return full
  const draft = { substantive: (full.version ?? 1) > 1, sha256: shaOf([full.heading, full.body]) }
  const accept: Detail["accept"] = !db.me.id
    ? { allowed: false, reason: "sign in to accept", ...draft }
    : full.owner && full.owner !== db.me.id
      ? { allowed: false, reason: `Only ${full.owner}, who owns it, can accept this draft.`, ...draft }
      : { allowed: true, ...draft }
  return { ...full, accept }
}

const isAccepted = (rule: Detail) => rule.last_accepted_version === rule.version
const notFound = () => HttpResponse.json({ error: "rule not found" }, { status: 404 })

export const handlers = [
  http.get("/api/v1/rules/:id", async ({ params, request }) => {
    await delay(LATENCY_MS)
    const rule = detail(String(params.id))
    if (!rule) return notFound()
    const body: Detail = { ...rule, ...(await asBlocks(request, rule.body ?? "")) }
    return HttpResponse.json(body)
  }),

  http.get("/api/v1/rules/:id/versions", async ({ params }) => {
    await delay(LATENCY_MS)
    const rule = detail(String(params.id))
    if (!rule) return notFound()
    const newest = { version: rule.version, heading: rule.heading, created_at: rule.created_at, accepted: isAccepted(rule) }
    const older = (rulePages.older[rule.id ?? 0] ?? []).map(({ version, heading, created_at, accepted }) => ({ version, heading, created_at, accepted }))
    const body: Ok<"/api/v1/rules/{id}/versions", "get"> = [newest, ...older]
    return HttpResponse.json(body)
  }),

  http.get("/api/v1/rules/:id/versions/:n", async ({ params, request }) => {
    await delay(LATENCY_MS)
    const rule = detail(String(params.id))
    if (!rule) return notFound()
    const n = Number(params.n)
    const named = n === rule.version ? { ...rule, accepted: isAccepted(rule) } : (rulePages.older[rule.id ?? 0] ?? []).find((v) => v.version === n)
    if (!named) return HttpResponse.json({ error: "rule version not found" }, { status: 404 })
    const body: Ok<"/api/v1/rules/{id}/versions/{n}", "get"> = {
      ...rule, version: n, heading: named.heading, body: named.body, accepted: named.accepted, ...(await asBlocks(request, named.body ?? "")),
    }
    return HttpResponse.json(body)
  }),

  http.post("/api/v1/rules/:id/accept", async ({ params, request }) => {
    await delay(LATENCY_MS)
    const rule = ruleByRef(String(params.id))
    const { accept, version } = detail(String(params.id)) ?? {}
    const read = (await request.json()) as components["schemas"]["AcceptRuleInput"]
    if (!rule) return notFound()
    if (!accept) return HttpResponse.json({ error: "only a draft rule can be accepted" }, { status: 422 })
    if (!accept.allowed) return HttpResponse.json({ error: accept.reason }, { status: 403 })
    if (read.version !== version || read.sha256 !== accept.sha256) return refuseChanged("accepted", rule.ref!)
    rule.status = "accepted"
    const body: Ok<"/api/v1/rules/{id}/accept", "post"> = rule
    return HttpResponse.json(body)
  }),
]
