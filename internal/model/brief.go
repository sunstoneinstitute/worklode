package model

// BriefBlocker is the slim projection of an open blocker in a Brief: just
// the fields an agent needs to see why a task waits. There is one per
// unsatisfied edge, so a blocker joined by two kinds is listed twice
// (WL-REQ-1901).
type BriefBlocker struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	State string `json:"state"`
	// Kind is the edge's sub-property, specDependsOn, buildDependsOn or
	// deployDependsOn, and Source who wrote it: manual, plan or derived. Both
	// are empty for a task that blocks only through plan ordering (WL-REQ-172).
	Kind   string `json:"kind"`
	Source string `json:"source"`
}

// DependencyStage is the word a view shows for a task dependency's edge type:
// "spec", "build" or "deploy". A stored dependsOn row reads as buildDependsOn
// (WL-REQ-1901). It is "" for every other type.
func DependencyStage(typ string) string {
	switch typ {
	case "specDependsOn":
		return "spec"
	case "buildDependsOn", "dependsOn":
		return "build"
	case "deployDependsOn":
		return "deploy"
	}
	return ""
}

// Brief is the wire form of GET /api/v1/tasks/{id}/brief: the bounded
// start-of-work payload for a task. Lease is null when the task has no
// active lease. OpenBlockers and BlockingPlans are always arrays (never
// null); BlockingPlans names the unfinished plans ordered before this task's
// plan (WL-REQ-172), which is the only thing holding a task whose blocking plan
// is still draft and has minted no task to name. MergeHeldBy is always an array
// too: the unsatisfied deployDependsOn edges, which hold the merge of the task's
// pull request and leave the task claimable (WL-REQ-1901). Parent is
// null for a root task (no omitempty, so the key is always present — see
// TaskHierarchy.Parent for the same convention on task detail). Skills carries the task's
// pinned skills (content inline) plus embedding-matched suggestions, in the
// same shape as POST /api/v1/skills/recommend. Blobs is always an array
// (never null) and carries absolute URLs (WL-REQ-231): an agent fetching a
// brief is not same-origin with the server and has nothing to resolve a
// root-relative reference against.
type Brief struct {
	Task          Task                `json:"task"`
	Body          string              `json:"body"`
	Branch        string              `json:"branch"`
	OpenBlockers  []BriefBlocker      `json:"open_blockers"`
	BlockingPlans []DocRef            `json:"blocking_plans"`
	MergeHeldBy   []BriefBlocker      `json:"merge_held_by"`
	Parent        *TaskParent         `json:"parent"`
	Lease         *Lease              `json:"lease"`
	Skills        SkillRecommendation `json:"skills"`
	Blobs         []TaskBlob          `json:"blobs"`
	// StalePlan is the ref of the plan this task was minted from when that
	// plan is stale (WL-REQ-171), "" otherwise: the task text may predate an
	// amendment to the spec the plan covers.
	StalePlan string `json:"stale_plan,omitempty"`
	// GovernedBy is the task's governing rules: its links plus its project's
	// accepted invariants (WL-REQ-165), as TaskDetail carries them.
	GovernedBy []TaskGovernance `json:"governed_by,omitempty"`
	// Review is set on a `review` task whose reviewed task has an open review.
	Review *BriefReview `json:"review,omitempty"`
	// DefinitionOfDone says in prose what closes the task, one line per done
	// reference, and Deliverables is the same list resolved (WL-REQ-134). When
	// the task declares nothing, DefinitionOfDone is null, Deliverables is [],
	// and the task body is the contract (WL-REQ-131).
	DefinitionOfDone *string            `json:"definition_of_done"`
	Deliverables     []BriefDeliverable `json:"deliverables"`
}

// BriefReview is the review a `review` task is claimed to work (WL-RULE-1320):
// its id and, when the author proposed one, the guide without skims. The guide
// comes from the same store read as GET /api/v1/reviews/{id}/guide
// (WL-RULE-1321).
type BriefReview struct {
	ID    int64        `json:"id"`
	Task  string       `json:"task"`
	Guide *ReviewGuide `json:"guide,omitempty"`
}

// BriefParams is the query string of GET /api/v1/tasks/{id}/brief?skills=.
// Skills is a pointer so the client can send skills=false explicitly (for
// callers that want the task row or the lease and nothing else — it skips
// pin resolution, the inlined bodies, and the embedding round trip); nil (the
// parameter omitted) behaves as true.
type BriefParams struct {
	Skills *bool `query:"skills,omitempty"`
}
