import { HttpResponse, http } from "msw"
import type { ProgressPlan, ProgressSpec, ProgressUserStory, ProjectProgress } from "@/api/progress"
import { refuseChanged } from "../as-read"
import type { Ok } from "../typed"

/** The dummy Progress page. The server derives all of it; here it is written out. */
function seed() {
  const progress: ProjectProgress = {
    project: "p1",
    event_cursor: 40,
    rally: { id: "WL-90", title: "October rally", members: 5, landed: 2 },
    counts: { active: 1, planning: 1, no_record: 1, built: 0 },
    bar: [
      { state: "built", count: 1 },
      { state: "in_progress", count: 2 },
      { state: "no_record", count: 1 },
      { state: "unplanned", count: 1 },
    ],
    groups: [
      {
        key: "active",
        specs: [
          {
            doc: 2,
            ref: "WL-SPEC-4",
            url: "/WL-SPEC-4",
            title: "Icon set",
            status: "accepted",
            group: "active",
            next: { kind: "in_progress", text: "2 open tasks in WL-PLAN-5", plans: ["WL-PLAN-5"] },
            counts: [
              { state: "your_turn", count: 1 },
              { state: "failing", count: 1 },
            ],
            sections: [
              { anchor: "sec-1", depth: 2, rule: "WL-REQ-11", url: "/projects/p1/rule/11", heading: "Icons", state: "built", plans: ["WL-PLAN-5"] },
              { anchor: "sec-1.1", depth: 3, rule: "WL-REQ-12", url: "/projects/p1/rule/12", heading: "Sizes", state: "in_progress", plans: ["WL-PLAN-5", "WL-PLAN-8"] },
              { anchor: "sec-1.2", depth: 3, rule: "WL-REQ-13", url: "/projects/p1/rule/13", heading: "Colours", state: "in_progress", plans: ["WL-PLAN-5"] },
            ],
            plans: [
              {
                doc: 5,
                ref: "WL-PLAN-5",
                url: "/WL-PLAN-5",
                title: "Draw the icons",
                status: "accepted",
                state: "in_progress",
                requires: ["WL-PLAN-4"],
                landed: 1,
                open: 2,
                tasks: [
                  { id: "WL-21", title: "Outline icons", class: "landed", position: "merged" },
                  {
                    id: "WL-22",
                    title: "Filled icons",
                    class: "active",
                    position: "in_review",
                    pr: 7,
                    pr_url: "https://github.com/sunstoneinstitute/worklode/pull/7",
                    merge: { repo: "sunstoneinstitute/worklode", number: 7 },
                  },
                  { id: "WL-23", title: "Two-tone icons", class: "unstarted", position: "ready" },
                ],
                acts: [{ act: "review" }],
              },
              {
                doc: 8,
                ref: "WL-PLAN-8",
                url: "/WL-PLAN-8",
                title: "Small sizes",
                status: "draft",
                state: "draft",
                landed: 0,
                open: 0,
                tasks: [],
                acts: [{ act: "accept", reason: "WL-PLAN-8 is owned by ada" }, { act: "review" }],
              },
            ],
            acts: [{ act: "rally" }, { act: "review" }],
          },
        ],
      },
      {
        key: "planning",
        specs: [
          {
            doc: 1,
            ref: "WL-SPEC-3",
            url: "/WL-SPEC-3",
            title: "Launch plan",
            status: "draft",
            group: "planning",
            next: { kind: "unplanned", text: "1 requirement unplanned" },
            sections: [{ anchor: "sec-1", depth: 2, rule: "WL-REQ-14", url: "/projects/p1/rule/14", heading: "Copy", state: "unplanned", plans: [] }],
            plans: [],
            acts: [{ act: "accept" }, { act: "plan" }, { act: "rally" }, { act: "review" }],
          },
        ],
      },
      {
        key: "no_record",
        specs: [
          {
            doc: 3,
            ref: "WL-SPEC-6",
            url: "/WL-SPEC-6",
            title: "Fonts",
            status: "accepted",
            group: "no_record",
            next: { kind: "no_record", text: "no execution record for WL-PLAN-9", plans: ["WL-PLAN-9"] },
            planning_task: "WL-30",
            sections: [{ anchor: "sec-1", depth: 2, rule: "WL-REQ-15", url: "/projects/p1/rule/15", heading: "Families", state: "no_record", plans: ["WL-PLAN-9"] }],
            plans: [
              { doc: 9, ref: "WL-PLAN-9", url: "/WL-PLAN-9", title: "Load the fonts", status: "accepted", state: "no_record", landed: 0, open: 0, tasks: [], acts: [{ act: "review", reason: "WL-PLAN-9 has no reviewers yet", link: { text: "No reviewers", url: "/WL-PLAN-9" } }] },
            ],
            acts: [{ act: "rally" }, { act: "review" }],
          },
        ],
      },
      { key: "built", specs: [] },
      { key: "no_requirements", specs: [] },
    ],
  }
  return { progress, cursor: 40, listeners: new Set<ReadableStreamDefaultController<Uint8Array>>() }
}

