import { cn } from "cn"
import type { components } from "@/api/schema"
import { AppLink, linkClass } from "@/components/view/app-link"
import { Chip } from "@/components/view/chip"
import { Section } from "@/components/view/page"
import { ShortList } from "@/components/view/short-list"
import { Time } from "@/components/view/time"
import { shortProjectName } from "@/lib/words"

type WaitingDocument = components["schemas"]["WaitingDocument"]

/**
 * The documents that wait for the reader's decision, first on Home and on a
 * project's Overview (WL-REQ-1998). Each is one link to the Review part of its
 * page, where the decision is made. Renders nothing when none waits.
 */
export function WaitingDocuments({ documents = [], inProject = false }: { documents?: WaitingDocument[]; /** The page names the project already */ inProject?: boolean }) {
  if (documents.length === 0) return null
  return (
    <Section title="Waiting for your decision" count={documents.length}>
      <div className="flex min-w-0 flex-col gap-2 rounded-card bg-surface p-5 text-sm text-text-primary">
        <ShortList items={documents} label="Waiting for your decision" more={documents.length === 6 ? "more document" : "more documents"}>
          {(document) => <Entry document={document} inProject={inProject} />}
        </ShortList>
      </div>
    </Section>
  )
}

function Entry({ document, inProject }: { document: WaitingDocument; inProject: boolean }) {
  const { submitted_by: by } = document
  return (
    <AppLink
      href={document.url ?? ""}
      className="-mx-2.5 flex min-w-0 flex-col gap-1 rounded-lg px-2.5 py-1.5 no-underline outline-none hover:text-text-primary hover:ring-1 hover:ring-highlight focus-visible:ring-3 focus-visible:ring-ring dark:hover:text-text-primary"
    >
      <span className="flex min-w-0 flex-wrap items-baseline gap-x-2 gap-y-1">
        <span className="font-mono text-13">{document.ref}</span>
        <span className={cn(linkClass, "min-w-0 font-medium wrap-anywhere")}>{document.title}</span>
        {document.needs_reviewer ? <Chip tone="warn">Needs a reviewer</Chip> : null}
      </span>
      <span className="flex min-w-0 flex-wrap gap-x-4 gap-y-1 text-13 text-text-primary/75">
        <span className="capitalize">{document.kind}</span>
        {inProject ? null : <span className="min-w-0 wrap-anywhere">{shortProjectName(document.project_name) || document.project}</span>}
        <span className="min-w-0 wrap-anywhere">
          {by ? `Submitted by ${by.name || by.id}` : "Asked"} <Time value={document.submitted_at} age />
        </span>
      </span>
    </AppLink>
  )
}
