package model

// MergeReportRequest is the body of POST /api/v1/merges. Repo takes any git
// remote URL form; the server normalizes it.
type MergeReportRequest struct {
	Repo  string   `json:"repo"`
	SHA   string   `json:"sha"`
	Tasks []string `json:"tasks"`
}

// LandedMerge names a commit on a repo's default branch that carries a task's
// work. Repo takes any git remote URL form.
type LandedMerge struct {
	Repo string `json:"repo"`
	SHA  string `json:"sha"`
}

// MergeUnmappedRepo is the MergeResult.Result of a close that named a merge in
// a repo its task's project does not map: the task closed, the merge was not
// recorded.
const MergeUnmappedRepo = "unmapped_repo"

// MergeResult is what recording one reported task did.
type MergeResult struct {
	Task   string `json:"task"`
	Result string `json:"result"`
}

// MergeReport is the response body of POST /api/v1/merges.
type MergeReport struct {
	Repo    string        `json:"repo"`
	SHA     string        `json:"sha"`
	Results []MergeResult `json:"results"`
}
