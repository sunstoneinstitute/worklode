import { useMe } from "@/api/queries"
import { Chip } from "@/components/view/chip"
import {
  type Candidate,
  type DossierFact,
  EDITORIAL_LANES,
  currentApproval,
  decisionNote,
  factsSince,
  openSignOff,
  outdatedApproval,
  revisionAt,
  signOffBlock,
  signersOf,
} from "@/lib/intake"
import { factLabel, list, roleLabel } from "@/lib/investigation"
import { DossierVersion, Moment } from "./Moment"
import { useNames, useWho } from "./people"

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

/**
 * The two sign-offs of Editorial Evaluation, side by side (WL-REQ-1609). Each
 * covers one exact version of the dossier: an approval of an earlier one stays
 * visible as outdated, with what changed since.
 */
export function DossierSignOffs({ candidate }: { candidate: Candidate }) {
  const version = candidate.revision ?? ""
  return (
    <div className="flex flex-col gap-4">
      <p>
        You are looking at <DossierVersion at={revisionAt(candidate, version)} id={version} />. Any change to the pitch, the findings, the sources or the project plan makes a
        new version, and approvals already given stop counting.
      </p>
      <div className="grid gap-4 md:grid-cols-2">
        {EDITORIAL_LANES.map((l) => (
          <SignOff key={l.lane} candidate={candidate} lane={l.lane} role={l.role} />
        ))}
      </div>
    </div>
  )
}

function SignOff({ candidate, lane, role }: { candidate: Candidate; lane: string; role: string }) {
  const me = useMe()
  const name = useNames()
  const approved = currentApproval(candidate, lane)
  const outdated = approved ? undefined : outdatedApproval(candidate, lane)
  const open = openSignOff(candidate, lane)
  const block = open ? signOffBlock(candidate, open, me) : ""
  const label = roleLabel(role)
  const signers = list(signersOf(candidate, lane), "or")

  return (
    <section aria-label={`${label} sign-off`} className="flex min-w-0 flex-col gap-3 rounded-card border border-divider-line/40 p-4 md:p-5">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h3 className="text-base font-medium">{label}</h3>
        {approved ? <Chip tone="good">Approved</Chip> : outdated ? <Chip tone="bad">Approval outdated</Chip> : <Chip tone="info">Waiting</Chip>}
      </div>
      {approved ? (
        <>
          <p>
            {name(approved.resolving_actor ?? "")} approved this version, <Moment value={approved.resolved_at} />.
          </p>
          {decisionNote(approved) ? <Quote>{decisionNote(approved)}</Quote> : null}
        </>
      ) : null}
      {outdated ? (
        <div className="flex flex-col gap-2 rounded-card bg-secondary p-3">
          <p>
            {name(outdated.resolving_actor ?? "")} approved <DossierVersion at={revisionAt(candidate, outdated.subject_revision)} id={outdated.subject_revision ?? ""} />.
            It has changed since, so this approval no longer counts:
          </p>
          <FactList facts={factsSince(candidate, outdated.subject_revision ?? "")} />
        </div>
      ) : null}
      {open ? (
        <>
          {block ? <p className="text-text-primary/75">{block}</p> : null}
          <p>{signers ? `${signers} can decide it.` : `As it stands, nobody can. Ask an administrator to give someone else the ${label} role.`}</p>
        </>
      ) : null}
    </section>
  )
}
