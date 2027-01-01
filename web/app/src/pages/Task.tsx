import { type MouseEvent, type ReactNode, useEffect, useState } from "react"
import { Link, useMatch, useNavigate, useParams } from "@tanstack/react-router"
import { useMe, useProject } from "@/api/queries"
import { type PrerequisiteNode, type TaskLink, type TaskPage, type TaskPrerequisites, usePublishTask, useTaskActivity, useTaskPage } from "@/api/task"
import { Button } from "@/components/ui/button"
import { LoadingBlock } from "@/components/ui/load-state"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { AppLink, RefLink, linkClass } from "@/components/view/app-link"
import { Chip, StateChip } from "@/components/view/chip"
import { People, ProjectLink } from "@/components/view/names"
import { Disclosure, Empty, Fact, Page, QueryPage, QueryPart } from "@/components/view/page"
import { Time } from "@/components/view/time"
import { TwoStepButton } from "@/components/view/two-step-button"
import type { Blocks } from "@/editor/BodyEditor"
import { BodyView } from "@/editor/BodyView"
import { ProjectFrame } from "@/layouts/ProjectLayout"
import { stageWords } from "@/lib/words"
import { NotFound } from "@/pages/NotFound"

/** A task, at /projects/$projectId/<its kind>/$n (WL-REQ-1755) */
export function Task() {
  const { projectId, n } = useParams({ strict: false }) as { projectId: string; n: string }
  const project = useProject(projectId)
  if (!/^[1-9]\d*$/.test(n)) return <NotFound />
  // ProjectLayout answers a project that fails to load
  if (!project.data) return <LoadingBlock label="Loading" className="m-5 h-80 lg:m-page" />
  return <TaskAt id={`${project.data.key}-${n}`} />
}

/** A task by its id alone, at /tasks/$taskId: the way to one whose project the link did not name */
export function TaskById() {
  const { taskId } = useParams({ strict: false }) as { taskId: string }
  const page = useTaskPage(taskId)
  return (
    <ProjectFrame projectId={page.data?.project}>
      <TaskAt id={taskId} />
    </ProjectFrame>
  )
}

function TaskAt({ id }: { id: string }) {
  const page = useTaskPage(id)
  const navigate = useNavigate()
  // This page's own address: the router's location is already the next page's while this one leaves
  const at = useMatch({ strict: false, select: (match) => match.pathname })
  const path = page.data?.path
  // The address may name another kind, or an id the task had before
  useEffect(() => {
    if (path && decodeURI(path) !== decodeURI(at)) void navigate({ to: path as never, hash: true, search: true as never, replace: true })
  }, [path, at, navigate])
  return (
    <QueryPage query={page} noun="the task">
      {(task) => <TaskView key={task.id} task={task} />}
    </QueryPage>
  )
}

const list = "flex flex-col gap-2"
const quiet = "text-text-primary/70"

const taskPath = (id: string) => `/tasks/${encodeURIComponent(id)}`

