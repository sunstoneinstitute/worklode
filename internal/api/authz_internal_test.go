package api

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// An internal test: the policy is deliberately unexported (it is not an API
// other packages should reach into), and the point of most of these checks is
// to hold the *table* to its claims, which only this package can see.

func adminSubject() Subject {
	return subjectFromActor(&store.Actor{ID: "root", Kind: "human", Admin: true}, authToken)
}

func userSubject() Subject {
	return subjectFromActor(&store.Actor{ID: "dana", Kind: "human"}, authToken)
}

// TestDecideDefaultDeny is the property the whole layer rests on: a
// permission nobody granted is refused, including one that simply has not
// been added to the table yet. Fail-closed is the difference between a policy
// and a suggestion.
func TestDecideDefaultDeny(t *testing.T) {
	t.Parallel()
	for _, sub := range []Subject{adminSubject(), userSubject(), {}} {
		d := Decide(Request{Subject: sub, Permission: Permission("task.teleport")})
		if d.Allowed {
			t.Errorf("subject %+v was allowed an ungranted permission", sub)
		}
		if d.Reason != "unknown_permission" {
			t.Errorf("reason = %q, want unknown_permission", d.Reason)
		}
	}
}

// TestDecideRoles checks the two-level model the server actually has: every
// authenticated actor works the tracker, admin-only permissions need the
// admin role, and an anonymous subject gets nothing.
func TestDecideRoles(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name    string
		sub     Subject
		perm    Permission
		allowed bool
		reason  string
	}{
		{"user may write tasks", userSubject(), permTaskWrite, true, "allowed"},
		{"user may not manage projects", userSubject(), permProjectAdmin, false, "no_role"},
		{"user may not mint tokens", userSubject(), permActorAdmin, false, "no_role"},
		{"user may author documents", userSubject(), permDocWrite, true, "allowed"},
		{"user may not import a corpus", userSubject(), permDocImport, false, "no_role"},
		{"admin may import a corpus", adminSubject(), permDocImport, true, "allowed"},
		{"admin may write tasks", adminSubject(), permTaskWrite, true, "allowed"},
		{"admin may manage projects", adminSubject(), permProjectAdmin, true, "allowed"},
		{"anonymous may not read", Subject{Via: authNone}, permTaskRead, false, "unauthenticated"},
		{"anonymous may not read the web", Subject{Via: authNone}, permWebRead, false, "unauthenticated"},
		{"open deployment may read the web", openSubject(), permWebRead, true, "allowed"},
		{"open deployment may write through the cockpit", openSubject(), permWebWrite, true, "allowed"},
		{"user may read ideas", userSubject(), permIdeaRead, true, "allowed"},
		{"user may write ideas", userSubject(), permIdeaWrite, true, "allowed"},
		{"admin may read ideas", adminSubject(), permIdeaRead, true, "allowed"},
		{"admin may write ideas", adminSubject(), permIdeaWrite, true, "allowed"},
		{"anonymous may not read ideas", Subject{Via: authNone}, permIdeaRead, false, "unauthenticated"},
		{"open deployment may read ideas", openSubject(), permIdeaRead, true, "allowed"},
		{"public needs nothing", Subject{Via: authNone}, permPublic, true, "public"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d := Decide(Request{Subject: tt.sub, Permission: tt.perm})
			if d.Allowed != tt.allowed || d.Reason != tt.reason {
				t.Errorf("Decide = {allowed:%v reason:%q}, want {allowed:%v reason:%q}",
					d.Allowed, d.Reason, tt.allowed, tt.reason)
			}
		})
	}
}

// TestOpenSubjectIsNeverAdmin pins the one deliberate asymmetry in the open
// (no login provider) bypass: it keeps the UI reachable, but it must not hand
// out administration. A future admin-only web route has to fail closed on an
// instance where anyone can reach the port.
func TestOpenSubjectIsNeverAdmin(t *testing.T) {
	t.Parallel()
	sub := openSubject()
	if sub.HasRole(RoleAdmin) {
		t.Fatal("the open-deployment subject holds the admin role")
	}
	if sub.Authenticated() {
		t.Error("the open-deployment subject reports itself authenticated")
	}
	if d := Decide(Request{Subject: sub, Permission: permProjectAdmin}); d.Allowed {
		t.Error("the open-deployment subject was allowed an admin permission")
	}
}

