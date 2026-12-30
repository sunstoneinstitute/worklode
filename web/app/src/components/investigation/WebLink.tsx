import type { ReactNode } from "react"
import { linkClass } from "@/components/view/app-link"

/** Text that links to a web address someone typed in, or just the text when the address is not one */
export function WebLink({ href, children }: { href: string | undefined; children: ReactNode }) {
  if (!/^https?:\/\//.test(href ?? "")) return children
  return (
    <a href={href} className={`wrap-anywhere ${linkClass}`}>
      {children}
    </a>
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
