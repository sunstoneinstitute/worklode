import type { ReactNode } from "react"
import { cn } from "cn"
import { linkClass } from "@/components/view/app-link"

/** Text that links to a web address someone typed in, or just the text when the address is not one. It opens in a new tab: the reader may be writing here. */
export function WebLink({ href, className, children }: { href: string | undefined; className?: string; children: ReactNode }) {
  return /^https?:\/\//.test(href ?? "") ? (
    <a href={href} target="_blank" rel="noreferrer" className={cn("wrap-anywhere", linkClass, className)}>
      {children}
    </a>
  ) : (
    children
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
