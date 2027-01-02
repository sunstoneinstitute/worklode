import { useNavigate, useParams, useSearch } from "@tanstack/react-router"
import { useId, useState } from "react"
import { useProject, useProjectDocs, useProjectRules } from "@/api/queries"
import { BackboneDocList } from "@/components/BackboneDocList"
import { BackboneRuleList } from "@/components/BackboneRuleList"
import { DocumentList } from "@/components/DocumentList"
import { OpenReviews } from "@/components/review/OpenReviews"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { Page, QueryPart } from "@/components/view/page"
import { DOCUMENT_TABS, type DocumentTab } from "@/lib/content-types"
import { shortProjectName } from "@/lib/words"

/**
 * A project's Documents page (WL-REQ-1805): its specs, plans and rules,
 * read-only, and its documents register, one tab each. The tab is `?tab=`.
 */
export function ProjectDocuments() {
  const { projectId } = useParams({ from: "/projects/$projectId/documents" })
  const { tab } = useSearch({ from: "/projects/$projectId/documents" })
  const project = useProject(projectId)
  const navigate = useNavigate()

  return (
    <Page title="Documents" tabTitle={project.data ? `${shortProjectName(project.data.name)}: Documents` : undefined}>
      <Tabs
        value={tab}
        onValueChange={(value) => void navigate({ to: ".", search: { tab: value as DocumentTab } })}
      >
        <TabsList>
          {DOCUMENT_TABS.map((option) => (
            <TabsTrigger key={option.value} value={option.value}>
              {option.label}
            </TabsTrigger>
          ))}
        </TabsList>
        <TabsContent value="specs">
          <SpecsOrPlans projectId={projectId} kind="spec" />
        </TabsContent>
        <TabsContent value="plans">
          <SpecsOrPlans projectId={projectId} kind="plan" />
        </TabsContent>
        <TabsContent value="rules">
          <Rules projectId={projectId} />
        </TabsContent>
        <TabsContent value="files">
          <DocumentList projectId={projectId} />
        </TabsContent>
      </Tabs>
      <OpenReviews projectId={projectId} />
    </Page>
  )
}

function SpecsOrPlans({ projectId, kind }: { projectId: string; kind: "spec" | "plan" }) {
  const [closed, setClosed] = useState(false)
  const docs = useProjectDocs(projectId, kind, closed)
  return (
    <>
      <ShowClosed what="superseded, withdrawn or executed" checked={closed} onChange={setClosed} />
      <QueryPart query={docs} noun={`${kind}s`}>
        {(data) => <BackboneDocList docs={data} label={kind === "spec" ? "Specs" : "Plans"} empty={closed ? `No ${kind}s yet` : `No open ${kind}s`} />}
      </QueryPart>
    </>
  )
}

function Rules({ projectId }: { projectId: string }) {
  const [closed, setClosed] = useState(false)
  const rules = useProjectRules(projectId, closed)
  return (
    <>
      <ShowClosed what="superseded or withdrawn" checked={closed} onChange={setClosed} />
      <QueryPart query={rules} noun="rules">
        {(data) => <BackboneRuleList rules={data} empty={closed ? "No rules yet" : "No open rules"} />}
      </QueryPart>
    </>
  )
}

/** Lists hide withdrawn, superseded and executed items until this is checked (WL-REQ-1805) */
function ShowClosed({ what, checked, onChange }: { what: string; checked: boolean; onChange: (checked: boolean) => void }) {
  const id = useId()
  return (
    <div className="flex flex-wrap items-center gap-x-2 py-2.5">
      <label className="flex items-center gap-1.5">
        <input type="checkbox" checked={checked} aria-describedby={id} onChange={(e) => onChange(e.target.checked)} />
        Show closed
      </label>
      <span id={id} className="text-text-primary/75">
        {what}
      </span>
    </div>
  )
}
