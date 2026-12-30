package api

import "strings"

// spaRoutes is every path pattern the SPA handles (WL-REQ-1305), in
// TanStack Router's syntax. web/app/src/routes.json carries the same list;
// TestSPARoutesMatchRouter fails when the two disagree. registerSPA routes
// each one to the SPA shell; registerAddresses answers every other web address.
var spaRoutes = []string{
	"/",
	"/approvals/$approvalId",
	"/deliveries",
	"/docs",
	"/docs/$id",
	"/docs/versions/$id/$n",
	"/drift",
	"/ideas",
	"/ideas/$ideaId/edit",
	"/ideas/$ideaId/intake",
	"/ideas/new",
	"/intake",
	"/inbox",
	"/projects",
	"/projects/$projectId",
	"/projects/$projectId/$kind/$n/edit",
	"/projects/$projectId/activity",
	"/projects/$projectId/bug/$n",
	"/projects/$projectId/chore/$n",
	"/projects/$projectId/costs",
	"/projects/$projectId/crew",
	"/projects/$projectId/decision/$n",
	"/projects/$projectId/decisions",
	"/projects/$projectId/deleted",
	"/projects/$projectId/deliverables",
	"/projects/$projectId/deliverables/new",
	"/projects/$projectId/design/$n",
	"/projects/$projectId/documents",
	"/projects/$projectId/feature/$n",
	"/projects/$projectId/milestones",
	"/projects/$projectId/plan/$n",
	"/projects/$projectId/plan/$n/$ver",
	"/projects/$projectId/plan/$n/edit",
	"/projects/$projectId/progress",
	"/projects/$projectId/rally/$n",
	"/projects/$projectId/review/$n",
	"/projects/$projectId/reviews",
	"/projects/$projectId/reviews/$reviewId",
	"/projects/$projectId/rule/$n",
	"/projects/$projectId/rule/$n/$ver",
	"/projects/$projectId/rule/$n/edit",
	"/projects/$projectId/spec/$n",
	"/projects/$projectId/spec/$n/$ver",
	"/projects/$projectId/spec/$n/edit",
	"/projects/$projectId/spike/$n",
	"/projects/$projectId/task/$n",
	"/projects/$projectId/tasks",
	"/projects/$projectId/term/$slug",
	"/reviews",
	"/tasks",
	"/tasks/$taskId",
}

// spaViaCanonical holds the spaRoutes paths registerSPA does not register,
// because a canonical URL's own handler reaches the SPA shell for them.
//
// The pages of a rule, a document, a task and a term: the handler resolves the
// ref first, answering 404 or a redirect (S20), so a dead link is a 404 and
// not a page that says so.
//
// The $kind edit page: ServeMux refuses it beside
// /projects/{proj}/rule/{n}/{ver}, since each is more specific on one segment.
// projectEntityPage hands {ver} "edit" to the shell.
var spaViaCanonical = map[string]bool{
	"/docs/$id":                          true,
	"/docs/versions/$id/$n":              true,
	"/projects/$projectId/$kind/$n/edit": true,
	"/projects/$projectId/bug/$n":        true,
	"/projects/$projectId/chore/$n":      true,
	"/projects/$projectId/decision/$n":   true,
	"/projects/$projectId/design/$n":     true,
	"/projects/$projectId/feature/$n":    true,
	"/projects/$projectId/plan/$n":       true,
	"/projects/$projectId/plan/$n/$ver":  true,
	"/projects/$projectId/plan/$n/edit":  true,
	"/projects/$projectId/rally/$n":      true,
	"/projects/$projectId/review/$n":     true,
	"/projects/$projectId/rule/$n":       true,
	"/projects/$projectId/rule/$n/$ver":  true,
	"/projects/$projectId/spec/$n":       true,
	"/projects/$projectId/spec/$n/$ver":  true,
	"/projects/$projectId/spec/$n/edit":  true,
	"/projects/$projectId/spike/$n":      true,
	"/projects/$projectId/task/$n":       true,
	"/projects/$projectId/term/$slug":    true,
	"/tasks/$taskId":                     true,
}

// muxPattern turns a TanStack route ("/projects/$id") into its ServeMux path
// ("/projects/{id}"), which is also its routeGuards key. "/" alone needs an
// end marker: ServeMux would read it as every path.
func muxPattern(route string) string {
	if route == "/" {
		return "/{$}"
	}
	segs := strings.Split(route, "/")
	for i, seg := range segs {
		if name, ok := strings.CutPrefix(seg, "$"); ok {
			segs[i] = "{" + name + "}"
		}
	}
	return strings.Join(segs, "/")
}
