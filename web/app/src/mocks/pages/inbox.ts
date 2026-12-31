import { HttpResponse, http } from "msw"
import type { Ok } from "../typed"

const inbox: Ok<"/api/v1/inbox", "get"> = {
  buckets: [
    {
      label: "Reviews assigned to you",
      items: [{ text: "Read a change's diff from GitHub", ref: "sunstoneinstitute/worklode#12", href: "https://github.com/sunstoneinstitute/worklode/pull/12", project: "p1", since: "2026-10-01T08:00:00Z" }],
    },
    {
      label: "Work assigned to you",
      items: [
        { text: "WL-102 Choose the retention window", href: "/projects/p1/decision/102", project: "p1", since: "2026-09-20T08:00:00Z" },
        { text: "DP-7 Load the station registry", href: "/projects/p2/task/7", project: "p2", since: "2026-10-04T08:00:00Z" },
      ],
    },
  ],
}

export const handlers = [
  http.get("/api/v1/inbox", () => HttpResponse.json(inbox)),
  http.get("/api/v1/inbox/indicator", () => {
    const body: Ok<"/api/v1/inbox/indicator", "get"> = { has_items: true }
    return HttpResponse.json(body)
  }),
]
