import { http, HttpResponse, delay } from "msw"
import { asBlocks } from "../handlers"
import type { Ok } from "../typed"

// Terms by project (WL-REQ-1368). "Blank sample" comes from the instance glossary.

const LATENCY_MS = import.meta.env.MODE === "test" ? 0 : 150

type Term = Ok<"/api/v1/projects/{id}/terms/{slug}", "get">

const seed = (): Record<string, Term[]> => ({
  p1: [
    {
      slug: "icon-font",
      instance: false,
      rule: {
        id: 21, ref: "WL-RULE-21", number: 21, project: "p1", heading: "Icon font", kind: "definition", status: "accepted",
        body: "A font whose letters are icons, see WL-RULE-11.\n", concept_iri: "https://worklode.io/ns/concept/icon-font",
      },
      needed_by: [{ type: "specDependsOn", from: "WL-RULE-11", from_heading: "One icon font", to: "WL-RULE-21", to_heading: "Icon font", source: "manual" }],
    },
    {
      slug: "blank-sample",
      instance: true,
      rule: { id: 31, ref: "GL-RULE-3", number: 3, project: "house-glossary", heading: "Blank sample", kind: "definition", status: "draft", body: "" },
      needed_by: null,
    },
  ],
})

export const terms = seed()
export const reset = () => void Object.assign(terms, seed())

export const handlers = [
  http.get("/api/v1/projects/:id/terms/:slug", async ({ params, request }) => {
    await delay(LATENCY_MS)
    const term = terms[String(params.id)]?.find((t) => t.slug === params.slug)
    if (!term) return HttpResponse.json({ error: "term not found" }, { status: 404 })
    const body: Term = { ...term, ...(await asBlocks(request, term.rule?.body ?? "")) }
    return HttpResponse.json(body)
  }),
]