export const progressDb = seed()

export function reset() {
  Object.assign(progressDb, seed())
}

/** The same requirements by user story: one that is under way, one that nothing builds, and the rest */
export function mockUserStories(): ProjectProgress {
  const [icons, launch, fonts] = [2, 1, 3].map((doc) => mockSpecs().find((spec) => spec.doc === doc))
  const active: ProgressUserStory = {
    ref: "WL-US-21",
    title: "Tell icons apart at a glance",
    url: "/projects/p1/rule/21",
    group: "active",
    next: icons?.next,
    counts: icons?.counts,
    sections: icons?.sections,
    plans: icons?.plans,
  }
  const empty: ProgressUserStory = {
    ref: "WL-US-22",
    title: "Read the page aloud",
    url: "/projects/p1/rule/22",
    group: "planning",
    next: { kind: "unplanned", text: "no requirement builds it" },
    sections: [],
    plans: [],
  }
  const rest: ProgressUserStory = {
    title: "Requirements outside every user story",
    group: "no_user_story",
    next: { kind: "unplanned", text: "1 requirement unplanned" },
    sections: [...(launch?.sections ?? []), ...(fonts?.sections ?? [])],
    plans: fonts?.plans,
  }
  return {
    ...progressDb.progress,
    counts: { active: 1, planning: 1, no_record: 0, built: 0 },
    groups: [
      { key: "active", user_stories: [active] },
      { key: "planning", user_stories: [empty] },
      { key: "no_record", user_stories: [] },
      { key: "built", user_stories: [] },
      { key: "no_user_story", user_stories: [rest] },
    ],
  }
}

export const mockSpecs = () => (progressDb.progress.groups ?? []).flatMap((group) => group.specs ?? [])

/** The mock spec with this doc id. Changing it is what "someone else did something" is here. */
export function mockSpec(doc: number): ProgressSpec {
  const spec = mockSpecs().find((spec) => spec.doc === doc)
  if (!spec) throw new Error(`no mock spec ${doc}`)
  return spec
}

/** Moves a mock spec to another group, as the server's derivation would */
export function moveMockSpec(doc: number, group: string) {
  const spec = mockSpec(doc)
  spec.group = group
  for (const each of progressDb.progress.groups ?? []) {
    each.specs = (each.specs ?? []).filter((other) => other.doc !== doc)
    if (each.key === group) each.specs.push(spec)
  }
}

/** Sends a frame to every open mock stream, as the real one does after a write */
function emit(specs: number[]) {
  const frame = new TextEncoder().encode(`id: ${++progressDb.cursor}\nevent: progress\ndata: ${JSON.stringify({ event: "mock", specs })}\n\n`)
  progressDb.progress.event_cursor = progressDb.cursor
  for (const listener of progressDb.listeners) listener.enqueue(frame)
}

const base = "/api/v1/projects/:id/progress"
const mine = (id: unknown) => id === "p1"
const missing = () => HttpResponse.json({ error: "not found" }, { status: 404 })
const emptyProgress = (project: string): ProjectProgress => ({ project, event_cursor: 0, counts: {}, bar: [], groups: [] })

