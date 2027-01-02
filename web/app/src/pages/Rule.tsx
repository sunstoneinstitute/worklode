import type { ReactNode } from "react"
import { Link, useParams, useSearch } from "@tanstack/react-router"
import { useProject } from "@/api/queries"
import { type RuleDetail, type RuleVersion, type RuleVersionDetail, ruleRead, useAcceptRule, useRule, useRuleVersion, useRuleVersions } from "@/api/rule"
import { ChangeNotice } from "@/components/ChangeNotice"
import { AppLink, RefLink, linkClass } from "@/components/view/app-link"
import { BodyChanges, ChangesSwitch, TextChange } from "@/components/view/BodyChanges"
import { Chip, StateChip } from "@/components/view/chip"
import { Disclosure, Empty, Page, QueryPage, QueryPart, Section } from "@/components/view/page"
import { Time } from "@/components/view/time"
import { TwoStepButton } from "@/components/view/two-step-button"
import { Button } from "@/components/ui/button"
import { LoadingBlock } from "@/components/ui/load-state"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import type { Blocks } from "@/editor/BodyEditor"
import { BodyView } from "@/editor/BodyView"
import type { Block } from "@/editor/bytes"
import { usePersonName } from "@/hooks/use-person-name"
import { linkWords, ruleKindWords } from "@/lib/words"
import { useBodyComments } from "@/editor/use-body-comments"
import { NotFound } from "@/pages/NotFound"

const NUMBER = /^[1-9]\d*$/

/** A design rule, or one of its versions, at /projects/$projectId/rule/$n and /$ver (WL-REQ-1756) */
export function Rule() {
  const { projectId, n, ver } = useParams({ strict: false }) as { projectId: string; n: string; ver?: string }
  const project = useProject(projectId)
  if (!NUMBER.test(n) || (ver !== undefined && !NUMBER.test(ver))) return <NotFound />
  // ProjectLayout answers a project that fails to load
  if (!project.data) return <LoadingBlock label="Loading" className="m-5 h-80 lg:m-page" />
  // The number names the rule; RULE is one spelling of its ref's kind
  return <RuleAt key={n} ruleRef={`${project.data.key}-RULE-${n}`} path={`/projects/${encodeURIComponent(projectId)}/rule/${n}`} version={ver === undefined ? undefined : Number(ver)} />
}

function RuleAt({ ruleRef, path, version }: { ruleRef: string; path: string; version?: number }) {
  const current = useRule(ruleRef)
  const named = useRuleVersion(ruleRef, version)
  return (
    <QueryPage query={current} noun="the rule">
      {(rule) =>
        version === undefined || version === rule.version ? (
          <>
            <RulePage rule={rule} current={rule} path={path} />
            {/* The page of one numbered version does not look (WL-REQ-1997) */}
            {version === undefined ? <ChangeNotice shown={current} watched={ruleRead(ruleRef)} name={rule.ref ?? ruleRef} /> : null}
          </>
        ) : (
          <QueryPage query={named} noun="this version">
            {(old) => <RulePage rule={old} current={rule} path={path} />}
          </QueryPage>
        )
      }
    </QueryPage>
  )
}

/**
 * Which version the text is compared with, from `?view=`: a version's number,
 * or `draft` for no comparison. A draft is compared with the accepted version
 * it would replace unless the address says otherwise (WL-REQ-1912). A withdrawn
 * or superseded rule is no draft, even if nobody accepted its newest version.
 */
function useComparison(rule: RuleVersionDetail, current: RuleDetail) {
  const view = String((useSearch({ strict: false }) as { view?: unknown }).view)
  const draft = rule.version === current.version && current.status === "draft"
  const accepted = draft ? current.last_accepted_version : undefined
  const named = NUMBER.test(view) && Number(view) !== rule.version ? Number(view) : undefined
  return { accepted, from: named ?? (view === "draft" ? undefined : accepted) }
}

