import { useInbox } from "@/api/inbox"
import { AppLink } from "@/components/view/app-link"
import { ProjectLink } from "@/components/view/names"
import { Empty, Page, QueryPart, Section } from "@/components/view/page"
import { Time } from "@/components/view/time"

/** What is waiting on the signed-in person, across every project they are on (WL-REQ-347). The server ranks it. */
export function Inbox() {
  const inbox = useInbox()
  return (
    <div className="min-h-screen bg-background pt-13 lg:pt-19">
      <Page title="Inbox">
        <QueryPart query={inbox} noun="your inbox">
          {(buckets) =>
            buckets.length === 0 ? (
              <Empty>Nothing is waiting on you.</Empty>
            ) : (
              buckets.map((bucket) => (
                <Section key={bucket.label} title={bucket.label ?? ""} count={bucket.items?.length}>
                  <ul className="rounded-card bg-surface px-5">
                    {bucket.items?.map((item, index) => (
                      <li key={index} className="flex flex-col gap-0.5 border-b border-divider-line/25 py-3 last:border-b-0">
                        <AppLink href={item.href ?? ""} className="self-start font-medium wrap-anywhere">
                          {item.text}
                        </AppLink>
                        <span className="text-13 wrap-anywhere text-text-primary/75">
                          {item.ref ? `${item.ref} · ` : null}
                          {item.project ? (
                            <>
                              <ProjectLink id={item.project} /> ·{" "}
                            </>
                          ) : null}
                          <Time value={item.since} age />
                        </span>
                      </li>
                    ))}
                  </ul>
                </Section>
              ))
            )
          }
        </QueryPart>
      </Page>
    </div>
  )
}
