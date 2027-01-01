// router.go registers the server's routes against one declarative table of
// permissions. The table is the point: a route's guard is stated next to its
// pattern, in one screenful anyone can review, instead of being inferable
// only from how deeply its handler is wrapped.
//
// Two boot-time checks make the table binding rather than advisory, which is
// what turns "we have middleware" into "nothing is unguarded":
//
//   - Registering a pattern the table does not name panics. A new endpoint
//     cannot ship without someone deciding what may reach it — including
//     deciding it is public, which is spelled out with a written reason.
//   - A table entry no route uses fails NewServer. Dead policy is how a table
//     drifts into fiction: an entry nobody enforces reads like a guard.
//
// Neither check can be satisfied by accident, and every existing test that
// boots a server exercises both.
package api

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
)

// routeGuard is one row of the table: the permission a route requires, plus,
// for public routes only, why it carries no worklode identity. The reason is
// mandatory for permPublic (checked by newRouter) because "this endpoint
// needs no authentication" is a claim that should have to be defended in the
// place someone reads it.
type routeGuard struct {
	perm   Permission
	public string
	// taskScope is what a task-scoped token (WL-REQ-48, WL-306) may do with
	// this route: nothing (the zero value — default deny), call it when the
	// path's {id} is the bound task (taskScopeBound), or call it freely
	// (taskScopeAny, for the worker surface that carries no task id).
	taskScope taskScope
	// session refuses a bearer token and the open subject: only a live web
	// session reaches the route (WL-REQ-1771).
	session bool
}

type taskScope int

const (
	taskScopeNone taskScope = iota
	taskScopeBound
	taskScopeAny
)

// guarded is the ordinary case: a route requiring perm.
func guarded(perm Permission) routeGuard { return routeGuard{perm: perm} }

// guardedBound is guarded plus the task-token grant: a task-scoped token may
// call this route when the path's {id} is its bound task.
func guardedBound(perm Permission) routeGuard {
	return routeGuard{perm: perm, taskScope: taskScopeBound}
}

// guardedAny is guarded plus the unbound task-token grant: the worker
// surface a task-scoped token needs that carries no task id in the path —
// reads, follow-up filing, document authoring.
func guardedAny(perm Permission) routeGuard {
	return routeGuard{perm: perm, taskScope: taskScopeAny}
}

// sessionOnly is guarded plus the session-only flag (WL-REQ-1771): the route
// refuses a bearer token and the open-deployment subject, accepting only a
// live web session. It is for acts that are one person's consent, such as
// accepting a lead handoff. The field also picks the OpenAPI security scheme.
func sessionOnly(perm Permission) routeGuard {
	return routeGuard{perm: perm, session: true}
}

// open marks a route as deliberately unauthenticated, with the reason it can
// be. Note this is about the *worklode* identity: the webhook routes below
// authenticate every request by HMAC signature, they just do not carry an
// actor.
func open(why string) routeGuard { return routeGuard{perm: permPublic, public: why} }

