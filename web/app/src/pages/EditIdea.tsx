import { useNavigate, useParams } from "@tanstack/react-router"
import { useIdea } from "@/api/queries"
import { IdeaForm } from "@/components/IdeaForm"
import { Main } from "@/components/view/main"
import { QueryPage } from "@/components/view/page"
import { usePageTitle } from "@/hooks/use-page-title"

/** Edits one of the caller's ideas, read fresh from its own route (WL-REQ-1810) */
export function EditIdea() {
  const { ideaId } = useParams({ from: "/ideas/$ideaId/edit" })
  const idea = useIdea(ideaId)
  const navigate = useNavigate()
  usePageTitle(idea.data ? `Edit idea: ${idea.data.title}` : undefined)
  const backToIdeas = () => void navigate({ to: "/ideas" })

  return (
    <div className="min-h-screen bg-background pt-13 lg:pt-19">
      <QueryPage query={idea} noun="the idea">
        {(data) => (
          <Main className="p-5 pt-8 lg:p-page">
            <IdeaForm key={ideaId} idea={data} onDone={backToIdeas} onClose={backToIdeas} />
          </Main>
        )}
      </QueryPage>
    </div>
  )
}
