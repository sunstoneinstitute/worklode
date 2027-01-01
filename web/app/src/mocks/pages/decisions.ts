import { HttpResponse, http } from "msw"
import type { components } from "@/api/schema"
import { refuseChanged, shaOf } from "../as-read"
import type { Ok } from "../typed"

type Decision = components["schemas"]["ProjectDecision"]
type Block = components["schemas"]["EditorBlock"]

const paragraph = (text: string): Block[] => [{ type: "paragraph", content: [{ type: "text", text, offset: 0 }], range: { start: 0, end: text.length } }]

function row(id: number, task: string, fields: Partial<Decision>): Decision {
  return {
    id, task, key: `q${id}`, position: id, status: "open", response_type: "yes_no", task_title: "Choose the launch date", task_state: "ready",
    ...fields,
    question_blocks: fields.question_blocks ?? paragraph(fields.question ?? ""),
  }
}

function seed(): Decision[] {
  const yours = { decider: "stig", decider_name: "Stig Bakken", decide: { allowed: true }, holds_up: ["WL-2"] }
  const free = { task_title: "Choose the units", decide: { allowed: true, assigns: true, closes: true } }
  return [
    row(1, "WL-1", {
      ...yours, key: "date", question: "Which **week** suits WL-2?", response_type: "single_select_notes", context: "Two talks clash.", context_blocks: paragraph("Two talks clash."),
      question_blocks: [{
        type: "paragraph", range: { start: 0, end: 26 },
        content: [
          { type: "text", text: "Which ", offset: 0 },
          { type: "text", text: "week", styles: { bold: true }, offset: 8 },
          { type: "text", text: " suits ", offset: 14 },
          { type: "link", href: "/tasks/WL-2", offset: 21, content: [{ type: "text", text: "WL-2", offset: 21 }] },
          { type: "text", text: "?", offset: 25 },
        ],
      }],
      options: [{ label: "Week 40", description: "after the talk" }, { label: "Week 41" }],
    }),
    row(2, "WL-1", { ...yours, key: "cities", question: "Which cities come first?", response_type: "multi_select", min_picks: 1, max_picks: 2, options: [{ label: "Oslo" }, { label: "Bergen" }, { label: "Basel" }] }),
    row(3, "WL-1", { ...yours, key: "print", group: "print", question: "Do we print it?" }),
    row(4, "WL-3", { ...free, key: "unit", question: "Which unit leads?", response_type: "pick_or_freetext", options: [{ label: "Particles" }, { label: "Grams" }] }),
    row(5, "WL-4", {
      key: "headline", question: "What is the headline?", response_type: "freetext", task_title: "Write the headline", decider: "ada", decider_name: "Ada Lovelace",
      decide: { allowed: false, reason: "WL-4 is assigned to Ada Lovelace, who decides" },
    }),
    row(6, "WL-5", {
      key: "colour", status: "answered", question: "Which colour?", response_type: "single_select_notes", options: [{ label: "Blue" }, { label: "Green" }], task_title: "Pick a colour", task_state: "merged",
      answer: { picked: ["Blue"], notes: "It reads better in print." }, decided_by: "ada", decided_by_name: "Ada Lovelace", decided_at: "2026-10-08T14:00:00Z",
    }),
    row(7, "WL-6", {
      key: "sure", status: "answered", question: "Are we sure?", task_title: "Ask again", task_state: "merged",
      answer: { value: "unsure" }, decided_by: "stig", decided_by_name: "Stig Bakken", decided_at: "2026-10-07T14:00:00Z",
    }),
    row(8, "WL-7", { key: "late", status: "lapsed", question: "Is it too late?", task_title: "Dropped", task_state: "abandoned" }),
  ]
}

export const decisions = { rows: seed() }

export const reset = () => {
  decisions.rows = seed()
}

const asked = ({ question, context, response_type, options, min_picks, max_picks }: Decision) => shaOf([question, context, response_type, options, min_picks, max_picks])

export const handlers = [
  http.get("/api/v1/projects/:id/decisions", ({ params }) => {
    const body: Ok<"/api/v1/projects/{id}/decisions", "get"> = params.id === "p1" ? decisions.rows.map((row) => ({ ...row, sha256: asked(row) })) : []
    return HttpResponse.json(body)
  }),

  http.post("/api/v1/tasks/:id/decisions/:key/decide", async ({ params, request }) => {
    const decision = decisions.rows.find((d) => d.task === params.id && d.key === params.key)
    if (!decision) return HttpResponse.json({ error: "decision not found" }, { status: 404 })
    const { sha256, ...answer } = (await request.json()) as components["schemas"]["AnswerDecisionInput"]
    if (decision.answer) {
      const own = decision.decided_by === "stig"
      // Sent again after the reply got lost: it is done
      if (own && shaOf(answer) === shaOf(decision.answer)) return HttpResponse.json<Ok<"/api/v1/tasks/{id}/decisions/{key}/decide", "post">>(decision)
      const { freetext, picked, value } = decision.answer
      const error = `${own ? "you" : decision.decided_by_name} already answered this question, and an answer is final: “${freetext || picked?.join(", ") || value}”. To ask again, add a new question`
      return HttpResponse.json({ error }, { status: 409 })
    }
    if (sha256 !== asked(decision)) return refuseChanged("recorded", "the question")
    decision.answer = answer
    Object.assign(decision, { status: "answered", decide: undefined, decided_by: "stig", decided_by_name: "Stig Bakken", decided_at: new Date().toISOString() })
    const body: Ok<"/api/v1/tasks/{id}/decisions/{key}/decide", "post"> = decision
    return HttpResponse.json(body)
  }),
]
