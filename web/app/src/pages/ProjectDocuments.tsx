import { useNavigate, useParams, useSearch } from "@tanstack/react-router"
import type { UseQueryResult } from "@tanstack/react-query"
import { useState, type ReactNode } from "react"
import { useProjectDocs, useProjectRules } from "@/api/queries"
import { BackboneDocList } from "@/components/BackboneDocList"
import { BackboneRuleList } from "@/components/BackboneRuleList"
import { DocumentList } from "@/components/DocumentList"
import { OpenReviews } from "@/components/review/OpenReviews"
import { LoadError, LoadingBlock } from "@/components/ui/load-state"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { Main } from "@/components/view/main"
import { DOCUMENT_TABS, type DocumentTab } from "@/lib/content-types"

/**
 * A project's Documents page (WL-REQ-1805): its specs, plans and rules,
 * read-only, and its documents register, one tab each. The tab is `?tab=`.
 */
export function ProjectDocuments() {
  const { projectId } = useParams({ from: "/projects/$projectId/documents" })
  const { tab } = useSearch({ from: "/projects/$projectId/documents" })
  const navigate = useNavigate()

  return (
    <Main className="p-5 pt-8 lg:p-page">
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
      <div className="mt-8 text-sm">
        <OpenReviews projectId={projectId} />
      </div>
    </Main>
  )
}

function Loaded<T>({ query, noun, children }: { query: UseQueryResult<T>; noun: string; children: (data: T) => ReactNode }) {
  if (query.isPending) return <LoadingBlock label={`Loading ${noun}`} className="h-64" />
  if (query.isError) return <LoadError message={`Couldn't load ${noun}.`} onRetry={() => void query.refetch()} />
  return children(query.data)
}

function SpecsOrPlans({ projectId, kind }: { projectId: string; kind: "spec" | "plan" }) {
  const [closed, setClosed] = useState(false)
  const docs = useProjectDocs(projectId, kind, closed)
  return (
    <>
      <ShowClosed checked={closed} onChange={setClosed} />
      <Loaded query={docs} noun={`${kind}s`}>
        {(data) => <BackboneDocList docs={data} empty={closed ? `No ${kind}s yet` : `No open ${kind}s`} />}
      </Loaded>
    </>
  )
}

function Rules({ projectId }: { projectId: string }) {
  const [closed, setClosed] = useState(false)
  const rules = useProjectRules(projectId, closed)
  return (
    <>
      <ShowClosed checked={closed} onChange={setClosed} />
      <Loaded query={rules} noun="rules">
        {(data) => <BackboneRuleList rules={data} empty={closed ? "No rules yet" : "No open rules"} />}
      </Loaded>
    </>
  )
}

/** Lists hide withdrawn, superseded and executed items until this is checked (WL-REQ-1805) */
function ShowClosed({ checked, onChange }: { checked: boolean; onChange: (checked: boolean) => void }) {
  return (
    <label className="flex items-center gap-1.5 py-2.5 text-sm text-text-primary">
      <input type="checkbox" checked={checked} onChange={(e) => onChange(e.target.checked)} />
      Show closed
    </label>
  )
}
