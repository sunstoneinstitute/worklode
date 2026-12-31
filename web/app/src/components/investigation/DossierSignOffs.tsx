import { useRef } from "react"
import { perform, useDecideDossier } from "@/api/intake"
import { useIdeaSources, useLitmusTests, useMe, usePreResearch } from "@/api/queries"
import { Button } from "@/components/ui/button"
import { Chip } from "@/components/view/chip"
import { useSeenVersion } from "@/hooks/use-seen-version"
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
import { type FreeFocus } from "@/lib/focus"
import { factLabel, list, oneOfRole, roleLabel } from "@/lib/investigation"
import { asSentence } from "@/lib/sentence"
import { DecisionForm } from "./DecisionForm"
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

/** Whether everything an approver reads is on screen, in the version they would sign off. The pitch and the plan come with the version itself. */
function useOnScreen({ idea, revision }: Candidate) {
  const id = idea?.id ?? ""
  const parts = [useLitmusTests(id, revision), usePreResearch(id, revision), useIdeaSources(id, revision)]
  if (parts.some((p) => p.isError && p.data === undefined)) return "failed"
  return parts.every((p) => p.data !== undefined && !p.isPlaceholderData) ? "yes" : "loading"
}

/**
 * The two sign-offs of Editorial Evaluation, side by side (WL-REQ-1609). Each
 * covers one exact version of the dossier: an approval of an earlier one stays
 * visible as outdated, with what changed since.
 */
export function DossierSignOffs({ candidate, onDecided }: { candidate: Candidate; onDecided: (free: FreeFocus) => void }) {
  const me = useMe()
  const version = candidate.revision ?? ""
  const { seen, changed, markSeen } = useSeenVersion(version, (since) => {
    const newer = factsSince(candidate, since)
    return newer.length > 0 && newer.every((f) => f.actor === me.id)
  })
  const about = useRef<HTMLParagraphElement>(null)
  const onScreen = useOnScreen(candidate)
  const wait = {
    yes: changed ? "Read the changes above first, then decide." : "",
    loading: "The dossier is loading. You can decide once all of it is on screen.",
    failed: "A part of the dossier could not be read. Reload the page, then decide.",
  }[onScreen]
  return (
    <div className="flex flex-col gap-4">
      <p ref={about} tabIndex={-1} className="outline-none">
        You are looking at <DossierVersion at={revisionAt(candidate, version)} id={version} />. Any change to the pitch, the findings, the sources or the project plan makes a
        new version, and approvals already given stop counting.
      </p>
      {changed ? (
        <div role="alert" className="flex flex-col items-start gap-2.5 rounded-card border border-divider-line/40 bg-secondary p-4">
          <p className="font-medium">
            The dossier changed while you had it open. {onScreen === "loading" ? "The new version is loading." : "Read the changes before you decide."}
          </p>
          <FactList facts={factsSince(candidate, seen)} />
          {onScreen === "yes" ? (
            <Button
              type="button"
              variant="outline"
              className="px-4"
              onClick={() => {
                markSeen()
                about.current?.focus()
              }}
            >
              I have read the changes
            </Button>
          ) : null}
        </div>
      ) : null}
      <div className="grid gap-4 md:grid-cols-2">
        {EDITORIAL_LANES.map((l) => (
          <SignOff key={l.lane} candidate={candidate} lane={l.lane} role={l.role} paused={wait} onDecided={onDecided} />
        ))}
      </div>
    </div>
  )
}

function SignOff({
  candidate,
  lane,
  role,
  paused,
  onDecided,
}: {
  candidate: Candidate
  lane: string
  role: string
  /** Why deciding has to wait: what it would cover is not on screen, or not read yet */
  paused: string
  onDecided: (free: FreeFocus) => void
}) {
  const me = useMe()
  const name = useNames()
  const decide = useDecideDossier()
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
      {!open ? null : block ? (
        <>
          <p className="text-text-primary/75">{block}</p>
          <p>{signers ? `${signers} can decide it.` : `As it stands, nobody can. Ask an administrator to give someone else the ${label} role.`}</p>
        </>
      ) : (
        <DecisionForm
          label={`${label} decision`}
          approve="Approve this version"
          refuse="Send it back"
          refuseHint={`Needed when you send it back. ${asSentence(oneOfRole(role), "")} then says what happens next: another round of Selection, a pause, or the end.`}
          pending={decide.isPending}
          paused={paused}
          onDecide={(verdict, note) => perform(decide, { id: open.id ?? 0, verdict: verdict === "approve" ? "approve" : "reject", note, revision: candidate.revision }, onDecided)}
        />
      )}
    </section>
  )
}
