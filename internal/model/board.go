package model

// Board is the `lode board --json` shape: the three reads the SPA project
// page (/projects/{id}) makes, returned together so the CLI and the page
// show one picture of a project. Summary is GET
// /api/v1/projects/{id}/summary, Tasks is GET /api/v1/tasks with the page's
// default state filter (BoardStates) in the server's order, and Crew is GET
// /api/v1/crew, which names the actors the other two mention.
type Board struct {
	Project string         `json:"project"`
	Summary ProjectSummary `json:"summary"`
	Tasks   []Task         `json:"tasks"`
	Crew    []CrewMember   `json:"crew"`
}

// BoardStates are the task states the project page's task list fetches until
// its State filter names others (OPEN_STATES in
// web/app/src/components/TaskList.tsx). `lode board` uses the same set.
var BoardStates = []string{"draft", "ready", "in_progress", "in_review"}