export const handlers = [
  http.get(base, ({ params, request }) => {
    const byUserStory = new URL(request.url).searchParams.get("by") === "userstory"
    const body: Ok<"/api/v1/projects/{id}/progress", "get"> = !mine(params.id) ? emptyProgress(String(params.id)) : byUserStory ? mockUserStories() : progressDb.progress
    return HttpResponse.json(body)
  }),
  http.get(`${base}/summary`, ({ params }) => {
    const { rally, draft, counts, bar } = mine(params.id) ? progressDb.progress : emptyProgress(String(params.id))
    const body: Ok<"/api/v1/projects/{id}/progress/summary", "get"> = { rally, draft, counts, bar }
    return HttpResponse.json(body)
  }),
  http.get(`${base}/spec/:doc`, ({ params }) => {
    const body: Ok<"/api/v1/projects/{id}/progress/spec/{doc}", "get"> | undefined = mockSpecs().find((spec) => String(spec.doc) === params.doc)
    return body ? HttpResponse.json(body) : missing()
  }),
  http.get(`${base}/events`, () => {
    let listener: ReadableStreamDefaultController<Uint8Array>
    const stream = new ReadableStream<Uint8Array>({
      start(controller) {
        listener = controller
        progressDb.listeners.add(controller)
        controller.enqueue(new TextEncoder().encode(": open\n\n"))
      },
      cancel: () => void progressDb.listeners.delete(listener),
    })
    return new HttpResponse(stream, { headers: { "Content-Type": "text/event-stream" } })
  }),

  http.post(`${base}/accept`, async ({ request }) => {
    const { doc, version, sha256 } = (await request.json()) as { doc: number; version?: number; sha256?: string }
    const target: ProgressSpec | ProgressPlan | undefined = mockSpecs()
      .flatMap((spec): (ProgressSpec | ProgressPlan)[] => [spec, ...(spec.plans ?? [])])
      .find((each) => each.doc === doc)
    if (!target) return missing()
    const offer = target.acts?.find(({ act }) => act === "accept")
    if (offer?.version !== version || offer?.sha256 !== sha256) return refuseChanged("accepted", target.ref ?? "")
    target.status = "accepted"
    target.acts = target.acts?.filter(({ act }) => act !== "accept")
    emit(mockSpecs().filter((spec) => spec === target || spec.plans?.some((plan) => plan === target)).map((spec) => spec.doc ?? 0))
    const body: Ok<"/api/v1/projects/{id}/progress/accept", "post"> = { doc, status: "accepted" }
    return HttpResponse.json(body)
  }),
  http.post(`${base}/plan`, async ({ request }) => {
    const { doc } = (await request.json()) as { doc: number }
    const spec = mockSpec(doc)
    spec.planning_task = "WL-99"
    spec.acts = spec.acts?.filter(({ act }) => act !== "plan")
    emit([doc])
    const body: Ok<"/api/v1/projects/{id}/progress/plan", "post"> = { task: "WL-99" }
    return HttpResponse.json(body)
  }),
  http.post(`${base}/rally/add`, () => {
    const added = progressDb.progress.draft ? 0 : 2
    progressDb.progress.draft ??= { id: "WL-91", title: "November rally", members: 2, landed: 0, specs: 1, acts: [{ act: "confirm" }, { act: "discard" }] }
    emit([])
    const body: Ok<"/api/v1/projects/{id}/progress/rally/add", "post"> = { rally: "WL-91", added }
    return HttpResponse.json(body)
  }),
  http.post(`${base}/rally/confirm`, () =>
    HttpResponse.json({ error: "WL-90 is already active; finish or abandon it first", active: "WL-90" }, { status: 409 }),
  ),
  http.post(`${base}/rally/discard`, () => {
    progressDb.progress.draft = undefined
    emit([])
    const body: Ok<"/api/v1/projects/{id}/progress/rally/discard", "post"> = { rally: "WL-91", state: "abandoned" }
    return HttpResponse.json(body)
  }),
  http.post(`${base}/merge`, async ({ request }) => {
    const { task } = (await request.json()) as { task: string }
    for (const each of mockSpecs().flatMap((spec) => spec.plans ?? []).flatMap((plan) => plan.tasks ?? [])) {
      if (each.id === task) Object.assign(each, { class: "landed", position: "merged", merge: undefined })
    }
    emit(mockSpecs().map((spec) => spec.doc ?? 0))
    const body: Ok<"/api/v1/projects/{id}/progress/merge", "post"> = { op: "op-1", queued: false }
    return HttpResponse.json(body)
  }),
]
