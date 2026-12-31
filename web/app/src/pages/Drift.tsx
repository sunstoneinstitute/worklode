import type { ReactNode } from "react"
import { useDriftBoard } from "@/api/drift"
import type { components } from "@/api/schema"
import { TableCell, TableRow } from "@/components/ui/table"
import { RefLink } from "@/components/view/app-link"
import { Chip } from "@/components/view/chip"
import { Empty, Page, QueryPart, Section } from "@/components/view/page"
import { ScrollTable } from "@/components/view/scroll-table"

type Board = components["schemas"]["DriftBoard"]

/**
 * What is ready, what holds the most work up, and where the code and the
 * design disagree, over every project (WL-REQ-1362). Read-only: drift is
 * resolved by changing a declaration or the code.
 */
export function Drift() {
  const board = useDriftBoard()
  return (
    <div className="min-h-screen bg-background pt-13 lg:pt-19">
      <Page
        title="Drift"
        meta="What can start now, what holds the most work up, and where the code and the design disagree, over every project. It is only for reading: a difference goes away when the design or the code changes."
      >
        <QueryPart query={board} noun="the drift board">
          {(data) => (
            <>
              <Frontier tasks={data.frontier ?? []} />
              <CriticalPath path={data.critical_path ?? {}} />
              <GraphHalf board={data} />
            </>
          )}
        </QueryPart>
      </Page>
    </div>
  )
}

/** What a part shows, under its title. It carries the word Worklode has for it. */
function Note({ children }: { children: ReactNode }) {
  return <p className="max-w-prose text-text-primary/75">{children}</p>
}

const STEPS = "The steps before a task include the finished ones."

function Frontier({ tasks }: { tasks: components["schemas"]["FrontierTask"][] }) {
  // A column with nothing in it would only make the reader ask what it is for
  const concerns = tasks.some((task) => task.concern)
  const columns = ["Task", "Priority", ...(concerns ? ["Concern"] : []), "Tasks it holds up", "Steps before it", "On the longest chain"]
  return (
    <Section title="Ready to start" count={tasks.length || undefined}>
      <Note>The ready frontier: tasks that wait for nothing now, in the order Worklode hands them out. {STEPS}</Note>
      {tasks.length === 0 ? (
        <Empty>Nothing is ready.</Empty>
      ) : (
        <ScrollTable label="Ready to start" columns={columns}>
          {tasks.map((task) => (
            <TableRow key={task.id}>
              <TableCell className="min-w-44 whitespace-normal">
                <RefLink refId={task.id ?? ""} />
                {task.title ? <div className="wrap-anywhere text-text-primary/75">{task.title}</div> : null}
              </TableCell>
              <TableCell>
                <Chip>{task.priority}</Chip>
              </TableCell>
              {concerns ? <TableCell>{task.concern}</TableCell> : null}
              <TableCell className="tabular-nums">{task.fan_out}</TableCell>
              <TableCell className="tabular-nums">{task.depth}</TableCell>
              <TableCell>{task.is_critical ? <Chip tone="warn">yes</Chip> : "no"}</TableCell>
            </TableRow>
          ))}
        </ScrollTable>
      )}
    </Section>
  )
}

function CriticalPath({ path }: { path: components["schemas"]["CriticalPath"] }) {
  const tasks = path.tasks ?? []
  return (
    <Section title="Longest chain" count={tasks.length || undefined}>
      <Note>
        The critical path: the open tasks on the longest chain where each waits for the one before it. It uses no time estimates. {STEPS}
      </Note>
      {tasks.length === 0 ? (
        <Empty>No open task waits for another.</Empty>
      ) : (
        <ScrollTable label="Longest chain" columns={["Task", "Steps before it", "Tasks it holds up"]}>
          {tasks.map((task) => (
            <TableRow key={task.id}>
              <TableCell className="min-w-44 whitespace-normal">
                <RefLink refId={task.id ?? ""} />
                {task.title ? <div className="wrap-anywhere text-text-primary/75">{task.title}</div> : null}
              </TableCell>
              <TableCell className="tabular-nums">{task.depth}</TableCell>
              <TableCell className="tabular-nums">{task.fan_out}</TableCell>
            </TableRow>
          ))}
        </ScrollTable>
      )}
      {/* A cycle has no depth, so it is no row of the table */}
      {(path.cycles ?? []).map((cycle) => (
        <p key={cycle?.join()} className="flex flex-wrap items-center gap-x-2 gap-y-1">
          <Chip tone="bad">cycle</Chip> These tasks wait for each other, so none of them can start:
          {cycle?.map((id, i) => (
            <span key={id}>
              <RefLink refId={id} />
              {i < cycle.length - 1 ? "," : null}
            </span>
          ))}
        </p>
      ))}
    </Section>
  )
}

function GraphHalf({ board }: { board: Board }) {
  if (board.graph !== "ok") {
    return (
      <Section title="Where code and design disagree">
        {board.graph === "not_configured" ? (
          <Empty>
            The knowledge graph is not configured, so nothing has looked for violations, stale intent or gaps. To see them, set <code>LODE_GRAPHSERVER_URL</code> on the server and run
            the derivers.
          </Empty>
        ) : (
          <Empty>
            The knowledge graph did not answer, so violations, stale intent and gaps are unknown right now. The lists above leave out any dependency that only
            the graph knows.
          </Empty>
        )}
      </Section>
    )
  }
  const gaps = board.gaps ?? []
  return (
    <>
      <Edges title="In the code, not in the design" basis="Violations: one part of the code uses another, and no document declares or accepts it." edges={board.violations ?? []} />
      <Edges title="In the design, not in the code" basis="Stale intent: a document says one part uses another, and the code does not." edges={board.stale_intent ?? []} />
      <Section title="Without a document" count={gaps.length || undefined}>
        <Note>Gaps: a part of the code that no document covers, or a path that belongs to no known part.</Note>
        {gaps.length === 0 ? (
          <Empty>None.</Empty>
        ) : (
          <ScrollTable label="Without a document" columns={["Part or repository", "Path"]}>
            {gaps.map((gap) => (
              <TableRow key={`${gap.component} ${gap.repo} ${gap.path}`}>
                <TableCell>
                  <Name iri={gap.component || gap.repo} />
                </TableCell>
                <TableCell>{gap.path}</TableCell>
              </TableRow>
            ))}
          </ScrollTable>
        )}
      </Section>
    </>
  )
}

/** A thing the graph names by an address, without the part every address starts with: `…/id/component/site/charts` shows "site/charts" */
function Name({ iri = "" }: { iri?: string }) {
  return <span title={iri}>{iri.replace(/^https?:\/\/.*?\/id\/[^/]+\//, "")}</span>
}

/** Dependencies present in only one of the design and the code; `basis` says which */
function Edges({ title, basis, edges }: { title: string; basis: string; edges: components["schemas"]["DriftEdge"][] }) {
  return (
    <Section title={title} count={edges.length || undefined}>
      <Note>{basis}</Note>
      {edges.length === 0 ? (
        <Empty>None.</Empty>
      ) : (
        <ScrollTable label={title} columns={["Part", "Uses"]}>
          {edges.map((edge) => (
            <TableRow key={`${edge.from} ${edge.to}`}>
              <TableCell>
                <Name iri={edge.from} />
              </TableCell>
              <TableCell>
                <Name iri={edge.to} />
              </TableCell>
            </TableRow>
          ))}
        </ScrollTable>
      )}
    </Section>
  )
}
