import { HttpResponse, http } from "msw"
import { refuseChanged, shaOf } from "../as-read"
import { db } from "../db"
import type { components } from "@/api/schema"
import type { Ok } from "../typed"

type TaskPage = Ok<"/api/v1/tasks/{id}/page", "get">
type ActivityRow = NonNullable<Ok<"/api/v1/tasks/{id}/activity", "get">["activity"]>[number]

const NO_USAGE = { input_tokens: 0, cache_write_5m_tokens: 0, cache_write_1h_tokens: 0, cache_read_tokens: 0, output_tokens: 0 }

/** A task with nothing but its own fields, the way the server answers for it */
export function taskPage(over: TaskPage & { id: string }): TaskPage {
  return {
    project: "p1",
    title: "Audit icon set",
    kind: "chore",
    state: "ready",
    priority: "medium",
    created_by: "stig",
    created_at: "2026-10-01T09:00:00Z",
    updated_at: "2026-10-02T10:30:00Z",
    display_state: over.state ?? "ready",
    path: `/projects/p1/chore/${over.id.split("-")[1]}`,
    edit_path: `/projects/p1/chore/${over.id.split("-")[1]}/edit`,
    pull_requests: [],
    relations: [
      { key: "blocked_by", label: "Blocked by", tasks: [] },
      { key: "blocks", label: "Blocks", tasks: [] },
      { key: "children", label: "Subtasks", tasks: [] },
    ],
    timeline: [{ at: "2026-10-01T09:00:00Z", type: "state", label: "State change", summary: "created by stig" }],
    has_activity: false,
    ...over,
  }
}

function seed() {
  const tasks: Record<string, TaskPage> = {
    "WL-1": taskPage({
      id: "WL-1",
      title: "Draft launch copy",
      kind: "feature",
      state: "in_progress",
      priority: "high",
      path: "/projects/p1/feature/1",
      edit_path: "/projects/p1/feature/1/edit",
      assignee: "stig",
      reviewers: ["ada"],
      due: "2026-10-30",
      milestone: "ms_1",
      milestone_title: "Launch",
      branch: "WL-1-draft-launch-copy",
      plan: { id: 3, ref: "WL-PLAN-5", title: "Launch rollout", status: "accepted", url: "/projects/p1/plan/5" },
      blocks: [{ type: "paragraph", content: [{ type: "text", text: "Write the copy for the launch page.", styles: {} }] }],
      body_sha256: "one",
      lease: { task_id: "WL-1", actor_id: "stig", worktree: "/home/stig/worklode/.worktrees/WL-1", expires_at: "2026-10-20T12:00:00Z" },
      agent_sessions: [
        { agent: "claude-code", agent_version: "3.1.0", session_id: "0198f3a2-aaaa-bbbb-cccc-1234567890ab", started_at: "2026-10-20T09:00:00Z", last_seen_at: "2026-10-20T09:30:00Z" },
      ],
      pull_requests: [
        { label: "#12", repo: "sunstoneinstitute/worklode", number: 12, title: "Launch copy", url: "https://github.com/sunstoneinstitute/worklode/pull/12", state: "open", ci: "running" },
        { label: "#9", repo: "sunstoneinstitute/worklode", number: 9, title: "Copy outline", url: "https://github.com/sunstoneinstitute/worklode/pull/9", state: "merged", merged_at: "2026-10-10T08:00:00Z" },
      ],
      prerequisites: {
        remaining: 3,
        direct: 2,
        candidates: ["WL-2", "WL-8"],
        levels: 2,
        below: 3,
        tree: [
          { id: "WL-7", title: "Agree the tone of voice", state: "blocked", kinds: "build", levels: 1, below: 2, children: [{ id: "WL-8", title: "Interview three readers", state: "ready", kinds: "spec" }, { id: "WL-2", title: "Audit icon set", ref: true }] },
          { id: "WL-2", title: "Audit icon set", state: "ready", kinds: "build" },
        ],
        list: [
          { id: "WL-7", title: "Agree the tone of voice", state: "blocked", needed_by: ["WL-1 (build)"] },
          { id: "WL-2", title: "Audit icon set", state: "ready", needed_by: ["WL-1 (build)", "WL-7 (build)"] },
          { id: "WL-8", title: "Interview three readers", state: "ready", needed_by: ["WL-7 (spec)"] },
        ],
      },
      relations: [
        { key: "blocked_by", label: "Blocked by", tasks: [{ id: "WL-7", title: "Agree the tone of voice", state: "blocked", kinds: ["build"] }] },
        { key: "blocks", label: "Blocks", tasks: [] },
        { key: "children", label: "Subtasks", tasks: [{ id: "WL-9", title: "Check the spelling", state: "merged" }] },
      ],
      hierarchy: { progress: { closed: 1, total: 1 } },
      governed_by: [{ rule: "WL-REQ-10", heading: "Launch copy is reviewed", rule_version: 1, current: 2, status: "accepted", source: "manual", url: "/projects/p1/rule/10" }],
      cost: {
        task: "WL-1",
        includes_children: true,
        sessions: 2,
        cost: {
          days: [{ day: "2026-10-20", currency: "USD", cost_amount: "1.234567", unpriced_tokens: 0, overhead: { ...NO_USAGE, cost_amount: "0", unpriced_tokens: 0 }, ...NO_USAGE, input_tokens: 12000, output_tokens: 3400 }],
          totals: [{ currency: "USD", cost_amount: "1.234567", unpriced_tokens: 0, overhead: { ...NO_USAGE, cost_amount: "0", unpriced_tokens: 0 }, ...NO_USAGE, input_tokens: 12000, output_tokens: 3400 }],
        },
      },
      has_activity: true,
    }),
    "WL-2": taskPage({ id: "WL-2" }),
    "WL-6": taskPage({ id: "WL-6", title: "Plan the follow-up post", state: "draft", display_state: "draft" }),
  }
  const activity: Record<string, ActivityRow[]> = {
    "WL-1": [
      { id: activityId(12), at: "2026-10-20T09:30:00Z", event: "subagent_completed", summary: "Explore 7 tool calls 1.5s", session: "0198f3a2-aaaa-bbbb-cccc-1234567890ab", agent: "claude-code", actor: "stig" },
      { id: activityId(11), at: "2026-10-20T09:29:00Z", event: "user_prompt", summary: "lode:work", session: "0198f3a2-aaaa-bbbb-cccc-1234567890ab", agent: "claude-code", actor: "stig" },
    ],
  }
  return { tasks, activity }
}

