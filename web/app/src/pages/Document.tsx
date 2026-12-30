import { type ReactNode, useEffect, useMemo, useRef, useState } from "react"
import { Link, useParams, useRouterState, useSearch } from "@tanstack/react-router"
import { type DocAddress, type DocPage, useAcceptCandidate, useAcceptDoc, useDocPage, usePublishTasks } from "@/api/docs"
import { DocApprovals } from "@/components/document/DocApprovals"
import { DocChanges } from "@/components/document/DocChanges"
import { SectionList, Text } from "@/components/document/SectionList"
import { NUMBER, useDocAddress, versionsPath } from "@/components/document/use-doc-address"
import { hashElement } from "@/components/document/use-landing"
import { useThreads } from "@/api/queries"
import { AppLink, linkClass } from "@/components/view/app-link"
import { Chip, StateChip } from "@/components/view/chip"
import { Disclosure, Empty, Fact, Page, QueryPage, Section } from "@/components/view/page"
import { Time } from "@/components/view/time"
import { TwoStepButton } from "@/components/view/two-step-button"
import { Button } from "@/components/ui/button"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import type { Block } from "@/editor/bytes"
import { openRuleRanges } from "@/editor/threads"
import { useBodyComments } from "@/editor/use-body-comments"
import { NotFound } from "@/pages/NotFound"

/** A spec or plan at /projects/$projectId/<kind>/$n (WL-REQ-1757) */
export function Document({ kind }: { kind: "spec" | "plan" }) {
  const address = useDocAddress(kind)
  return address ? <DocumentAt address={address} /> : <NotFound />
}

/** A document with no address under its project, at /docs/$id: it was deleted, or never got a number */
export function DocumentById() {
  const { id } = useParams({ strict: false }) as { id: string }
  if (!NUMBER.test(id)) return <NotFound />
  return (
    <div className="min-h-screen bg-background pt-13 lg:pt-19">
      <DocumentAt address={{ id: Number(id) }} />
    </div>
  )
}

function DocumentAt({ address }: { address: DocAddress }) {
  const source = (useSearch({ strict: false }) as { body?: string }).body === "source"
  const query = useDocPage(address, source)
  return (
    <QueryPage query={query} noun="the document">
      {(page) => <DocumentPage page={page} />}
    </QueryPage>
  )
}

function DocumentPage({ page }: { page: DocPage }) {
  const { tombstone } = page
  return (
    <Page
      title={page.title ?? ""}
      tabTitle={[page.ref, page.title].filter(Boolean).join(" ")}
      chips={
        <>
          <StateChip state={page.status ?? ""} />
          <Chip>{page.ref || page.slug}</Chip>
          <Chip>version {page.version}</Chip>
        </>
      }
      actions={
        page.edit_path ? (
          <Button asChild variant="outline">
            <Link to={page.edit_path as never}>Edit</Link>
          </Button>
        ) : undefined
      }
      meta={
        <>
          <Fact label="Project">
            <AppLink href={`/projects/${page.project}`}>{page.project}</AppLink>
          </Fact>
          <Fact label="Created">
            <Time value={page.created_at} /> by {page.created_by}
          </Fact>
          <Fact label="Updated">
            <Time value={page.updated_at} />
          </Fact>
          {page.owner && page.owner !== page.created_by ? <Fact label="Owner">{page.owner}</Fact> : null}
          <Fact label="Issued">{page.issued}</Fact>
          {page.generated_by_task ? (
            <Fact label="Written by">
              <AppLink href={`/tasks/${page.generated_by_task}`}>{page.generated_by_task}</AppLink>
            </Fact>
          ) : null}
        </>
      }
    >
      <RuleNotice page={page} />
      {tombstone ? (
        <p role="status">
          {tombstone.deleted_by} deleted this document on <Time value={tombstone.deleted_at} />.{tombstone.justification ? ` Reason: ${tombstone.justification}` : null}
        </p>
      ) : null}
      {page.candidate ? <Candidate page={page} /> : null}
      <Review page={page} />
      <Contents page={page} />
      <Body page={page} />
      <Notes page={page} />
      <Relations page={page} />
      <Versions page={page} />
    </Page>
  )
}

