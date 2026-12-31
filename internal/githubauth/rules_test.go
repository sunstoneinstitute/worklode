package githubauth

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

// A branch whose rules include merge_queue or pull_request reports true for
// that rule; one whose rules are something else, or empty, reports false. Same endpoint, same token path —
// only the payload differs.
func TestBranchRules(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		rules  []string
		want   bool
		wantPR bool
	}{
		{"queue", []string{"pull_request", "merge_queue"}, true, true},
		{"no queue", []string{"pull_request", "required_status_checks"}, false, true},
		{"no PR rule", []string{"required_status_checks"}, false, false},
		{"no rules at all", nil, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := &appFixture{branchRules: map[string][]string{"main": tc.rules}}
			auth := f.start(t)

			got, gotPR, err := auth.BranchRules(context.Background(), "acme/app", "main")
			if err != nil {
				t.Fatalf("BranchRules: %v", err)
			}
			if got != tc.want || gotPR != tc.wantPR {
				t.Errorf("BranchRules = (%v, %v), want (%v, %v)", got, gotPR, tc.want, tc.wantPR)
			}
			if !f.called("GET", "/repos/acme/app/rules/branches/main") {
				t.Error("the rules endpoint was never called")
			}
			f.assertTokenAuth(t, "/repos/acme/app/rules/branches/main")
		})
	}
}

// The statuses a merge needs come from the same list.
func TestProtectionOf(t *testing.T) {
	t.Parallel()
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/app/installation":
			io.WriteString(w, `{"id":7}`)
		case "/app/installations/7/access_tokens":
			io.WriteString(w, `{"token":"ghs_test"}`)
		case "/repos/acme/app/rules/branches/main":
			io.WriteString(w, `[{"type":"merge_queue","parameters":{"merge_method":"SQUASH"}},
				{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"ci"},{"context":"worklode/review"}]}}]`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(app.Close)
	auth := &AppAuth{AppID: "1", Key: testKey(), BaseURL: app.URL}
	got, err := auth.ProtectionOf(context.Background(), "acme/app", "main")
	if err != nil {
		t.Fatal(err)
	}
	if !got.MergeQueue || got.PullRequest || !slices.Equal(got.RequiredStatuses, []string{"ci", "worklode/review"}) {
		t.Errorf("ProtectionOf = %+v", got)
	}
}

// A repo the App is not installed on leaves the answer unknown: the caller
// must get an error, never a false that would be recorded as "no queue".
func TestBranchRulesAppNotInstalled(t *testing.T) {
	t.Parallel()
	f := &appFixture{}
	auth := f.start(t)

	if _, _, err := auth.BranchRules(context.Background(), "acme/other", "main"); err == nil {
		t.Fatal("BranchRules on an uninstalled repo returned no error")
	}
}