// routeGuards names the guard for every route the server serves, keyed by the
// exact ServeMux pattern (method included — GET and POST on one path are
// different capabilities and get different rows).
//
// The /metrics and /healthz routes are absent by construction: they are
// served on the separate admin listener, which is never routed through the
// public ingress and has no authentication middleware at all.
var routeGuards = map[string]routeGuard{
	// --- web UI (WL-SPEC-82) ---------------------------------------------------
	// The SPA shell (WL-REQ-1303): registerSPA registers each spaRoutes path.
	"GET /{$}":                                   guarded(permWebRead),
	"GET /inbox":                                 guarded(permWebRead),
	"GET /ideas":                                 guarded(permWebRead),
	"GET /ideas/new":                             guarded(permWebRead),
	"GET /ideas/{ideaId}/edit":                   guarded(permWebRead),
	"GET /ideas/{ideaId}/intake":                 guarded(permWebRead),
	"GET /reviews":                               guarded(permWebRead),
	"GET /approvals/{approvalId}":                guarded(permWebRead),
	"GET /intake":                                guarded(permWebRead),
	"GET /projects":                              guarded(permWebRead),
	"GET /projects/{projectId}/tasks":            guarded(permWebRead),
	"GET /tasks":                                 guarded(permWebRead),
	"GET /projects/{projectId}/activity":         guarded(permWebRead),
	"GET /projects/{projectId}/crew":             guarded(permWebRead),
	"GET /projects/{projectId}/documents":        guarded(permWebRead),
	"GET /projects/{projectId}":                  guarded(permWebRead),
	"GET /projects/{projectId}/deleted":          guarded(permWebRead),
	"GET /projects/{projectId}/decisions":        guarded(permWebRead),
	"GET /projects/{projectId}/reviews":          guarded(permWebRead),
	"GET /projects/{projectId}/deliverables":     guarded(permWebRead),
	"GET /projects/{projectId}/deliverables/new": guarded(permWebWrite),
	"GET /projects/{projectId}/milestones":       guarded(permWebRead),
	// The rule body editor; the document and task one is served through
	// "GET /projects/{proj}/{kind}/{n}/{ver}" (spaViaCanonical).
	"GET /projects/{projectId}/rule/{n}/edit":      guarded(permWebRead),
	"GET /projects/{projectId}/reviews/{reviewId}": guarded(permWebRead),
	"GET /projects/{projectId}/progress":           guarded(permWebRead),
	// The task and plan pages' Publish button: `lode task publish` (draft ->
	// ready), permTaskWrite like PATCH /api/v1/tasks/{id}.
	"POST /api/v1/projects/{id}/tasks/publish": sessionOnly(permTaskWrite),
	"GET /deliveries":                          guarded(permWebRead),
	"GET /knowledge":                           guarded(permWebRead),
	"GET /projects/{id}/{section}":             guarded(permWebRead),
	"GET /tasks/{id}":                          guarded(permWebRead),
	"GET /docs":                                guarded(permWebRead),
	"GET /docs/{id}":                           guarded(permWebRead),
	// Shaped /docs/versions/{id}/{n} rather than /docs/{id}/versions/{n}: the
	// latter is ambiguous with "GET /docs/ref/{ref...}" below when {id}
	// matches the literal "ref" — net/http's ServeMux refuses to register two
	// patterns neither of which is more specific for every path they share,
	// and here it isn't. The JSON API's sibling route below keeps the
	// straightforward /api/v1/docs/{id}/versions/{n} order because there is
	// no /api/v1/docs/ref/{ref...} pattern to collide with.
	"GET /docs/versions/{id}/{n}": guarded(permWebRead),
	"GET /docs/ref/{ref...}":      guarded(permWebRead),
	// The rule page and its canonical URL scheme (S20). The literal
	// "rule" segment in the first pattern wins over the {kind} wildcard in
	// the second for any path both could match (net/http's ServeMux ranks a
	// literal segment over a wildcard at the same depth), so a rule's own
	// page is never shadowed by the task and document pages.
	"GET /projects/{proj}/rule/{n}":         guarded(permWebRead),
	"GET /projects/{proj}/rule/{n}/{ver}":   guarded(permWebRead),
	"GET /projects/{proj}/term/{slug}":      guarded(permWebRead),
	"GET /projects/{proj}/{kind}/{n}":       guarded(permWebRead),
	"GET /projects/{proj}/{kind}/{n}/{ver}": guarded(permWebRead),
	"GET /rules/{ref}":                      guarded(permWebRead),
	// The bare-reference shortcut (WL-721): /{ref} 302s to the task or the
	// document. An ordinary web read, and less specific than every literal
	// route above, so it only answers what nothing else claims.
	"GET /{ref}": guarded(permWebRead),
	"GET /drift": guarded(permWebRead),

	// --- unauthenticated by design ------------------------------------------
	"GET /static/":                open("the SPA's content-hashed build output; no project data"),
	"GET /auth/login":             open("starts the login flow"),
	"GET /auth/callback":          open("finishes the login flow"),
	"POST /hooks/github":          open("authenticated by HMAC signature, not by an actor"),
	"POST /hooks/flux":            open("authenticated by HMAC signature, not by an actor"),
	"POST /hooks/catalog":         open("authenticated by HMAC signature, not by an actor"),
	"POST /hooks/ci":              open("authenticated by HMAC signature, not by an actor"),
	"POST /hooks/pipeline":        open("authenticated by HMAC signature, not by an actor"),
	"POST /hooks/cms":             open("authenticated by HMAC signature, not by an actor"),
	"GET /auth/oidc/config":       open("issuer discovery the CLI needs before it can log in"),
	"POST /auth/oidc/token":       open("exchanges a verified Keycloak ID token for a wl_ token"),
	"GET /.well-known/lode-login": open("login-endpoint discovery, by definition pre-login"),
	"GET /auth/cli/login":         open("starts the server-mediated CLI login flow"),
	"POST /auth/cli/token":        open("redeems a one-time CLI login code"),
	"GET /api/v1/openapi.json":    open("the API's own description; carries no project data"),

	// --- MCP (WL-SPEC-88) ------------------------------------------------------
	// Streamable HTTP is POST. GET has a row so it reaches the stateless
	// handler's 405 rather than GET /{ref}; a bare "/mcp"
	// pattern conflicts with that route. permProjectRead is held by every
	// authenticated actor; each tool's own API call is guarded by its
	// route's row (WL-RULE-1823).
	"POST /mcp": guarded(permProjectRead),
	"GET /mcp":  guarded(permProjectRead),

	// OAuth discovery for MCP clients (WL-REQ-1834).
	"GET /.well-known/oauth-protected-resource":     open("RFC 9728 discovery, by definition pre-login"),
	"GET /.well-known/oauth-protected-resource/mcp": open("RFC 9728 discovery, by definition pre-login"),
	"GET /.well-known/oauth-authorization-server":   open("RFC 8414 discovery, by definition pre-login"),
	"GET /oauth/authorize":                          open("starts an MCP client's OAuth login, by definition pre-login"),
	// The handler checks the browser session and the consent cookie itself
	// (WL-REQ-1838): it answers with a redirect to the client, not a page.
	"POST /oauth/consent": open("an MCP consent post; the handler requires the browser session"),
	// A cross-site form post by OAuth clients; the code and PKCE verifier authenticate it.
	"POST /oauth/token": open("an MCP client redeeming a single-use authorization code with its PKCE verifier"),

	// --- tasks ---------------------------------------------------------------
	"POST /api/v1/tasks":                     guardedAny(permTaskWrite),
	"GET /api/v1/tasks":                      guardedAny(permTaskRead),
	"GET /api/v1/tasks/{id}":                 guardedBound(permTaskRead),
	"GET /api/v1/tasks/{id}/page":            guardedBound(permTaskRead),
	"GET /api/v1/tasks/{id}/brief":           guardedBound(permTaskRead),
	"GET /api/v1/blockers":                   guarded(permTaskRead),
	"GET /api/v1/tasks/{id}/blockers":        guardedBound(permTaskRead),
	"GET /api/v1/tasks/{id}/cost":            guardedBound(permTaskRead),
	"GET /api/v1/tasks/{id}/timeline":        guardedBound(permTaskRead),
	"GET /api/v1/tasks/{id}/activity":        guardedBound(permTaskRead),
	"GET /api/v1/tasks/{id}/activity/events": guardedBound(permTaskRead),
	// A task's blob references (WL-REQ-228). Listing is a task read; both
	// halves of the reference graph are task writes.
	"GET /api/v1/tasks/{id}/blobs":           guardedBound(permTaskRead),
	"POST /api/v1/tasks/{id}/blobs":          guardedBound(permTaskWrite),
	"DELETE /api/v1/tasks/{id}/blobs/{hash}": guardedBound(permTaskWrite),
	"PATCH /api/v1/tasks/{id}":               guardedBound(permTaskWrite),
	"PUT /api/v1/tasks/{id}/skills":          guardedBound(permTaskWrite),
	"POST /api/v1/tasks/{id}/reviewers":      guardedBound(permTaskWrite),
	"GET /api/v1/tasks/{id}/checklist":       guardedBound(permTaskRead),
	"POST /api/v1/tasks/{id}/checklist":      guardedBound(permTaskWrite),
	"POST /api/v1/tasks/{id}/edges":          guardedBound(permTaskWrite),
	"DELETE /api/v1/tasks/{id}/edges":        guardedBound(permTaskWrite),
	"POST /api/v1/tasks/{id}/governed-by":    guardedBound(permTaskWrite),
	"DELETE /api/v1/tasks/{id}/governed-by":  guardedBound(permTaskWrite),
	"POST /api/v1/tasks/{id}/decompose":      guardedBound(permTaskWrite),
	"POST /api/v1/tasks/{id}/state":          guardedBound(permTaskWrite),
	"POST /api/v1/tasks/{id}/abandon":        guardedBound(permTaskWrite),
	"POST /api/v1/tasks/{id}/complete":       guardedBound(permTaskWrite),
	// The escalation ladder (WL-REQ-171). A task write like release and block,
	// which is what it is made of: the executor gives the task back and files
	// the design work that has to land first.
	"POST /api/v1/tasks/{id}/escalate": guardedBound(permTaskWrite),
	// The ladder's non-escalating rungs (WL-RULE-179): a gap logged without
	// stopping, and the fixer's start/finish. Task writes like escalate, but
	// event-only — no lease, no edge, no task state.
	"POST /api/v1/tasks/{id}/gap":    guardedBound(permTaskWrite),
	"POST /api/v1/tasks/{id}/fix":    guardedBound(permTaskWrite),
	"POST /api/v1/tasks/{id}/reopen": guarded(permTaskWrite),
	// Delete and undelete are task writes like the rest (WL-REQ-117). Deliberately
	// not admin-only: a per-role delete permission would be the first of an
	// RBAC model this repo does not have (WL-REQ-53). What stops a careless
	// delete on a prod instance is the justification WL-REQ-117 demands, not a
	// narrower role.
	"DELETE /api/v1/tasks/{id}":                 guarded(permTaskWrite),
	"POST /api/v1/tasks/{id}/undelete":          guarded(permTaskWrite),
	"POST /api/v1/tasks/claim-next":             guarded(permTaskClaim),
	"POST /api/v1/work/replan":                  guarded(permTaskClaim),
	"POST /api/v1/tasks/{id}/claim":             guardedBound(permTaskClaim),
	"POST /api/v1/tasks/{id}/renew":             guardedBound(permTaskClaim),
	"POST /api/v1/tasks/{id}/release":           guardedBound(permTaskClaim),
	"POST /api/v1/tasks/{id}/start":             guardedBound(permTaskClaim),
	"POST /api/v1/tasks/{id}/stop":              guardedBound(permTaskClaim),
	"POST /api/v1/tasks/{id}/lease/worktree":    guardedBound(permTaskClaim),
	"POST /api/v1/tasks/{id}/agent-session":     guardedBound(permTaskClaim),
	"POST /api/v1/tasks/{id}/agent-session/end": guardedBound(permTaskClaim),
	// Both are actor writes, not task-scoped surfaces: guarded blocks a
	// task-scoped token so claim can't drain instructions leased to a
	// different task the same actor also holds (0016 multi-lease).
	"POST /api/v1/tasks/{id}/instructions": guarded(permTaskWrite),

	// Reading the decision rows of a task (WL-REQ-176): the same permission
	// and the same task-token grant as GET /api/v1/tasks/{id}, which already
	// carries these rows in its detail.
	"GET /api/v1/tasks/{id}/decisions":       guardedBound(permTaskRead),
	"GET /api/v1/tasks/{id}/decisions/{key}": guardedBound(permTaskRead),

	// Posing and rewording a decision row (WL-REQ-176). Not guardedBound: a
	// PATCH may re-parent the row to another task, which a task-scoped
	// token has no business reaching.
	"POST /api/v1/tasks/{id}/decisions":        guarded(permTaskWrite),
	"PATCH /api/v1/tasks/{id}/decisions/{key}": guarded(permTaskWrite),

	// Recording an answer, which on a decision-kind task also closes it: a
	// task transition, guarded like /done and /start.
	"POST /api/v1/tasks/{id}/decisions/{key}/decide": guarded(permTaskWrite),

	"POST /api/v1/instructions/claim":  guarded(permTaskClaim),
	"POST /api/v1/tasks/{id}/assign":   guarded(permTaskAssign),
	"POST /api/v1/tasks/{id}/unassign": guarded(permTaskAssign),

	// --- documents (WL-REQ-164, WL-REQ-167, WL-REQ-170) --------------------------------------
	// Reading and writing the corpus is its own capability (see permDocRead in
	// authz.go). The accept routes are permDocWrite like the rest: whether a
	// given actor may accept a given document is the owner gate of WL-REQ-170,
	// a per-document fact the store checks, not a role. Owner transfer
	// (WL-REQ-1658) is the same shape: guarded rather than guardedAny, matching
	// accept and revision/accept, since it is another deliberate act on the
	// document's identity rather than routine authoring.
	"POST /api/v1/docs":        guardedAny(permDocWrite),
	"GET /api/v1/docs":         guardedAny(permDocRead),
	"GET /api/v1/docs/resolve": guardedAny(permDocRead),
	"GET /api/v1/docs/lint":    guardedAny(permDocRead),
	// A corpus-wide edge repair, admin-only like the importer's PUT edges.
	"POST /api/v1/docs/covers/resolve":   guarded(permDocImport),
	"GET /api/v1/docs/sections":          guardedAny(permDocRead),
	"GET /api/v1/docs/page":              guardedAny(permDocRead),
	"GET /api/v1/docs/page/version":      guardedAny(permDocRead),
	"GET /api/v1/docs/{id}":              guardedAny(permDocRead),
	"GET /api/v1/docs/{id}/versions":     guardedAny(permDocRead),
	"GET /api/v1/docs/{id}/progress":     guardedAny(permDocRead),
	"GET /api/v1/docs/{id}/referrers":    guardedAny(permDocRead),
	"GET /api/v1/docs/{id}/versions/{n}": guardedAny(permDocRead),
	"GET /api/v1/rules":                  guardedAny(permDocRead),
	"GET /api/v1/rules/{id}":             guardedAny(permDocRead),
	"POST /api/v1/rules":                 guardedAny(permDocWrite),
	// Accepting is the rule owner's act, gated in the store like a
	// document accept, and not open to a task-scoped token.
	"POST /api/v1/rules/{id}/accept":      guarded(permDocWrite),
	"PUT /api/v1/rules/{id}":              guardedAny(permDocWrite),
	"PATCH /api/v1/rules/{id}":            guardedAny(permDocWrite),
	"GET /api/v1/rules/{id}/closure":      guardedAny(permDocRead),
	"GET /api/v1/rules/{id}/referrers":    guardedAny(permDocRead),
	"GET /api/v1/rules/{id}/versions":     guardedAny(permDocRead),
	"GET /api/v1/rules/{id}/versions/{n}": guardedAny(permDocRead),
	"POST /api/v1/rules/{id}/edges":       guardedAny(permDocWrite),
	"DELETE /api/v1/rules/{id}/edges":     guardedAny(permDocWrite),
	// The refactor primitive (S24): same guard as the rule edge write above.
	"POST /api/v1/projects/{id}/rules/supersede": guardedAny(permDocWrite),
	// Normalizing and re-extracting inline references writes docs, tasks and
	// rules in bulk: the permission `lode doc edit` needs (WL-REQ-1860).
	"POST /api/v1/projects/{id}/refs/derive": guardedAny(permDocWrite),
	"GET /api/v1/projects/{id}/refs/stats":   guardedAny(permDocRead),
	// Renaming a ref spans projects, so it is not project-scoped (WL-REQ-1945).
	"POST /api/v1/refs/rename":               guarded(permRefRename),
	"GET /api/v1/projects/{id}/terms":        guardedAny(permDocRead),
	"GET /api/v1/projects/{id}/terms/{slug}": guardedAny(permDocRead),
	// The body editor's lock (WL-REQ-1868): permDocWrite here, and the
	// handler also checks permTaskWrite for a task. guarded, not guardedAny:
	// agents take no lock.
	"GET /api/v1/locks/{kind}/{id}":         guarded(permDocWrite),
	"POST /api/v1/locks/{kind}/{id}":        guarded(permDocWrite),
	"PUT /api/v1/locks/{kind}/{id}":         guarded(permDocWrite),
	"DELETE /api/v1/locks/{kind}/{id}":      guarded(permDocWrite),
	"POST /api/v1/locks/{kind}/{id}/unlock": guarded(permDocWrite),
	"PUT /api/v1/docs/{id}/body":            guardedAny(permDocWrite),
	"POST /api/v1/docs/{id}/patch":          guardedAny(permDocWrite),
	"PUT /api/v1/docs/{id}/edges":           guarded(permDocImport),
	"POST /api/v1/docs/{id}/edges":          guardedAny(permDocWrite),
	"DELETE /api/v1/docs/{id}/edges":        guardedAny(permDocWrite),
	"POST /api/v1/docs/{id}/rules":          guardedAny(permDocWrite),
	"DELETE /api/v1/docs/{id}/rules/{rule}": guardedAny(permDocWrite),
	"POST /api/v1/docs/{id}/rules/accept":   guarded(permDocWrite),
	"PATCH /api/v1/docs/{id}":               guardedAny(permDocWrite),
	"POST /api/v1/docs/{id}/submit":         guardedAny(permDocWrite),
	"POST /api/v1/docs/{id}/accept":         guarded(permDocWrite),
	"POST /api/v1/docs/{id}/revise":         guardedAny(permDocWrite),
	"POST /api/v1/docs/{id}/withdraw":       guardedAny(permDocWrite),
	"POST /api/v1/docs/{id}/owner":          guarded(permDocWrite),
	"POST /api/v1/docs/{id}/notes":          guardedAny(permDocWrite),
	"GET /api/v1/docs/{id}/notes":           guardedAny(permDocRead),
	// --- reviews of documents and rules (WL-REQ-1323) ------------------------
	// Reads take doc.read and writes doc.write, as the doc and rule routes do.
	// A review of a task's change also needs task.read or task.write, which the
	// handler decides once it knows the subject (allowTaskSubject).
	"POST /api/v1/reviews":                             guardedAny(permDocWrite),
	"GET /api/v1/reviews":                              guardedAny(permDocRead),
	"GET /api/v1/reviews/{id}":                         guardedAny(permDocRead),
	"POST /api/v1/reviews/{id}/threads":                guardedAny(permDocWrite),
	"POST /api/v1/reviews/{id}/threads/{tid}/messages": guardedAny(permDocWrite),
	"POST /api/v1/reviews/{id}/threads/{tid}/resolve":  guardedAny(permDocWrite),
	"GET /api/v1/docs/{id}/threads":                    guardedAny(permDocRead),
	"GET /api/v1/rules/{id}/threads":                   guardedAny(permDocRead),
	"POST /api/v1/docs/{id}/threads":                   guardedAny(permDocWrite),
	"POST /api/v1/threads/{tid}/messages":              guardedAny(permDocWrite),
	"POST /api/v1/threads/{tid}/resolve":               guardedAny(permDocWrite),
	"POST /api/v1/reviews/{id}/rounds":                 guardedAny(permDocWrite),
	"GET /api/v1/reviews/{id}/rounds/{n}":              guardedAny(permDocRead),
	"GET /api/v1/reviews/{id}/events":                  guardedAny(permDocRead),
	"PUT /api/v1/reviews/{id}/guide":                   guardedAny(permDocWrite),
	"GET /api/v1/reviews/{id}/guide":                   guardedAny(permDocRead),
	"GET /api/v1/reviews/{id}/diff":                    guardedAny(permDocRead),
	"GET /api/v1/reviews/{id}/blob":                    guardedAny(permDocRead),
	// Setting the reviewer set (WL-REQ-170, WL-359) is the same shape as owner
	// transfer: guarded rather than guardedAny, since it too is a deliberate
	// act on the document's identity, gated in the store on the same
	// owner-or-admin authority TransferDocOwner checks.
	"POST /api/v1/docs/{id}/reviewers": guarded(permDocWrite),
	// Asking for review is authoring, not deciding: same permission as
	// submit, and reachable by the task-scoped token an agent writes a
	// document under.
	"POST /api/v1/docs/{id}/request-approval": guardedAny(permDocWrite),
	"PUT /api/v1/docs/{id}/revision":          guardedAny(permDocWrite),
	"DELETE /api/v1/docs/{id}/revision":       guardedAny(permDocWrite),
	"POST /api/v1/docs/{id}/revision/accept":  guarded(permDocWrite),
	// The document half of WL-REQ-117; see the task entries above.
	"DELETE /api/v1/docs/{id}":        guarded(permDocWrite),
	"POST /api/v1/docs/{id}/undelete": guarded(permDocWrite),

	// --- approvals (WL-REQ-124) --------------------------------------------
	// Reading the queue and filing an ad-hoc requirement (WL-REQ-1607), and
	// deciding (WL-REQ-1608). guarded, not guardedAny: a task-scoped token
	// cannot decide.
	"GET /api/v1/approvals":              guarded(permApprovalRead),
	"POST /api/v1/approvals":             guarded(permApprovalRequire),
	"GET /api/v1/approvals/{id}":         guarded(permApprovalRead),
	"POST /api/v1/approvals/{id}/decide": guarded(permApprovalDecide),
	"POST /api/v1/approvals/{id}/note":   sessionOnly(permApprovalNote),
	// Taking back what the route above files. Whose it is to take back is
	// store.CheckWithdrawal's.
	"POST /api/v1/approvals/{id}/withdraw": guarded(permApprovalRequire),

	// --- skills --------------------------------------------------------------
	"GET /api/v1/skills":                       guardedAny(permSkillRead),
	"GET /api/v1/skills/{name}":                guardedAny(permSkillRead),
	"GET /api/v1/skills/{name}/archive/{hash}": guardedAny(permSkillRead),
	"POST /api/v1/skills/recommend":            guardedAny(permSkillRead),
	"POST /api/v1/skills/sync":                 guarded(permSkillAdmin),

	// --- search ----------------------------------------------------------------
	// guardedAny, not guarded: search is worker surface carrying no task id,
	// like the skills reads above.
	"GET /api/v1/search": guardedAny(permSearchRead),

	// The jump box's completions (WL-REQ-1246). Not sessionOnly, which would
	// refuse the open subject and break the box on an open instance.
	"GET /api/v1/jump": guarded(permWebRead),

	// --- prober (WL-RULE-121) -----------------------------------------------------
	"GET /api/v1/probe-targets":     guarded(permArtifactProbe),
	"POST /api/v1/artifact-reports": guarded(permArtifactProbe),

	// --- blobs (WL-SPEC-78) -----------------------------------------------------
	// The upload is an ordinary API route. The read is an asset route: it is
	// registered with r.asset, which takes either a bearer token or a web
	// session, since a task page's <img> and an agent's fetch both land here
	// (see eitherGuard in authz.go).
	"POST /api/v1/blobs":    guardedAny(permBlobWrite),
	"GET /blob/{hash}":      guardedAny(permBlobRead),
	"POST /api/v1/blobs/gc": guarded(permBlobAdmin),

	// --- secrets (WL-SPEC-74) ---------------------------------------------------
	// Metadata only — names, purposes and op:// references, never values —
	// but vault and item names describe the org's secret topology, so the
	// route is authenticated like any other.
	"GET /api/v1/secrets/catalog": guardedAny(permSecretRead),
	// permTaskClaim, not permSecretRead: reporting which names were
	// materialized is a step of the claim ceremony, performed by the actor
	// taking the lease, and it writes to the task's audit trail. It belongs
	// with claim/renew/release/start/stop; permission to read the catalog
	// should not imply permission to write task history.
	"POST /api/v1/tasks/{id}/secrets-materialized": guardedBound(permTaskClaim),

	// --- delivery ------------------------------------------------------------
	// Reporting a merge advances tasks, so it needs the same permission the
	// state/abandon endpoints do. The webhook reporter carries no actor and is
	// authenticated by HMAC instead; this one is a person's CLI token.
	"POST /api/v1/merges": guardedAny(permTaskWrite),

	// --- projects, actors, tokens -------------------------------------------
	"GET /api/v1/crew":                   guarded(permProjectRead),
	"GET /api/v1/projects":               guardedAny(permProjectRead),
	"GET /api/v1/projects/resolve":       guardedAny(permProjectRead),
	"GET /api/v1/repos/branch-rules":     guardedAny(permProjectRead),
	"GET /api/v1/projects/{id}":          guardedAny(permProjectRead),
	"GET /api/v1/projects/{id}/cockpit":  guarded(permProjectRead),
	"GET /api/v1/projects/{id}/rally":    guarded(permProjectRead),
	"GET /api/v1/projects/{id}/progress": guardedAny(permProjectRead),
	// The Progress page's live refresh (WL-REQ-1787) and stream
	// (WL-REQ-1339). permWebRead and not permEventStream: a frame carries
	// nothing the page's own reader could not already see (WL-REQ-1786).
	"GET /api/v1/projects/{id}/progress/spec/{doc}": guarded(permWebRead),
	"GET /api/v1/projects/{id}/progress/summary":    guarded(permWebRead),
	"GET /api/v1/projects/{id}/progress/events":     guarded(permWebRead),
	// The Progress page's writes (WL-REQ-1783), a browser session's alone:
	// the actor is the session's and no token stands in for one
	// (WL-REQ-1338 rules 6 and 9). Each carries the permission of what it
	// writes. Who may accept a document is the store's owner gate (rule 5).
	"POST /api/v1/projects/{id}/progress/accept":        sessionOnly(permDocWrite),
	"POST /api/v1/projects/{id}/progress/plan":          sessionOnly(permTaskWrite),
	"POST /api/v1/projects/{id}/progress/rally/add":     sessionOnly(permTaskWrite),
	"POST /api/v1/projects/{id}/progress/rally/confirm": sessionOnly(permTaskWrite),
	"POST /api/v1/projects/{id}/progress/rally/discard": sessionOnly(permTaskWrite),
	"POST /api/v1/projects/{id}/progress/merge":         sessionOnly(permTaskWrite),
	"GET /api/v1/projects/{id}/graph":                   guardedAny(permProjectRead),
	"GET /api/v1/projects/{id}/rules/lint":              guardedAny(permDocRead),
	"GET /api/v1/projects/{id}/docs/sync":               guardedAny(permDocRead),
	// Whose project it is to lead is the store's check (requireLead).
	"POST /api/v1/projects/{id}/docs/sync": guarded(permDocWrite),
	// Which events a caller sees is decided per event (WL-RULE-1918).
	"GET /api/v1/projects/{id}/activity":      guarded(permProjectRead),
	"GET /api/v1/projects/{id}/decisions":     guarded(permTaskRead),
	"GET /api/v1/projects/{id}/deliverables":  guarded(permDeliverableRead),
	"POST /api/v1/projects/{id}/deliverables": guarded(permDeliverableWrite),
	"PATCH /api/v1/deliverables/{id}":         guarded(permDeliverableWrite),
	"POST /api/v1/deliverables/{id}/report":   guarded(permDeliverableWrite),
	"GET /api/v1/deliverables/{id}":           guarded(permDeliverableRead),
	"GET /api/v1/deliverables":                guarded(permDeliverableRead),
	"GET /api/v1/projects/{id}/milestones":    guarded(permMilestoneRead),
	"POST /api/v1/projects/{id}/milestones":   guarded(permMilestoneWrite),
	"GET /api/v1/milestones/{id}":             guarded(permMilestoneRead),
	"DELETE /api/v1/milestones/{id}":          guarded(permMilestoneWrite),

	// Shows a form's Markdown before it is saved, so it takes what a form takes.
	"POST /api/v1/projects/{id}/preview": guarded(permWebWrite),

	// entity_edges (WL-REQ-122): typed references between entities of
	// different kinds. Any crew member may declare a dependency, matching
	// deliverable creation.
	"POST /api/v1/references":                guarded(permReferenceWrite),
	"GET /api/v1/references":                 guarded(permReferenceRead),
	"GET /api/v1/projects/{id}/participants": guarded(permProjectRead),
	"GET /api/v1/projects/{id}/summary":      guarded(permProjectRead),
	// The documents register (WL-REQ-1798).
	"GET /api/v1/projects/{id}/documents":  guarded(permProjectRead),
	"POST /api/v1/projects/{id}/documents": guarded(permProjectWrite),
	"PATCH /api/v1/documents/{id}":         guarded(permProjectWrite),
	"DELETE /api/v1/documents/{id}":        guarded(permProjectWrite),
	// Home, its Morning Brief and the inbox (WL-REQ-346, WL-REQ-347):
	// permWebRead, as their pages carry. Moving the brief's boundary is
	// session-only (WL-REQ-1771): a forged cutoff needs a live session's
	// identity to attribute the advance to.
	"GET /api/v1/home":            guarded(permWebRead),
	"POST /api/v1/home/reviewed":  sessionOnly(permWebWrite),
	"GET /api/v1/inbox":           guarded(permWebRead),
	"GET /api/v1/inbox/indicator": guarded(permWebRead),
	// Ideas (WL-REQ-1799). Who may see or change one idea is the store's
	// visibility predicate; these only say who may use the routes.
	"GET /api/v1/ideas":             guardedAny(permIdeaRead),
	"POST /api/v1/ideas":            guardedAny(permIdeaWrite),
	"GET /api/v1/ideas/{id}":        guardedAny(permIdeaRead),
	"PATCH /api/v1/ideas/{id}":      guardedAny(permIdeaWrite),
	"POST /api/v1/ideas/{id}/share": guardedAny(permIdeaWrite),
	"DELETE /api/v1/ideas/{id}":     guardedAny(permIdeaWrite),
	// Idea findings (WL-REQ-1800) and sources (WL-REQ-1798); the store's visibility predicate decides.
	"GET /api/v1/ideas/{id}/litmus-tests":  guardedAny(permIdeaRead),
	"POST /api/v1/ideas/{id}/litmus-tests": guardedAny(permIdeaWrite),
	"GET /api/v1/ideas/{id}/pre-research":  guardedAny(permIdeaRead),
	"PUT /api/v1/ideas/{id}/pre-research":  guardedAny(permIdeaWrite),
	"GET /api/v1/ideas/{id}/sources":       guardedAny(permIdeaRead),
	"POST /api/v1/ideas/{id}/sources":      guardedAny(permIdeaWrite),
	// From a shared idea to a project (WL-REQ-1609). guarded, not guardedAny:
	// a task-scoped token decides nothing here. Who may take each act is the
	// store's.
	"GET /api/v1/intake":                 guarded(permIdeaRead),
	"GET /api/v1/intake/{id}":            guarded(permIdeaRead),
	"POST /api/v1/intake/{id}/selection": guarded(permIdeaWrite),
	"POST /api/v1/intake/{id}/gate1":     guarded(permIdeaWrite),
	"POST /api/v1/intake/{id}/gate2":     guarded(permIdeaWrite),
	"PUT /api/v1/intake/{id}/proposal":   guarded(permIdeaWrite),
	"POST /api/v1/intake/{id}/park":      guarded(permIdeaWrite),
	"POST /api/v1/intake/{id}/close":     guarded(permIdeaWrite),
	// Versions put up for sign-off, and the gate CI and the CMS read
	// (WL-REQ-1608).
	"GET /api/v1/deliverables/{id}/versions":     guarded(permDeliverableRead),
	"POST /api/v1/deliverables/{id}/versions":    guarded(permDeliverableWrite),
	"GET /api/v1/deliverables/{id}/publish-gate": guarded(permDeliverableRead),
	// The stage and the two acts of its lead (WL-REQ-1602); the store checks
	// who the lead and the deputy are.
	"GET /api/v1/projects/{id}/stage":                   guarded(permProjectRead),
	"POST /api/v1/projects/{id}/stage":                  guarded(permProjectWrite),
	"POST /api/v1/projects/{id}/close":                  guarded(permProjectWrite),
	"POST /api/v1/projects/{id}/participants":           guarded(permCrewWrite),
	"DELETE /api/v1/projects/{id}/participants/{actor}": guarded(permCrewWrite),
	// Invitations (WL-REQ-1605): people who will join the Crew once they can
	// sign in.
	"POST /api/v1/projects/{id}/invitations":            guarded(permCrewWrite),
	"POST /api/v1/projects/{id}/invitations/{inv}/link": guarded(permCrewWrite),
	"DELETE /api/v1/projects/{id}/invitations/{inv}":    guarded(permCrewWrite),
	"GET /api/v1/projects/{id}/contributors":            guarded(permProjectRead),
	"GET /api/v1/projects/{id}/crew-history":            guarded(permProjectRead),
	// Lead handoff (WL-REQ-1605). Anyone who may change the Crew can ask for
	// one or cancel it. Accept and authorize take a live web session: consent
	// to accountability is a person at a browser, not a bearer token in a
	// script. The store checks who that person is.
	"POST /api/v1/projects/{id}/lead-handoff":           guarded(permCrewWrite),
	"DELETE /api/v1/projects/{id}/lead-handoff":         guarded(permCrewWrite),
	"POST /api/v1/projects/{id}/lead-handoff/accept":    sessionOnly(permCrewWrite),
	"POST /api/v1/projects/{id}/lead-handoff/authorize": sessionOnly(permCrewWrite),
	// Reporting overhead usage (WL-REQ-40) is not a claim on any one task,
	// so every authenticated role may report it — see permProjectReport.
	"POST /api/v1/projects/{id}/session-usage": guarded(permProjectReport),
	"POST /api/v1/projects":                    guarded(permProjectAdmin),
	"PATCH /api/v1/projects/{id}":              guarded(permProjectAdmin),
	// Settings writes get the same guard as focus (the PATCH above): a
	// project setting like plan_tokens_hard changes what every caller's
	// plan writes are refused against, not just the one making the change.
	"PATCH /api/v1/projects/{id}/settings": guarded(permProjectAdmin),
	"POST /api/v1/projects/{id}/repos":     guarded(permProjectAdmin),
	// Stamping governance on a project sits with the permission that creates
	// projects; the flow vocabulary is instance configuration, so applying one
	// is an administrative act on the project, not a review act.
	"POST /api/v1/projects/{id}/approval-flow": guarded(permProjectAdmin),
	"PATCH /api/v1/repos/{owner}/{name}":       guarded(permProjectAdmin),
	"DELETE /api/v1/repos/{owner}/{name}":      guarded(permProjectAdmin),
	"POST /api/v1/actors":                      guarded(permActorAdmin),
	"POST /api/v1/tasks/{id}/tokens":           guarded(permTaskToken),
	"POST /api/v1/actors/{id}/tokens":          guarded(permActorAdmin),
	"DELETE /api/v1/tokens":                    guarded(permActorAdmin),

	// --- agent telemetry (WL-SPEC-80) -------------------------------------------
	// permProjectReport: the permission Edge Agent's usage report already
	// carries, since this is the same kind of act — an agent reporting its
	// own telemetry. guardedAny because the path carries no task id; the
	// handler itself refuses a batch stamped with a task the token is not
	// bound to.
	"POST /otlp/v1/logs": guardedAny(permProjectReport),

	// --- events (WL-RULE-179/WL-REQ-182) --------------------------------------------
	"GET /api/v1/events": guarded(permEventRead),
	// A route of its own rather than ?follow=1 on the line above: the table
	// keys on the exact pattern, so the stream's permission stays data
	// instead of becoming a branch inside a handler.
	"GET /api/v1/events/stream":                  guarded(permEventStream),
	"GET /api/v1/event-subscribers":              guarded(permEventRead),
	"GET /api/v1/graph/projection/failures":      guarded(permProjectionRead),
	"POST /api/v1/event-subscribers/{name}/seek": guarded(permEventAdmin),

	// --- identity (WL-SPEC-80) --------------------------------------------------
	"GET /api/v1/whoami": guardedAny(permWhoAmI),

	// --- reconciliation (WL-SPEC-80) ---------------------------------------------
	"POST /api/v1/reconcile": guarded(permReconcile),

	// --- drift, gaps and critical path (WL-SPEC-82) ----------------------------
	// One permission for all three reads: they are one screen's worth of the
	// same picture.
	"GET /api/v1/drift":         guarded(permOverviewRead),
	"GET /api/v1/drift/board":   guarded(permOverviewRead),
	"GET /api/v1/gaps":          guarded(permOverviewRead),
	"GET /api/v1/critical-path": guarded(permOverviewRead),
	// The one write on this surface, and admin-only; see permDeriveRun.
	"POST /api/v1/derive": guarded(permDeriveRun),
}