/** Says so when the URL's `#rule-<n>` names a rule this document does not arrange (WL-REQ-1809) */
function RuleNotice({ page }: { page: DocPage }) {
  const hash = useRouterState({ select: (state) => state.location.hash })
  const number = /^rule-(\d+)$/.exec(hash)?.[1]
  const missing = number !== undefined && !(page.contents ?? []).some((s) => s.rule?.endsWith(`-${number}`))
  useEffect(() => {
    if (missing && !hashElement(hash)) scrollTo(0, 0)
  }, [hash, missing])
  if (!missing) return null
  const ref = `${page.project_key}-RULE-${number}`
  return (
    <p role="status">
      This document does not arrange rule {number}. {page.project_key ? <>See <AppLink href={`/${ref}`}>{ref}</AppLink>.</> : null}
    </p>
  )
}

function Candidate({ page }: { page: DocPage }) {
  const accept = useAcceptCandidate(page.id ?? 0)
  const candidate = page.candidate!
  return (
    <div className="flex flex-wrap items-center gap-x-4 gap-y-2 rounded-card border border-divider-line/40 p-4">
      <p className="max-w-[75ch] min-w-0 flex-1 basis-80">
        <strong className="font-medium">A candidate revision is open</strong>, by {candidate.created_by} (<Time value={candidate.created_at} />
        ). The accepted version stays authoritative until it lands.
      </p>
      <TwoStepButton confirm={`Accept the candidate revision of ${page.ref}`} disabledReason={candidate.accept?.reason} onConfirm={() => accept.mutateAsync()}>
        Accept revision
      </TwoStepButton>
    </div>
  )
}

function Review({ page }: { page: DocPage }) {
  const accept = useAcceptDoc(page.id ?? 0)
  const publish = usePublishTasks(page.project ?? "", page.id ?? 0)
  const reviewers = page.reviewers ?? []
  const approvals = page.approvals ?? []
  const drafts = `${page.publish?.tasks} draft ${page.publish?.tasks === 1 ? "task" : "tasks"}`
  return (
    <Section
      title="Review"
      actions={
        page.accept || page.publish ? (
          <div className="flex flex-wrap items-center gap-2.5">
            {page.accept ? (
              <TwoStepButton confirm={`Accept ${page.ref}`} disabledReason={page.accept.reason} onConfirm={() => accept.mutateAsync()}>
                Accept
              </TwoStepButton>
            ) : null}
            {page.publish ? (
              <TwoStepButton confirm={`Publish ${drafts} of ${page.ref}`} disabledReason={page.publish.reason} onConfirm={() => publish.mutateAsync()}>
                Publish {drafts}
              </TwoStepButton>
            ) : null}
          </div>
        ) : undefined
      }
    >
      {reviewers.length === 0 ? (
        <Empty>No reviewers assigned.{approvals.length === 0 ? " No approvals open." : null}</Empty>
      ) : (
        <ul aria-label="Reviewers" className="flex flex-wrap items-center gap-x-5 gap-y-2">
          <li aria-hidden="true" className="text-text-primary/60">
            Reviewers
          </li>
          {reviewers.map((reviewer) => (
            <li key={reviewer} className="flex items-center gap-2">
              {reviewer} {page.reviewers_awaiting?.includes(reviewer) ? <Chip tone="warn">awaiting</Chip> : <Chip tone="good">reviewed</Chip>}
            </li>
          ))}
        </ul>
      )}
      {approvals.length > 0 ? <DocApprovals approvals={approvals} /> : reviewers.length > 0 ? <Empty>No approvals open.</Empty> : null}
    </Section>
  )
}

