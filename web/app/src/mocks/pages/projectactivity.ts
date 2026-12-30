import { HttpResponse, http } from "msw"
import type { Ok } from "../typed"

type Page = Ok<"/api/v1/projects/{id}/activity", "get">

const HOUR = 3_600_000
const at = (hoursAgo: number) => new Date(Date.now() - hoursAgo * HOUR).toISOString()

export const activityKinds: Page["kinds"] = [
  { value: "tasks", label: "Tasks" },
  { value: "documents", label: "Documents and rules" },
  { value: "reviews", label: "Reviews and approvals" },
  { value: "code", label: "Code and delivery" },
  { value: "project", label: "Project and crew" },
]

const entries: Page["entries"] = [
  {
    id: 9,
    at: at(0),
    kind: "tasks",
    actor: "Ada Lovelace",
    sentence: [{ text: "Ada Lovelace claimed " }, { text: "WL-1 Draft launch copy", url: "/projects/p1/feature/1" }],
  },
  {
    id: 8,
    at: at(72),
    kind: "code",
    sentence: [{ text: "WL-2 Ship the site", url: "/projects/p1/feature/2" }, { text: " landed on the main branch of o/site" }],
    changes: ["State changed from in review to merged"],
  },
  {
    id: 7,
    at: at(72.1),
    kind: "documents",
    actor: "Ada Lovelace",
    sentence: [{ text: "Ada Lovelace withdrew " }, { text: "WL-SPEC-4 Icon set", url: "/projects/p1/spec/4" }],
    note: "Replaced by the shared set.",
  },
]

export const handlers = [
  http.get("/api/v1/projects/:id/activity", ({ request }) => {
    const kind = new URL(request.url).searchParams.get("kind")
    const body: Page = { entries: (entries ?? []).filter((entry) => !kind || entry.kind === kind), kinds: activityKinds }
    return HttpResponse.json(body)
  }),
]
