import { HttpResponse, http } from "msw"
import type { Ok } from "../typed"

/** The board with a graph that answers; a test overrides the parts it is about */
export const driftBoard: Ok<"/api/v1/drift/board", "get"> = {
  graph: "ok",
  frontier: [
    { id: "WL-1", title: "Draft launch copy", project: "p1", priority: "high", concern: "usability", fan_out: 2, depth: 1, is_critical: true },
    { id: "WL-3", title: "Map every weather station", project: "p1", priority: "low", fan_out: 0, depth: 0, is_critical: false },
  ],
  critical_path: {
    max_depth: 2,
    tasks: [
      { id: "WL-1", title: "Draft launch copy", project: "", priority: "", depth: 1, fan_out: 2, is_critical: true },
      { id: "WL-2", title: "", project: "", priority: "", depth: 2, fan_out: 0, is_critical: true },
    ],
    cycles: [["WL-7", "WL-8"]],
  },
  violations: [{ from: "worklode/internal/ui", to: "worklode/internal/api" }],
  stale_intent: [{ from: "pipeline/ingest", to: "pipeline/warehouse" }],
  gaps: [{ component: "https://worklode.io/ns/id/component/site/charts" }, { repo: "sunstoneinstitute/pipeline", path: "jobs/daily.py" }],
}

export const handlers = [http.get("/api/v1/drift/board", () => HttpResponse.json(driftBoard))]