// TestAdminOnlyDenialWording checks the message an admin-gated refusal
// carries. It is derived from the policy rather than written per route, so
// this is what keeps every admin route saying the same thing.
func TestAdminOnlyDenialWording(t *testing.T) {
	t.Parallel()
	for _, perm := range []Permission{
		permProjectAdmin, permActorAdmin, permSkillAdmin, permDocImport,
	} {
		d := Decide(Request{Subject: userSubject(), Permission: perm})
		if got := denialMessage(d); got != "admin required" {
			t.Errorf("%s denial message = %q, want %q", perm, got, "admin required")
		}
	}
	d := Decide(Request{Subject: Subject{Via: authNone}, Permission: permTaskRead})
	if got := denialMessage(d); got != "forbidden" {
		t.Errorf("non-admin denial message = %q, want %q", got, "forbidden")
	}
}

// TestEveryGuardedPermissionIsGranted checks the two halves of the model
// agree: every permission a route requires exists in the policy, and every
// permission in the policy guards at least one route. Either kind of drift
// leaves a rule that looks enforced and is not.
func TestEveryGuardedPermissionIsGranted(t *testing.T) {
	t.Parallel()
	used := map[Permission]bool{}
	for pattern, g := range routeGuards {
		if g.perm == permPublic {
			continue
		}
		if _, ok := grants[g.perm]; !ok {
			t.Errorf("route %q requires %q, which the grants table does not define "+
				"(Decide would deny every caller)", pattern, g.perm)
		}
		used[g.perm] = true
	}
	// Granted ahead of their routes, which WL-1177 adds; delete the entry then.
	pending := map[Permission]bool{permIdeaRead: true, permIdeaWrite: true}
	// Checked per event by event log visibility (WL-RULE-1918), not per route.
	pending[permEventReadAll] = true
	for perm := range grants {
		if !used[perm] && !pending[perm] {
			t.Errorf("permission %q is granted to roles but guards no route", perm)
		}
	}
}

// TestPublicRoutesAreAnExplicitList is the review gate on unauthenticated
// surface area. Adding a route that anyone on the network may call means
// editing this list, in a diff, on purpose — it cannot happen by forgetting a
// wrapper.
func TestPublicRoutesAreAnExplicitList(t *testing.T) {
	t.Parallel()
	want := []string{
		"GET /.well-known/lode-login",
		"GET /.well-known/oauth-authorization-server",
		"GET /.well-known/oauth-protected-resource",
		"GET /.well-known/oauth-protected-resource/mcp",
		"GET /api/v1/openapi.json",
		"GET /assets/",
		"GET /auth/callback",
		"GET /auth/cli/login",
		"GET /auth/login",
		"GET /auth/oidc/config",
		"GET /oauth/authorize",
		"GET /static/",
		"POST /auth/cli/token",
		"POST /auth/oidc/token",
		"POST /hooks/catalog",
		"POST /hooks/ci",
		"POST /hooks/cms",
		"POST /hooks/flux",
		"POST /hooks/github",
		"POST /hooks/pipeline",
		"POST /oauth/consent",
		"POST /oauth/token",
	}

	var got []string
	for pattern, g := range routeGuards {
		if g.perm == permPublic {
			got = append(got, pattern)
			if strings.TrimSpace(g.public) == "" {
				t.Errorf("public route %q states no reason", pattern)
			}
		}
	}
	slices.Sort(got)

	if !slices.Equal(got, want) {
		t.Errorf("the set of unauthenticated routes changed.\n got: %v\nwant: %v\n\n"+
			"If this is intended, update the list here — deliberately, having "+
			"checked the new route is safe to expose.", got, want)
	}
}

