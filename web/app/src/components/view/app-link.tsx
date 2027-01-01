import type { ComponentProps, MouseEvent } from "react"
import { useQueryClient } from "@tanstack/react-query"
import { createLink, useRouter } from "@tanstack/react-router"
import { cn } from "cn"
import { isAppPath } from "@/lib/app-paths"
import { appPath, isPlainClick } from "@/lib/ref-path"
import { parseSearch } from "@/lib/search-params"

/** The one look of a text link in a page's content */
export const linkClass = "underline decoration-from-font underline-offset-2 hover:text-primary dark:hover:text-highlight"

/**
 * The router's link without its own aria-current: the router marks every link
 * to the open page, and only a navigation entry is one (WL-REQ-331). `current`
 * is what the caller marked.
 */
const Link = createLink(({ "aria-current": _active, current, ...props }: ComponentProps<"a"> & { current?: ComponentProps<"a">["aria-current"] }) => (
  <a {...props} aria-current={current} />
))

/**
 * A link whose target the server names. A path the SPA owns navigates inside
 * the app, and so does a ref whose page it owns (`/rules/WL-REQ-12`); anything
 * else is a full page load.
 */
export function AppLink({
  href,
  className,
  "aria-current": current,
  resetScroll,
  ...props
}: { href: string; /** false keeps the page where it is, for a link to another view of it */ resetScroll?: boolean } & Omit<ComponentProps<"a">, "href">) {
  const merged = cn(linkClass, className)
  if (!isAppPath(href)) return <ServerLink href={href} className={merged} aria-current={current} {...props} />
  const url = new URL(href, "http://app")
  return (
    <Link
      // Server-named paths are not route literals, so the typed `to` cannot check them
      to={url.pathname as never}
      search={parseSearch(url.search) as never}
      hash={url.hash.slice(1) || undefined}
      current={current}
      resetScroll={resetScroll}
      className={merged}
      {...(props as object)}
    />
  )
}

function ServerLink({ href, onClick, ...props }: { href: string } & Omit<ComponentProps<"a">, "href">) {
  const router = useRouter()
  const queryClient = useQueryClient()
  function follow(event: MouseEvent<HTMLAnchorElement>) {
    onClick?.(event)
    const path = isPlainClick(event) ? appPath(href, queryClient) : undefined
    if (!path) return
    event.preventDefault()
    router.history.push(path)
  }
  return <a href={href} onClick={follow} {...props} />
}

/** A `<KEY>-…` reference as a link. `href` is its canonical URL when the caller has it; `/<ref>` resolves otherwise. */
export function RefLink({ refId, href }: { refId: string; href?: string }) {
  return (
    <AppLink href={href || `/${refId}`} className="font-medium whitespace-nowrap">
      {refId}
    </AppLink>
  )
}
