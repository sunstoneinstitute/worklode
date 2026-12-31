import { useTaskRecord } from "@/api/queries"
import { browser } from "@/api/session"
import { Main } from "@/components/view/main"
import { QueryPage } from "@/components/view/page"
import { taskForm } from "@/forms/configs"
import { SchemaForm } from "@/forms/SchemaForm"
import { usePageTitle } from "@/hooks/use-page-title"

/** Edits a task, its body under the lock (WL-REQ-1892). `viewHref` is its cockpit page, where leaving goes. */
export function EditTask({ taskRef, viewHref }: { taskRef: string; viewHref: string }) {
  const task = useTaskRecord(taskRef)
  usePageTitle(task.data ? `Edit ${task.data.id}: ${task.data.title}` : undefined)
  const leave = () => browser.assign(viewHref)
  return (
    <QueryPage query={task} noun="the task">
      {(record) => (
        <Main className="p-5 pt-8 lg:p-page">
          <SchemaForm key={record.id} config={taskForm} record={record} lockKind="task" asRead={{ title: "if_title" }} title={`${record.id}: ${record.title}`} noun="the task" onDone={leave} onClose={leave} />
        </Main>
      )}
    </QueryPage>
  )
}