/** `rule` is the version shown, `current` the newest one */
function RulePage({ rule, current, path }: { rule: RuleVersionDetail; current: RuleDetail; path: string }) {
  const newest = rule.version === current.version
  const personName = usePersonName()
  const versions = useRuleVersions(current.ref ?? "")
  const { accepted, from } = useComparison(rule, current)
  const oldHeading = from === undefined ? undefined : versions.data?.find((v) => v.version === from)?.heading
  const body: BodyProps = { rule, from, top: <Comparison shown={rule.version ?? 0} from={from} accepted={accepted} /> }
  return (
    <Page
      title={
        <>
          {rule.ref}: <TextChange before={oldHeading} after={rule.heading} />
        </>
      }
      tabTitle={`${rule.ref}: ${rule.heading}`}
      chips={
        <>
          <StateChip state={rule.status ?? ""} />
          <Chip>{ruleKindWords(rule.kind)}</Chip>
          <Chip>version {rule.version}</Chip>
          {rule.owner ? <Chip title={rule.owner}>{`owner ${personName(rule.owner)}`}</Chip> : null}
          {(rule.tags ?? []).map((tag) => (
            <Chip key={tag}>{tag}</Chip>
          ))}
        </>
      }
      actions={newest ? <Actions rule={current} path={path} /> : undefined}
    >
      {newest ? null : (
        <p role="status">
          This is version {rule.version}. The current version is {current.version}. <AppLink href={path}>Back to the current version</AppLink>
        </p>
      )}
      <div className="grid min-w-0 gap-x-10 gap-y-8 lg:grid-cols-4 lg:grid-rows-[auto_1fr]">
        {newest ? <CurrentBody {...body} rule={current} /> : <Body {...body} />}
        <div className="flex min-w-0 flex-col gap-8 border-t border-divider-line/40 pt-8 lg:col-span-3">
          <ArrangedIn rule={rule} />
          <CoveredBy rule={rule} />
          <Governs rule={rule} />
          <OtherRules rule={rule} />
          <QueryPart query={versions} noun="the versions">
            {(list) => (list.length ? <Versions list={list} shown={rule.version} path={path} /> : null)}
          </QueryPart>
        </div>
      </div>
    </Page>
  )
}

function Actions({ rule, path }: { rule: RuleDetail; path: string }) {
  const accept = useAcceptRule(rule)
  const signedOut = rule.accept?.reason === "sign in to accept" ? rule.accept.reason : undefined
  return (
    <>
      {rule.accept && !rule.accept.allowed && !signedOut ? <p className="text-text-primary/75">{rule.accept.reason}</p> : null}
      {rule.accept && (rule.accept.allowed || signedOut) ? (
        <>
          <TwoStepButton confirm={`Accept ${rule.ref} v${rule.version}`} disabledReason={signedOut} onConfirm={() => accept.mutateAsync(false)}>
            Accept
          </TwoStepButton>
          {rule.accept.substantive ? (
            <TwoStepButton
              variant="outline"
              confirm={`Accept ${rule.ref} v${rule.version} as substantive`}
              disabledReason={signedOut}
              onConfirm={() => accept.mutateAsync(true)}
            >
              Accept as substantive
            </TwoStepButton>
          ) : null}
        </>
      ) : null}
      <Button asChild variant="outline">
        <Link to={`${path}/edit` as never}>Edit</Link>
      </Button>
    </>
  )
}

/** Says what the text is compared with, and offers the text alone */
function Comparison({ shown, from, accepted }: { shown: number; from?: number; accepted?: number }) {
  if (accepted !== undefined && (from === undefined || from === accepted)) return <ChangesSwitch from={accepted} to={shown} />
  if (from === undefined) return null
  return (
    <p role="status">
      This shows what changed from version {from} to version {shown}.{" "}
      <Link to="." search={{ view: accepted === undefined ? undefined : "draft" } as never} className={linkClass}>
        Show version {shown} alone
      </Link>
    </p>
  )
}

