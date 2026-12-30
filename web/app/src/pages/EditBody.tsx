import { useParams } from "@tanstack/react-router"
import { useProject } from "@/api/queries"
import { LoadingBlock } from "@/components/ui/load-state"
import { EditBodyPage } from "@/editor/EditBodyPage"
import { TASK_PATHS } from "@/lib/task-kinds"
import { EditTask } from "@/pages/EditTask"
import { NotFound } from "@/pages/NotFound"

// What the cockpit's /projects/{proj}/{kind}/{n} resolves (internal/api/canonicalurl.go):
// a document kind, else a task's
const DOC_KINDS = ["spec", "plan"]
const TASK_KINDS: readonly string[] = TASK_PATHS

/**
 * Edits a document's body, or a task, at /projects/$projectId/$kind/$n/edit
 * (WL-RULE-1306). A spec's and a plan's own routes name their `kind`.
 */
export function EditBody({ kind: named }: { kind?: string }) {
  const { projectId, kind = named ?? "", n } = useParams({ strict: false }) as { projectId: string; kind?: string; n: string }
  const project = useProject(projectId)
  const known = DOC_KINDS.includes(kind) || TASK_KINDS.includes(kind)
  if (!known || !/^[1-9]\d*$/.test(n)) return <NotFound />
  if (!project.data) return <LoadingBlock label="Loading" className="m-5 h-80 lg:m-page" />
  const key = project.data.key
  const viewHref = `/projects/${projectId}/${kind}/${n}`
  if (!DOC_KINDS.includes(kind)) return <EditTask taskRef={`${key}-${n}`} viewHref={viewHref} />
  return <EditBodyPage target={{ kind: "doc", ref: `${key}-${kind.toUpperCase()}-${n}` }} viewHref={viewHref} />
}
