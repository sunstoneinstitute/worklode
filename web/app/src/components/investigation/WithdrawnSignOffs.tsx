import { oneOfRole } from "@/lib/investigation"
import { asSentence } from "@/lib/sentence"
import { type PublishGate, laneName, versionLabel } from "@/lib/signoffs"
import { Quote } from "./DossierSignOffs"
import { LazyDetails } from "./LazyDetails"
import { Moment } from "./Moment"
import { useWho } from "./people"

/** The sign-offs of a deliverable that somebody added by hand and somebody withdrew again, newest first, with the reason (WL-REQ-1607) */
export function WithdrawnSignOffs({ gate }: { gate: PublishGate }) {
  const who = useWho()
  const rows = gate.withdrawn ?? []
  if (!rows.length) return null
  return (
    <LazyDetails title="Withdrawn sign-offs" count={rows.length}>
      {() => (
        <ul className="flex flex-col gap-4">
          {rows.map((w) => (
            <li key={w.approval} className="flex min-w-0 flex-col gap-1.5">
              <p>
                <span className="font-medium">{laneName(w.lane) || "Sign-off without a name"}</span>
                {w.required_actor ? `, asked of ${who(w.required_actor)}` : w.required_role ? `, asked of ${oneOfRole(w.required_role)}` : ""}
                {w.revision ? ` on ${versionLabel(w.revision)}` : ""}.
              </p>
              {w.decided_by ? (
                <p>
                  {asSentence(who(w.decided_by), "")} had {w.state === "rejected" ? "turned it down" : "asked for changes"}.
                </p>
              ) : null}
              <p>
                {asSentence(who(w.withdrawn_by ?? ""), "")} withdrew it, <Moment value={w.withdrawn_at} />.
              </p>
              <Quote>{w.reason ?? ""}</Quote>
            </li>
          ))}
        </ul>
      )}
    </LazyDetails>
  )
}