// TestAgentWritesInARunAreAnExplicitList is the same review gate for the
// agents of an unattended run, which nobody watches: every write their token
// can reach is on this list, and a new route is off it until someone adds it.
func TestAgentWritesInARunAreAnExplicitList(t *testing.T) {
	t.Parallel()
	want := []string{
		"POST /api/v1/blobs",
		"POST /api/v1/skills/recommend", // a read with a body
		"POST /api/v1/tasks",            // draft follow-ups only, see mayFile
		"POST /api/v1/tasks/{id}/agent-session",
		"POST /api/v1/tasks/{id}/agent-session/end",
		"POST /api/v1/tasks/{id}/claim",
		"POST /api/v1/tasks/{id}/lease/worktree",
		"POST /api/v1/tasks/{id}/renew",
		"POST /otlp/v1/logs",
	}
	var got []string
	for pattern, g := range routeGuards {
		if !g.inRun {
			continue
		}
		got = append(got, pattern)
		if g.taskScope == taskScopeNone || strings.HasPrefix(pattern, "GET ") {
			t.Errorf("%q is marked alsoInRun, which has no effect on it", pattern)
		}
		if strings.Contains(pattern, "/tasks/{id}") && g.taskScope != taskScopeBound {
			t.Errorf("%q lets an agent write to other tasks than its own", pattern)
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("the writes open to an unattended run's agents changed.\n got: %v\nwant: %v", got, want)
	}
}

// TestAgentReadsInARunAreAnExplicitList is the same gate for reads. The routes
// here narrow the answer to the agent's project and what its task builds on;
// those left out are refused.
func TestAgentReadsInARunAreAnExplicitList(t *testing.T) {
	t.Parallel()
	closed := []string{
		"GET /api/v1/docs/{id}/referrers",
		"GET /api/v1/ideas",
		"GET /api/v1/ideas/{id}",
		"GET /api/v1/ideas/{id}/litmus-tests",
		"GET /api/v1/ideas/{id}/pre-research",
		"GET /api/v1/ideas/{id}/sources",
		"GET /api/v1/reviews",
		"GET /api/v1/reviews/{id}",
		"GET /api/v1/reviews/{id}/blob",
		"GET /api/v1/reviews/{id}/diff",
		"GET /api/v1/reviews/{id}/events",
		"GET /api/v1/reviews/{id}/guide",
		"GET /api/v1/reviews/{id}/rounds/{n}",
		"GET /api/v1/rules/{id}/referrers",
		"GET /api/v1/secrets/catalog",
	}
	var got []string
	for pattern, g := range routeGuards {
		read := strings.HasPrefix(pattern, "GET ")
		if g.runRead != nil && (!read || g.taskScope != taskScopeAny) {
			t.Errorf("%q is marked readInRun, which has no effect on it", pattern)
		}
		if read && g.taskScope == taskScopeAny && g.runRead == nil {
			got = append(got, pattern)
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, closed) {
		t.Errorf("the reads closed to an unattended run's agents changed.\n got: %v\nwant: %v", got, closed)
	}
}

// TestNoWriteRouteIsPublic is a blunter cross-check on the same surface: a
// route that mutates state must never be reachable without either an actor or
// a signature. The signed webhooks and the two login-flow POSTs are the
// enumerated exceptions, each of which authenticates by other means.
func TestNoWriteRouteIsPublic(t *testing.T) {
	t.Parallel()
	signedOrLogin := map[string]bool{
		"POST /hooks/github":    true, // HMAC
		"POST /hooks/flux":      true, // HMAC
		"POST /hooks/catalog":   true, // HMAC
		"POST /hooks/ci":        true, // HMAC
		"POST /hooks/cms":       true, // HMAC
		"POST /hooks/pipeline":  true, // HMAC
		"POST /auth/oidc/token": true, // verifies a Keycloak ID token
		"POST /auth/cli/token":  true, // redeems a one-time code
		"POST /oauth/consent":   true, // checks the session and the consent cookie
		"POST /oauth/token":     true, // redeems a one-time code with its PKCE verifier
	}
	for pattern, g := range routeGuards {
		if g.perm != permPublic || signedOrLogin[pattern] {
			continue
		}
		if method, _, ok := strings.Cut(pattern, " "); ok && method != http.MethodGet {
			t.Errorf("route %q mutates state and is public with no signature check", pattern)
		}
	}
}

// TestRouterRejectsUndeclaredRoute proves the boot-time guarantee rather than
// asserting it in a comment: registering a route the table does not name
// panics, so an unguarded endpoint cannot reach production.
func TestRouterRejectsUndeclaredRoute(t *testing.T) {
	t.Parallel()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("registering an undeclared route did not panic")
		}
		if msg, ok := r.(string); !ok || !strings.Contains(msg, "routeGuards") {
			t.Fatalf("panic = %v, want it to name routeGuards", r)
		}
	}()
	rt := newRouter(&server{}, http.NewServeMux())
	rt.api("GET /api/v1/undeclared", func(http.ResponseWriter, *http.Request) {})
}

// TestRouterRejectsPublicWithoutReason checks the other half: a route may be
// unauthenticated, but not silently so.
func TestRouterRejectsPublicWithoutReason(t *testing.T) {
	t.Parallel()
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("a public route with no stated reason did not panic")
		}
	}()
	// An injected table, so a case about a malformed table cannot leave the
	// real one modified for whatever runs next.
	rt := newRouterWithGuards(&server{}, http.NewServeMux(), map[string]routeGuard{
		"GET /silent": {perm: permPublic},
	})
	rt.public("GET /silent", http.NotFoundHandler())
}

