import { useMemo } from "react"
import { useNavigate, useSearch } from "@tanstack/react-router"
import { type DocumentIndexFilter, useDocumentIndex } from "@/api/documentindex"
import { useMe, useProjects } from "@/api/queries"
import type { Doc } from "@/api/types"
import { ChipNav } from "@/components/ui/chip-nav"
import { TableCell, TableRow } from "@/components/ui/table"
import { AppLink } from "@/components/view/app-link"
import { StateChip } from "@/components/view/chip"
import { FilterSelect, SearchBox } from "@/components/view/filters"
import { Empty, Page, QueryPart } from "@/components/view/page"
import { ScrollTable } from "@/components/view/scroll-table"
import { shortProjectName } from "@/lib/words"

const KINDS = [
  { value: "spec", label: "Specs" },
  { value: "plan", label: "Plans" },
]

// The chips for no ?status=, which hides withdrawn, superseded and executed
// documents (WL-REQ-1664), and for ?status=all
const CURRENT = "current"
const ALL = "all"

function capitalise(word: string) {
  return word.charAt(0).toUpperCase() + word.slice(1)
}

/**
 * The Knowledge destination (WL-REQ-331): every project's specs and plans,
 * in project order. `?status=`, `?project=`, `?kind=` and `?owner=` are the
 * server's filters; `?q=` narrows the rows shown.
 */
export function Documents() {
  const search: DocumentIndexFilter & { q?: string } = useSearch({ from: "/docs" })
  const { q, owner, ...rest } = search
  // An empty ?status= names no status, so it hides nothing
  const filter = { ...rest, owner, status: rest.status === "" ? ALL : rest.status }
  const index = useDocumentIndex(filter)
  const projects = useProjects()
  const me = useMe()
  const navigate = useNavigate()
  const names = useMemo(() => new Map((projects.data ?? []).map((p) => [p.id, p.name])), [projects.data])
  const set = (patch: Record<string, string | undefined>) =>
    void navigate({ to: ".", search: { ...search, ...patch } as never, replace: true, resetScroll: false })

  return (
    <div className="min-h-screen bg-background pt-13 lg:pt-19">
      <Page title="Documents" meta="Every project's specs and plans.">
        {me.admin ? (
          <aside aria-label="Drift" className="flex flex-col gap-1 rounded-card bg-surface p-5">
            <AppLink href="/drift" className="self-start font-medium">
              Drift board
            </AppLink>
            <p className="text-text-primary/75">
              Where the code and the design disagree, and which open tasks hold up the most work, over every project. Only admins see this link.
            </p>
          </aside>
        ) : null}
        <QueryPart query={index} noun="the documents">
          {({ docs, statuses }) => {
            const rows = matching(docs, q, names)
            const narrowed = Boolean(q || filter.project || filter.kind || owner)
            return (
              <div className="flex min-w-0 flex-col gap-5">
                <div className="flex flex-col gap-3">
                  <ChipNav
                    label="Status"
                    options={[CURRENT, ...statuses, ALL].map((value) => ({ value, label: capitalise(value) }))}
                    value={filter.status ?? CURRENT}
                    onChange={(value) => set({ status: value === CURRENT ? undefined : value })}
                  />
                  <div className="flex flex-wrap items-center gap-2.5">
                    <SearchBox label="Search documents" value={q} onChange={(value) => set({ q: value })} />
                    <FilterSelect
                      label="Project"
                      all="All projects"
                      options={(projects.data ?? []).map((p) => ({ value: p.id ?? "", label: p.name || (p.id ?? "") }))}
                      value={filter.project}
                      onChange={(value) => set({ project: value })}
                    />
                    <FilterSelect label="Kind" all="Specs and plans" options={KINDS} value={filter.kind} onChange={(value) => set({ kind: value })} />
                    {owner ? <FilterSelect label="Owner" all="Any owner" options={[]} value={owner} onChange={(value) => set({ owner: value })} /> : null}
                    <p role="status" className="ml-auto text-text-primary/75">
                      {rows.length === 1 ? "1 document" : `${rows.length} documents`}
                    </p>
                  </div>
                </div>
                {rows.length === 0 ? (
                  <Empty>
                    {narrowed
                      ? "No documents match."
                      : filter.status === undefined
                        ? "No current documents. Specs and plans land here as they are authored."
                        : "No documents with this status."}
                  </Empty>
                ) : (
                  <DocumentTable docs={rows} names={names} />
                )}
              </div>
            )
          }}
        </QueryPart>
      </Page>
    </div>
  )
}

/** The documents whose ref, title or project holds every word of `q` */
function matching(docs: Doc[], q: string | undefined, names: Map<string | undefined, string | undefined>) {
  const words = (q ?? "").toLowerCase().split(/\s+/).filter(Boolean)
  if (words.length === 0) return docs
  return docs.filter((doc) => {
    const text = `${doc.ref} ${doc.title} ${doc.project} ${names.get(doc.project) ?? ""}`.toLowerCase()
    return words.every((word) => text.includes(word))
  })
}

function DocumentTable({ docs, names }: { docs: Doc[]; names: Map<string | undefined, string | undefined> }) {
  return (
    <ScrollTable label="Documents" columns={["Reference", "Title", "Project", "Status", "Version"]}>
      {docs.map((doc) => (
        <TableRow key={doc.id}>
          <TableCell>
            <AppLink href={doc.url ?? `/docs/${doc.id}`} className="font-medium">
              {doc.ref}
            </AppLink>
          </TableCell>
          <TableCell className="min-w-44 whitespace-normal">
            <AppLink href={doc.url ?? `/docs/${doc.id}`} className="wrap-anywhere no-underline hover:underline">
              {doc.title}
            </AppLink>
          </TableCell>
          <TableCell>
            <AppLink href={`/projects/${doc.project}`} title={doc.project} className="block w-max max-w-60 whitespace-normal">
              {shortProjectName(names.get(doc.project)) || doc.project}
            </AppLink>
          </TableCell>
          <TableCell>
            <StateChip state={doc.status ?? ""} />
          </TableCell>
          <TableCell className="tabular-nums">{doc.version}</TableCell>
        </TableRow>
      ))}
    </ScrollTable>
  )
}
