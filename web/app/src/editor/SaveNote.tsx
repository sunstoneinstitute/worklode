import type { SaveProblem } from "@/api/mutations"
import { Button } from "@/components/ui/button"

/** Puts the cursor in a block of the editor on this page */
function goToBlock(id: string) {
  const block = document.querySelector<HTMLElement>(`.bn-editor [data-node-type="blockContainer"][data-id="${CSS.escape(id)}"]`)
  if (!block) return
  block.scrollIntoView({ block: "center" })
  const field = block.querySelector("textarea")
  if (field) return field.focus()
  block.closest<HTMLElement>(".bn-editor")!.focus()
  const text = block.querySelector(".bn-inline-content, th, td") ?? block
  getSelection()?.collapse(text, 0)
}

/** Says next to Save why a body was not stored as it is shown, with a way to the block (WL-REQ-1868) */
export function SaveNote({ problem }: { problem: SaveProblem }) {
  const { block_id: id, excerpt } = problem.block
  return (
    <div role="alert" className="flex flex-wrap items-center gap-4 text-sm text-destructive">
      <p>
        {problem.kind === "refused"
          ? `Not saved. ${problem.block.message ?? ""} Your text is still here.`
          : "Saved, but what was stored reads differently from what you see here. Your text is still here, and a copy is kept in this browser."}
        {excerpt ? ` It starts with “${excerpt}”.` : ""}
      </p>
      {id ? (
        <Button type="button" variant="outline" onClick={() => goToBlock(id)}>
          Go to it
        </Button>
      ) : null}
    </div>
  )
}
