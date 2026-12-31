package cli

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// --- projects ---------------------------------------------------------

// CreateProject calls POST /api/v1/projects.
func (c *Client) CreateProject(ctx context.Context, in model.CreateProjectInput) (model.Project, []byte, error) {
	return doJSON[model.Project](ctx, c, http.MethodPost, "/api/v1/projects", in, "project")
}

// ListProjects calls GET /api/v1/projects.
func (c *Client) ListProjects(ctx context.Context) (model.ProjectListResponse, []byte, error) {
	return doJSON[model.ProjectListResponse](ctx, c, http.MethodGet, "/api/v1/projects", nil, "project list")
}

// SetProjectFocus calls PATCH /api/v1/projects/{id} with the ordered focus
// list and returns the updated project. focus is always sent non-nil (an
// empty slice clears the focus) since the server rejects a missing/null
// focus with 422.
func (c *Client) SetProjectFocus(ctx context.Context, id string, focus []string) (model.Project, []byte, error) {
	if focus == nil {
		focus = []string{}
	}
	return c.patchProject(ctx, id, model.PatchProjectInput{Focus: &focus})
}

// PinProjectFocus calls PATCH /api/v1/projects/{id} to set (or clear) the
// curated pinned-focus card and returns the updated project. An empty note
// clears the card; pinnedBy is an actor id or a plain display name. The fields
// are always sent, so the server reads note:"" as an explicit clear.
func (c *Client) PinProjectFocus(ctx context.Context, id, note, pinnedBy string) (model.Project, []byte, error) {
	return c.patchProject(ctx, id, model.PatchProjectInput{
		FocusNote:     &note,
		FocusPinnedBy: &pinnedBy,
	})
}

// SetProjectNextDecision calls PATCH /api/v1/projects/{id} to set (or clear)
// the curated next-decision card and returns the updated project. An empty
// title clears the card. The fields are always sent, so the server reads
// title:"" as an explicit clear.
func (c *Client) SetProjectNextDecision(ctx context.Context, id, title, accountable, readiness string) (model.Project, []byte, error) {
	return c.patchProject(ctx, id, model.PatchProjectInput{
		DecisionTitle:       &title,
		DecisionAccountable: &accountable,
		DecisionReadiness:   &readiness,
	})
}

// patchProject PATCHes in to /api/v1/projects/{id} and decodes the updated
// project it returns, shared by the project-mutation client methods.
func (c *Client) patchProject(ctx context.Context, id string, in model.PatchProjectInput) (model.Project, []byte, error) {
	return doJSON[model.Project](ctx, c, http.MethodPatch, "/api/v1/projects/"+url.PathEscape(id), in, "project")
}

// ProjectDetail calls GET /api/v1/projects/{id}. A zero from or to leaves
// that end of the cost window unbounded.
func (c *Client) ProjectDetail(ctx context.Context, id string, from, to time.Time) (model.ProjectDetail, []byte, error) {
	var p model.ProjectDetailParams
	if !from.IsZero() {
		p.From = from.Format(time.DateOnly)
	}
	if !to.IsZero() {
		p.To = to.Format(time.DateOnly)
	}
	return doJSON[model.ProjectDetail](ctx, c, http.MethodGet, withParams("/api/v1/projects/"+url.PathEscape(id), p), nil, "project detail")
}

// ReportProjectSessionUsage calls POST /api/v1/projects/{id}/session-usage:
// report one session's complete usage across the project, every task it
// billed plus the remainder, replaced together (WL-REQ-40).
func (c *Client) ReportProjectSessionUsage(ctx context.Context, projectID string, in model.ProjectSessionUsageInput) error {
	_, err := c.do(ctx, http.MethodPost,
		"/api/v1/projects/"+url.PathEscape(projectID)+"/session-usage", in)
	return err
}

