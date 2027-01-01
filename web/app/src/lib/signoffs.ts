import type { components } from "@/api/schema"
import type { Project } from "@/api/types"

export type ProjectStage = components["schemas"]["ProjectStage"]

/** A project's own stages, in order */
export const PROJECT_STAGES = ["research", "report", "story", "distribution"]

/** An engineering project has no stages and no sign-off path; a story does (WL-REQ-1602) */
export function isInvestigation(project: Project | undefined) {
  return project?.labels?.kind === "sunstone-story" || project?.approval_flow_name === "story"
}
