import { type ReactNode, useEffect, useRef, useState } from "react"
import { useHome, useReviewBrief } from "@/api/home"
import type { components } from "@/api/schema"
import { Avatar, AvatarFallback } from "@/components/ui/avatar"
import { WaitingDocuments } from "@/components/WaitingDocuments"
import { ActivitySentence } from "@/components/view/activity-sentence"
import { AppLink } from "@/components/view/app-link"
import { Chip } from "@/components/view/chip"
import { Empty, Fact, Page, QueryPart, Section } from "@/components/view/page"
import { Time } from "@/components/view/time"
import { TwoStepButton } from "@/components/view/two-step-button"
import { initials } from "@/lib/initials"
import { shortProjectName } from "@/lib/words"

type Schemas = components["schemas"]

/** Where a login lands: the documents waiting for the person's decision (WL-REQ-1998), the Morning Brief and the person's projects (WL-REQ-346). The server picks and orders both. */
export function Home() {
  const home = useHome()
  const [reviewed, setReviewed] = useState<number>()
  return (
    <div className="min-h-screen bg-background pt-13 lg:pt-19">
      <Page title="Home">
        <QueryPart query={home} noun="Home">
          {({ mode, cards, brief, waiting_documents }) => (
            <>
              <WaitingDocuments documents={waiting_documents} />
              {reviewed === undefined ? null : <Reviewed key={reviewed} />}
              {brief ? <MorningBrief brief={brief} onReviewed={setReviewed} /> : null}
              {mode === "empty" ? (
                <Empty>
                  You are not on any project yet. <AppLink href="/projects">Browse all projects</AppLink>
                </Empty>
              ) : cards?.length ? (
                <Section title="Projects" count={cards.length}>
                  <ul className="grid grid-cols-1 gap-4 md:grid-cols-2">
                    {cards.map((card) => (
                      <li key={card.project} className="flex min-w-0">
                        <ProjectCard card={card} />
                      </li>
                    ))}
                  </ul>
                </Section>
              ) : (
                <Empty>No projects yet.</Empty>
              )}
            </>
          )}
        </QueryPart>
      </Page>
    </div>
  )
}

/** Says the brief was reviewed, and takes the focus: the button that did it is disabled or gone by now */
function Reviewed() {
  const line = useRef<HTMLParagraphElement>(null)
  useEffect(() => line.current?.focus(), [])
  return (
    <p ref={line} role="status" tabIndex={-1} className="outline-none">
      Reviewed. Your next brief starts from here.
    </p>
  )
}

function MorningBrief({ brief, onReviewed }: { brief: Schemas["MorningBrief"]; onReviewed: (cutoff: number) => void }) {
  const review = useReviewBrief()
  const cutoff = brief.cutoff ?? 0
  const groups = brief.groups ?? []
  return (
    <Section title="Morning Brief">
      <div className="flex min-w-0 flex-col gap-5 rounded-card bg-surface p-5 lg:p-panel">
        {brief.truncated ? <p className="text-text-primary/75">Showing the oldest {brief.shown} events since your last review.</p> : null}
        {groups.length === 0 ? <Empty>Nothing needing you since your last review.</Empty> : null}
        {groups.map((group) => (
          <BriefGroup key={group.project} group={group} />
        ))}
        <div className="flex flex-wrap items-center gap-x-4 gap-y-2">
          <TwoStepButton
            variant="outline"
            confirm="Mark this brief as reviewed"
            disabledReason={brief.can_review ? undefined : "Nothing has happened since your last review"}
            onConfirm={async () => {
              await review.mutateAsync(cutoff)
              onReviewed(cutoff)
            }}
          >
            Reviewed through now
          </TwoStepButton>
          <p className="text-text-primary/75">Clears what happened until now. What needs you stays.</p>
        </div>
      </div>
    </Section>
  )
}

