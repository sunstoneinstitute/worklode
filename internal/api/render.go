// render.go holds the reference a document's web address is built from. The
// pages themselves are the web app's (web/app), so no handler renders one.
package api

import (
	"strconv"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// docWebRef is a document's direct cockpit reference: the cross-corpus
// shorthand, which every kind now carries (WL-REQ-122).
func docWebRef(d model.Doc, projectKey string) string {
	return projectKey + "-" + strings.ToUpper(d.Kind) + "-" + strconv.Itoa(d.Number)
}
