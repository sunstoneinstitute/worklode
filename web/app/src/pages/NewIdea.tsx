import { useNavigate } from "@tanstack/react-router"
import { IdeaForm } from "@/components/IdeaForm"
import { Main } from "@/components/view/main"
import { usePageTitle } from "@/hooks/use-page-title"

/** A new, private idea (WL-REQ-1806). Saving and closing both go back to Ideas. */
export function NewIdea() {
  usePageTitle("New idea")
  const navigate = useNavigate()
  const backToIdeas = () => void navigate({ to: "/ideas" })
  return (
    <div className="min-h-screen bg-background pt-13 lg:pt-19">
      <Main className="p-5 pt-8 lg:p-page">
        <IdeaForm onDone={backToIdeas} onClose={backToIdeas} />
      </Main>
    </div>
  )
}
