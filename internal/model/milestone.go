package model

import "time"

// Milestone is one ordered container in a project (WL-REQ-118). It stores
// identity, title, and ordering only; Progress is derived on read from its
// tasks and its deliverables' reported state, never stored.
type Milestone struct {
	ID        string            `json:"id"` // <KEY>-MILE-<n>
	Project   string            `json:"project"`
	Title     Markdown          `json:"title"`
	Position  int               `json:"position"`
	DueOn     string            `json:"due_on"` // YYYY-MM-DD or ""
	CreatedBy string            `json:"created_by"`
	CreatedAt time.Time         `json:"created_at"`
	UpdatedAt time.Time         `json:"updated_at"`
	Progress  MilestoneProgress `json:"progress"`
}

// MilestoneProgress is the derived query WL-REQ-118 makes of a milestone's
// children. Closed and live follow the pinned buckets in the plan's global
// constraints; ComputeMilestoneProgress is the only producer.
type MilestoneProgress struct {
	TasksTotal        int `json:"tasks_total"`
	TasksClosed       int `json:"tasks_closed"`
	DeliverablesTotal int `json:"deliverables_total"`
	DeliverablesLive  int `json:"deliverables_live"`
}

// MilestoneListResponse is GET /api/v1/projects/{id}/milestones.
type MilestoneListResponse struct {
	Milestones []Milestone `json:"milestones"`
}

// MilestoneDetail is GET /api/v1/milestones/{id}: the milestone plus the
// children the progress was derived from.
type MilestoneDetail struct {
	Milestone
	InlineRefs
	Tasks        []Task        `json:"tasks"`
	Deliverables []Deliverable `json:"deliverables"`
	// FieldAccess names the fields the caller may not change (WL-REQ-1890).
	FieldAccess FieldAccess `json:"field_access,omitempty"`
}

// MilestoneDeletion is DELETE /api/v1/milestones/{id}: the milestone that was
// removed and everything the removal let go of. The lists are ids, in id
// order, and they are the only record of the grouping outside the event log —
// the caller has to be able to put it back.
type MilestoneDeletion struct {
	Milestone Milestone `json:"milestone"`
	// Tasks is the tasks the delete detached. Work is never deleted with a
	// milestone: --cascade detaches its tasks, and a delete without it is
	// refused while any remain.
	Tasks []string `json:"tasks"`
	// Deleted is the deliverables that went with the milestone under
	// --cascade. Without it a milestone holding deliverables is refused.
	Deleted []string `json:"deleted"`
	// References is the milestone's own outbound references, dropped with it.
	References []string `json:"references"`
}

// CreateMilestoneInput is POST /api/v1/projects/{id}/milestones. Position 0
// means append after the project's last milestone.
type CreateMilestoneInput struct {
	Title    Markdown `json:"title"`
	Position int      `json:"position,omitempty"`
}

// MilestoneDeleteParams is the query string of DELETE /api/v1/milestones/{id}.
type MilestoneDeleteParams struct {
	// Cascade, when true, deletes the milestone's deliverables and detaches
	// its tasks instead of refusing a delete on a milestone that still holds
	// children.
	Cascade bool `query:"cascade,omitempty"`
}