function TaskView({ task }: { task: TaskPage }) {
  const { project = "" } = task
  const base = `/projects/${encodeURIComponent(project)}`
  const reviewers = task.reviewers ?? []
  return (
    <Page
      title={`${task.id}: ${task.title}`}
      chips={
        <>
          <StateChip state={task.display_state ?? ""} />
          <Chip title="Priority">{task.priority}</Chip>
          <Chip title="Kind">{task.kind}</Chip>
          {task.human_only ? <Chip>people only</Chip> : null}
          {task.needs_decomposition ? <Chip>needs splitting up</Chip> : null}
        </>
      }
      actions={<Actions task={task} />}
      meta={
        <>
          <Fact label="Project">
            <ProjectLink id={project} />
          </Fact>
          {task.milestone ? (
            <Fact label="Milestone">
              <AppLink href={`${base}/milestones`}>{task.milestone}</AppLink> {task.milestone_title}
            </Fact>
          ) : null}
          <Fact label="Assigned to">{task.assignee ? <People ids={[task.assignee]} /> : null}</Fact>
          <Fact label="Reviewers">{reviewers.length ? <People ids={reviewers} /> : null}</Fact>
          <Fact label="Due">{task.due}</Fact>
          <Fact label="Concern">{task.concern}</Fact>
          {task.plan ? (
            <Fact label="Plan">
              <DocLink doc={task.plan} />
            </Fact>
          ) : null}
          {task.about ? (
            <Fact label="About">
              <DocLink doc={task.about} anchor={task.about_anchor} />
            </Fact>
          ) : null}
          {task.review ? (
            <Fact label="Review">
              <AppLink href={`${base}/reviews/${task.review.id}`}>
                {task.review.state}, round {task.review.round}
              </AppLink>
            </Fact>
          ) : null}
          <Fact label="Branch">{task.branch ? <code className="text-xs wrap-anywhere">{task.branch}</code> : null}</Fact>
          <Fact label="Skills">{(task.skills ?? []).join(", ")}</Fact>
          <Fact label="Secrets">{(task.secrets ?? []).join(", ")}</Fact>
          <span>
            <span className="text-text-primary/60">Created</span> <Time value={task.created_at} /> by <People ids={[task.created_by]} />
          </span>
          <Fact label="Updated">
            <Time value={task.updated_at} />
          </Fact>
        </>
      }
    >
      <Notices task={task} deleted={`${base}/deleted`} />
      <section aria-label="Body" className="min-w-0">
        {task.blocks?.length ? <BodyView key={task.body_sha256} blocks={task.blocks as Blocks} /> : <Empty>This task has no description.</Empty>}
      </section>
      <div>
        <Prerequisites task={task} />
        <Decisions task={task} />
        <Attachments task={task} />
        <PullRequests task={task} />
        <Sessions task={task} />
        <Activity task={task} />
        <Generated task={task} />
        <Links task={task} />
        <Timeline task={task} />
      </div>
    </Page>
  )
}

function Actions({ task }: { task: TaskPage }) {
  const signedIn = !!useMe().id
  const publish = usePublishTask(task)
  return (
    <>
      {task.state === "draft" && !task.tombstone ? (
        <TwoStepButton confirm={`Publish ${task.id}`} disabledReason={signedIn ? undefined : "sign in to publish"} onConfirm={() => publish.mutateAsync()}>
          Publish
        </TwoStepButton>
      ) : null}
      {task.edit_path ? (
        <Button asChild variant="outline">
          <Link to={task.edit_path as never}>Edit</Link>
        </Button>
      ) : null}
    </>
  )
}

/** What a reader needs before the body: that the task is deleted, who holds it, and what its delivery waits for */
function Notices({ task, deleted }: { task: TaskPage; deleted: string }) {
  const lease = task.lease
  const held = task.prerequisites?.merge_held_by ?? []
  const warnings = task.deploy_warnings ?? []
  const open = (task.pull_requests ?? []).filter((pr) => pr.state === "open")
  if (!task.tombstone && !lease && !held.length && !warnings.length && !open.length) return null
  return (
    <ul className={list}>
      {task.tombstone ? (
        <li>
          <Chip tone="bad">deleted</Chip> Deleted <Time value={task.tombstone.deleted_at} /> by <People ids={[task.tombstone.deleted_by]} />. It can be restored from the{" "}
          <AppLink href={deleted}>deleted items</AppLink>.{task.tombstone.justification ? ` Reason: ${task.tombstone.justification}` : ""}
        </li>
      ) : null}
      {lease ? (
        <li>
          <strong className="font-medium">Claimed by</strong> <People ids={[lease.actor_id]} /> until <Time value={lease.expires_at} />
          {lease.worktree ? (
            <>
              {" "}
              in <code className="text-xs wrap-anywhere">{lease.worktree}</code>
            </>
          ) : null}
        </li>
      ) : null}
      {held.length ? (
        <li>
          <strong className="font-medium">Merge later:</strong> its pull request waits for <Named ids={held} from={task.relations} />, which {held.length === 1 ? "goes" : "go"} live first. The work itself can go on.
        </li>
      ) : null}
      {warnings.map((w) => (
        <li key={`${w.environment}:${w.id}`}>
          <Chip tone="warn">deployed too early</Chip> This is on {w.environment}, but <RefLink refId={w.id ?? ""} href={taskPath(w.id ?? "")} /> {w.title}, which goes first, is not.
        </li>
      ))}
      {open.map((pr) => (
        <PullRequest key={`${pr.repo}#${pr.number}`} pr={pr} />
      ))}
    </ul>
  )
}

