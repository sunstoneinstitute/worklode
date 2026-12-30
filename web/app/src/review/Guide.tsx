import type { ReviewGuide } from "@/api/queries"
import { People } from "@/components/view/names"

/** The author's guide to a review: an overview, and what to know about each file (WL-RULE-1320) */
export function Guide({ guide }: { guide: ReviewGuide }) {
  return (
    <section aria-label="Guide" className="flex flex-col gap-2">
      <h2 className="font-medium">Guide</h2>
      {guide.stale ? <p>This guide is from an earlier round.</p> : null}
      <p>{guide.overview}</p>
      <ul className="flex flex-col gap-2">
        {(guide.files ?? []).map((f) => (
          <li key={f.path} className="flex flex-col gap-1">
            <span className="font-medium">{f.path}{f.scrutiny ? " (scrutinize)" : ""}</span>
            {f.orientation ? <span>{f.orientation}</span> : null}
            {(f.skims ?? []).map((s) => (
              <span key={`${s.from}-${s.to}`} className="text-text-primary/50">
                Lines {s.from}-{s.to}: skimmed by <People ids={[s.decided_by]} />
              </span>
            ))}
          </li>
        ))}
      </ul>
    </section>
  )
}
