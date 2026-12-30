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
        meta="The ready frontier and the critical path come from Worklode's own tasks, and use no time estimates. Violations, stale intent and gaps come from the knowledge graph."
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

function Note({ children }: { children: ReactNode }) {
  return <span className="text-text-primary/75">{children}</span>
}

function Frontier({ tasks }: { tasks: components["schemas"]["FrontierTask"][] }) {
  return (
    <Section title="Ready frontier" count={tasks.length || undefined}>
      {tasks.length === 0 ? (
        <Empty>Nothing is ready.</Empty>
      ) : (
        <ScrollTable label="Ready frontier" columns={["Task", "Priority", "Concern", "Fan-out", "Depth", "Critical"]}>
          {tasks.map((task) => (
            <TableRow key={task.id}>
              <TableCell className="min-w-44 whitespace-normal">
                <RefLink refId={task.id ?? ""} />
                {task.title ? <div className="wrap-anywhere text-text-primary/75">{task.title}</div> : null}
              </TableCell>
              <TableCell>
                <Chip>{task.priority}</Chip>
              </TableCell>
              <TableCell>{task.concern}</TableCell>
              <TableCell className="tabular-nums">{task.fan_out}</TableCell>
              <TableCell className="tabular-nums">{task.depth}</TableCell>
              <TableCell>{task.is_critical ? <Chip tone="warn">critical</Chip> : null}</TableCell>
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
    <Section title="Critical path" actions={<Note>chain length {path.max_depth ?? 0}</Note>}>
      {tasks.length === 0 ? (
        <Empty>No dependency chain: nothing blocks anything else.</Empty>
      ) : (
        <ScrollTable label="Critical path" columns={["Depth", "Task", "Fan-out"]}>
          {tasks.map((task) => (
            <TableRow key={task.id}>
              <TableCell className="tabular-nums">{task.depth}</TableCell>
              <TableCell>
                <RefLink refId={task.id ?? ""} />
              </TableCell>
              <TableCell className="tabular-nums">{task.fan_out}</TableCell>
            </TableRow>
          ))}
        </ScrollTable>
      )}
      {/* A cycle has no depth, so it is no row of the table */}
      {(path.cycles ?? []).map((cycle) => (
        <p key={cycle?.join()} className="flex flex-wrap items-center gap-x-2 gap-y-1">
          <Chip tone="bad">cycle</Chip>
          {cycle?.map((id, i) => (
            <span key={id}>
              {i > 0 ? "→ " : null}
              <RefLink refId={id} />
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
      <Section title="Violations, stale intent and gaps">
        {board.graph === "not_configured" ? (
          <Empty>
            The knowledge graph is not configured, so nothing has looked for these. To see them, set <code>LODE_GRAPHSERVER_URL</code> on the server and run
            the derivers.
          </Empty>
        ) : (
          <Empty>
            The knowledge graph did not answer, so these are unknown right now. The frontier and the critical path above leave out any dependency that only
            the graph knows.
          </Empty>
        )}
      </Section>
    )
  }
  const gaps = board.gaps ?? []
  return (
    <>
      <Edges title="Violations" basis="observed, not declared or acknowledged" edges={board.violations ?? []} />
      <Edges title="Stale intent" basis="declared, not observed" edges={board.stale_intent ?? []} />
      <Section title="Gaps" count={gaps.length || undefined} actions={<Note>no governing document, or an unmatched path</Note>}>
        {gaps.length === 0 ? (
          <Empty>None.</Empty>
        ) : (
          <ScrollTable label="Gaps" columns={["Subject", "Path"]}>
            {gaps.map((gap) => (
              <TableRow key={`${gap.component} ${gap.repo} ${gap.path}`}>
                <TableCell>{gap.component || gap.repo}</TableCell>
                <TableCell>{gap.path}</TableCell>
              </TableRow>
            ))}
          </ScrollTable>
        )}
      </Section>
    </>
  )
}

/** Dependencies present in only one of the design and the code; `basis` says which */
function Edges({ title, basis, edges }: { title: string; basis: string; edges: components["schemas"]["DriftEdge"][] }) {
  return (
    <Section title={title} count={edges.length || undefined} actions={<Note>{basis}</Note>}>
      {edges.length === 0 ? (
        <Empty>None.</Empty>
      ) : (
        <ScrollTable label={title} columns={["From", "Requires"]}>
          {edges.map((edge) => (
            <TableRow key={`${edge.from} ${edge.to}`}>
              <TableCell>{edge.from}</TableCell>
              <TableCell>{edge.to}</TableCell>
            </TableRow>
          ))}
        </ScrollTable>
      )}
    </Section>
  )
}