const CI_TONE = { passed: "good", failed: "bad", running: "warn" } as const

function PullRequest({ pr }: { pr: NonNullable<TaskPage["pull_requests"]>[number] }) {
  return (
    <li className="flex flex-wrap items-center gap-x-2 gap-y-1">
      <span>
        Pull request{" "}
        {pr.url ? (
          <AppLink href={pr.url} className="font-medium" title={pr.repo}>
            {pr.label}
          </AppLink>
        ) : (
          <span className="font-medium">{pr.label}</span>
        )}{" "}
        {pr.title}
      </span>
      <StateChip state={pr.state ?? ""} />
      {pr.ci ? <Chip tone={CI_TONE[pr.ci as keyof typeof CI_TONE]}>CI {pr.ci}</Chip> : null}
      {pr.queued ? <Chip tone="info">in merge queue</Chip> : null}
      <Time value={pr.merged_at} />
    </li>
  )
}

/** The pull requests that are done; the open ones stand above the body */
function PullRequests({ task }: { task: TaskPage }) {
  const done = (task.pull_requests ?? []).filter((pr) => pr.state !== "open")
  if (!done.length) return null
  return (
    <Disclosure title="Merged and closed pull requests" count={done.length}>
      <ul className={list}>
        {done.map((pr) => (
          <PullRequest key={`${pr.repo}#${pr.number}`} pr={pr} />
        ))}
      </ul>
    </Disclosure>
  )
}

type DocRef = NonNullable<TaskPage["plan"]>

