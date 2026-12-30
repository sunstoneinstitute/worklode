package api

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

// loginPagesFixture renders every page of loginpages.go, with names that need
// escaping.
func loginPagesFixture() map[string]*httptest.ResponseRecorder {
	out := map[string]*httptest.ResponseRecorder{}
	render := func(name string, f func(w http.ResponseWriter)) {
		rr := httptest.NewRecorder()
		f(rr)
		out[name] = rr
	}
	render("code", func(w http.ResponseWriter) { renderCLICode(w, `o'<b>brien`, "c0de") })
	render("consent", func(w http.ResponseWriter) {
		renderConsent(w, `o'<b>brien`, "the Worklode connector in claude.ai", "c0n5ent")
	})
	render("error", func(w http.ResponseWriter) { webErr(w, http.StatusNotFound, `no <b>task</b> here`) })
	render("not found", func(w http.ResponseWriter) { webErr(w, http.StatusNotFound, "not found") })
	render("login error", func(w http.ResponseWriter) { loginErr(w, http.StatusBadGateway, "no answer") })
	return out
}

var (
	styleElement  = regexp.MustCompile(`(?s)<style>(.*?)</style>`)
	scriptElement = regexp.MustCompile(`(?s)<script>(.*?)</script>`)
)

// Each page's policy allows exactly the style and script element it carries. A
// hash that misses leaves the page unstyled or the Copy button dead, which no
// other Go test would notice.
func TestLoginPagesMatchTheirPolicy(t *testing.T) {
	t.Parallel()
	for name, rr := range loginPagesFixture() {
		body, csp := rr.Body.String(), rr.Header().Get("Content-Security-Policy")
		for _, want := range []string{"default-src 'none'", "base-uri 'none'", "frame-ancestors 'none'"} {
			if !strings.Contains(csp, want) {
				t.Errorf("%s: policy %q lacks %s", name, csp, want)
			}
		}
		for kind, re := range map[string]*regexp.Regexp{"style-src": styleElement, "script-src": scriptElement} {
			var want []string
			for _, m := range re.FindAllStringSubmatch(body, -1) {
				want = append(want, cspHash(m[1]))
			}
			var got []string
			for _, d := range strings.Split(csp, "; ") {
				if src, ok := strings.CutPrefix(d, kind+" "); ok {
					got = strings.Fields(src)
				}
			}
			if !slices.Equal(got, want) {
				t.Errorf("%s: %s allows %v, the page carries %v", name, kind, got, want)
			}
		}
		if strings.Contains(body, " style=") || strings.Contains(body, " src=") {
			t.Errorf("%s: an inline style or a loaded file, which the policy drops:\n%s", name, body)
		}
		if got := rr.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("%s: Cache-Control = %q; want no-store", name, got)
		}
		if strings.Contains(body, "<b>") {
			t.Errorf("%s: a value reached the page unescaped", name)
		}
	}
}

// The consent page's two answers redirect to the client. A browser applies
// form-action to those redirects, so naming one would stop both.
func TestConsentPagePolicyLeavesFormActionOpen(t *testing.T) {
	t.Parallel()
	pages := loginPagesFixture()
	if csp := pages["consent"].Header().Get("Content-Security-Policy"); strings.Contains(csp, "form-action") {
		t.Errorf("consent policy = %q; form-action blocks the redirect to the client", csp)
	}
	for _, name := range []string{"code", "error"} {
		if csp := pages[name].Header().Get("Content-Security-Policy"); !strings.Contains(csp, "form-action 'none'") {
			t.Errorf("%s policy = %q; want form-action 'none'", name, csp)
		}
	}
}

// What the pages say (WL-REQ-58, WL-REQ-1838).
func TestLoginPagesText(t *testing.T) {
	t.Parallel()
	const actor = "o&#39;&lt;b&gt;brien"
	for name, want := range map[string][]string{
		"code": {
			"<title>worklode: finish signing in</title>", "Signed in as " + actor, ">c0de</code>",
			"It can be used once, and expires in 5 minutes.", "<kbd>lode login</kbd>",
			// Hidden until the script that makes it work has run
			`data-copy="cli-code" hidden>Copy</button>`,
			"You can close this tab once the terminal accepts it.",
		},
		"consent": {
			"<title>worklode: connect</title>", "Signed in as " + actor,
			"Allow the Worklode connector in claude.ai to use Worklode as " + actor + "?",
			`<form method="post" action="/oauth/consent">`,
			`<input type="hidden" name="consent_id" value="c0n5ent">`,
			`<button type="submit" class="primary" name="decision" value="allow">Allow</button>`,
			`<button type="submit" name="decision" value="deny">Deny</button>`,
		},
		"error": {
			"<title>worklode: page not found</title>", "<h1>Page not found</h1>",
			"No &lt;b&gt;task&lt;/b&gt; here.", `<a href="/">Go to Worklode</a>`, "Error 404",
		},
		"not found": {"<h1>Page not found</h1>", "<p>There is nothing at this address.</p>"},
		"login error": {
			"<h1>You are not signed in</h1>", "No answer.", `<a href="/auth/login">Sign in again</a>`, "Error 502",
		},
	} {
		body := loginPagesFixture()[name].Body.String()
		for _, s := range want {
			if !strings.Contains(body, s) {
				t.Errorf("%s: no %q in:\n%s", name, s, body)
			}
		}
	}
}

func TestLoginFont(t *testing.T) {
	t.Parallel()
	if got := loginFont(fstest.MapFS{"index.html": {}}); got != "" {
		t.Errorf("a binary with no web build declares %q", got)
	}
	const name = "static/dm-sans-latin-wght-normal-Xz1.woff2"
	if got := loginFont(fstest.MapFS{name: {}}); !strings.Contains(got, `url("/`+name+`")`) {
		t.Errorf("font = %q; want the build's %s", got, name)
	}
}

func TestSentence(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"not found":               "Not found.",
		"redirect_uri is missing": "redirect_uri is missing",
		"already one.":            "Already one.",
		"":                        "",
	} {
		if got := sentence(in); got != want {
			t.Errorf("sentence(%q) = %q; want %q", in, got, want)
		}
	}
}