// router wires handlers onto a ServeMux through routeGuards, recording which
// entries were used so NewServer can reject a table that has drifted from the
// routes it claims to describe.
type router struct {
	srv *server
	mux *http.ServeMux
	// guards is routeGuards for the real server; a test injects its own so a
	// case about a malformed table never mutates the package-level one.
	guards map[string]routeGuard
	used   map[string]bool
}

func newRouter(s *server, mux *http.ServeMux) *router {
	return newRouterWithGuards(s, mux, routeGuards)
}

func newRouterWithGuards(s *server, mux *http.ServeMux, guards map[string]routeGuard) *router {
	return &router{srv: s, mux: mux, guards: guards, used: make(map[string]bool, len(guards))}
}

// guardFor returns the declared guard for pattern, panicking when the table
// does not name it. A panic and not an error: this is a programming mistake
// discovered at startup with a fixed set of routes, exactly like the pattern
// conflicts ServeMux itself panics on, and every test that builds a server
// runs it.
func (r *router) guardFor(pattern string) routeGuard {
	g, ok := r.guards[pattern]
	if !ok {
		panic(fmt.Sprintf("route %q has no entry in routeGuards: every route "+
			"declares the permission it requires, or open(\"why\") if it needs none", pattern))
	}
	if g.perm == permPublic && g.public == "" {
		panic(fmt.Sprintf("route %q is public with no stated reason", pattern))
	}
	r.used[pattern] = true
	return g
}