// GetProject returns one project by id, or a *ClientError with Status 404 if
// no such project exists. There is no single-project GET endpoint, so this
// filters the project list.
func (c *Client) GetProject(ctx context.Context, id string) (model.Project, error) {
	resp, _, err := c.ListProjects(ctx)
	if err != nil {
		return model.Project{}, err
	}
	for _, p := range resp.Projects {
		if p.ID == id {
			return p, nil
		}
	}
	return model.Project{}, &ClientError{Status: http.StatusNotFound, Msg: "project not found: " + id}
}

// ResolveRemote calls GET /api/v1/projects/resolve, returning the project the
// given git remote URL maps to. The URL is sent exactly as git reported it —
// the server owns normalization — and a *ClientError with Status 404 means
// the repo is not mapped to any project.
func (c *Client) ResolveRemote(ctx context.Context, remote string) (model.Project, error) {
	p, _, err := doJSON[model.Project](ctx, c, http.MethodGet,
		withParams("/api/v1/projects/resolve", model.ProjectResolveParams{Remote: remote}), nil, "project")
	return p, err
}

// AddRepo calls POST /api/v1/projects/{id}/repos. An empty doneState leaves
// the mapping at the server's default terminal delivery state.
func (c *Client) AddRepo(ctx context.Context, projectID, repo, doneState string) (model.AddRepoResult, []byte, error) {
	return doJSON[model.AddRepoResult](ctx, c, http.MethodPost, "/api/v1/projects/"+url.PathEscape(projectID)+"/repos", model.AddRepoInput{Repo: repo, DoneState: doneState}, "repo add response")
}

// Reconcile calls POST /api/v1/reconcile and returns the run report.
// Admin-only on the server; synchronous.
func (c *Client) Reconcile(ctx context.Context, in model.ReconcileInput) (model.ReconcileResponse, []byte, error) {
	return doJSON[model.ReconcileResponse](ctx, c, http.MethodPost, "/api/v1/reconcile", in, "reconcile")
}

// AddCrewMember calls POST /api/v1/projects/{id}/participants, adding one
// role-labelled Crew member (WL-REQ-123). An empty role means "member";
// the returned member carries every role that actor holds on the project,
// not just the one just added. Deputy marks the member as the project's one
// deputy; it is mutually exclusive with lead.
func (c *Client) AddCrewMember(ctx context.Context, project, actor, role string, lead, deputy bool) (model.CrewMember, []byte, error) {
	return doJSON[model.CrewMember](ctx, c, http.MethodPost,
		"/api/v1/projects/"+url.PathEscape(project)+"/participants",
		model.AddCrewMemberInput{Actor: actor, Role: role, Lead: lead, Deputy: deputy}, "crew member")
}

// ListCrew calls GET /api/v1/projects/{id}/participants: every member of a
// project's Crew (WL-REQ-123), lead-first then by when they were added.
// An empty roster is an empty slice, not nil.
func (c *Client) ListCrew(ctx context.Context, project string) ([]model.CrewMember, []byte, error) {
	resp, raw, err := c.ProjectCrew(ctx, project)
	if err != nil {
		return nil, nil, err
	}
	return resp.Participants, raw, nil
}

// ProjectCrew calls GET /api/v1/projects/{id}/participants and returns the
// whole envelope: the roster and the pending lead handoff, if any.
func (c *Client) ProjectCrew(ctx context.Context, project string) (model.ParticipantListResponse, []byte, error) {
	return doJSON[model.ParticipantListResponse](ctx, c, http.MethodGet,
		"/api/v1/projects/"+url.PathEscape(project)+"/participants", nil, "participant list")
}

// RequestLeadHandoff calls POST /api/v1/projects/{id}/lead-handoff, opening a
// ceremony moving the project's lead to `to` (WL-REQ-1605). Accepting and
// authorizing happen on the web app's Crew page; no client method does them.
func (c *Client) RequestLeadHandoff(ctx context.Context, project, to string) (model.LeadHandoff, []byte, error) {
	return doJSON[model.LeadHandoff](ctx, c, http.MethodPost,
		"/api/v1/projects/"+url.PathEscape(project)+"/lead-handoff",
		model.RequestLeadHandoffInput{To: to}, "lead handoff")
}

