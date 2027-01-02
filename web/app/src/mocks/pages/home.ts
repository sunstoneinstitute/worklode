import { HttpResponse, http } from "msw"
import type { components } from "@/api/schema"
import type { Ok } from "../typed"

type Home = Ok<"/api/v1/home", "get">

function seed(): Home {
  return {
    mode: "actor",
    cards: [
      {
        project: "p1",
        name: "Worklode",
        key: "WL",
        role: "Lead",
        signal: "2 approvals awaiting you",
        in_progress: 4,
        in_review: 1,
        blocked: 0,
        crew: ["Stig Bakken", "Ada Lovelace", "Bob", "Grace Hopper", "Alan Turing"],
        crew_more: 2,
        last_activity: "2026-10-05T09:30:00Z",
      },
      { project: "p2", name: "Data platform", key: "DP", role: "Member", signal: "You are on this project", in_progress: 0, in_review: 0, blocked: 0, crew: [], crew_more: 0 },
    ],
    waiting_documents: [
      {
        ref: "WL-SPEC-3",
        title: "Launch plan",
        kind: "spec",
        url: "/projects/p1/spec/3#review",
        project: "p1",
        project_name: "Worklode",
        submitted_by: { id: "ada", name: "Ada Lovelace" },
        submitted_at: new Date(Date.now() - 3 * 86_400_000).toISOString(),
        needs_reviewer: false,
      },
    ],
    brief: {
      cutoff: 412,
      cutoff_at: "2026-10-05T09:00:00Z",
      can_review: true,
      truncated: false,
      shown: 7,
      groups: [
        {
          project: "p1",
          name: "Worklode",
          focus_note: "Ship the migration first",
          needs_you: [
            { text: "2 approvals awaiting you", href: "/reviews" },
            { text: "Assigned to you: WL-102 Choose the retention window", href: "/projects/p1/decision/102" },
          ],
          outcomes: [
            { entries: [{ id: 401, at: "2026-10-05T08:00:00Z", kind: "tasks", sentence: [{ text: "Ada Lovelace marked " }, { text: "WL-90 Ship the exporter", url: "/projects/p1/feature/90" }, { text: " done" }] }] },
            {
              label: "2 added to the crew",
              entries: [
                { id: 402, at: "2026-10-05T08:10:00Z", kind: "project", sentence: [{ text: "Stig Bakken added Grace Hopper to the crew as engineer" }] },
                { id: 403, at: "2026-10-05T08:11:00Z", kind: "project", sentence: [{ text: "Stig Bakken added Alan Turing to the crew as editor" }] },
              ],
            },
          ],
          stopped: [
            { entries: [{ id: 404, at: "2026-10-05T09:00:00Z", kind: "tasks", sentence: [{ text: "The claim on " }, { text: "WL-91 Backfill the index", url: "/projects/p1/task/91" }, { text: " ran out" }] }] },
          ],
          routine: 3,
        },
      ],
    },
  }
}

let home = seed()

export const handlers = [
  http.get("/api/v1/home", () => HttpResponse.json(home)),

  // Clears what came from events and keeps the open state, as the server does
  http.post("/api/v1/home/reviewed", async ({ request }) => {
    const { cutoff } = (await request.json()) as components["schemas"]["BriefReviewedInput"]
    if (!cutoff || cutoff <= 0) return HttpResponse.json({ error: "cutoff must be a positive event id" }, { status: 422 })
    const groups = home.brief?.groups ?? []
    home = {
      ...home,
      brief: { cutoff, can_review: false, truncated: false, shown: 0, groups: groups.map((g) => ({ ...g, outcomes: [], stopped: [], routine: 0 })) },
    }
    return new HttpResponse(null, { status: 204 })
  }),
]

export function reset() {
  home = seed()
}