type Comments = ReturnType<typeof useBodyComments>["comments"]
/** `from` is the version to compare with, `top` what stands above the text */
type BodyProps = { rule: RuleVersionDetail; from?: number; top: ReactNode; comments?: Comments }

function Body({ rule, from, top, comments }: BodyProps) {
  const key = `${rule.version}:${rule.body_sha256}`
  return (
    <section aria-label="Text" className="flex min-w-0 flex-col gap-4 lg:col-span-3">
      {top}
      {from !== undefined ? (
        <ChangedText key={`${from}:${key}`} rule={rule} from={from} />
      ) : rule.blocks?.length ? (
        <BodyView key={key} blocks={rule.blocks as Blocks} comments={comments} />
      ) : (
        <Empty>This rule has no text.</Empty>
      )}
    </section>
  )
}

function ChangedText({ rule, from }: { rule: RuleVersionDetail; from: number }) {
  const old = useRuleVersion(rule.ref ?? "", from)
  if (old.isPending) return <LoadingBlock label="Loading" className="h-40" />
  return <BodyChanges before={old.data ? ((old.data.blocks ?? []) as Blocks) : null} after={(rule.blocks ?? []) as Blocks} />
}

const NO_BLOCKS: Block[] = []

/** The current version's text beside its comments (WL-REQ-1317) */
function CurrentBody({ rule, ...body }: Omit<BodyProps, "rule"> & { rule: RuleDetail }) {
  const { comments, panel } = useBodyComments(
    { kind: "rule", id: rule.id ?? 0, ref: rule.ref ?? "", openOn: rule.arranged_in?.[0]?.doc },
    { blocks: rule.blocks ?? NO_BLOCKS, body: rule.body ?? "", version: rule.version ?? 0, comparing: body.from !== undefined },
  )
  return (
    <>
      <Body {...body} rule={rule} comments={comments} />
      <div className="min-w-0 lg:row-span-2">{panel}</div>
    </>
  )
}

const list = "flex flex-col gap-2"
const quiet = "text-text-primary/70"

function ArrangedIn({ rule }: { rule: RuleVersionDetail }) {
  const rows = rule.arranged_in ?? []
  return (
    <Section title="Part of">
      {rows.length === 0 ? (
        <Empty>No document has this rule yet.</Empty>
      ) : (
        <ul className={list}>
          {rows.map((a) => (
            <li key={`${a.doc}#${a.anchor}`}>
              <AppLink href={`/${a.doc_ref}#${a.anchor}`} className="font-medium">
                {a.doc_ref}, section {(a.anchor ?? "").replace(/^sec-/, "")}
              </AppLink>{" "}
              <span className={quiet}>heading level {a.depth}</span>
            </li>
          ))}
        </ul>
      )}
    </Section>
  )
}

const CLOSED = ["superseded", "withdrawn"]

function CoveredBy({ rule }: { rule: RuleVersionDetail }) {
  const plans = rule.covered_by ?? []
  const rows = (live: boolean) => {
    const some = plans.filter((p) => !CLOSED.includes(p.status ?? "") === live)
    if (some.length === 0) return null
    return (
      <ul className={list}>
        {some.map((p) => (
          <li key={p.doc} className="flex flex-wrap items-center gap-2">
            <RefLink refId={p.doc_ref ?? ""} /> <StateChip state={p.status ?? ""} />
          </li>
        ))}
      </ul>
    )
  }
  const closed = rows(false)
  return (
    <Section title="Covered by">
      {rows(true) ?? <Empty>No plan covers this rule.</Empty>}
      {closed ? (
        <Disclosure title="Superseded and withdrawn plans" count={plans.filter((p) => CLOSED.includes(p.status ?? "")).length}>
          {closed}
        </Disclosure>
      ) : null}
    </Section>
  )
}

