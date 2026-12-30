// rulepage.go serves a rule's page at its canonical URL (S20):
// GET /projects/{proj}/rule/{n} and its version sibling. /rules/{ref} is
// the resolving redirect the autolinker targets, the counterpart of
// /docs/ref/{ref...}. The rest of the URL scheme is in canonicalurl.go.

package api

import (
	"fmt"
	"net/http"
	"strconv"

	"github.com/sunstoneinstitute/worklode/internal/designdoc"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// rulePage handles GET /projects/{proj}/rule/{n} and its /{ver} sibling:
// the canonical rule URL (S20). It answers 404 for a rule or version that
// does not exist and redirects a renamed rule to its own page; the SPA draws
// the page (WL-REQ-1756).
func (s *server) rulePage(w http.ResponseWriter, r *http.Request) {
	p, redirected := s.projectFromPath(w, r, r.PathValue("proj"))
	if p == nil || redirected {
		return
	}
	n, err := strconv.ParseInt(r.PathValue("n"), 10, 64)
	if err != nil || n <= 0 {
		webErr(w, http.StatusNotFound, "not found")
		return
	}
	var c *model.Rule
	ver := r.PathValue("ver")
	if ver != "" {
		var v int
		v, err = strconv.Atoi(ver)
		if err != nil || v <= 0 {
			webErr(w, http.StatusNotFound, "not found")
			return
		}
		var d *model.RuleVersionDetail
		if d, err = s.st.GetRuleVersion(r.Context(), p.Key, n, v); err == nil {
			c = &d.Rule
		}
	} else {
		c, err = s.st.GetRule(r.Context(), p.Key, n)
	}
	if err != nil {
		s.webStoreErr(w, err)
		return
	}
	if c.Project != p.ID || c.Number != n {
		target := rulePath(c)
		if ver != "" {
			target += "/" + ver
		}
		http.Redirect(w, r, withQuery(target, r), http.StatusFound)
		return
	}
	s.spaShell(w, r)
}

// rulePath is a rule's canonical page.
func rulePath(c *model.Rule) string {
	return fmt.Sprintf("/projects/%s/rule/%d", c.Project, c.Number)
}

// ruleRefRedirect handles GET /rules/{ref}: the resolving redirect the
// autolinker targets, the counterpart of /docs/ref/.
func (s *server) ruleRefRedirect(w http.ResponseWriter, r *http.Request) {
	ref, ok := designdoc.ParseRuleRef(r.PathValue("ref"))
	if !ok {
		webErr(w, http.StatusNotFound, "not found")
		return
	}
	p, err := s.st.ProjectByKey(r.Context(), ref.Key)
	if err != nil {
		webErr(w, http.StatusNotFound, "not found")
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/projects/%s/rule/%d", p.ID, ref.Number), http.StatusFound)
}