function Contents({ page }: { page: DocPage }) {
  const contents = page.contents ?? []
  if (contents.length === 0) return null
  return (
    <Disclosure title="Table of contents" count={contents.length}>
      <Table>
        <TableHeader>
          <TableRow>
            <TableHead>Section</TableHead>
            <TableHead>Anchor</TableHead>
            <TableHead>Last changed in</TableHead>
            <TableHead>State</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {contents.map((section, i) => (
            <TableRow key={section.anchor || i}>
              <TableCell className="min-w-48 whitespace-normal" style={{ paddingInlineStart: `${Math.max((section.depth ?? 2) - 2, 0) + 0.5}rem` }}>
                <AppLink href={`#${section.anchor}`}>{sectionName(section)}</AppLink>
              </TableCell>
              <TableCell className="font-mono text-13">#{section.anchor}</TableCell>
              <TableCell>version {section.last_revised_in}</TableCell>
              <TableCell>{section.published ? <Chip tone="good">published</Chip> : <Chip>draft</Chip>}</TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </Disclosure>
  )
}

/** A section by its number and heading */
const sectionName = ({ number, heading }: { number?: string; heading?: string }) => [number, heading].filter(Boolean).join(" ")

const NO_BLOCKS: Block[] = []

function Body({ page }: { page: DocPage }) {
  const text = page.text ?? {}
  const subject = { kind: "doc" as const, id: page.id ?? 0, ref: page.ref ?? "", openOn: page.id }
  const compare = useSearch({ strict: false, select: (search: { body?: string }) => (search.body ? undefined : page.compare) })
  const headings = useMemo(() => Object.fromEntries((page.contents ?? []).map((s) => [s.anchor, sectionName(s)])), [page.contents])
  const { comments, panel } = useBodyComments(subject, {
    blocks: NO_BLOCKS,
    body: page.body ?? "",
    version: page.version ?? 0,
    comparing: compare !== undefined,
    sections: headings,
  })
  const threads = useThreads(subject).data
  // On a narrow screen the panel is below the whole text, out of sight of a selection
  const [selected, setSelected] = useState(false)
  const beside = useRef<HTMLDivElement>(null)
  const watched = useMemo(
    () => ({
      ...comments,
      highlights: [...comments.highlights, ...openRuleRanges(threads ?? [], page.text?.sections ?? [], page.body ?? "")],
      onSelect: comments.onSelect
        ? (anchor: Parameters<NonNullable<typeof comments.onSelect>>[0]) => {
            comments.onSelect?.(anchor)
            setSelected(anchor !== null)
          }
        : undefined,
    }),
    [comments, threads, page],
  )
  const live = !page.tombstone
  const ruleAnchors = useMemo(
    () => Object.fromEntries((page.contents ?? []).flatMap((s) => (s.rule ? [[`rule-${s.rule.slice(s.rule.lastIndexOf("-") + 1)}`, s.anchor ?? ""]] : []))),
    [page.contents],
  )
  return (
    <div className="grid min-w-0 gap-x-10 gap-y-8 lg:grid-cols-4">
      <Section title="Body" className="lg:col-span-3" actions={<BodyMode page={page} changes={compare !== undefined} />}>
        {compare ? (
          <>
            <p role="status">
              This shows what {compare.candidate ? `the candidate, version ${compare.to},` : `version ${compare.to}`} changes in version {compare.from}, the last accepted one.
            </p>
            <DocChanges id={page.id ?? 0} from={compare.from ?? 0} to={compare.candidate ? "candidate" : (compare.to ?? 0)} ruleAnchors={ruleAnchors} />
          </>
        ) : (
          <>
            {text.fold_failed ? <p role="status">The amendments could not be read, so this is the stored text without them.</p> : null}
            <SectionList text={text} project={page.project ?? ""} comments={live ? watched : undefined} />
          </>
        )}
      </Section>
      {live ? (
        <div ref={beside} className="min-w-0 scroll-mt-(--fragment-offset) lg:sticky lg:top-(--fragment-offset) lg:max-h-[calc(100vh-var(--fragment-offset)-1rem)] lg:self-start lg:overflow-y-auto">
          {panel}
        </div>
      ) : null}
      {selected && !compare ? (
        <Button
          type="button"
          className="fixed right-5 bottom-5 z-10 lg:hidden"
          onClick={() => {
            setSelected(false)
            beside.current?.scrollIntoView()
            beside.current?.querySelector("textarea")?.focus({ preventScroll: true })
          }}
        >
          Comment on the selection
        </Button>
      ) : null}
    </div>
  )
}

/** Which text is on screen, and the way to the others */
function BodyMode({ page, changes }: { page: DocPage; changes: boolean }) {
  const source = !page.text?.folded && !page.text?.fold_failed
  const mode = (label: string, on: boolean, search: { body?: "text" | "source" }) =>
    on ? (
      <span aria-current="true" className="font-medium">
        {label}
      </span>
    ) : (
      <Link to={page.path as never} search={search as never} resetScroll={false} className={linkClass}>
        {label}
      </Link>
    )
  return (
    <nav aria-label="Which text" className="flex flex-wrap gap-x-4 gap-y-1 text-13">
      {page.compare ? mode("Changes", changes, {}) : null}
      {mode("With amendments", !changes && !source, page.compare ? { body: "text" } : {})}
      {mode("Stored source", !changes && source, { body: "source" })}
    </nav>
  )
}

function Notes({ page }: { page: DocPage }) {
  const notes = page.notes ?? []
  return (
    <Section title="Notes" count={notes.length || undefined}>
      {notes.length === 0 ? (
        <Empty>None.</Empty>
      ) : (
        <ul className="flex flex-col gap-5">
          {notes.map((note) => (
            <li key={note.id} className="flex min-w-0 flex-col gap-1.5">
              <p className="flex flex-wrap gap-x-3 gap-y-1 text-13 text-text-primary/75">
                <AppLink href={`#${note.anchor}`}>#{note.anchor}</AppLink>
                <span>{note.created_by}</span>
                <Time value={note.created_at} />
                {note.task ? <AppLink href={`/tasks/${note.task}`}>{note.task}</AppLink> : null}
              </p>
              {note.blocks?.length ? <Text blocks={note.blocks} label="Note" project={page.project ?? ""} /> : null}
            </li>
          ))}
        </ul>
      )}
    </Section>
  )
}

function Relations({ page }: { page: DocPage }) {
  const out = page.relations?.out ?? []
  const into = page.relations?.in ?? []
  return (
    <Disclosure title="Relations" count={out.length + into.length}>
      <RelationList title="Out of this document" rows={out} />
      <RelationList title="Into this document" rows={into} />
    </Disclosure>
  )
}

function RelationList({ title, rows }: { title: string; rows: NonNullable<NonNullable<DocPage["relations"]>["out"]> }) {
  return (
    <section aria-label={title} className="flex flex-col gap-2">
      <h3 className="font-medium">{title}</h3>
      {rows.length === 0 ? (
        <Empty>None.</Empty>
      ) : (
        <ul className="flex flex-col gap-3 sm:gap-1.5">
          {rows.map((row, i) => (
            <li key={i} className="flex flex-wrap items-center gap-x-2 gap-y-1 wrap-anywhere">
              {row.anchor ? <AppLink href={`#${row.anchor}`}>#{row.anchor}</AppLink> : null}
              <Chip>{row.type}</Chip>
              <span className="min-w-0">{row.url ? <AppLink href={row.url}>{row.label}</AppLink> : row.label}</span>
            </li>
          ))}
        </ul>
      )}
    </section>
  )
}

function Versions({ page }: { page: DocPage }) {
  const versions = page.versions ?? []
  if (versions.length === 0) return null
  const base = versionsPath(page.path, page.id)
  const link = (version: number | undefined, children: ReactNode) => <AppLink href={`${base}/${version}`}>{children}</AppLink>
  return (
    <Disclosure title="Versions" count={versions.length}>
      <Table>
        <TableHeader>
          <TableRow>
            <TableHead>Version</TableHead>
            <TableHead>Title</TableHead>
            <TableHead>Issued</TableHead>
            <TableHead>Snapshot</TableHead>
            <TableHead>Accepted</TableHead>
            <TableHead>Compare</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {versions.map((v) => (
            <TableRow key={v.version}>
              <TableCell>{link(v.version, v.version)}</TableCell>
              <TableCell className="min-w-48 whitespace-normal">{link(v.version, v.title)}</TableCell>
              <TableCell>{v.issued}</TableCell>
              <TableCell>
                <Time value={v.created_at} />
              </TableCell>
              <TableCell>{v.accepted ? "yes" : null}</TableCell>
              <TableCell>
                {v.version === page.version ? null : (
                  <AppLink href={`${base}/${page.version}?from=${v.version}`}>
                    {v.version} to {page.version}
                    <span className="sr-only">: what changed</span>
                  </AppLink>
                )}
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </Disclosure>
  )
}
