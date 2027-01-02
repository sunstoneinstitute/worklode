import { useNavigate, useParams } from "@tanstack/react-router"
import { type Milestone, useMilestones } from "@/api/planning"
import { useProject } from "@/api/queries"
import { usePlanLock } from "@/api/stage"
import { PlanNote } from "@/components/investigation/PlanNote"
import { Page, QueryPage, QueryPart } from "@/components/view/page"
import { SchemaForm } from "@/forms/SchemaForm"
import { deliverableForm } from "@/forms/configs"
import { fillUrl } from "@/forms/rules"
import type { FormConfig } from "@/forms/types"
import { shortProjectName } from "@/lib/words"

/** The form for one project: its own submit route, draft and milestones */
function formFor(project: string, milestones: Milestone[]): FormConfig {
  const { create, schema } = deliverableForm
  if (!create) throw new Error("the deliverable form has no create mode")
  const choices = milestones.map((m) => ({ const: m.id ?? "", title: m.title || (m.id ?? "") }))
  return {
    ...deliverableForm,
    id: `${deliverableForm.id}:${project}`,
    create: { ...create, submit: { ...create.submit, url: fillUrl(create.submit.url, { id: project }) } },
    schema: {
      ...schema,
      properties: { ...schema.properties, milestone: { ...schema.properties.milestone, oneOf: [{ const: "", title: "No milestone" }, ...choices] } },
    },
  }
}

/** Declares a deliverable. It offers no state: a state is reported, never declared (WL-RULE-121). */
export function NewDeliverable() {
  const { projectId } = useParams({ from: "/projects/$projectId/deliverables/new" })
  const navigate = useNavigate()
  const project = useProject(projectId)
  const milestones = useMilestones(projectId)
  const { locked } = usePlanLock(projectId)
  const leave = () => void navigate({ to: "/projects/$projectId/deliverables", params: { projectId } })

  return (
    <QueryPage query={project} noun="the project">
      {({ name }) => (
        <Page title={`Declare a deliverable in ${shortProjectName(name)}`} tabTitle={`${shortProjectName(name)}: New deliverable`}>
          <PlanNote projectId={projectId} />
          {locked ? null : (
            <QueryPart query={milestones} noun="the milestones">
              {(data) => (
                <SchemaForm
                  config={formFor(projectId, data.milestones)}
                  heading={() => null}
                  intro={<p className="max-w-prose text-sm">A deliverable is a declared, checkable output of this project. Declaring it does not make it done.</p>}
                  noun="the deliverable"
                  invalidates={["projects"]}
                  onDone={leave}
                  onClose={leave}
                />
              )}
            </QueryPart>
          )}
        </Page>
      )}
    </QueryPage>
  )
}
