import { Link, useParams, useSearch } from "@tanstack/react-router"
import { type DocAddress, type DocVersionPage, useDocVersionPage } from "@/api/docs"
import { DocChanges } from "@/components/document/DocChanges"
import { DocTitle } from "@/components/document/InlineText"
import { SectionList } from "@/components/document/SectionList"
import { NUMBER, useDocAddress, versionsPath } from "@/components/document/use-doc-address"
import { AppLink, linkClass } from "@/components/view/app-link"
import { Chip, StateChip } from "@/components/view/chip"
import { Fact, Page, QueryPage, Section } from "@/components/view/page"
import { Time } from "@/components/view/time"
import { NotFound } from "@/pages/NotFound"

// The versions table's integer column; the server refuses a larger number
const MAX_VERSION = 2 ** 31 - 1

/** One version of a spec or plan at /projects/$projectId/<kind>/$n/$ver (WL-REQ-1928) */
export function DocumentVersion({ kind }: { kind: "spec" | "plan" }) {
  const address = useDocAddress(kind)
  const { ver } = useParams({ strict: false }) as { ver: string }
  return <VersionAt address={address} version={ver} />
}

/** One version of a document that has no address under its project, at /docs/versions/$id/$n */
export function DocumentVersionById() {
  const { id, n } = useParams({ strict: false }) as { id: string; n: string }
  return (
    <div className="min-h-screen bg-background pt-13 lg:pt-19">
      <VersionAt address={NUMBER.test(id) ? { id: Number(id) } : null} version={n} />
    </div>
  )
}

function VersionAt({ address, version }: { address: DocAddress | null; version: string }) {
  const number = NUMBER.test(version) ? Number(version) : 0
  return address && number > 0 && number <= MAX_VERSION ? <Loaded address={address} version={number} /> : <NotFound />
}

function Loaded({ address, version }: { address: DocAddress; version: number }) {
  const query = useDocVersionPage(address, version)
  return (
    <QueryPage query={query} noun="this version">
      {(page) => <VersionPage page={page} />}
    </QueryPage>
  )
}

function VersionPage({ page }: { page: DocVersionPage }) {
  const doc = page.doc ?? {}
  const ref = doc.ref || doc.slug
  const { from } = useSearch({ strict: false }) as { from?: number }
  const comparing = from !== undefined && from !== page.version
  return (
    <Page
      title={<DocTitle runs={page.text?.title} title={page.title} />}
      tabTitle={`${ref} version ${page.version} ${page.title}`}
      chips={
        <>
          <StateChip state={doc.status ?? ""} />
          <Chip>{ref}</Chip>
          <Chip>version {page.version}</Chip>
        </>
      }
      meta={
        <>
          <Fact label="Project">
            <AppLink href={`/projects/${doc.project}`}>{doc.project}</AppLink>
          </Fact>
          <Fact label="Snapshot">
            <Time value={page.created_at} />
          </Fact>
          <Fact label="Issued">{page.issued}</Fact>
        </>
      }
    >
      <p role="status">
        {page.current ? (
          <>
            This is the current version. <AppLink href={page.path ?? ""}>Open the document</AppLink>
          </>
        ) : (
          <>
            This is version {page.version}. The current version is {doc.version}. <AppLink href={page.path ?? ""}>Back to the current version</AppLink>{" "}
            <AppLink href={`${versionsPath(page.path, doc.id)}/${doc.version}?from=${page.version}`}>See what changed since</AppLink>
          </>
        )}
      </p>
      <Section title="Body">
        {comparing ? (
          <>
            <p role="status">
              This shows what changed from version {from} to version {page.version}.{" "}
              <Link to="." search={{} as never} resetScroll={false} className={linkClass}>
                Show version {page.version} alone
              </Link>
            </p>
            <DocChanges id={doc.id ?? 0} from={from} to={page.version ?? 0} />
          </>
        ) : (
          <SectionList text={page.text ?? {}} project={doc.project ?? ""} />
        )}
      </Section>
    </Page>
  )
}
