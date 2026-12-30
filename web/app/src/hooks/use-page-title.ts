import { useEffect } from "react"

const APP = "Worklode"

/** Names the browser tab after the page: "WL-SPEC-3 Launch plan · Worklode" */
export function usePageTitle(title: string | undefined) {
  useEffect(() => {
    document.title = title ? `${title} · ${APP}` : APP
    return () => {
      document.title = APP
    }
  }, [title])
}
