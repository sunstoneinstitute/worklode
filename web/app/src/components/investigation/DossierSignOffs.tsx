import type { DossierFact } from "@/lib/intake"
import { factLabel } from "@/lib/investigation"
import { Moment } from "./Moment"
import { useWho } from "./people"

/** What changed on the dossier, who did it and when */
export function FactList({ facts }: { facts: DossierFact[] }) {
  const who = useWho()
  return (
    <ul className="flex list-disc flex-col gap-1 pl-5">
      {facts.map((f) => (
        <li key={f.revision}>
          {factLabel(f.type ?? "")}{" "}
          <span className="text-text-primary/75">
            by {who(f.actor ?? "")}, <Moment value={f.at} />
          </span>
          {f.reason ? <Quote>{f.reason}</Quote> : null}
        </li>
      ))}
    </ul>
  )
}

/** Someone's own words, as they wrote them */
export function Quote({ children }: { children: string }) {
  return <blockquote className="border-l-2 border-divider-line/50 pl-3 whitespace-pre-line wrap-anywhere">{children}</blockquote>
}
