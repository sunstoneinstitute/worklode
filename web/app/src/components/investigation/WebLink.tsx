import { type MouseEvent, type ReactNode, useState } from "react"
import { cn } from "cn"
import { linkClass } from "@/components/view/app-link"
import { isPlainClick } from "@/lib/ref-path"

/**
 * Text that links to a web address someone typed in, or just the text when the
 * address is not one. It opens in a new tab: the reader may be writing here.
 * A page shown inside another page's frame may not be allowed to open one, and
 * the click would do nothing; the address then shows, to be copied.
 */
export function WebLink({ href, className, children }: { href: string | undefined; className?: string; children: ReactNode }) {
  const [blocked, setBlocked] = useState(false)
  if (!/^https?:\/\//.test(href ?? "")) return children
  function follow(event: MouseEvent) {
    if (window.self === window.top || !isPlainClick(event)) return
    event.preventDefault()
    // Asked for without noreferrer, or it could not be told from a refused one
    const tab = window.open("", "_blank")
    if (tab) {
      tab.opener = null
      tab.location.href = href!
    }
    setBlocked(!tab)
  }
  return (
    <>
      <a href={href} target="_blank" rel="noreferrer" onClick={follow} className={cn("wrap-anywhere", linkClass, className)}>
        {children}
      </a>
      {blocked ? (
        <span role="status" className="block text-13">
          Links cannot be opened from here. Copy the address instead: <span className="font-mono break-all select-all">{href}</span>
        </span>
      ) : null}
    </>
  )
}

const URL_IN_TEXT = /(https?:\/\/[^\s]+[^\s.,;:!?)])/

/** A line someone wrote, with the web addresses in it as links */
export function WithLinks({ children }: { children: string }): ReactNode {
  return children.split(URL_IN_TEXT).map((part, i) =>
    i % 2 ? (
      <WebLink key={i} href={part}>
        {part}
      </WebLink>
    ) : (
      part
    ),
  )
}