function DocLink({ doc, anchor }: { doc: DocRef; anchor?: string }) {
  return (
    <>
      <RefLink refId={`${doc.ref}${anchor ? `#${anchor}` : ""}`} href={`${doc.url || `/${doc.ref}`}${anchor ? `#${anchor}` : ""}`} /> {doc.title}
    </>
  )
}

function Ids({ ids }: { ids: string[] }) {
  return ids.map((id, i) => (
    <span key={id}>
      {i ? ", " : null}
      <RefLink refId={id} href={taskPath(id)} />
    </span>
  ))
}

/** Tasks in a sentence, each with its title where the page has it */
function Named({ ids, from }: { ids: string[]; from: TaskPage["relations"] }) {
  const known = (from ?? []).flatMap((relation) => relation.tasks ?? [])
  return ids.map((id, i) => (
    <span key={id}>
      {i === 0 ? null : i === ids.length - 1 ? " and " : ", "}
      <RefLink refId={id} href={taskPath(id)} /> {known.find((task) => task.id === id)?.title}
    </span>
  ))
}

function TaskLine({ task }: { task: TaskLink }) {
  const { id = "", title, state = "", deleted, kinds } = task
  return (
    <li>
      <RefLink refId={id} href={taskPath(id)} /> {title} <StateChip state={state} /> {deleted ? <Chip tone="bad">deleted</Chip> : null}
      {kinds?.length ? <span className={quiet}> ({kinds.map(stageWords).join(", ")})</span> : null}
    </li>
  )
}

const plural = (n: number, one: string) => `${n} ${one}${n === 1 ? "" : "s"}`

/** Every open task this one waits for: the tree a level at a time, then all of them by name */
function Prerequisites({ task }: { task: TaskPage }) {
  const p = task.prerequisites
  if (!p?.remaining && !p?.plans?.length) return null
  const { remaining = 0, direct = 0, hidden = 0, candidates = [], cycle = [], plans = [], tree = [], list: all = [] } = p
  return (
    <Disclosure title="Prerequisites" count={remaining} id="prerequisites">
      <p>
        <strong className="font-medium">{remaining}</strong> open prerequisite {remaining === 1 ? "task" : "tasks"}, <strong className="font-medium">{direct}</strong> direct.
        {candidates.length ? (
          <>
            {" "}
            Ready to start next: <Ids ids={candidates} />.{" "}
            <span className={quiet}>No open task holds them up. An unfinished plan, or somebody already working on them, still can.</span>
          </>
        ) : null}
      </p>
      {cycle.length ? (
        <p role="note">
          <Chip tone="bad">cycle</Chip> The prerequisites loop back through <Ids ids={cycle} />. No task on the loop can finish first, so the list above is not complete. In
          the tree, the link that closes the loop is marked cycle.
        </p>
      ) : null}
      {hidden ? (
        <p role="note">
          The tree shows the {remaining - hidden} nearest prerequisites; {hidden} more are in the list below.
        </p>
      ) : null}
      {plans.length ? (
        <>
          <h3 className="font-medium">Plans that come first</h3>
          <ul className={list}>
            {plans.map((plan) => (
              <li key={plan.id}>
                <DocLink doc={plan} /> <StateChip state={plan.status ?? ""} />
              </li>
            ))}
          </ul>
        </>
      ) : null}
      {tree.length ? (
        <>
          <Tree task={task} prerequisites={p} />
          <details>
            <summary className="cursor-pointer">Full list, nearest first</summary>
            <ol className={`${list} pt-3`}>
              {all.map((node) => (
                <li key={node.id}>
                  <RefLink refId={node.id ?? ""} href={taskPath(node.id ?? "")} /> {node.title} <StateChip state={node.state ?? ""} /> {node.cycle ? <Chip tone="bad">cycle</Chip> : null}{" "}
                  <span className={quiet}>needed by {(node.needed_by ?? []).join(", ")}</span>
                </li>
              ))}
            </ol>
          </details>
        </>
      ) : null}
    </Disclosure>
  )
}

const card = "flex w-72 max-w-full flex-col gap-1 rounded-lg border border-divider-line/40 p-3"
const cardId = (id: string | undefined) => `prerequisite-${id}`

function Tree({ task, prerequisites: p }: { task: TaskPage; prerequisites: TaskPrerequisites }) {
  return (
    <div className="flex flex-col gap-3">
      <div id={cardId(task.id)} tabIndex={-1} className={`${card} border-highlight`}>
        <Card node={{ id: task.id, title: task.title, levels: p.levels, below: p.below }} label={<Chip>this task</Chip>} />
      </div>
      <Level nodes={p.tree ?? []} />
    </div>
  )
}

function Level({ nodes }: { nodes: PrerequisiteNode[] }) {
  return (
    <ul className="flex flex-wrap items-start gap-3 border-l border-divider-line/40 pl-3">
      {nodes.map((node) => (
        // An opened card takes the row, so its next level has room below it
        <li key={`${node.id}${node.ref ? "-again" : ""}`} className="max-w-full min-w-0 has-[>details[open]]:basis-full">
          <Node node={node} />
        </li>
      ))}
    </ul>
  )
}

/** One place a task stands in the tree. It is drawn in full once; anywhere else is a link to that card. */
function Node({ node }: { node: PrerequisiteNode }) {
  if (node.ref) {
    return (
      <a href={`#${cardId(node.id)}`} title={[node.id, node.title].filter(Boolean).join(": ")} onClick={(event) => reveal(event, cardId(node.id))} className={`${card} w-auto flex-row flex-wrap items-center border-dashed ${linkClass}`}>
        <span aria-hidden="true">↪</span> {node.id} {node.kinds ? <span className={quiet}>{node.kinds}</span> : null} {node.cycle ? <Chip tone="bad">cycle</Chip> : <span className={quiet}>shown above</span>}
      </a>
    )
  }
  const body = <Card node={node} label={<StateChip state={node.state ?? ""} />} opens={!!node.children?.length} />
  if (!node.children?.length) {
    return (
      <div id={cardId(node.id)} tabIndex={-1} className={card}>
        {body}
      </div>
    )
  }
  return (
    <details id={cardId(node.id)} tabIndex={-1} className="min-w-0 [&[open]>summary_[data-opens]]:rotate-90">
      <summary className={`${card} cursor-pointer list-none [&::-webkit-details-marker]:hidden`}>{body}</summary>
      <div className="pt-3 pl-3">
        <Level nodes={node.children} />
      </div>
    </details>
  )
}

/** `opens` draws the triangle of a card whose own prerequisites unfold below it */
function Card({ node, label, opens = false }: { node: PrerequisiteNode; label: ReactNode; opens?: boolean }) {
  return (
    <>
      <span className="flex flex-wrap items-center gap-2">
        <RefLink refId={node.id ?? ""} href={taskPath(node.id ?? "")} />
        {label}
        {node.kinds ? <span className={quiet}>{node.kinds}</span> : null}
      </span>
      <span className="wrap-anywhere">{node.title}</span>
      {node.levels ? (
        <span className={quiet}>
          {opens ? (
            <span role="img" aria-label="Opens the level below." className="mr-1.5 inline-block transition-transform" data-opens>
              ▸
            </span>
          ) : null}
          {plural(node.levels, "level")} · {plural(node.below ?? 0, "task")} below
        </span>
      ) : null}
    </>
  )
}

/** Follows a reference to its card, which may sit under cards that are closed */
function reveal(event: MouseEvent, id: string) {
  const target = document.getElementById(id)
  if (!target) return
  event.preventDefault()
  for (let el = target.parentElement; el; el = el.parentElement) if (el instanceof HTMLDetailsElement) el.open = true
  target.scrollIntoView({ block: "center" })
  target.focus({ preventScroll: true })
}

function Decisions({ task }: { task: TaskPage }) {
  const decisions = task.decisions ?? []
  if (!decisions.length) return null
  const open = decisions.filter((d) => !d.answer).length
  return (
    <Disclosure title="Decisions" count={open ? `${decisions.length}, ${open} open` : decisions.length}>
      <ol className="flex flex-col gap-5">
        {decisions.map((d) => (
          <li key={d.key} className="flex flex-col gap-1.5">
            <h3 className="font-medium whitespace-pre-wrap">
              {d.key}: {d.question}
            </h3>
            {d.context ? <p className="whitespace-pre-wrap">{d.context}</p> : null}
            {d.options?.length ? (
              <ul className="ml-5 list-disc">
                {d.options.map((o) => (
                  <li key={o.label}>
                    {o.label}
                    {o.description ? <span className={quiet}>: {o.description}</span> : null}
                  </li>
                ))}
              </ul>
            ) : null}
            {d.answer ? (
              <p>
                <strong className="font-medium">Answer:</strong> {[(d.answer.picked ?? []).join(", "), d.answer.value, d.answer.freetext].filter(Boolean).join(". ")}
                {d.answer.notes ? `. ${d.answer.notes}` : ""}{" "}
                <span className={quiet}>
                  <People ids={[d.decided_by]} /> <Time value={d.decided_at} />
                </span>
              </p>
            ) : (
              <p className={quiet}>Not answered yet.</p>
            )}
          </li>
        ))}
      </ol>
    </Disclosure>
  )
}

/** Files attached to the task; an image in the body shows there */
function Attachments({ task }: { task: TaskPage }) {
  const files = (task.blobs ?? []).filter((b) => b.attached)
  if (!files.length) return null
  return (
    <Disclosure title="Attachments" count={files.length}>
      <ul className={list}>
        {files.map((b) => (
          <li key={b.hash}>
            <AppLink href={b.url ?? ""} className="wrap-anywhere">
              {b.filename || b.hash}
            </AppLink>{" "}
            <span className={quiet}>
              {b.media_type}, {bytes(b.size ?? 0)}
            </span>
          </li>
        ))}
      </ul>
    </Disclosure>
  )
}

function bytes(n: number) {
  if (n < 1000) return `${n} B`
  return n < 1_000_000 ? `${(n / 1000).toFixed(1)} kB` : `${(n / 1_000_000).toFixed(1)} MB`
}

// The harnesses a session can name (model.KnownAgents); another shows as it is
const AGENTS: Record<string, string> = {
  "claude-code": "Claude Code",
  codex: "Codex",
  copilot: "Copilot",
  cursor: "Cursor",
  aider: "Aider",
  opencode: "OpenCode",
  amp: "Amp",
  pi: "Pi",
}

function Sessions({ task }: { task: TaskPage }) {
  const sessions = task.agent_sessions ?? []
  if (!sessions.length && !task.cost) return null
  return (
    <Disclosure title={sessions.length ? "Agent sessions" : "Agent cost"} count={sessions.length || undefined}>
      {sessions.length ? (
        <ul className={list}>
          {sessions.map((s) => (
            <li key={s.session_id} className="flex flex-wrap items-center gap-x-2 gap-y-1">
              <span className="font-medium">{AGENTS[s.agent ?? ""] ?? (s.agent || "agent")}</span>
              {s.agent_version ? <span className={quiet}>{s.agent_version}</span> : null}
              <span>
                {task.lease ? (
                  <>
                    <People ids={[task.lease.actor_id]} />,{" "}
                  </>
                ) : null}
                started <Time value={s.started_at} age />
                {s.ended_at ? null : (
                  <>
                    , last seen <Time value={s.last_seen_at} age />
                  </>
                )}
              </span>
              {s.ended_at ? <Chip>ended</Chip> : <Chip tone="good">running</Chip>}
            </li>
          ))}
        </ul>
      ) : null}
      {task.cost ? <Cost cost={task.cost} /> : null}
    </Disclosure>
  )
}

const count = (n: number | undefined) => (n ?? 0).toLocaleString("en-GB")

function Cost({ cost: { sessions = 0, cost } }: { cost: NonNullable<TaskPage["cost"]> }) {
  const days = cost?.days ?? []
  const totals = cost?.totals ?? []
  const unpriced = totals.reduce((n, t) => n + (t.unpriced_tokens ?? 0), 0)
  return (
    <>
      <p>
        {totals.length ? (
          <>
            <strong className="font-medium">{totals.map((t) => `${money(t.cost_amount)} ${t.currency}`).join(" + ")}</strong> over{" "}
          </>
        ) : (
          "No usage reported for "
        )}
        {plural(sessions, "session")}, those of the tasks under this one included.
        {unpriced ? ` ${count(unpriced)} tokens have no price on file, so the amount is too low.` : ""}
      </p>
      {days.length ? (
        <Table aria-label="Cost by day">
          <TableHeader>
            <TableRow>
              {["Day", "Cost", "Input tokens", "Cache written", "Cache read", "Output tokens"].map((h) => (
                <TableHead key={h}>{h}</TableHead>
              ))}
            </TableRow>
          </TableHeader>
          <TableBody>
            {days.map((d) => (
              <TableRow key={`${d.day} ${d.currency}`}>
                <TableCell>{d.day}</TableCell>
                <TableCell>
                  {money(d.cost_amount)} {d.currency}
                </TableCell>
                <TableCell>{count(d.input_tokens)}</TableCell>
                <TableCell>{count((d.cache_write_5m_tokens ?? 0) + (d.cache_write_1h_tokens ?? 0))}</TableCell>
                <TableCell>{count(d.cache_read_tokens)}</TableCell>
                <TableCell>{count(d.output_tokens)}</TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      ) : null}
    </>
  )
}

/** An amount at two decimals; real spend under half a cent is "<0.01", never free (model.Money) */
function money(amount = "") {
  const n = Number(amount)
  if (Number.isNaN(n)) return amount
  return n > 0 && n < 0.005 ? "<0.01" : n.toFixed(2)
}

/** The agent's activity, read and followed only while the section is open */
function Activity({ task }: { task: TaskPage }) {
  const [open, setOpen] = useState(false)
  if (!task.has_activity && !task.agent_sessions?.some((s) => !s.ended_at)) return null
  return (
    <Disclosure title="Activity" onToggle={setOpen}>
      {open ? <ActivityLog id={task.id ?? ""} /> : null}
    </Disclosure>
  )
}

function ActivityLog({ id }: { id: string }) {
  const { log, rows, hasOlder, showOlder } = useTaskActivity(id)
  return (
    <QueryPart query={log} noun="the activity">
      {() =>
        rows.length === 0 ? (
          <Empty>No activity recorded yet.</Empty>
        ) : (
          <>
            <ol aria-label="Activity" className="flex flex-col gap-1.5">
              {rows.map((r) => (
                <li key={r.id} className="flex flex-wrap gap-x-3">
                  <Time value={r.at} />
                  <span className="font-medium">{r.event}</span>
                  {r.summary && r.summary !== r.event ? <Summary text={r.summary} /> : null}
                  {r.session ? (
                    <span className={quiet} title={r.session}>
                      {r.session.slice(-8)}
                    </span>
                  ) : null}
                </li>
              ))}
            </ol>
            {hasOlder ? (
              <Button type="button" variant="outline" size="sm" className="self-start" disabled={log.isFetchingNextPage} onClick={showOlder}>
                {log.isFetchNextPageError ? "Try again" : "Show older"}
              </Button>
            ) : null}
          </>
        )
      }
    </QueryPart>
  )
}

/** What a row says, cut when it is long: an error's text can run to pages */
function Summary({ text }: { text: string }) {
  if (text.length <= 160) return <span className="min-w-0 wrap-anywhere">{text}</span>
  return (
    <details className="min-w-0 wrap-anywhere">
      <summary className="cursor-pointer">{text.slice(0, 120)}…</summary>
      {text}
    </details>
  )
}

function Generated({ task }: { task: TaskPage }) {
  const docs = task.generated ?? []
  if (!docs.length) return null
  return (
    <Disclosure title="Generated documents" count={docs.length} open>
      <ul className={list}>
        {docs.map((d) => (
          <li key={d.id}>
            <DocLink doc={d} /> <StateChip state={d.status ?? ""} />
            <p className={quiet}>
              Review:{" "}
              {d.reviews?.length
                ? d.reviews.map((r, i) => (
                    <span key={r.id}>
                      {i ? ", " : null}
                      <RefLink refId={r.id ?? ""} href={taskPath(r.id ?? "")} /> ({(r.state ?? "").replaceAll("_", " ")})
                    </span>
                  ))
                : "none"}
            </p>
          </li>
        ))}
      </ul>
    </Disclosure>
  )
}

// What the event a task came from says, by its type
const EVENTS: Record<string, string> = { "wl:DocumentSubmitted": "a document was sent for review", "wl:DocumentAccepted": "a document was accepted" }

/** The tasks and rules this one is tied to, each kind of tie that it has */
function Links({ task }: { task: TaskPage }) {
  const relations = (task.relations ?? []).filter((r) => r.tasks?.length)
  const rules = task.governed_by ?? []
  const progress = task.hierarchy?.progress
  const total = relations.reduce((n, r) => n + (r.tasks?.length ?? 0), rules.length)
  return (
    <Disclosure title="Links to other tasks and rules" count={total}>
      {total || task.informed_by ? null : <Empty>No links to other tasks or rules.</Empty>}
      <dl className="grid gap-x-6 gap-y-3 sm:grid-cols-[9rem_1fr]">
        {relations.map((r) => (
          <Tie key={r.key} label={r.label ?? ""} note={r.key === "children" && progress?.total ? `${progress.closed} of ${progress.total} closed` : undefined}>
            {r.tasks?.map((t) => <TaskLine key={t.id} task={t} />)}
          </Tie>
        ))}
        {rules.length ? (
          <Tie label="Follows the rules">
            {rules.map((g) => (
              <li key={`${g.rule} ${g.source}`}>
                <RefLink refId={g.rule ?? ""} href={g.url} /> {g.heading} <StateChip state={g.status ?? ""} /> <span className={quiet}>{ruleVersion(g)}</span>
                {g.resolves_to?.length ? (
                  <>
                    {" "}
                    <span className={quiet}>replaced by</span>{" "}
                    {g.resolves_to.map((ref, i) => (
                      <span key={ref}>
                        {i ? ", " : null}
                        <RefLink refId={ref} href={`/rules/${ref}`} />
                      </span>
                    ))}
                  </>
                ) : null}
              </li>
            ))}
          </Tie>
        ) : null}
        {task.informed_by ? (
          <Tie label="Created because">
            <li>
              {EVENTS[task.informed_by_type ?? ""] ?? task.informed_by_type} <span className={quiet}>(event {task.informed_by})</span>
            </li>
          </Tie>
        ) : null}
      </dl>
    </Disclosure>
  )
}

/** How a governing link stands to its rule: the version it was made at when the rule has moved on, or the one it is held to */
function ruleVersion({ rule_version: made = 0, current = 0, pinned }: NonNullable<TaskPage["governed_by"]>[number]) {
  if (pinned) return `(held to version ${pinned})`
  return made > 0 && made < current ? `(at version ${made}; the rule is now at version ${current})` : ""
}

function Tie({ label, note, children }: { label: string; note?: string; children: ReactNode }) {
  return (
    <>
      <dt className="font-medium">
        {label}
        {note ? <span className={`block font-normal ${quiet}`}>{note}</span> : null}
      </dt>
      <dd className="min-w-0">
        <ul className={list}>{children}</ul>
      </dd>
    </>
  )
}

function Timeline({ task }: { task: TaskPage }) {
  const rows = task.timeline ?? []
  return (
    <Disclosure title="Timeline" count={rows.length}>
      {rows.length === 0 ? (
        <Empty>No timeline entries yet.</Empty>
      ) : (
        <ol aria-label="Timeline" className="flex flex-col gap-2.5">
          {rows.map((r, i) => (
            // Rows have no id, and the list only grows at its end
            <li key={i} className="grid gap-x-4 gap-y-0.5 sm:grid-cols-[8rem_7rem_1fr]">
              <Time value={r.at} />
              <span className="font-medium">{r.label}</span>
              <div className="min-w-0 wrap-anywhere">
                {r.summary}{" "}
                {r.url ? (
                  <AppLink href={r.url} rel="noreferrer" className="whitespace-nowrap">
                    Open source
                  </AppLink>
                ) : null}
                {r.detail ? (
                  <details>
                    <summary className="cursor-pointer">see more</summary>
                    <pre className="whitespace-pre-wrap">{r.detail}</pre>
                  </details>
                ) : null}
              </div>
            </li>
          ))}
        </ol>
      )}
    </Disclosure>
  )
}
