import { TaskList } from "@/components/TaskList"
import { Main } from "@/components/view/main"
import { usePageTitle } from "@/hooks/use-page-title"

/** Every task across every project, with a Project column (WL-REQ-1803) */
export function Tasks() {
  usePageTitle("Tasks")
  return (
    <div className="min-h-screen bg-background pt-13 lg:pt-19">
      <Main className="p-5 pt-8 lg:p-page">
        <TaskList showProject syncWithUrl />
      </Main>
    </div>
  )
}
