import { HttpResponse, http } from "msw"
import type { components } from "@/api/schema"
import { db } from "../db"
import type { Ok } from "../typed"

type Task = components["schemas"]["Task"]
type Doc = components["schemas"]["Doc"]

function seed(): { tasks: Task[]; docs: Doc[] } {
  return {
    tasks: [
      {
        id: "WL-90",
        project: "p1",
        title: "Import the old backlog",
        kind: "chore",
        priority: "low",
        state: "in_progress",
        tombstone: { deleted_at: "2026-10-02T09:30:00Z", deleted_by: "ada", justification: "Imported twice. This is the copy nobody worked on." },
      },
      { id: "WL-91", project: "p1", title: "Try-out task", kind: "feature", priority: "medium", state: "ready", tombstone: { deleted_at: "2026-10-01T08:00:00Z" } },
    ],
    docs: [
      {
        id: 90,
        project: "p1",
        kind: "spec",
        number: 9,
        ref: "WL-SPEC-9",
        slug: "009-launch-plan",
        title: "Launch plan, first try",
        status: "draft",
        tombstone: { deleted_at: "2026-10-03T12:00:00Z", deleted_by: "stig", justification: "Replaced by WL-SPEC-3." },
      },
    ],
  }
}

export let deleted = seed()

export function reset() {
  deleted = seed()
}

export const handlers = [
  http.get("/api/v1/tasks", ({ request }) => {
    const params = new URL(request.url).searchParams
    // Undefined hands the request to the shared handler
    if (params.get("deleted") !== "true") return undefined
    const body: Ok<"/api/v1/tasks", "get"> = { tasks: deleted.tasks.filter((t) => t.project === params.get("project")) }
    return HttpResponse.json(body)
  }),

  http.get("/api/v1/docs", ({ request }) => {
    const params = new URL(request.url).searchParams
    if (params.get("deleted") !== "true") return undefined
    const body: Ok<"/api/v1/docs", "get"> = { docs: deleted.docs.filter((d) => d.project === params.get("project")) }
    return HttpResponse.json(body)
  }),

  http.post("/api/v1/tasks/:id/undelete", ({ params }) => {
    const row = deleted.tasks.find((t) => t.id === params.id)
    if (!row) return HttpResponse.json({ error: `${params.id} is not deleted. It may already have been restored.` }, { status: 422 })
    deleted.tasks = deleted.tasks.filter((t) => t !== row)
    const body: Ok<"/api/v1/tasks/{id}/undelete", "post"> = { ...row, tombstone: undefined }
    db.tasks.push({ ...body, assignee: "", due: "" })
    return HttpResponse.json(body)
  }),

  http.post("/api/v1/docs/:id/undelete", ({ params }) => {
    const row = deleted.docs.find((d) => String(d.id) === params.id)
    if (!row) return HttpResponse.json({ error: `There is no document ${params.id} to restore.` }, { status: 404 })
    deleted.docs = deleted.docs.filter((d) => d !== row)
    const body: Ok<"/api/v1/docs/{id}/undelete", "post"> = { ...row, tombstone: undefined }
    return HttpResponse.json(body)
  }),
]