// CancelLeadHandoff calls DELETE /api/v1/projects/{id}/lead-handoff, closing
// the pending ceremony without moving the lead. 204, so raw is empty.
func (c *Client) CancelLeadHandoff(ctx context.Context, project string) ([]byte, error) {
	return c.do(ctx, http.MethodDelete,
		"/api/v1/projects/"+url.PathEscape(project)+"/lead-handoff", nil)
}

// ProjectSummary calls GET /api/v1/projects/{id}/summary (WL-REQ-1797).
func (c *Client) ProjectSummary(ctx context.Context, project string) (model.ProjectSummary, []byte, error) {
	return doJSON[model.ProjectSummary](ctx, c, http.MethodGet,
		"/api/v1/projects/"+url.PathEscape(project)+"/summary", nil, "project summary")
}

// RemoveCrewMember calls DELETE /api/v1/projects/{id}/participants/{actor},
// removing every role that actor holds on the project in one act (WL-REQ-1605).
// The server answers 204 with no body, so the returned raw bytes are
// always empty; it is returned anyway to match AddCrewMember/ListCrew's
// shape, letting the caller's --json path print via printRaw the same way.
// A removal refused because the member still owns open work comes back as a
// *ClientError whose message names each item, so the caller can print the
// responsibility list as the server wrote it.
func (c *Client) RemoveCrewMember(ctx context.Context, project, actor string) ([]byte, error) {
	return c.do(ctx, http.MethodDelete,
		"/api/v1/projects/"+url.PathEscape(project)+"/participants/"+url.PathEscape(actor), nil)
}

// InviteToCrew calls POST /api/v1/projects/{id}/invitations, naming somebody
// who joins the Crew once they can sign in (WL-REQ-1605).
func (c *Client) InviteToCrew(ctx context.Context, project string, in model.InviteCrewInput) (model.CrewInvitation, []byte, error) {
	return doJSON[model.CrewInvitation](ctx, c, http.MethodPost,
		"/api/v1/projects/"+url.PathEscape(project)+"/invitations", in, "crew invitation")
}

// LinkCrewInvitation calls POST
// /api/v1/projects/{id}/invitations/{inv}/link: the invited person joins the
// Crew as actor, with the invitation's role.
func (c *Client) LinkCrewInvitation(ctx context.Context, project, invitation, actor string) (model.CrewMember, []byte, error) {
	return doJSON[model.CrewMember](ctx, c, http.MethodPost,
		"/api/v1/projects/"+url.PathEscape(project)+"/invitations/"+url.PathEscape(invitation)+"/link",
		model.LinkInvitationInput{Actor: actor}, "crew member")
}

// WithdrawCrewInvitation calls DELETE
// /api/v1/projects/{id}/invitations/{inv}. 204, so raw is empty.
func (c *Client) WithdrawCrewInvitation(ctx context.Context, project, invitation string) ([]byte, error) {
	return c.do(ctx, http.MethodDelete,
		"/api/v1/projects/"+url.PathEscape(project)+"/invitations/"+url.PathEscape(invitation), nil)
}

// SetRepoDoneState calls PATCH /api/v1/repos/{owner}/{name} (204, no body),
// setting the terminal delivery state for an already-mapped repo.
func (c *Client) SetRepoDoneState(ctx context.Context, repo, doneState string) ([]byte, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" {
		return nil, fmt.Errorf("repo must be owner/name, got %q", repo)
	}
	return c.do(ctx, http.MethodPatch,
		"/api/v1/repos/"+url.PathEscape(owner)+"/"+url.PathEscape(name),
		model.SetRepoDoneStateInput{DoneState: doneState})
}

