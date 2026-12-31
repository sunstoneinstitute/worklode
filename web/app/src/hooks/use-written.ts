import { type ChangeEvent, createContext, useContext, useEffectEvent, useLayoutEffect, useRef } from "react"
import { useRouter } from "@tanstack/react-router"
import { LostAnswer, onceRecorded } from "@/api/queries"
import { formatDay } from "@/lib/investigation"

/** What somebody wrote in a form, by the names of its fields */
export interface Written {
  act: string
  words: { label: string; text: string }[]
  /** The page it was written on */
  path?: string
  /** These words were sent, and nobody knows whether they were recorded. It settles when they turn out to be, with those that were typed since. */
  recorded?: Promise<Written["words"]>
  /** Typed after the form was sent, and what was sent is recorded */
  late?: boolean
}

/** The place on the page for words whose form has gone (`KeepWritten`) */
export const WrittenPlace = createContext<((written: Written) => void) | undefined>(undefined)

/** Around one act that may not be possible all the time (`More`): it stays while something is written in it */
export interface Hold {
  /** Why the act cannot be taken now, "" while it can */
  gone: string
  written: () => void
  /** The act went through, or its reader discarded what they wrote */
  done: () => void
}
export const HoldPlace = createContext<Hold | undefined>(undefined)

/** Why a form's act has to wait, "" when it can be taken. One that is being sent waits for nothing. */
export function usePaused(own: string, busy: boolean) {
  const hold = useContext(HoldPlace)
  return busy ? "" : own || hold?.gone || ""
}

type Field = HTMLInputElement | HTMLTextAreaElement
const isText = (el: EventTarget): el is Field => el instanceof HTMLTextAreaElement || (el instanceof HTMLInputElement && !["radio", "checkbox", "file"].includes(el.type))

/**
 * Knows what is written in a form and not sent yet. A page reads itself again,
 * and what it then shows can have no place for the form: a step that somebody
 * else took, a right that is gone. The words then go to the `KeepWritten`
 * around the form. Not when their act went through, also when that shows only
 * later (`LostAnswer`), nor when the reader cancelled the form or went to
 * another page.
 *
 * Give the form `onChange`, tell `sent` the promise of each act, which fails
 * when the act does, and call `drop` when the reader cancels.
 */
export function useWritten(act: string) {
  const place = useContext(WrittenPlace)
  const hold = useContext(HoldPlace)
  const router = useRouter({ warn: false }) as ReturnType<typeof useRouter> | null
  const fields = useRef(new Set<Field>())
  const path = useRef<string>(undefined)
  /** The act on its way, or without an answer: what each field held then, and what became of it */
  const last = useRef<{ held: Map<Field, string>; failure: Promise<unknown> }>(undefined)

  const leave = useEffectEvent(() => {
    const filled = [...fields.current].filter((el) => el.isConnected && el.value.trim())
    if (!filled.length || path.current !== router?.state.location.pathname) return
    const say = (el: Field) => ({ label: el.labels?.[0]?.textContent ?? "", text: el.type === "date" ? formatDay(el.value) : el.value.trim() })
    const written: Written = { act, words: filled.map(say), path: path.current }
    if (!last.current) return void place?.(written)
    const { held, failure } = last.current
    const later = filled.filter((el) => held.get(el) !== el.value.trim()).map(say)
    void failure.then(async (error) => {
      if (!error) return
      if (!(error instanceof LostAnswer)) place?.(written)
      else if (!(await error.isRecorded())) place?.({ ...written, recorded: error.recorded.then(() => later) })
      else if (later.length) place?.({ ...written, words: later, late: true })
    })
  })
  useLayoutEffect(() => () => leave(), [])

  function drop() {
    fields.current.clear()
    last.current = undefined
    hold?.done()
  }

  return {
    onChange(event: ChangeEvent<HTMLFormElement>) {
      const field: EventTarget = event.target
      if (isText(field)) fields.current.add(field)
      path.current = router?.state.location.pathname
      hold?.written()
    },
    sent(write: Promise<unknown>) {
      const held = new Map([...fields.current].map((el) => [el, el.value.trim()]))
      const act = { held, failure: write.then(() => undefined, (error: unknown) => error) }
      last.current = act
      void act.failure.then((error) => {
        if (last.current !== act) return
        if (!error) drop()
        else if (!(error instanceof LostAnswer)) last.current = undefined
      })
      const typedSince = () => [...fields.current].some((el) => held.get(el) !== el.value.trim())
      void act.failure.then((error) => onceRecorded(error, () => last.current === act && !typedSince() && drop()))
    },
    drop,
  }
}
