import { useId, useRef, useState } from "react"
import { Button } from "@/components/ui/button"
import { Textarea } from "@/components/ui/textarea"

/** What a reader had typed in a form that has left the page, to copy */
export function Words({ text }: { text: string }) {
  const id = useId()
  const box = useRef<HTMLTextAreaElement>(null)
  const [copied, setCopied] = useState("")

  async function copy() {
    box.current?.select()
    try {
      await navigator.clipboard.writeText(text)
      setCopied("Copied.")
    } catch {
      // Without https a browser has no clipboard for a page
      setCopied("Selected. Copy it with your keyboard or menu.")
    }
  }

  return (
    // A drag in the text selects it. The toast would take it for a swipe.
    <div onPointerDown={(event) => event.stopPropagation()} className="mt-2 flex flex-col items-start gap-1.5">
      <label htmlFor={id}>What you wrote:</label>
      <Textarea ref={box} id={id} readOnly value={text} className="max-h-40" />
      <span className="flex flex-wrap items-center gap-2">
        <Button type="button" size="sm" variant="outline" onClick={() => void copy()}>
          Copy
        </Button>
        <span role="status">{copied}</span>
      </span>
    </div>
  )
}
