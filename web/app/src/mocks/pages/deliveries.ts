import { HttpResponse, http } from "msw"
import type { Ok } from "../typed"

type List = Ok<"/api/v1/deliverables", "get">

const declared = { description: "", url: "", created_by: "ada", created_at: "2026-09-01T09:00:00Z", updated_at: "2026-09-01T09:00:00Z" }
const unreported = { artifact: "", label: "", reported_state: "", reported_at: null, reported_provenance: "" }
const unreviewed = { state: "none", label: "No review required", approved: 0, total: 0 }

export const deliveries: List["deliveries"] = [
  {
    ...declared,
    id: "DP-DEL-1",
    project: "p2",
    project_name: "Data platform",
    name: "Station table",
    milestone_title: "Stations mapped",
    url: "https://example.org/stations",
    artifact: "gs://dp/stations.csv",
    label: "",
    reported_state: "updated",
    reported_at: "2026-10-02T08:30:00Z",
    reported_provenance: "observed",
    reported_url: "https://example.org/stations/4",
    reported_version: "4",
    review: { state: "awaiting", label: "Awaiting review", approved: 1, total: 3, waiting_for: ["Ada Lovelace", "editors"] },
  },
  {
    ...declared,
    ...unreported,
    id: "WL-DEL-1",
    project: "p1",
    project_name: "Worklode",
    name: "Launch post",
    review: unreviewed,
  },
  {
    ...declared,
    ...unreported,
    id: "WL-DEL-2",
    project: "p1",
    project_name: "Worklode",
    name: "Icon set",
    reported_state: "removed",
    reported_at: "2026-10-03T10:00:00Z",
    reported_provenance: "user_reported",
    review: unreviewed,
  },
]

export const handlers = [
  http.get("/api/v1/deliverables", ({ request }) => {
    const query = new URL(request.url).searchParams
    const [project, state] = [query.get("project"), query.get("state")]
    const body: List = {
      deliveries: (deliveries ?? []).filter((d) => (!project || d.project === project) && (!state || (d.reported_state || "declared") === state)),
      states: ["declared", "published", "updated", "deprecated", "removed", "failed"],
    }
    return HttpResponse.json(body)
  }),
]
