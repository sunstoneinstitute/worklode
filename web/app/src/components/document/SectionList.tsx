import { type ReactNode, memo, useEffect, useMemo, useState } from "react"
import type { DocText, DocTextAmendment, DocTextSection } from "@/api/docs"
import { InlineText } from "@/components/document/InlineText"
import { ruleAnchor } from "@/components/document/use-doc-address"
import { useLanding } from "@/components/document/use-landing"
import { AppLink, RefLink } from "@/components/view/app-link"
import { Chip, StateChip } from "@/components/view/chip"
import { People } from "@/components/view/names"
import { usePersonName } from "@/hooks/use-person-name"
import { listed } from "@/lib/sentence"
import { ruleKindWords } from "@/lib/words"
import type { Blocks } from "@/editor/BodyEditor"
import { ONE_STOP } from "@/editor/BodyKeys"
import { BodyView } from "@/editor/BodyView"
import { type Block, bodyBytes } from "@/editor/bytes"
import { linkTerms } from "@/editor/term-marks"
import type { BodyComments } from "@/editor/threads"

// Mounting an editor costs a few milliseconds and React stops at 50 nested
// updates, so a long document's sections arrive a few at a time
const BATCH = 8

/**
 * A document's text, cut at its headings by the server (WL-REQ-1926): the
 * text above the first heading, then every section with the facts of the rule
 * it shows. The headings are there at once, so a link into the page lands
 * before the text around it has arrived. To show other text for a section,
 * pass a section with other blocks.
 */
export function SectionList({ text, project, comments }: { text: DocText; project: string; comments?: BodyComments }) {
  const sections = text.sections ?? []
  const [ready, setReady] = useState(BATCH)
  const settled = ready > sections.length
  useEffect(() => {
    if (settled) return
    const timer = setTimeout(() => setReady((n) => n + BATCH))
    return () => clearTimeout(timer)
  }, [ready, settled])
  useLanding(ready)
  return (
    <div className="flex min-w-0 flex-col gap-8" {...{ [ONE_STOP]: "" }}>
      {text.preamble?.length ? <Text blocks={text.preamble} label="Introduction" project={project} comments={comments} /> : null}
      {sections.map((section, i) => (
        <SectionView key={section.anchor || i} section={section} project={project} comments={comments} ready={i < ready} />
      ))}
    </div>
  )
}

const plainText = (runs: DocTextSection["heading"]): string => (runs ?? []).map((run) => run.text || plainText(run.content)).join("")

const HEADING_SIZE: Record<number, string> = { 1: "text-xl", 2: "text-xl", 3: "text-lg" }

const SectionView = memo(function SectionView({
  section,
  project,
  comments,
  ready,
}: {
  section: DocTextSection
  project: string
  comments?: BodyComments
  ready: boolean
}) {
  const level = Math.min(Math.max(section.level ?? 2, 2), 6)
  const Heading = `h${level}` as "h2"
  const heading = useMemo(() => linkTerms([{ type: "paragraph", content: section.heading ?? [] } as Block], project)[0].content, [section.heading, project])
  const { rule } = section
  return (
    // The rule's own fragment beside the section's
    <div id={rule?.ref ? ruleAnchor(rule.ref) : undefined} className="relative flex min-w-0 scroll-mt-(--fragment-offset) flex-col gap-2">
      {rule?.shows_draft ? <DraftBar rule={rule} /> : null}
      <Heading id={section.anchor || undefined} className={`max-w-[60ch] scroll-mt-(--fragment-offset) leading-snug font-medium wrap-anywhere ${HEADING_SIZE[level] ?? "text-base"}`}>
        <InlineText runs={(heading as DocTextSection["heading"]) ?? []} />
        {section.task ? (
          <>
            {" ("}
            <AppLink href={`/tasks/${section.task}`} className="whitespace-nowrap">
              {section.task}
            </AppLink>
            {")"}
          </>
        ) : null}
        {rule?.shows_draft ? (
          <>
            {" "}
            <Chip tone="info">draft v{rule.draft}</Chip>
          </>
        ) : null}
      </Heading>
      {rule ? <RuleLine rule={rule} /> : null}
      {ready ? (
        <>
          {section.blocks?.length ? <Text blocks={section.blocks} label={`Text of ${plainText(section.heading)}`} project={project} comments={comments} /> : null}
          {rule?.draft && !rule.shows_draft ? (
            <Aside>
              <AppLink href={rule.path ?? ""}>
                Version {rule.draft} of {rule.ref} is a draft
              </AppLink>
              {rule.authors?.length ? <> by <People ids={rule.authors} /></> : null} and is not shown here.
            </Aside>
          ) : null}
          {(section.pending ?? []).map((amender) => (
            <Aside key={amender.ref}>
              <Amender {...amender} /> will amend this section once it is accepted.
            </Aside>
          ))}
          {(section.amendments ?? []).map((amendment) => (
            <Amendment key={amendment.ref} amendment={amendment} project={project} />
          ))}
        </>
      ) : null}
    </div>
  )
})

