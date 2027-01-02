import { Link, useRouterState } from "@tanstack/react-router"
import { FolderCurve } from "@/components/FolderCurve"
import { MoreIcon } from "@/components/icons"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu"
import { AppLink } from "@/components/view/app-link"
import { isCurrentItem, projectNavItems } from "@/lib/project-nav"
import { shortProjectName } from "@/lib/words"

// 20px (Header's own px-5) + 43px (Header's lg icon width, w-10.75) + 10px
// (Header's icon-to-text gap-2.5) — the exact left edge of "Worklode" in
// Header, so this breadcrumb's text lines up with it (the user asked for
// this alignment specifically, not the page's general 70px margin).
const TEXT_INSET = "73px"

// The current page is underlined, so it does not rest on colour alone. The mark
// of focus is light like the text: --ring is the blue of this bar.
const BAR_ITEM =
  "flex items-center gap-2 border-b-2 border-transparent py-1 text-xs leading-none font-medium whitespace-nowrap text-text-light no-underline outline-text-light hover:text-text-light hover:border-text-light/50 dark:hover:text-text-light aria-[current=page]:border-text-light"

export function ProjectToolbar({
  projectId,
  projectName = "Project Name",
  hasSpecs = false,
}: {
  projectId: string
  projectName?: string
  /** Whether the project has a Progress page */
  hasSpecs?: boolean
}) {
  const pathname = useRouterState({ select: (state) => state.location.pathname })
  const base = `/projects/${projectId}`
  const items = projectNavItems(hasSpecs)
  const bar = items.filter((item) => "bar" in item)
  const more = items.filter((item) => !("bar" in item))
  // On a page that lives under More, the button names it
  const current = more.find((item) => isCurrentItem(pathname, base, item))
  return (
    <div
      data-secondary-toolbar
      className="z-40 hidden h-14.5 w-full items-center gap-10 overflow-hidden bg-gradient-to-r from-gradient-start to-gradient-end pr-5 lg:flex"
    >
      {/*
        One continuous light "tab": a solid rectangle (bg-background, same
        color as FolderCurve's fill) covers the breadcrumb area,
        stopping exactly where the curve image begins (right-64, matching
        the image's own w-64) — not stretched/skewed to cover more area,
        since the flat majority of that shape is just a solid color anyway.
        Important: the rectangle must NOT extend under the image itself —
        the curve's actual "curve" is a transparent cutout in the image that
        reveals the gradient behind it; a rectangle spanning the full width
        would fill that cutout in with solid color too and hide the curve
        entirely. flex-1 + the image's own object-cover/object-right means
        this whole tab still resizes with the available space automatically.
      */}
      <div className="relative flex h-[calc(100%-12px)] min-w-0 flex-1 items-center self-end">
        <div className="absolute inset-y-0 right-64 left-0 bg-background" />
        <FolderCurve className="absolute inset-y-0 right-0 h-full w-64" />
        {/* A long name ends before the curve, where its text would stand on blue */}
        <p
          title={projectName}
          className="relative z-10 truncate pr-24 text-15 font-medium text-text-primary"
          style={{ paddingLeft: TEXT_INSET }}
        >
          <Link to="/projects" className="underline decoration-from-font underline-offset-2">
            Projects
          </Link>
          {" / "}
          {shortProjectName(projectName)}
        </p>
      </div>

      {/*
        Icon-only from lg (1024px), labels return at xl (1280px). The
        labeled version needs ~900px on its own — combined with the
        breadcrumb, that doesn't actually fit until well past lg (see
        AGENTS.md) — so lg gets the icon-only tier instead of overlapping.
      */}
      <nav aria-label="Project" className="hidden shrink-0 items-center gap-6 lg:flex 2xl:gap-10">
        {bar.map((item) => (
          <AppLink
            key={item.label}
            href={base + item.path}
            aria-label={item.label}
            title={item.label}
            aria-current={isCurrentItem(pathname, base, item) ? "page" : undefined}
            className={BAR_ITEM}
          >
            <item.Icon size={24} />
            <span className="hidden xl:inline">{item.label}</span>
          </AppLink>
        ))}
        <DropdownMenu>
          <DropdownMenuTrigger aria-label={current ? `${current.label}. More project pages` : "More project pages"} title="More project pages" className={`${BAR_ITEM} cursor-pointer`}>
            <MoreIcon size={24} />
            <span className="hidden xl:inline">{current?.label ?? "More"}</span>
          </DropdownMenuTrigger>
          <DropdownMenuContent>
            {more.map((item) => (
              <DropdownMenuItem key={item.label} asChild>
                <AppLink
                  href={base + item.path}
                  aria-current={isCurrentItem(pathname, base, item) ? "page" : undefined}
                  className="gap-2.5 no-underline aria-[current=page]:font-medium"
                >
                  <item.Icon size={20} />
                  {item.label}
                </AppLink>
              </DropdownMenuItem>
            ))}
          </DropdownMenuContent>
        </DropdownMenu>
      </nav>
    </div>
  )
}
