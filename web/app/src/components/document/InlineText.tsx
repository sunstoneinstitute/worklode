import type { ReactNode } from "react"
import type { components } from "@/api/schema"
import { AppLink } from "@/components/view/app-link"

type Run = components["schemas"]["InlineContent"]

const TAGS = { bold: "strong", italic: "em", strike: "s", code: "code" } as const

/** Runs of text as the server sends them, for a heading drawn outside a BodyView */
export function InlineText({ runs }: { runs: Run[] }): ReactNode {
  return runs.map((run, i) => {
    if (run.type === "link") {
      return (
        <AppLink key={i} href={run.href ?? ""}>
          <InlineText runs={run.content ?? []} />
        </AppLink>
      )
    }
    return Object.entries(TAGS).reduce<ReactNode>(
      (text, [style, Tag]) => (run.styles?.[style] ? <Tag key={i}>{text}</Tag> : text),
      run.text ?? "",
    )
  })
}

/** A document's title with its references as links, or as plain text from a server that sends no runs */
export function DocTitle({ runs, title }: { runs?: Run[]; title?: string }): ReactNode {
  return runs?.length ? <InlineText runs={runs} /> : title
}
