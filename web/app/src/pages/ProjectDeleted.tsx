import { type ReactNode, useState } from "react"
import { useParams } from "@tanstack/react-router"
import { toast } from "sonner"
import { useDeletedDocs, useDeletedTasks, useRestoreDoc, useRestoreTask } from "@/api/deleted"
import type { components } from "@/api/schema"
import { useProject } from "@/api/queries"
import { AppLink, RefLink } from "@/components/view/app-link"
import { Empty, Page, QueryPart, Section } from "@/components/view/page"
import { Row, RowList } from "@/components/view/row-list"
import { Time } from "@/components/view/time"
import { TwoStepButton } from "@/components/view/two-step-button"

/**
 * A project's deleted tasks and documents (WL-REQ-117): who deleted each one,
 * when and why, and a Restore button. The justification is collected so that
 * someone can review the delete here.
 */
export function ProjectDeleted() {
  const { projectId } = useParams({ from: "/projects/$projectId/deleted" })
  const project = useProject(projectId)
  const tasks = useDeletedTasks(projectId)
  const docs = useDeletedDocs(projectId)
  const restoreTask = useRestoreTask()
  const restoreDoc = useRestoreDoc()
  const [refusal, setRefusal] = useState("")

  // A refusal shows beside its button. When the row left the list meanwhile
  // (someone else restored it) there is no button left, so the page shows it.
  async function restore(name: string, write: () => Promise<void>, stillListed: () => Promise<boolean>) {
    setRefusal("")
    try {
      await write()
    } catch (error) {
      if (await stillListed()) throw error
      setRefusal(error instanceof Error ? error.message : "The restore was refused.")
      return
    }
    toast.success(`Restored ${name}`)
  }

  return (
    <Page title="Deleted" tabTitle={project.data ? `${project.data.name}: Deleted` : undefined}>
      <p className="max-w-prose text-text-primary/75">
        A deleted task or document is hidden from every other page but never removed. Restoring it puts it back where it was, with its history and links.
      </p>
      {refusal ? (
        <p role="alert" className="rounded-card bg-surface p-5 text-destructive">
          {refusal}
        </p>
      ) : null}
      <Section title="Tasks" count={tasks.data?.length}>
        <QueryPart query={tasks} noun="the deleted tasks">
          {(rows) =>
            rows.length === 0 ? (
              <Empty>No deleted tasks in this project.</Empty>
            ) : (
              <RowList label="Deleted tasks">
                {rows.map((t) => (
                  <DeletedRow
                    key={t.id}
                    name={t.id ?? ""}
                    link={<RefLink refId={t.id ?? ""} href={`/tasks/${t.id}`} />}
                    title={t.title}
                    facts={[t.kind, t.priority, t.state]}
                    tombstone={t.tombstone}
                    onRestore={() =>
                      restore(
                        t.id ?? "",
                        () => restoreTask.mutateAsync(t.id ?? ""),
                        async () => !!(await tasks.refetch()).data?.some((row) => row.id === t.id),
                      )
                    }
                  />
                ))}
              </RowList>
            )
          }
        </QueryPart>
      </Section>
      <Section title="Documents" count={docs.data?.length}>
        <QueryPart query={docs} noun="the deleted documents">
          {(rows) =>
            rows.length === 0 ? (
              <Empty>No deleted documents in this project.</Empty>
            ) : (
              <RowList label="Deleted documents">
                {rows.map((d) => {
                  // An old document without a number has no ref
                  const ref = d.ref || (d.kind ?? "")
                  const name = d.ref || (d.slug ?? "")
                  return (
                    <DeletedRow
                      key={d.id}
                      name={name}
                      // By its own id: a live document may have taken the number
                      link={<AppLink href={`/docs/${d.id}`} className="font-medium whitespace-nowrap">{ref}</AppLink>}
                      title={d.title}
                      slug={d.slug}
                      facts={[d.kind, d.status]}
                      tombstone={d.tombstone}
                      onRestore={() =>
                        restore(
                          name,
                          () => restoreDoc.mutateAsync(d.id ?? 0),
                          async () => !!(await docs.refetch()).data?.some((row) => row.id === d.id),
                        )
                      }
                    />
                  )
                })}
              </RowList>
            )
          }
        </QueryPart>
      </Section>
    </Page>
  )
}

function DeletedRow({
  name,
  link,
  title,
  slug,
  facts,
  tombstone,
  onRestore,
}: {
  name: string
  link: ReactNode
  title?: string
  slug?: string
  facts: (string | undefined)[]
  tombstone?: components["schemas"]["Tombstone"]
  onRestore: () => Promise<void>
}) {
  return (
    <Row
      side={
        <TwoStepButton variant="outline" confirm={`Restore ${name}`} onConfirm={onRestore}>
          Restore
        </TwoStepButton>
      }
    >
      <p className="wrap-anywhere">
        {link} {title}
      </p>
      {slug ? <p className="font-mono text-xs wrap-anywhere text-text-primary/75">{slug}</p> : null}
      <p className="text-text-primary/75">
        {facts
          .filter(Boolean)
          .map((fact) => fact!.replaceAll("_", " "))
          .join(" · ")}
      </p>
      <p className="text-text-primary/75">
        Deleted{tombstone?.deleted_by ? ` by ${tombstone.deleted_by}` : ""} · <Time value={tombstone?.deleted_at} />
      </p>
      {tombstone?.justification ? (
        <p className="max-w-prose wrap-anywhere">{tombstone.justification}</p>
      ) : (
        <p className="text-text-primary/75">No justification was recorded.</p>
      )}
    </Row>
  )
}
