import type { ReactNode } from "react"
import type { components } from "@/api/schema"
import type { Blocks } from "@/editor/BodyEditor"
import { BodyView, useLinkedTerms } from "@/editor/BodyView"
import { AppLink } from "./app-link"

type Block = components["schemas"]["EditorBlock"]
type Run = components["schemas"]["InlineContent"]

/**
 * A short Markdown field, such as a question. One paragraph, which is nearly
 * all of them, is plain inline text; anything longer is a whole BodyView.
 * Load the blocks for reading, as a body's are.
 */
export function ShortBody({ blocks }: { blocks: Block[] | undefined }) {
  const linked = useLinkedTerms((blocks ?? []) as Blocks) as Block[]
  const [first, ...rest] = linked
  if (!first) return null
  if (rest.length === 0 && first.type === "paragraph" && !first.children?.length) return <Runs runs={first.content as Run[]} />
  return <BodyView key={JSON.stringify(blocks)} blocks={linked as Blocks} />
}

function Runs({ runs = [] }: { runs?: Run[] }) {
  return runs.map((run, i) =>
    run.type === "link" ? (
      <AppLink key={i} href={run.href ?? ""}>
        <Runs runs={run.content} />
      </AppLink>
    ) : (
      <Styled key={i} run={run} />
    ),
  )
}

const TAGS = { code: "code", bold: "strong", italic: "em", strike: "s" } as const

function Styled({ run }: { run: Run }) {
  let text: ReactNode = run.text
  for (const [style, Tag] of Object.entries(TAGS)) if (run.styles?.[style]) text = <Tag>{text}</Tag>
  return text
}
