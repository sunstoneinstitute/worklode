import { type ReactNode, type Ref, useMemo, useState } from "react"
import { cn } from "cn"
import { linkClass } from "@/components/view/app-link"
import { type Hold, HoldPlace } from "@/hooks/use-written"

/**
 * A second, quieter act under the main one: closed until asked for. Once its
 * form's act goes through it closes again, with nothing left in the form.
 *
 * Keep it in place when the act comes and goes with what others do, and say so
 * with `gone`. It then leaves the page only while nothing is written in it.
 */
export function More({
  title,
  gone = "",
  plain = false,
  stays = false,
  children,
  ref,
}: {
  title: string
  /** Why the act cannot be taken now, "" while it can */
  gone?: string
  /** The act is the main one for now: it stands open, without its line. It folds away after that, unless something is written in it. */
  plain?: boolean
  /** Stays open after its act, for one more of the same */
  stays?: boolean
  children: ReactNode
  ref?: Ref<HTMLDetailsElement>
}) {
  const [open, setOpen] = useState(false)
  const [written, setWritten] = useState(false)
  const [round, setRound] = useState(0)
  const [was, setWas] = useState(plain)
  if (was !== plain) {
    setWas(plain)
    setOpen(written)
  }
  const hold = useMemo<Hold>(
    () => ({
      gone,
      written: () => setWritten(true),
      done: () => {
        setWritten(false)
        if (stays) return
        setOpen(false)
        setRound((n) => n + 1)
      },
    }),
    [gone, stays],
  )
  if (gone && !written) return null
  return (
    <details ref={ref} open={plain || open} onToggle={(event) => plain || setOpen(event.currentTarget.open)} className="min-w-0">
      <summary
        hidden={plain}
        className={`w-fit cursor-pointer list-none rounded-sm outline-none focus-visible:ring-3 focus-visible:ring-ring/80 [&::-webkit-details-marker]:hidden ${linkClass}`}
      >
        {title}
      </summary>
      <HoldPlace value={hold}>
        <div key={round} className={cn("max-w-xl", !plain && "pt-3")}>
          {children}
        </div>
      </HoldPlace>
    </details>
  )
}