// api registers a /api/v1 route behind apiGuard: bearer-token authentication
// exactly as before, or (D3) the web session's posture when there is no
// bearer token.
func (r *router) api(pattern string, h http.HandlerFunc) {
	g := r.guardFor(pattern)
	r.mux.Handle(pattern, r.srv.apiGuard(g, h))
}

// bearerAPI is api for a route that only a bearer token may call: a request
// without one answers 401 before apiGuard can resolve a session or the open
// subject in its place. /mcp uses it (WL-REQ-1822), so an MCP client is told
// to authenticate rather than refused as a cross-site write.
func (r *router) bearerAPI(pattern string, h http.HandlerFunc) {
	guarded := r.srv.apiGuard(r.guardFor(pattern), h)
	r.mux.HandleFunc(pattern, r.srv.withChallenge(func(w http.ResponseWriter, req *http.Request) {
		if token, ok := strings.CutPrefix(req.Header.Get("Authorization"), "Bearer "); !ok || token == "" {
			writeErr(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		guarded(w, req)
	}))
}

// web registers a web UI route behind webGuard, which resolves the session
// (or the open-deployment subject) and applies the same policy.
func (r *router) web(pattern string, h http.HandlerFunc) {
	g := r.guardFor(pattern)
	r.mux.HandleFunc(pattern, r.srv.webGuard(g.perm, h))
}

// asset registers an asset route behind eitherGuard. An asset route is one
// that serves bytes a *page* references rather than a document a caller
// navigates to — today, WL-SPEC-78's /blob/{hash}. It is neither api nor web
// because both audiences fetch it directly: an agent with a bearer token, and
// a browser loading an <img> on a task page with its session cookie. Routing
// it through api would 401 every image on a page; routing it through web
// would 401 every agent. eitherGuard accepts both and applies the same
// policy, and answers a refusal in JSON rather than by redirecting a
// subresource fetch into a login page.
func (r *router) asset(pattern string, h http.HandlerFunc) {
	g := r.guardFor(pattern)
	r.mux.HandleFunc(pattern, r.srv.eitherGuard(g.perm, r.srv.requireTaskScope(g, h)))
}

// public registers a route that carries no worklode identity. It still goes
// through the table, so "unauthenticated" is a row someone wrote rather than
// a wrapper someone forgot.
func (r *router) public(pattern string, h http.Handler) {
	g := r.guardFor(pattern)
	if g.perm != permPublic {
		panic(fmt.Sprintf("route %q is registered as public but the table requires %q", pattern, g.perm))
	}
	r.mux.Handle(pattern, h)
}

// publicFunc is public for an http.HandlerFunc.
func (r *router) publicFunc(pattern string, h http.HandlerFunc) { r.public(pattern, h) }

// unusedGuards lists table entries no route claimed, sorted for a stable
// error message. A non-empty result means the table describes a server that
// does not exist.
func (r *router) unusedGuards() []string {
	var unused []string
	for pattern := range r.guards {
		if !r.used[pattern] {
			unused = append(unused, pattern)
		}
	}
	slices.Sort(unused)
	return unused
}

// checkComplete returns an error when the table and the routes disagree.
func (r *router) checkComplete() error {
	if unused := r.unusedGuards(); len(unused) > 0 {
		return fmt.Errorf("routeGuards declares %d route(s) nothing registered: %s",
			len(unused), strings.Join(unused, ", "))
	}
	return nil
}

// navOutcome classifies a response status for the
// worklode_web_navigation_requests_total outcome label.
func navOutcome(status int) string {
	switch {
	case status == http.StatusNotFound:
		return "not_found"
	case status >= 500:
		return "error"
	case status >= 400:
		return "rejected"
	default:
		return "ok"
	}
}

// navWrap counts next's answers in worklode_web_navigation_requests_total under
// destination. It also collects the destination, so initNavMetrics can start
// each series the registered routes can emit at zero.
//
// Registration-time only: the append is unsynchronised, and registerRoutes runs
// once per NewServer, before any request is served.
func (s *server) navWrap(destination string, next http.HandlerFunc) http.HandlerFunc {
	s.navDestinations = append(s.navDestinations, destination)
	return func(w http.ResponseWriter, r *http.Request) {
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		next(sw, r)
		s.observeNavigation(destination, navOutcome(sw.status))
	}
}
