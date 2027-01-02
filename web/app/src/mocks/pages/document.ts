import { HttpResponse, http } from "msw"
import type { components } from "@/api/schema"
import { refuseChanged, shaOf } from "../as-read"
import { db } from "../db"
import type { Ok } from "../typed"

type DocPage = Ok<"/api/v1/docs/page", "get">
type DocVersionPage = Ok<"/api/v1/docs/page/version", "get">
type Block = components["schemas"]["EditorBlock"]
type Draft = components["schemas"]["DocDraft"]
type AcceptInput = components["schemas"]["AcceptDocRulesInput"]
type AsRead = components["schemas"]["AcceptDocInput"]

const DAY = 86_400_000
const at = (day: number) => new Date(Date.UTC(2026, 9, 1, 9) + day * DAY).toISOString()

const encoder = new TextEncoder()

/**
 * Sections cut from `body`, one paragraph each, with their byte offsets, as
 * the server cuts them. A heading is `## 2. Text {#sec-2}`.
 */
export function cut(body: string): NonNullable<NonNullable<DocPage["text"]>["sections"]> {
  const bytes = (chars: number) => encoder.encode(body.slice(0, chars)).length
  return [...body.matchAll(/^(#{2,6}) (.*?) \{#(\S+)\}\n\n(?:([^#\n].*)\n)?/gm)].map((m) => {
    const start = m.index
    const text = m[4]
    const from = text ? bytes(start + m[0].lastIndexOf(text)) : 0
    return {
      anchor: m[3],
      level: m[1].length,
      heading: [{ type: "text", text: m[2], offset: bytes(start) + m[1].length + 1 }],
      blocks: text ? [paragraph(text, from)] : undefined,
    }
  })
}

const paragraph = (text: string, offset = 0): Block => ({ type: "paragraph", content: [{ type: "text", text, offset }], range: { start: offset, end: offset + encoder.encode(text).length } })

const ICON_BODY = [
  "# Icon set",
  "",
  "One set of icons for every page.",
  "",
  "## 1. Scope {#sec-1}",
  "",
  "Icons in the web app, not on the site.",
  "",
  "## 2. One font {#sec-2}",
  "",
  "Every page draws its icons from a [[Glyph]] font.",
  "",
  "### 2.1 Sizes {#sec-2.1}",
  "",
  "Two sizes, 16 and 24.",
  "",
].join("\n")

const PARTY_BODY = `# Launch party

Cake, then speeches.

### Task 1 — Order the cake {#task-1}

A cake for forty.
`

function seed(): DocPage[] {
  const icons = cut(ICON_BODY)
  icons[1] = {
    ...icons[1],
    rule: { ref: "WL-RULE-11", path: "/projects/p1/rule/11", edit_path: "/projects/p1/rule/11/edit", kind: "invariant", status: "accepted", draft: 3 },
    amendments: [
      { ref: "WL-REQ-10", arranged_at: "WL-SPEC-3#sec-4", heading: [{ type: "text", text: "Print is different", offset: 0 }], blocks: [paragraph("A printed page may use drawings.")] },
    ],
    pending: [{ ref: "WL-REQ-13" }],
  }
  icons[2] = { ...icons[2], rule: { ref: "WL-REQ-12", path: "/projects/p1/rule/12", edit_path: "/projects/p1/rule/12/edit", kind: "requirement", status: "draft" } }
  return [
    {
      id: 2,
      project: "p1",
      project_key: "WL",
      ref: "WL-SPEC-4",
      kind: "spec",
      number: 4,
      slug: "icon-set",
      title: "Icon set",
      status: "accepted",
      version: 2,
      issued: "2026-10-02",
      owner: "ada",
      created_by: "bob",
      generated_by_task: "WL-1",
      created_at: at(0),
      updated_at: at(1),
      body: ICON_BODY,
      path: "/projects/p1/spec/4",
      contents: [
        { anchor: "sec-1", number: "1", heading: "Scope", depth: 2, position: 0, last_revised_in: 1, published: true },
        { anchor: "sec-2", number: "2", heading: "One font", depth: 2, position: 1, last_revised_in: 2, published: true, rule: "WL-RULE-11", rule_status: "accepted", pending: 3 },
        { anchor: "sec-2.1", number: "2.1", heading: "Sizes", depth: 3, position: 2, last_revised_in: 2, published: false, rule: "WL-REQ-12", rule_status: "draft" },
      ],
      text: { folded: true, preamble: [paragraph("One set of icons for every page.", 12)], sections: icons },
      notes: [{ id: 1, doc: 2, anchor: "sec-1", body: "Say why.", created_by: "stig", created_at: at(2), task: "WL-2", blocks: [paragraph("Say why.")] }],
      relations: {
        out: [
          { type: "requires", label: "WL-SPEC-3#sec-2 Launch plan", url: "/projects/p1/spec/3#sec-2", anchor: "sec-1" },
          { type: "references", label: "the brand book" },
        ],
        in: [{ type: "isCoveredBy", label: "WL-PLAN-5 Launch rollout", url: "/projects/p1/plan/5" }],
      },
      versions: [
        { version: 2, title: "Icon set", issued: "2026-10-02", created_at: at(1), accepted: true },
        { version: 1, title: "Icons", issued: "", created_at: at(0) },
      ],
    },
    {
      id: 7,
      project: "p1",
      project_key: "WL",
      ref: "WL-PLAN-7",
      kind: "plan",
      number: 7,
      slug: "launch-party",
      title: "Launch party",
      status: "draft",
      version: 1,
      owner: "ada",
      created_by: "ada",
      created_at: at(4),
      updated_at: at(4),
      reviewers: ["bob", "stig"],
      reviewers_awaiting: ["stig"],
      reviews: [
        { reviewer: "bob", state: "approved", version: "1", approval: 30, by: "bob", at: at(4) },
        { reviewer: "stig", state: "awaiting", version: "1", approval: 31 },
      ],
      body: PARTY_BODY,
      path: "/projects/p1/plan/7",
      edit_path: "/projects/p1/plan/7/edit",
      accept: { allowed: true },
      publish: { allowed: true, tasks: [{ id: "WL-8", title: "Order the cake", state: "draft" }, { id: "WL-9", title: "Write the speech", state: "draft" }] },
      approvals: [
        {
          id: 31, entity_kind: "doc", entity_id: "doc:7", entity_ref: "WL-PLAN-7", title: "Launch party", url: "/projects/p1/plan/7", project: "p1", project_name: "Website",
          subject_revision: "1", lane: "stig", state: "awaiting", required_actor: "stig", required_actor_name: "Stig", created_at: at(4), decide: { allowed: true },
        },
      ],
      text: { folded: true, preamble: [paragraph("Cake, then speeches.", 16)], sections: cut(PARTY_BODY) },
      relations: {},
      versions: [{ version: 1, title: "Launch party", issued: "", created_at: at(4) }],
    },
  ]
}

/** Opens a candidate revision of the spec, which its page then shows as changes */
export function openCandidate({ onRequest }: { onRequest?: boolean } = {}) {
  Object.assign(docPages[0], {
    candidate: { created_by: "bob", created_at: at(3), accept: { allowed: true } },
    compare: { from: 2, to: 3, candidate: true, on_request: onRequest },
  })
}

const DRAFTS: Draft[] = [
  { rule: "WL-RULE-11", path: "/projects/p1/rule/11", anchor: "sec-2", number: "2", heading: "One font", version: 3, sha256: "a1", authors: ["bob", "ada"], owner: "ada", mine: true },
  { rule: "WL-REQ-12", path: "/projects/p1/rule/12", anchor: "sec-2.1", number: "2.1", heading: "Sizes", version: 2, sha256: "b1", authors: ["stig"], owner: "stig", mine: false },
]
/** What the drafts say in place of the spec's words */
const DRAFT_WORDS: [string, string][] = [
  ["Every page draws", "Every page must draw"],
  ["16 and 24", "16 and 28"],
]
const drafted = (text: string) => DRAFT_WORDS.reduce((all, [old, now]) => all.replace(old, now), text)
let opensOn: DocPage["view"]

/** Gives two rules of the spec a newer draft. `view` is what its page opens on for the viewer, `owns` the rules they may accept. */
export function openDrafts({ view, owns = ["WL-RULE-11"] }: { view?: DocPage["view"]; owns?: string[] } = {}) {
  opensOn = view
  docPages[0].drafts = {
    rules: DRAFTS.map((draft) => ({ ...draft, mine: owns.includes(draft.rule!) })),
    accept: owns.length ? { allowed: true } : { allowed: false, reason: "only a rule's owner accepts its draft, and you own none of these rules" },
  }
  for (const section of docPages[0].text?.sections ?? []) {
    const draft = DRAFTS.find(({ rule }) => rule === section.rule?.ref)
    if (draft) Object.assign(section.rule!, { draft: draft.version, authors: draft.authors })
  }
}

/** The text an open candidate revision would land */
const candidateOf = (page: DocPage) => (page.body ?? "").replace("16 and 24", "16 and 32")

/** The hash of what accepting `body` puts into force: the newest drafts of the rules with it */
const inForce = (page: DocPage, body = page.body) => shaOf(page.drafts ? [body, page.drafts.rules?.map(({ rule, sha256 }) => [rule, sha256])] : body)

/** The page with what each act on it sends back, and the drafts an accept takes along */
function hashed(page: DocPage): DocPage {
  const drafts = page.drafts?.rules?.map(({ rule }) => rule!)
  const { accept, candidate, publish } = page
  return {
    ...page,
    accept: accept && { drafts, ...accept, sha256: inForce(page) },
    candidate: candidate && { ...candidate, accept: { drafts, ...candidate.accept, sha256: inForce(page, candidateOf(page)) } },
    publish: publish && { ...publish, sha256: shaOf(publish.tasks) },
    approvals: page.approvals?.map((approval) => ({ ...approval, text_sha256: shaOf(page.body), decision_sha256: shaOf("none yet") })),
  }
}

/** The page as the server shows it in a view: the one asked for, or the one it opens on */
function inView(stored: DocPage, asked: string | null): DocPage {
  const page = hashed(stored)
  const known = asked === "revision" ? page.compare : asked === "drafts" || asked === "changes" ? page.drafts : undefined
  const view = asked ? (known ? asked : "published") : ((page.drafts ? opensOn : undefined) ?? (page.compare && !page.compare.on_request ? "revision" : "published"))
  if (view !== "drafts") return { ...page, view }
  const sections = page.text?.sections?.map((section) => {
    if (!page.drafts?.rules?.some(({ rule }) => rule === section.rule?.ref)) return section
    return { ...section, rule: { ...section.rule, status: "draft", shows_draft: true }, blocks: JSON.parse(drafted(JSON.stringify(section.blocks))) as Block[] }
  })
  return { ...page, view, text: { ...page.text, sections } }
}

/** The documents with a full page; every other one in `db.docs` gets a bare one */
export let docPages = seed()

export function reset() {
  docPages = seed()
  opensOn = undefined
}

function find(url: URL): DocPage | undefined {
  const q = url.searchParams
  const path = q.get("id") ? `/docs/${q.get("id")}` : `/projects/${q.get("project")}/${q.get("kind")}/${q.get("number")}`
  const page = docPages.find((p) => p.path === path)
  if (page) return page
  const doc = db.docs.find((d) => `/projects/${d.project}/${d.kind}/${d.ref?.split("-").at(-1)}` === path)
  return doc && { ...doc, version: 1, created_by: "ada", created_at: doc.updated_at, path, text: { folded: true }, relations: {} }
}

/** A whole body's headings and paragraphs, as a comparison reads them: a rule's heading ends with its ref */
function whole(page: DocPage, body = page.body ?? ""): Block[] {
  const refs = Object.fromEntries((page.contents ?? []).map((s) => [s.anchor, s.rule]))
  return body
    .split("\n\n")
    .map((part) => part.trim())
    .filter(Boolean)
    .map((part) => {
      const heading = /^(#+) (.*?)(?: \{#(\S+)\})?$/.exec(part)
      if (!heading) return paragraph(part)
      return { type: "heading", props: { level: heading[1].length, anchor: heading[3] ?? "" }, content: [{ type: "text", text: heading[2] + (refs[heading[3]] ? ` (${refs[heading[3]]})` : ""), offset: 0 }] }
    })
}

const notFound = () => HttpResponse.json({ error: "not found" }, { status: 404 })
const ok = () => HttpResponse.json({})

// A task page's Publish names a task, not a plan: undefined leaves it to that page's mock
export const handlers = [
  http.get("/api/v1/docs/page", ({ request }) => {
    const url = new URL(request.url)
    const page = find(url)
    if (!page) return notFound()
    if (url.searchParams.get("body") !== "source") return HttpResponse.json<DocPage>(inView(page, url.searchParams.get("view")))
    const sections = page.text?.sections?.map((s) => ({ ...s, amendments: undefined, pending: undefined, task: undefined }))
    return HttpResponse.json<DocPage>({ ...hashed(page), view: "published", text: { ...page.text, folded: false, sections } })
  }),
  http.get("/api/v1/docs/page/version", ({ request }) => {
    const url = new URL(request.url)
    const page = find(url)
    const version = page?.versions?.find((v) => v.version === Number(url.searchParams.get("version")))
    if (!page || !version) return notFound()
    return HttpResponse.json<DocVersionPage>({
      doc: { ...page, body: "" },
      path: page.path,
      ...version,
      current: version.version === page.version,
      text: { folded: false, sections: cut("## 1. Scope {#sec-1}\n\nIcons, wherever they are.\n") },
    })
  }),
  http.get("/api/v1/docs/:id", ({ params, request }) => {
    const page = docPages.find((p) => p.id === Number(params.id))
    if (page?.body === undefined) return undefined
    const which = new URL(request.url).searchParams.get("body")
    const body = which === "candidate" ? candidateOf(page) : which === "drafts" ? drafted(page.body) : page.body
    return HttpResponse.json({ blocks: whole(page, body), body_sha256: shaOf(body) })
  }),
  http.get("/api/v1/docs/:id/versions/:n", ({ params }) => {
    const page = docPages.find((p) => p.id === Number(params.id))
    if (!page?.versions?.some((v) => v.version === Number(params.n))) return notFound()
    const body = page.body ?? ""
    return HttpResponse.json({ blocks: whole(page, Number(params.n) === page.version ? body : body.replace("Two sizes", "Three sizes")), body_sha256: `v${params.n}` })
  }),
  http.post("/api/v1/docs/:id/accept", async ({ params, request }) => {
    const page = docPages.find((p) => p.id === Number(params.id))
    if (!page) return notFound()
    const read = (await request.json()) as AsRead
    if (read.version !== page.version || read.sha256 !== inForce(page)) return refuseChanged("accepted", page.ref!)
    Object.assign(page, { status: "accepted", accept: undefined, drafts: undefined })
    return ok()
  }),
  http.post("/api/v1/docs/:id/revision/accept", async ({ params, request }) => {
    const page = docPages.find((p) => p.id === Number(params.id))
    if (!page) return notFound()
    const read = (await request.json()) as AsRead
    if (read.version !== page.version || read.sha256 !== inForce(page, candidateOf(page))) return refuseChanged("accepted", page.ref!)
    Object.assign(page, { version: 3, candidate: undefined, compare: undefined, drafts: undefined })
    return ok()
  }),
  http.post("/api/v1/docs/:id/rules/accept", async ({ params, request }) => {
    const page = docPages.find((p) => p.id === Number(params.id))
    if (!page?.drafts) return notFound()
    const sent = ((await request.json()) as AcceptInput).rules ?? []
    const drafts = page.drafts.rules ?? []
    const changed = sent.filter((s) => !drafts.some((d) => d.rule === s.rule && d.version === s.version && d.sha256 === s.sha256)).map((s) => s.rule!)
    if (changed.length > 0) return HttpResponse.json({ error: "nothing was accepted", rules: changed }, { status: 409 })
    const left = drafts.filter((d) => !sent.some((s) => s.rule === d.rule))
    page.version! += 1
    page.drafts = left.length ? { rules: left, accept: { allowed: false, reason: "you own none of these rules" } } : undefined
    return HttpResponse.json({ rules: sent.map((s) => s.rule!), specs: [{ ref: page.ref!, version: page.version! }] })
  }),
  http.post("/api/v1/projects/:id/tasks/publish", async ({ request }) => {
    const { plan, sha256 } = (await request.clone().json()) as components["schemas"]["TaskPublishInput"]
    const page = docPages.find((p) => p.id === plan)
    if (!page) return undefined
    if (sha256 !== shaOf(page.publish?.tasks)) return refuseChanged("published", page.ref!, `the draft tasks of ${page.ref} changed after you read them`)
    page.publish = undefined
    return ok()
  }),
  http.post("/api/v1/approvals/:id/decide", async ({ params, request }) => {
    const page = docPages.find((p) => p.approvals?.some((a) => a.id === Number(params.id)))
    if (!page) return undefined
    const { text_sha256, decision_sha256, verdict, note } = (await request.clone().json()) as components["schemas"]["DecideApprovalInput"]
    if (decision_sha256 !== shaOf("none yet") || text_sha256 !== shaOf(page.body)) return refuseChanged("decided", page.ref!)
    page.approvals = page.approvals?.filter((a) => a.id !== Number(params.id))
    page.reviewers_awaiting = verdict === "approve" ? [] : page.reviewers_awaiting
    const review = page.reviews?.find((r) => r.approval === Number(params.id))
    const state = { approve: "approved", request_changes: "changes_requested", reject: "rejected" }[verdict!]
    if (review) Object.assign(review, { state, by: review.reviewer, at: at(5), note })
    return ok()
  }),
]