// RemoveRepo calls DELETE /api/v1/repos/{owner}/{name} (204, no body),
// unmapping a repo from its project. The repo's tasks, documents and
// ingestion history keep the project they were filed under; only future
// ingestion stops resolving through the mapping.
func (c *Client) RemoveRepo(ctx context.Context, repo string) ([]byte, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" {
		return nil, fmt.Errorf("repo must be owner/name, got %q", repo)
	}
	return c.do(ctx, http.MethodDelete,
		"/api/v1/repos/"+url.PathEscape(owner)+"/"+url.PathEscape(name), nil)
}

// ProjectTable prints one row per project: id, key, name, repos. Each repo is
// rendered as "owner/name (done_state)".
func ProjectTable(w io.Writer, projects []model.Project) {
	tw := newTabwriter(w)
	fmt.Fprintln(tw, "ID\tKEY\tNAME\tREPOS")
	for _, p := range projects {
		repos := make([]string, 0, len(p.Repos))
		for _, m := range p.Repos {
			repos = append(repos, fmt.Sprintf("%s (%s)", m.Repo, m.DoneState))
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", p.ID, p.Key, p.Name, strings.Join(repos, ", "))
	}
	tw.Flush()
}

// ProjectDetailRender prints `lode project show`: the project's identity,
// focus, and repos, then one cost block per currency. window is the human
// label for the cost period.
func ProjectDetailRender(w io.Writer, d model.ProjectDetail, window string) {
	fmt.Fprintf(w, "%s%s — %s\n", d.ID, KeySuffix(d.Key), d.Name)
	FocusLine(w, d.Focus)
	if len(d.Repos) > 0 {
		fmt.Fprintln(w, "repos:")
		tw := newTabwriter(w)
		for _, r := range d.Repos {
			fmt.Fprintf(tw, "  %s\tdone: %s\n", r.Repo, r.DoneState)
		}
		tw.Flush()
	}
	CostRender(w, d.Cost, window)
}

// FocusLine writes the "focus: a, b" (or "focus: (none)") line for a project's
// ranking focus.
func FocusLine(w io.Writer, focus []string) {
	if len(focus) == 0 {
		fmt.Fprintln(w, "focus: (none)")
		return
	}
	fmt.Fprintf(w, "focus: %s\n", strings.Join(focus, ", "))
}

// ReconcileRender prints `lode task reconcile`: the run id, what the replay pass
// repaired (or would repair, on a dry run), and what the poll pass did.
func ReconcileRender(w io.Writer, resp model.ReconcileResponse) {
	verb := "repaired"
	if resp.DryRun {
		verb = "would repair"
	}
	fmt.Fprintf(w, "run %s\n", resp.RunID)
	if resp.Replay != nil {
		fmt.Fprintf(w, "replay: %s %d of %d candidate event(s), %d still unmapped\n",
			verb, resp.Replay.Replayed, resp.Replay.Candidates, resp.Replay.StillUnmapped)
		for _, e := range resp.Replay.Errors {
			fmt.Fprintf(w, "  error: %s\n", e)
		}
		if n := resp.Replay.ErrorsOmitted; n > 0 {
			fmt.Fprintf(w, "  ... and %d more error(s), not reported\n", n)
		}
		if resp.Replay.Truncated {
			fmt.Fprintf(w, "  batch full: more candidates remain, run again\n")
		}
	}
	switch {
	case resp.PollSkipped != "":
		fmt.Fprintf(w, "poll: skipped (%s)\n", resp.PollSkipped)
	case resp.PollError != "":
		// Replay's report above still stands; only engine 2 failed.
		fmt.Fprintf(w, "poll: failed (%s)\n", resp.PollError)
	case resp.Poll != nil:
		// "observed" rather than verb: a candidate line lists the facts the
		// run found on GitHub for that task, not the subset that was new.
		fmt.Fprintf(w, "poll: %s %d candidate task(s)\n", pollVerb(resp.Poll.DryRun), resp.Poll.Candidates)
		for _, rep := range resp.Poll.Repaired {
			fmt.Fprintf(w, "  %s (%s, was %s): %d PR(s), %d landed commit(s)\n",
				rep.TaskID, rep.Repo, rep.State, len(rep.PRsUpdated), len(rep.CommitsLanded))
		}
		for _, e := range resp.Poll.Errors {
			fmt.Fprintf(w, "  error: %s\n", e)
		}
	}
}

// pollVerb keeps the poll line's dry-run marker on the poll's own DryRun,
// not the response's: they agree today, and a reader must not have to know
// that to trust the line.
func pollVerb(dryRun bool) string {
	if dryRun {
		return "examined (dry run)"
	}
	return "examined"
}

// CrewRender renders a project's whole Crew: the roster with a pending lead
// handoff, then the people invited who have not joined yet.
func CrewRender(w io.Writer, crew model.ParticipantListResponse) {
	CrewTable(w, crew.Participants, crew.LeadHandoff)
	open := slices.DeleteFunc(slices.Clone(crew.Invitations), func(i model.CrewInvitation) bool { return i.LinkedActor != "" })
	if len(open) == 0 {
		return
	}
	fmt.Fprintln(w)
	tw := newTabwriter(w)
	fmt.Fprintln(tw, "INVITED\tNAME\tROLE\tEMAIL\tSINCE")
	for _, i := range open {
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\n", i.ID, i.DisplayName, i.Role, i.Email, LocalTime(i.InvitedAt))
	}
	tw.Flush()
}

// CrewTable renders a project's Crew roster: name, roles comma-joined, a
// "lead" marker on the row of the project's one lead, if any, and a line for
// a pending lead handoff.
func CrewTable(w io.Writer, members []model.CrewMember, handoff *model.LeadHandoff) {
	tw := newTabwriter(w)
	fmt.Fprintln(tw, "ACTOR\tNAME\tROLES\tLEAD")
	for _, m := range members {
		lead := ""
		if m.Lead {
			lead = "lead"
		}
		// display_name is nullable; the web page falls back to the actor id
		// (web/app/src/pages/ProjectCrew.tsx), so the CLI table matches it rather than
		// printing a blank NAME cell.
		name := m.DisplayName
		if name == "" {
			name = m.Actor
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", m.Actor, name, strings.Join(m.Roles, ", "), lead)
	}
	tw.Flush()
	if handoff != nil {
		fmt.Fprintf(w, "\nlead handoff pending: %s -> %s (requested %s)%s\n",
			handoff.From, handoff.To, LocalTime(handoff.RequestedAt), handoffProgress(handoff))
	}
}

// handoffProgress names the steps of a pending ceremony already recorded.
func handoffProgress(h *model.LeadHandoff) string {
	var done []string
	if h.OutgoingAcceptedAt != nil {
		done = append(done, h.From+" accepted")
	}
	if h.IncomingAcceptedAt != nil {
		done = append(done, h.To+" accepted")
	}
	if h.EditorAuthorizedBy != "" {
		done = append(done, "editor "+h.EditorAuthorizedBy+" authorized")
	}
	if h.ScienceAuthorizedBy != "" {
		done = append(done, "science lead "+h.ScienceAuthorizedBy+" authorized")
	}
	if len(done) == 0 {
		return ""
	}
	return "; " + strings.Join(done, ", ")
}

// LeadHandoffRequested confirms a lead-handoff request: both leads, and where
// acceptance happens.
func LeadHandoffRequested(w io.Writer, h model.LeadHandoff) {
	fmt.Fprintf(w, "requested lead handoff on project %s: %s -> %s (%s)\n",
		h.Project, h.From, h.To, LocalTime(h.RequestedAt))
	fmt.Fprintf(w, "they accept on the project's Crew page in the web app: the lead moves once %s and %s both accept\n", h.From, h.To)
}
