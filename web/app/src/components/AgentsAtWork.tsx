import { type ProjectCockpit, type WorkItem, useProjectCockpit, workItems } from "@/api/projectcockpit"
import { RefLink } from "@/components/view/app-link"
import { Chip } from "@/components/view/chip"
import { Section } from "@/components/view/page"
import { Row, RowList } from "@/components/view/row-list"
import { Time } from "@/components/view/time"
import { agentName } from "@/lib/agent-name"

type Session = NonNullable<ProjectCockpit["agent_sessions"]>[number]

/** One task an agent is on: who holds it and what runs on it */
interface AgentTask {
  id: string
  title: string
  url: string
  /** Set when an agent holds the task, which it then does for the owner (WL-REQ-1763) */
  delegate?: string
  owner?: string
  sessions: Session[]
}

/**
 * What agents are doing in the project (WL-REQ-336): each task an agent holds
 * or a session runs on, the latest seen first. A task's state, assignee and
 * evidence are in the task list below, which says nothing of agents.
 * Nothing shows while no agent is on anything.
 */
export function AgentsAtWork({ projectId }: { projectId: string }) {
  const { data } = useProjectCockpit(projectId)
  const tasks = data ? agentTasks(workItems(data), data.agent_sessions ?? []) : []
  if (tasks.length === 0) return null
  return (
    <Section title="Agents" count={tasks.length} className="text-sm text-text-primary">
      <RowList label="Tasks agents are on">
        {tasks.map((task) => (
          <Row
            key={task.id}
            side={task.sessions.length > 0 ? <Chip tone="good">{task.sessions.length > 1 ? `${task.sessions.length} running` : "running"}</Chip> : null}
          >
            <p className="wrap-anywhere">
              <RefLink refId={task.id} href={task.url} /> {task.title}
            </p>
            {task.delegate ? (
              <p className="wrap-anywhere text-text-primary/75">
                Claimed by {task.delegate}, {task.owner ? `on behalf of ${task.owner}` : "assigned to nobody"}
              </p>
            ) : null}
            {task.sessions.map((session, i) => (
              <p key={i} className="wrap-anywhere text-text-primary/75">
                {[agentName(session.agent), session.agent_version].filter(Boolean).join(" ")}
                {/* The delegate above runs its own sessions; anyone else is named */}
                {task.delegate || !session.actor?.name ? null : `, run by ${session.actor.name}`}
                {" · started "}
                <Time value={session.started_at} age />
                {" · last seen "}
                <Time value={session.last_seen_at} age />
              </p>
            ))}
          </Row>
        ))}
      </RowList>
    </Section>
  )
}

/** Running tasks in the order their sessions came, then those held with nothing running */
function agentTasks(items: WorkItem[], sessions: Session[]): AgentTask[] {
  const work = new Map(items.map((item) => [item.id, item]))
  const tasks = new Map<string, AgentTask>()
  const add = (id: string, title: string, url: string) => {
    const item = work.get(id)
    const task = { id, title, url, delegate: item?.delegate?.name, owner: item?.owner?.name, sessions: [] }
    tasks.set(id, task)
    return task
  }
  for (const session of sessions) {
    const id = session.task ?? ""
    const task = tasks.get(id) ?? add(id, session.task_title ?? "", session.task_url ?? "")
    task.sessions.push(session)
  }
  for (const item of items) {
    if (item.delegate && !tasks.has(item.id ?? "")) add(item.id ?? "", item.title ?? "", item.url ?? "")
  }
  return [...tasks.values()]
}
