import type { ReviewThread } from "@/api/queries"
import { type Place, sortThreads } from "./change"
import { Fold } from "./GatePanel"
import { ThreadCard } from "./ThreadCard"

const HEADING = "review-findings"

/** Every thread of the change as a card, what blocks it first; settled ones are folded away */
export function Findings({ threads, places, onJump }: {
  threads: ReviewThread[]
  places: Map<number, Place>
  onJump: (thread: ReviewThread, place: Place) => void
}) {
  const { blocking, questions, notes, settled } = sortThreads(threads)
  const counts = [
    [blocking.length, "must change", "must change"],
    [questions.length, "question", "questions"],
    [notes.length, "note", "notes"],
  ] as const
  const card = (t: ReviewThread) => {
    const place = places.get(t.id ?? 0)
    // An open thread always shows in its file; a settled one leaves only its line to go to
    const there = place && (t.status === "open" || place.row !== null)
    return (
      <li key={t.id}>
        <ThreadCard thread={t} onJump={there ? () => onJump(t, place) : undefined} onResolved={() => document.getElementById(HEADING)?.focus()} />
      </li>
    )
  }
  return (
    <section aria-labelledby={HEADING} className="flex flex-col gap-3 text-sm">
      <div>
        <h2 id={HEADING} tabIndex={-1} className="text-lg font-medium outline-none">
          Findings
        </h2>
        <p className="text-muted-foreground">
          {counts.filter(([n]) => n).map(([n, one, many]) => `${n} ${n === 1 ? one : many}`).join(", ") || "Nothing open."}
        </p>
      </div>
      <ul className="flex flex-col gap-3">{[...blocking, ...questions, ...notes].map(card)}</ul>
      {settled.length ? (
        <Fold label={`${settled.length} settled`}>
          <ul className="flex flex-col gap-3">{settled.map(card)}</ul>
        </Fold>
      ) : null}
    </section>
  )
}