function BriefGroup({ group }: { group: Schemas["MorningBriefGroup"] }) {
  const routine = group.routine ?? 0
  return (
    <div className="flex min-w-0 flex-col gap-3 border-b border-divider-line/25 pb-5">
      <div className="flex flex-wrap items-baseline gap-x-3 gap-y-1">
        <h3 className="text-base font-medium wrap-anywhere">
          <AppLink href={`/projects/${group.project}`}>{shortProjectName(group.name)}</AppLink>
        </h3>
        {group.focus_note ? <span className="wrap-anywhere text-text-primary/75">{group.focus_note}</span> : null}
      </div>
      {group.needs_you?.length ? (
        <BriefTier label="Needs you">
          {group.needs_you.map((item, index) => (
            <li key={index} className="font-semibold wrap-anywhere">
              {item.href ? <AppLink href={item.href}>{item.text}</AppLink> : item.text}
            </li>
          ))}
        </BriefTier>
      ) : null}
      <Happened label="Done and changed" kinds={group.outcomes} />
      <Happened label="Stopped" kinds={group.stopped} />
      {routine > 0 ? (
        <details>
          <summary className="cursor-pointer text-text-primary/75">{routine === 1 ? "1 routine update" : `${routine} routine updates`}</summary>
          <p className="pt-1 text-text-primary/75">
            Routine changes are only counted here. The project&rsquo;s <AppLink href={`/projects/${group.project}/activity`}>Activity</AppLink>{" "}
            page lists them. The count clears when you mark the brief as reviewed.
          </p>
        </details>
      ) : null}
    </div>
  )
}

function BriefTier({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className="flex min-w-0 flex-col gap-1">
      <h4 className="text-13 text-text-primary/75">{label}</h4>
      <ul className="flex min-w-0 flex-col gap-1">{children}</ul>
    </div>
  )
}

/** What happened, one line per kind: an event says itself, several of a kind are counted and open to say each */
function Happened({ label, kinds }: { label: string; kinds: Schemas["MorningBriefKind"][] | null | undefined }) {
  if (!kinds?.length) return null
  return (
    <BriefTier label={label}>
      {kinds.map(({ label: many, entries }, index) => {
        const lines = entries ?? []
        return (
          <li key={index} className="min-w-0">
            {lines.length === 1 ? (
              <BriefEvent entry={lines[0]} />
            ) : (
              <details>
                <summary className="cursor-pointer rounded-sm outline-none focus-visible:ring-3 focus-visible:ring-ring/80">{many}</summary>
                <ul className="flex min-w-0 flex-col gap-1 py-1 pl-4">
                  {lines.map((entry) => (
                    <li key={entry.id}>
                      <BriefEvent entry={entry} />
                    </li>
                  ))}
                </ul>
              </details>
            )}
          </li>
        )
      })}
    </BriefTier>
  )
}

function BriefEvent({ entry }: { entry: Schemas["ProjectActivityEntry"] }) {
  return (
    <div className="flex min-w-0 flex-wrap gap-x-3">
      <ActivitySentence entry={entry} />
      <span className="text-text-primary/60">
        <Time value={entry.at} age />
      </span>
    </div>
  )
}

/** One project, as one link with nothing to press inside it */
function ProjectCard({ card }: { card: Schemas["HomeCard"] }) {
  const crew = card.crew ?? []
  const more = card.crew_more ?? 0
  return (
    <AppLink
      href={`/projects/${card.project}`}
      className="flex w-full min-w-0 flex-col gap-3 rounded-card bg-surface p-5 no-underline outline-none hover:text-text-primary hover:ring-1 hover:ring-highlight focus-visible:ring-3 focus-visible:ring-ring dark:hover:text-text-primary"
    >
      <span className="flex flex-wrap items-center gap-2">
        <span className="min-w-0 text-lg leading-tight font-medium wrap-anywhere">{card.name}</span>
        <Chip>{card.key}</Chip>
        {card.role ? <Chip tone={card.role === "Lead" ? "info" : "neutral"}>{card.role}</Chip> : null}
      </span>
      {card.signal ? <span className="text-text-primary/75">{card.signal}</span> : null}
      <span className="flex flex-wrap gap-x-5 gap-y-1">
        <Fact label="In progress">{card.in_progress}</Fact>
        <Fact label="In review">{card.in_review}</Fact>
        <Fact label="Blocked">{card.blocked}</Fact>
      </span>
      {crew.length ? (
        <span className="flex flex-wrap items-center gap-1.5">
          <span className="sr-only">
            Crew: {crew.join(", ")}
            {more > 0 ? ` and ${more} more` : ""}
          </span>
          {crew.map((name, index) => (
            <Avatar key={index} size="sm" aria-hidden="true" title={name}>
              <AvatarFallback>{initials(name)}</AvatarFallback>
            </Avatar>
          ))}
          {more > 0 ? <span aria-hidden="true">+{more}</span> : null}
        </span>
      ) : null}
      <span className="mt-auto text-13 text-text-primary/75">
        {card.last_activity ? (
          <>
            Last activity <Time value={card.last_activity} />
          </>
        ) : (
          "No activity yet"
        )}
      </span>
    </AppLink>
  )
}
