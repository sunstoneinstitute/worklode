package api

import (
	"slices"
	"strings"
)

// SignSessionForTest exposes signSession to the api_test package, which needs
// a valid session cookie to exercise the blob route's web-session path.
var SignSessionForTest = signSession

// WriteRoutesForTest lists every registered route that is not a read, for
// tests that must account for all of them.
func WriteRoutesForTest() []string {
	var out []string
	for route := range routeGuards {
		if !strings.HasPrefix(route, "GET ") {
			out = append(out, route)
		}
	}
	slices.Sort(out)
	return out
}
