import { useParams } from "@tanstack/react-router"
import { type TermDetail, useTerm } from "@/api/term"
import { AppLink } from "@/components/view/app-link"
import { Chip, StateChip } from "@/components/view/chip"
import { Empty, Fact, Page, QueryPage, Section } from "@/components/view/page"
import type { Blocks } from "@/editor/BodyEditor"
import { BodyView } from "@/editor/BodyView"

/** A definition as the term it defines, at /projects/$projectId/term/$slug (WL-REQ-1368) */
export function Term() {
  const { projectId, slug } = useParams({ strict: false }) as { projectId: string; slug: string }
  return (
    <QueryPage query={useTerm(projectId, slug)} noun="the term">
      {(term) => <TermPage key={`${projectId} ${slug}`} term={term} />}
    </QueryPage>
  )
}

function TermPage({ term }: { term: TermDetail }) {
  const { rule } = term
  if (!rule) return null
  const neededBy = term.needed_by ?? []
  return (
    <Page
      title={rule.heading ?? ""}
      chips={
        <>
          <StateChip state={rule.status ?? ""} />
          <Chip>term</Chip>
          {term.instance ? <Chip title="This project does not define the term itself, so this is the meaning all projects share">shared glossary</Chip> : null}
        </>
      }
      meta={
        <>
          <Fact label="Defined by">
            <AppLink href={`/projects/${encodeURIComponent(rule.project ?? "")}/rule/${rule.number}`} className="font-medium">
              {rule.ref}
            </AppLink>
          </Fact>
          <Fact label="Short name">{term.slug ? <span className="font-mono text-13 wrap-anywhere">{term.slug}</span> : null}</Fact>
          <Fact label="Concept">{rule.concept_iri ? <span className="font-mono text-13 wrap-anywhere">{rule.concept_iri}</span> : null}</Fact>
        </>
      }
    >
      <Section title="Definition">
        {term.blocks?.length ? <BodyView key={term.body_sha256} blocks={term.blocks as Blocks} /> : <Empty>This term has no definition text yet.</Empty>}
      </Section>
      <Section title="Rules that use it" count={neededBy.length || undefined}>
        {neededBy.length === 0 ? (
          <Empty>No rule uses this term yet.</Empty>
        ) : (
          <ul className="flex flex-col gap-2">
            {neededBy.map((e) => (
              <li key={`${e.type} ${e.from}`} className="wrap-anywhere">
                <AppLink href={`/rules/${e.from}`} className="font-medium whitespace-nowrap">
                  {e.from}
                </AppLink>{" "}
                {e.from_heading}
              </li>
            ))}
          </ul>
        )}
      </Section>
    </Page>
  )
}
