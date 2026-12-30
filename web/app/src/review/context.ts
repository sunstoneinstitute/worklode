import { type Dispatch, type SetStateAction, createContext, useContext } from "react"
import type { useOpenChangeThread } from "@/api/changereview"
import type { LineTarget } from "./change"

/** What a person has typed and not sent. Kept in localStorage, so a phone that drops the tab loses nothing. */
export type Drafts = {
  comment: string
  /** The line the comment is on, or null once its line is gone or it was closed */
  target: LineTarget | null
  note: string
  /** By thread id */
  replies: Record<string, string>
}

export const NO_DRAFTS: Drafts = { comment: "", target: null, note: "", replies: {} }

export type ChangeReviewContext = {
  id: string
  /** False on a closed review: threads read, nothing writes */
  writable: boolean
  drafts: Drafts
  setDrafts: Dispatch<SetStateAction<Drafts>>
  /** The comment being sent, whichever line the form is on by now */
  opening: ReturnType<typeof useOpenChangeThread>
  nameOf: (actor: string | undefined) => string
  /** Says what just happened to a screen reader */
  announce: (text: string) => void
}

export const ChangeReviewContext = createContext<ChangeReviewContext | null>(null)

export function useChangeReview() {
  const context = useContext(ChangeReviewContext)
  if (!context) throw new Error("useChangeReview outside a change review")
  return context
}
