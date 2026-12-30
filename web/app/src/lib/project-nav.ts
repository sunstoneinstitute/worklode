import {
  DashboardIcon,
  DescriptionIcon,
  FlagIcon,
  GavelIcon,
  GroupIcon,
  InventoryIcon,
  PaymentsIcon,
  RateReviewIcon,
  TasksIcon,
  TimelineIcon,
  TrashIcon,
  TrendingUpIcon,
} from "@/components/icons"

/**
 * A project's destinations (WL-REQ-332), for the desktop ProjectToolbar and
 * the mobile menu. The toolbar shows the `bar` items and puts the rest under
 * More. A path the SPA does not own yet is a full page load (AppLink).
 */
export const PROJECT_NAV_ITEMS = [
  { label: "Overview", Icon: DashboardIcon, path: "", bar: true },
  { label: "Tasks", Icon: TasksIcon, path: "/tasks", bar: true },
  // Only a project with a spec has a Progress page
  { label: "Progress", Icon: TrendingUpIcon, path: "/progress", bar: true, needsSpecs: true },
  { label: "Documents", Icon: DescriptionIcon, path: "/documents", bar: true },
  { label: "Milestones", Icon: FlagIcon, path: "/milestones", bar: true },
  { label: "Crew", Icon: GroupIcon, path: "/crew", bar: true },
  { label: "Deliverables", Icon: InventoryIcon, path: "/deliverables", also: "/deliverables/new" },
  { label: "Reviews", Icon: RateReviewIcon, path: "/reviews" },
  { label: "Decisions", Icon: GavelIcon, path: "/decisions" },
  { label: "Activity", Icon: TimelineIcon, path: "/activity" },
  { label: "Costs", Icon: PaymentsIcon, path: "/costs" },
  { label: "Deleted", Icon: TrashIcon, path: "/deleted" },
] as const satisfies readonly { label: string; Icon: typeof DashboardIcon; path: string; also?: string; bar?: boolean; needsSpecs?: boolean }[]

export function projectNavItems(hasSpecs: boolean) {
  return PROJECT_NAV_ITEMS.filter((item) => hasSpecs || !("needsSpecs" in item))
}

/** isCurrent for one of a project's destinations; `base` is the project's own address */
export function isCurrentItem(pathname: string, base: string, item: (typeof PROJECT_NAV_ITEMS)[number]) {
  return isCurrent(pathname, base + item.path, "also" in item ? base + item.also : undefined)
}

/** The global destinations (WL-REQ-331), in bar order */
export const GLOBAL_NAV_ITEMS = [
  { label: "Ideas", path: "/ideas" },
  { label: "Intake", path: "/intake" },
  { label: "Projects", path: "/projects" },
  { label: "Tasks", path: "/tasks" },
  { label: "Knowledge", path: "/docs", also: "/drift" },
] as const satisfies readonly { label: string; path: string; also?: string }[]

/**
 * Whether `path` is the destination the current page belongs to. Only exact pages mark: a task's own page is no
 * destination. `also` is a page that lives under the destination without one of its own.
 */
export function isCurrent(pathname: string, path: string, also?: string) {
  const page = pathname.replace(/(.)\/$/, "$1")
  return page === path || page === also
}