/** The id of an activity row, as the server writes one: a timestamp and a hash, each padded */
export function activityId(n: number) {
  return `${String(n).padStart(19, "0")}-${"7".padStart(20, "0")}`
}

/** What the task page's mocks answer from. Tests change it freely. */
export const taskDb = seed()

export function reset() {
  Object.assign(taskDb, seed())
}

/** The hash of what publishing a task is about: its title and its body */
const textOf = ({ title, blocks }: TaskPage) => shaOf([title, blocks])

const notFound = () => HttpResponse.json({ error: "not found" }, { status: 404 })

export const handlers = [
  http.get("/api/v1/tasks/:id/page", ({ params }) => {
    const page = taskDb.tasks[String(params.id)]
    return page ? HttpResponse.json({ ...page, body_sha256: shaOf(page.blocks), text_sha256: textOf(page) }) : notFound()
  }),

  http.get("/api/v1/tasks/:id/activity", ({ params, request }) => {
    const query = new URL(request.url).searchParams
    const before = query.get("before")
    const limit = Number(query.get("limit")) || 200
    const rows = (taskDb.activity[String(params.id)] ?? []).filter((r) => !before || (r.id ?? "") < before)
    const activity = rows.slice(0, limit)
    const body: Ok<"/api/v1/tasks/{id}/activity", "get"> = { activity, next_before: rows.length > limit ? activity.at(-1)?.id : undefined }
    return HttpResponse.json(body)
  }),

  // A stream that stays open and says nothing
  http.get("/api/v1/tasks/:id/activity/events", () => new HttpResponse(new ReadableStream({ start: (c) => c.enqueue(new TextEncoder().encode(":\n\n")) }), { headers: { "Content-Type": "text/event-stream" } })),

  http.post("/api/v1/projects/:id/tasks/publish", async ({ request }) => {
    const { task = "", sha256 } = (await request.json()) as components["schemas"]["TaskPublishInput"]
    const page = taskDb.tasks[task]
    if (!page) return notFound()
    if (page.state !== "draft") return refuseChanged("published", task, `${task} is ${page.state}, not draft`)
    if (sha256 !== textOf(page)) return refuseChanged("published", task)
    taskDb.tasks[task] = { ...page, state: "ready", display_state: "ready" }
    const row = db.tasks.find((t) => t.id === task)
    if (row) row.state = "ready"
    const body: Ok<"/api/v1/projects/{id}/tasks/publish", "post"> = { published: [task] }
    return HttpResponse.json(body)
  }),
]
