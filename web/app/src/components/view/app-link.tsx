import type { ComponentProps } from "react"
import { Link } from "@tanstack/react-router"
import { cn } from "cn"
import { isAppPath } from "@/lib/app-paths"

/** The one look of a text link in a page's content */
export const linkClass = "underline decoration-from-font underline-offset-2 hover:text-primary dark:hover:text-highlight"

/**
 * A link whose target the server names. A path the SPA owns navigates
 * inside the app; anything else is a full page load.
 */
export function AppLink({ href, className, ...props }: { href: string } & Omit<ComponentProps<"a">, "href">) {
  const merged = cn(linkClass, className)
  if (!isAppPath(href)) return <a href={href} className={merged} {...props} />
  const url = new URL(href, "http://app")
  return (
    <Link
      // Server-named paths are not route literals, so the typed `to` cannot check them
      to={url.pathname as never}
      search={Object.fromEntries(url.searchParams) as never}
      hash={url.hash.slice(1) || undefined}
      // The router marks an active link aria-current="page"; only this exact page is
      activeOptions={{ exact: true, includeSearch: false }}
      className={merged}
      {...(props as object)}
    />
  )
}

/** A `<KEY>-…` reference as a link. `href` is its canonical URL when the caller has it; `/<ref>` resolves otherwise. */
export function RefLink({ refId, href }: { refId: string; href?: string }) {
  return (
    <AppLink href={href || `/${refId}`} className="font-medium whitespace-nowrap">
      {refId}
    </AppLink>
  )
}
