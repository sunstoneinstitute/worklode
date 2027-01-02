import type { CSSProperties } from "react"
import { useParams, useRouterState } from "@tanstack/react-router"
import { useInboxIndicator } from "@/api/inbox"
import { useProject } from "@/api/queries"
import { InboxDot } from "@/components/InboxDot"
import { AppLink } from "@/components/view/app-link"
import { GLOBAL_NAV_ITEMS, isCurrent, isCurrentItem, projectNavItems } from "@/lib/project-nav"
import { shortProjectName } from "@/lib/words"

// Matches Figma's Mobile Components > Menu Mobile ("Open"): the global
// destinations, and the open project's pages under its name.

// Waits for the panel's roll-down to mostly finish before items start
// fading in on open (see [data-mobile-menu-item] in index.css), then
// staggers each item after that by this step. Set as a CSS custom
// property: index.css only applies it while opening, and closing uses a
// fixed, fast, unstaggered delay instead.
const STAGGER_BASE_MS = 180
const STAGGER_STEP_MS = 40

function itemDelay(index: number) {
  return { "--item-delay": `${STAGGER_BASE_MS + index * STAGGER_STEP_MS}ms` } as CSSProperties
}

const LINK = "text-text-light no-underline hover:text-text-light hover:underline dark:hover:text-text-light"

export function MobileMenu({ onNavigate }: { onNavigate?: () => void }) {
  const { projectId } = useParams({ strict: false })
  const pathname = useRouterState({ select: (state) => state.location.pathname })
  const waiting = useInboxIndicator(pathname)
  return (
    <div data-mobile-menu className="fixed inset-x-0 top-13 bottom-0 z-40 lg:hidden">
      <nav
        aria-label="Menu"
        data-mobile-menu-panel
        className="flex h-full flex-col items-center gap-8 overflow-y-auto bg-primary px-5 pt-10 pb-10 [--ring:var(--color-text-light)]"
      >
        {GLOBAL_NAV_ITEMS.map((item, index) => (
          <AppLink
            key={item.path}
            href={item.path}
            aria-current={isCurrent(pathname, item.path, "also" in item ? item.also : undefined) ? "page" : undefined}
            data-mobile-menu-item
            style={itemDelay(index)}
            className={`${LINK} text-xl font-medium`}
            onClick={onNavigate}
          >
            {item.label}
          </AppLink>
        ))}
        <AppLink
          href="/inbox"
          aria-label={waiting ? "Inbox: something is waiting on you" : undefined}
          data-mobile-menu-item
          style={itemDelay(GLOBAL_NAV_ITEMS.length)}
          className={`${LINK} flex items-center gap-2 text-xl font-medium`}
          onClick={onNavigate}
        >
          Inbox
          {waiting ? <InboxDot /> : null}
        </AppLink>
        {projectId ? <ProjectLinks projectId={projectId} pathname={pathname} onNavigate={onNavigate} /> : null}
      </nav>
    </div>
  )
}

function ProjectLinks({ projectId, pathname, onNavigate }: { projectId: string; pathname: string; onNavigate?: () => void }) {
  const project = useProject(projectId)
  if (!project.data) return null
  return (
    <div data-mobile-menu-item style={itemDelay(GLOBAL_NAV_ITEMS.length + 1)} className="flex w-full flex-col gap-5 border-t border-text-light/40 pt-8 text-text-light">
      <h2 className="text-lg font-medium">{shortProjectName(project.data.name)}</h2>
      <div className="grid grid-cols-2 gap-x-5 gap-y-4">
        {projectNavItems(project.data.has_specs ?? false).map((item) => (
          <AppLink
            key={item.label}
            href={`/projects/${projectId}${item.path}`}
            aria-current={isCurrentItem(pathname, `/projects/${projectId}`, item) ? "page" : undefined}
            className={`${LINK} flex items-center gap-2.5 text-base`}
            onClick={onNavigate}
          >
            <item.Icon size={22} />
            {item.label}
          </AppLink>
        ))}
      </div>
    </div>
  )
}