type Rule = NonNullable<DocTextSection["rule"]>

/** The mark in the margin beside a section that shows a draft. It names the draft and who wrote it, and leads to the rule's page (WL-REQ-1924). */
function DraftBar({ rule }: { rule: Rule }) {
  const person = usePersonName()
  const name = `Draft v${rule.draft} of ${rule.ref}${rule.authors?.length ? `, written by ${listed(rule.authors.map(person))}` : ""}`
  return (
    <AppLink href={rule.path ?? ""} aria-label={name} className="group absolute inset-y-0 -left-4 z-10 w-3 no-underline outline-none">
      <span className="absolute inset-y-0 left-1 w-1 rounded-full bg-highlight group-hover:left-0.5 group-hover:w-2 group-focus-visible:left-0.5 group-focus-visible:w-2 group-focus-visible:ring-2 group-focus-visible:ring-ring" />
      <span
        aria-hidden="true"
        className="sticky top-(--fragment-offset) ml-4 hidden w-max max-w-72 -translate-y-full rounded-lg bg-popover px-3 py-2 text-13 text-popover-foreground shadow-md ring-1 ring-border group-hover:block group-focus-visible:block"
      >
        {name}
      </span>
    </AppLink>
  )
}

/** The rule a section shows, in one line under its heading */
function RuleLine({ rule }: { rule: Rule }) {
  return (
    <p className="flex flex-wrap items-center gap-x-3 gap-y-1 text-13 text-text-primary/75">
      <RefLink refId={rule.ref ?? ""} href={rule.path} />
      {rule.kind ? <span>{ruleKindWords(rule.kind)}</span> : null}
      {rule.shows_draft ? (
        rule.authors?.length ? <span>draft by <People ids={rule.authors} /></span> : null
      ) : rule.status === "accepted" ? (
        <span>accepted</span>
      ) : rule.status ? (
        <StateChip state={rule.status} />
      ) : null}
      {rule.edit_path ? (
        <AppLink href={rule.edit_path} aria-label={`Edit ${rule.ref}`}>
          Edit
        </AppLink>
      ) : null}
    </p>
  )
}

function Aside({ children }: { children: ReactNode }) {
  return <p className="max-w-[75ch] border-l-2 border-(--color-accent) pl-3 text-13">{children}</p>
}

function Amender({ ref, arranged_at }: { ref?: string; arranged_at?: string }) {
  return (
    <>
      <RefLink refId={ref ?? ""} />
      {arranged_at ? (
        <>
          {" ("}
          <RefLink refId={arranged_at} />)
        </>
      ) : null}
    </>
  )
}

/** An amendment in force, under the text it amends and named by the rule it comes from (WL-REQ-165) */
function Amendment({ amendment, project }: { amendment: DocTextAmendment; project: string }) {
  return (
    <div role="group" aria-label={`Amended by ${amendment.ref}`} className="mt-2 flex min-w-0 flex-col gap-2 border-l-2 border-highlight pl-4">
      <p className="text-13 text-text-primary/75">
        Amended by <Amender {...amendment} />
      </p>
      <p className="max-w-[75ch] font-medium wrap-anywhere">
        <InlineText runs={amendment.heading ?? []} />
      </p>
      {amendment.blocks?.length ? <Text blocks={amendment.blocks} label={`Text of ${plainText(amendment.heading)}`} project={project} /> : null}
      {(amendment.amendments ?? []).map((nested) => (
        <Amendment key={nested.ref} amendment={nested} project={project} />
      ))}
    </div>
  )
}

// BodyView reads its blocks once, so other blocks need another key
const keys = new WeakMap<Block[], number>()
let lastKey = 0
function keyOf(blocks: Block[]) {
  const key = keys.get(blocks) ?? ++lastKey
  keys.set(blocks, key)
  return key
}

/** One stretch of the text. `comments` is the whole document's: a stretch shows and starts the ones on its own bytes. */
export function Text({ blocks, label, project, comments }: { blocks: Block[]; label: string; project: string; comments?: BodyComments }) {
  // A page outside its project's routes still links the project's terms
  const linked = useMemo(() => linkTerms(blocks, project), [blocks, project])
  const own = useMemo<BodyComments | undefined>(() => {
    const bytes = bodyBytes(linked)
    if (!comments || !bytes) return undefined
    const highlights = comments.highlights.flatMap((range) => {
      const start = Math.max(range.start, bytes.start)
      const end = Math.min(range.end, bytes.end)
      return start < end ? [{ ...range, start, end }] : []
    })
    return { ...comments, source: linked, highlights }
  }, [comments, linked])
  return <BodyView key={keyOf(blocks)} blocks={linked as Blocks} comments={own} label={label} />
}