// TestUnusedGuardsAreReported checks the dead-policy check: a table entry no
// route claims is reported, because a rule nothing enforces reads like a
// guard to the next person who greps for it.
func TestUnusedGuardsAreReported(t *testing.T) {
	t.Parallel()
	rt := newRouter(&server{}, http.NewServeMux())
	err := rt.checkComplete()
	if err == nil {
		t.Fatal("a router that registered nothing reported a complete table")
	}
	if !strings.Contains(err.Error(), "GET /api/v1/tasks") {
		t.Errorf("error does not name the unregistered routes: %v", err)
	}
}

// TestRequireSession checks the authentication-method gate WL-REQ-124
// puts in front of approval decisions: only a subject authenticated by a
// live session cookie reaches the wrapped handler. A bearer token and the
// open-deployment bypass are refused exactly like an unauthenticated caller
// — this is a check on Via, not on role, so an admin token does not pass
// either.
func TestRequireSession(t *testing.T) {
	t.Parallel()
	for _, via := range []authMethod{authNone, authToken, authSession, authOpen} {
		t.Run(string(via), func(t *testing.T) {
			s := &server{log: slog.Default()}
			reached := false
			h := s.requireSession(permApprovalDecide, func(http.ResponseWriter, *http.Request) {
				reached = true
			})

			r := httptest.NewRequest(http.MethodPost, "/approvals/1/decide", nil)
			r = withSubject(r, Subject{Via: via, Roles: []Role{RoleUser, RoleAdmin}})
			rr := httptest.NewRecorder()
			h(rr, r)

			if via == authSession {
				if !reached {
					t.Fatal("a session subject did not reach the handler")
				}
				return
			}
			if reached {
				t.Fatalf("via %q reached the wrapped handler", via)
			}
			if rr.Code != http.StatusForbidden {
				t.Errorf("via %q: status = %d, want %d", via, rr.Code, http.StatusForbidden)
			}
			const want = "approving requires a signed-in browser session"
			if !strings.Contains(rr.Body.String(), want) {
				t.Errorf("via %q: body = %q, want it to contain %q", via, rr.Body.String(), want)
			}
		})
	}
}

// TestSubjectFromActorGroups pins that Subject.Groups is a plain passthrough
// of store.Actor.Groups — no filtering, no re-derivation — so the staleness
// requireSession guards against is the actor row's, not something this
// mapping adds on top.
func TestSubjectFromActorGroups(t *testing.T) {
	t.Parallel()
	groups := []string{"crew-backbone", "org-admins"}
	sub := subjectFromActor(&store.Actor{ID: "dana", Kind: "human", Groups: groups}, authSession)
	if !slices.Equal(sub.Groups, groups) {
		t.Errorf("Groups = %v, want %v", sub.Groups, groups)
	}
}

// TestHasReviewSurface: WL-SPEC-84's POST /api/v1/reviews is in the table, so
// the Progress page's Review button is enabled (WL-REQ-1337).
func TestHasReviewSurface(t *testing.T) {
	t.Parallel()
	if !hasReviewSurfaceIn(routeGuards) {
		t.Error("hasReviewSurfaceIn(routeGuards) = false; want true now POST /api/v1/reviews is registered")
	}
}

// TestHasReviewSurfaceOnceRegistered: the day WL-SPEC-84 adds a route under
// POST /api/v1/reviews, this flips to true with no change to the predicate —
// only the table needs to grow.
func TestHasReviewSurfaceOnceRegistered(t *testing.T) {
	t.Parallel()
	guards := map[string]routeGuard{"POST /api/v1/reviews/_x": guarded(permWebRead)}
	if !hasReviewSurfaceIn(guards) {
		t.Error("hasReviewSurfaceIn = false with a POST /api/v1/reviews/_x entry; want true")
	}
}

// TestOpenReviewNeedsTaskWrite: the route guard takes doc.write, so opening a
// review over a task is decided in the handler. Every real role holds both
// permissions today, so only a subject built here can lack task.write.
func TestOpenReviewNeedsTaskWrite(t *testing.T) {
	t.Parallel()
	s := &server{log: slog.Default()}
	r := httptest.NewRequest(http.MethodPost, "/api/v1/reviews", strings.NewReader(
		`{"task":"WL-1","base_ref":"0123456789abcdef0123456789abcdef01234567"}`))
	rr := httptest.NewRecorder()
	s.openReview(rr, withSubject(r, Subject{Via: authToken, ActorID: "dana"}))
	if rr.Code != http.StatusForbidden {
		t.Errorf("status = %d, want 403, body %s", rr.Code, rr.Body.String())
	}
}

