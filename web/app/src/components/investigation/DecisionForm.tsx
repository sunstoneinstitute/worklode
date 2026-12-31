import { useRef, useState } from "react"
import { Button } from "@/components/ui/button"
import { usePaused } from "@/hooks/use-written"
import { ActForm, type ActFormHandle, TextArea } from "./fields"

/**
 * One sign-off: approve what is on screen, or refuse it with a reason. The
 * caller sends the version that was on screen; a refusal by the server shows
 * here and records nothing.
 */
export function DecisionForm({
  label,
  approve,
  refuse,
  refuseHint,
  pending,
  paused = "",
  onDecide,
}: {
  /** Names the form for screen readers: "Editor decision" */
  label: string
  approve: string
  refuse: string
  /** What refusing does, beside the reason field */
  refuseHint: string
  pending: boolean
  /** Why deciding has to wait; the note typed so far stays */
  paused?: string
  /** Sends the decision; returns the act's promise */
  onDecide: (verdict: "approve" | "refuse", note: string) => Promise<unknown>
}) {
  const [note, setNote] = useState("")
  const [missing, setMissing] = useState(false)
  const form = useRef<ActFormHandle>(null)
  const why = usePaused(paused, pending)
  return (
    <ActForm
      ref={form}
      label={label}
      submit={approve}
      pending={pending}
      paused={paused}
      onSubmit={() => {
        setMissing(false)
        return onDecide("approve", note.trim())
      }}
      extra={
        <Button
          type="button"
          variant="outline"
          disabled={why !== ""}
          aria-disabled={pending || undefined}
          className="px-4 aria-disabled:opacity-50"
          onClick={() =>
            form.current?.take(() => {
              const empty = !note.trim()
              setMissing(empty)
              return empty ? undefined : onDecide("refuse", note.trim())
            })
          }
        >
          {refuse}
        </Button>
      }
    >
      <TextArea
        label="Note"
        hint={refuseHint}
        rows={2}
        value={note}
        onChange={(value) => {
          setNote(value)
          if (value.trim()) setMissing(false)
        }}
        error={missing ? "Write the reason first, so the others know what to change." : undefined}
      />
    </ActForm>
  )
}