// How a task came to follow a rule, and a rule to name another
const TASK_LINKS: Record<string, string> = { plan: "from its plan", manual: "linked by hand", gate: "from its pull request" }
const RULE_LINKS: Record<string, string> = { manual: "linked by hand", derived: "read from the text", refactor: "recorded with the change" }

function Governs({ rule }: { rule: RuleVersionDetail }) {
  const tasks = rule.governed_tasks ?? []
  return (
    <Section title="Tasks it governs" count={tasks.length || undefined}>
      {tasks.length === 0 ? (
        <Empty>No task follows this rule yet.</Empty>
      ) : (
        <ul className={list}>
          {tasks.map((t) => (
            <li key={t.id} className="flex flex-wrap items-center gap-x-2 gap-y-1">
              <AppLink href={`/tasks/${t.id}`} className="font-medium whitespace-nowrap">
                {t.id}
              </AppLink>
              <span className="min-w-0 wrap-anywhere">{t.title}</span>
              <StateChip state={t.state ?? ""} />
              <span className={quiet}>
                {TASK_LINKS[t.source ?? ""] ?? t.source}, at version {t.rule_version}
              </span>
            </li>
          ))}
        </ul>
      )}
    </Section>
  )
}

function OtherRules({ rule }: { rule: RuleVersionDetail }) {
  const edges = rule.edges ?? []
  return (
    <Section title="Links to other rules" count={edges.length || undefined}>
      {edges.length === 0 ? (
        <Empty>No links to other rules.</Empty>
      ) : (
        <ul className={list}>
          {edges.map((e) => {
            const out = e.from === rule.ref
            const [verb, tail] = linkWords(e.type)
            const other = (
              <>
                <RuleRef to={(out ? e.to : e.from) ?? ""} /> {out ? e.to_heading : e.from_heading}
              </>
            )
            return (
              <li key={`${e.type} ${e.from} ${e.to} ${e.source}`} className="wrap-anywhere">
                {out ? <>This rule {verb} {other}</> : <>{other} {verb} this rule</>}
                {tail ? ` ${tail}` : null} <span className={quiet}>({RULE_LINKS[e.source ?? ""] ?? e.source})</span>
              </li>
            )
          })}
        </ul>
      )}
    </Section>
  )
}

function RuleRef({ to }: { to: string }) {
  return (
    <AppLink href={`/rules/${to}`} className="font-medium whitespace-nowrap">
      {to}
    </AppLink>
  )
}

/** Always from the older version to the newer one */
function CompareLink({ path, from, to }: { path: string; from: number; to: number }) {
  return (
    <Link to={`${path}/${to}` as never} search={{ view: from } as never} className={linkClass}>
      {from} to {to}
      <span className="sr-only">: what changed</span>
    </Link>
  )
}

function Versions({ list, shown, path }: { list: RuleVersion[]; shown?: number; path: string }) {
  return (
    <Section title="Versions" count={list.length}>
      <Table>
        <TableHeader>
          <TableRow>
            <TableHead>Version</TableHead>
            <TableHead>Heading</TableHead>
            <TableHead>Created</TableHead>
            <TableHead>Accepted</TableHead>
            <TableHead>Compare</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {list.map((v) => (
            <TableRow key={v.version} aria-current={v.version === shown ? "true" : undefined}>
              <TableCell>
                <Link to={`${path}/${v.version}` as never} className={linkClass}>
                  {v.version}
                </Link>
              </TableCell>
              <TableCell className="min-w-40 wrap-anywhere whitespace-normal">
                <Link to={`${path}/${v.version}` as never} className={linkClass}>
                  {v.heading}
                </Link>
              </TableCell>
              <TableCell>
                <Time value={v.created_at} />
              </TableCell>
              <TableCell>{v.accepted ? "yes" : v.accepted_unrecorded ? "not recorded" : "no"}</TableCell>
              <TableCell>
                {v.version === shown || !v.version || !shown ? null : (
                  <CompareLink path={path} from={Math.min(v.version, shown)} to={Math.max(v.version, shown)} />
                )}
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </Section>
  )
}