// TestFieldGrantsNameWriteInputs is WL-REQ-1889's drift check: every entry
// names a kind listed here, and a field that kind's write input carries. A
// kind joins fieldInputs in the change that wires its detail and write routes.
func TestFieldGrantsNameWriteInputs(t *testing.T) {
	t.Parallel()
	fieldInputs := map[string]any{"task": model.EditTaskInput{}}
	for kind, fields := range fieldGrants {
		input, ok := fieldInputs[kind]
		if !ok {
			t.Errorf("fieldGrants names kind %q, which has no write input here", kind)
			continue
		}
		wire := map[string]bool{}
		typ := reflect.TypeOf(input)
		for i := range typ.NumField() {
			name, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
			wire[name] = true
		}
		for field := range fields {
			if !wire[field] {
				t.Errorf("fieldGrants[%q] names %q, which %s lacks", kind, field, typ.Name())
			}
		}
	}
}

func TestFieldGrantDecide(t *testing.T) {
	t.Parallel()
	const reason = "only the lead changes the milestone"
	lead := fieldEntity{Roles: []Role{roleLead, roleCrew}}
	crew := fieldEntity{Roles: []Role{roleCrew}}
	for _, tc := range []struct {
		name   string
		grant  fieldGrant
		sub    Subject
		entity fieldEntity
		want   bool
	}{
		{"instance role admits", fieldGrant{who: []Role{RoleAdmin, roleLead}, whoReason: reason}, adminSubject(), crew, true},
		{"project role admits", fieldGrant{who: []Role{RoleAdmin, roleLead}, whoReason: reason}, userSubject(), lead, true},
		{"neither admits", fieldGrant{who: []Role{RoleAdmin, roleLead}, whoReason: reason}, userSubject(), crew, false},
		{"a non-participant is no crew", fieldGrant{who: []Role{roleCrew}, whoReason: reason}, userSubject(), fieldEntity{}, false},
		{"onceSet, empty", fieldGrant{lockedWhen: onceSet, lockedReason: reason}, userSubject(), fieldEntity{}, true},
		{"onceSet, set", fieldGrant{lockedWhen: onceSet, lockedReason: reason}, userSubject(),
			fieldEntity{Stored: map[string]string{"plan": "7"}}, false},
		{"whileNotDraft, draft", fieldGrant{lockedWhen: whileNotDraft, lockedReason: reason}, userSubject(), fieldEntity{Status: "draft"}, true},
		{"whileNotDraft, accepted", fieldGrant{lockedWhen: whileNotDraft, lockedReason: reason}, userSubject(), fieldEntity{Status: "accepted"}, false},
		{"kindFixed, feature", fieldGrant{lockedWhen: kindFixed, lockedReason: reason}, userSubject(),
			fieldEntity{Stored: map[string]string{"kind": "feature"}}, true},
		{"kindFixed, decision", fieldGrant{lockedWhen: kindFixed, lockedReason: reason}, userSubject(),
			fieldEntity{Stored: map[string]string{"kind": "decision"}}, false},
	} {
		ok, why := tc.grant.decide(tc.sub, "plan", tc.entity)
		if ok != tc.want {
			t.Errorf("%s: allowed = %v, want %v", tc.name, ok, tc.want)
		}
		if ok == (why != "") {
			t.Errorf("%s: allowed %v with reason %q", tc.name, ok, why)
		}
	}
}

func TestDecideField(t *testing.T) {
	t.Parallel()
	decision := fieldEntity{Stored: map[string]string{"kind": "decision", "plan": "7"}}
	if ok, why := decideField(userSubject(), "task", "kind", decision); ok || why != "kind cannot change once set" {
		t.Errorf("decision kind: ok %v, why %q", ok, why)
	}
	if ok, why := decideField(userSubject(), "task", "title", decision); !ok || why != "" {
		t.Errorf("a field with no entry: ok %v, why %q", ok, why)
	}
	if got := refusedFields(userSubject(), "task", decision, map[string]string{"kind": "decision", "plan": "7"}); got != nil {
		t.Errorf("repeating stored values refused: %v", got)
	}
	if got := refusedFields(userSubject(), "task", decision, map[string]string{"kind": "chore", "plan": "8"}); len(got) != 2 {
		t.Errorf("changed locked fields: %v", got)
	}
	if got := fieldAccess(userSubject(), "task", fieldEntity{Stored: map[string]string{"kind": "feature"}}); got != nil {
		t.Errorf("nothing locked: %v", got)
	}
	if got := fieldAccess(userSubject(), "task", decision); len(got) != 2 {
		t.Errorf("decision with a plan: %v", got)
	}
}
