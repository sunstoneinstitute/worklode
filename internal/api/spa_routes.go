package api

import "strings"

// spaRoutes is every path pattern the SPA handles (WL-REQ-1305), in
// TanStack Router's syntax. web/app/src/routes.json carries the same list;
// TestSPARoutesMatchRouter fails when the two disagree. registerSPA routes
// each one to the SPA shell; the templ cockpit serves every other path.
var spaRoutes = []string{
	"/deliveries",
	"/docs",
	"/drift",
	"/ideas",
	"/ideas/$ideaId/edit",
	"/ideas/$ideaId/intake",
	"/ideas/new",
	"/projects",
	"/projects/$projectId",
	"/projects/$projectId/$kind/$n/edit",
	"/projects/$projectId/activity",
	"/projects/$projectId/crew",
	"/projects/$projectId/deleted",
	"/projects/$projectId/documents",
	"/projects/$projectId/progress",
	"/projects/$projectId/reviews/$reviewId",
	"/projects/$projectId/rule/$n",
	"/projects/$projectId/rule/$n/$ver",
	"/projects/$projectId/rule/$n/edit",
	"/projects/$projectId/tasks",
	"/projects/$projectId/term/$slug",
	"/tasks",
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
	"/projects/$projectId/$kind/$n/edit": true,
	"/projects/$projectId/rule/$n":       true,
	"/projects/$projectId/rule/$n/$ver":  true,
	"/projects/$projectId/term/$slug":    true,
}

// muxPattern turns a TanStack route ("/projects/$id") into its ServeMux path
// ("/projects/{id}"), which is also its routeGuards key.
func muxPattern(route string) string {
	segs := strings.Split(route, "/")
	for i, seg := range segs {
		if name, ok := strings.CutPrefix(seg, "$"); ok {
			segs[i] = "{" + name + "}"
		}
	}
	return strings.Join(segs, "/")
}
