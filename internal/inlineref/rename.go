package inlineref

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/refkind"
)

// Renames maps an old ref to the ref that replaced it (WL-REQ-1945):
// "WL-7" → "WL-912", "WL-REQ-15" → "WL-REQ-2000", "WL-SPEC-9" → "DP-SPEC-3".
// A rule is matched under every rule infix, so a key written WL-RULE-15
// finds a citation spelled WL-REQ-15 and the other way round.
type Renames map[string]string

// canon is the key a ref is looked up under: a rule's infix is folded to
// RULE, because every rule infix names one rule (WL-REQ-1642).
func canon(key, infix string, number int64) string {
	if t, _ := refkind.Lookup(infix); t == refkind.Rule {
		infix = refkind.RULE
	}
	if infix == "" {
		return key + "-" + strconv.FormatInt(number, 10)
	}
	return key + "-" + infix + "-" + strconv.FormatInt(number, 10)
}

// canonRef folds a spelled ref ("WL-REQ-15", "WL-7") to its lookup key.
func canonRef(ref string) (string, bool) {
	if m := nodeFull.FindStringSubmatch(ref); m != nil {
		n, err := strconv.ParseInt(m[3], 10, 64)
		return canon(m[1], m[2], n), err == nil
	}
	if m := taskFull.FindStringSubmatch(ref); m != nil {
		n, err := strconv.ParseInt(m[2], 10, 64)
		return canon(m[1], "", n), err == nil
	}
	return "", false
}

// lookup is the folded form of r, for the rewrite.
func (r Renames) lookup() map[string]string {
	out := make(map[string]string, len(r))
	for from, to := range r {
		if k, ok := canonRef(from); ok {
			out[k] = to
		}
	}
	return out
}

// Keys is every project key a Renames' old refs carry, the set Scan needs
// to recognise a bare task id when the caller knows no other keys.
func (r Renames) Keys() map[string]bool {
	out := map[string]bool{}
	for from := range r {
		if m := nodeFull.FindStringSubmatch(from); m != nil {
			out[m[1]] = true
		} else if m := taskFull.FindStringSubmatch(from); m != nil {
			out[m[1]] = true
		}
	}
	return out
}

// renameable reports whether a rename rewrites h (WL-REQ-1947). Unlike
// Normalize it rewrites a literal citation, because the ref it spells has one
// meaning; a keyword form and a URL with no scheme and host are short forms
// and stay as written, since the alias still resolves them.
func renameable(h Hit) bool {
	switch h.Form {
	case FormKeyword:
		return false
	case FormURL:
		return h.Absolute
	}
	return true
}

// Rename rewrites every citation of an old ref in text to its new ref and
// returns the new text and the number of citations rewritten (WL-REQ-1947).
// keys is the set of project keys a bare <KEY>-<n> counts as a task id for;
// the keys of renames are always added. Fenced code is left alone, as Scan
// skips it, and no line is added or removed.
func Rename(text string, renames Renames, keys map[string]bool) (string, int) {
	if len(renames) == 0 || text == "" {
		return text, 0
	}
	all := renames.Keys()
	for k := range keys {
		all[k] = true
	}
	m := renames.lookup()
	hits := Scan(text, all)
	lines := strings.Split(text, "\n")
	count := 0
	for i := len(hits) - 1; i >= 0; i-- {
		h := hits[i]
		if !renameable(h) {
			continue
		}
		repl, ok := renameHit(h, m)
		if !ok {
			continue
		}
		l := lines[h.Line-1]
		// An autolink <url> becomes a plain ref, as Normalize writes it.
		start, end := span(l, h)
		lines[h.Line-1] = l[:start] + repl + l[end:]
		count++
	}
	return strings.Join(lines, "\n"), count
}

// renameHit is the text that replaces h, or false when h names no renamed
// ref.
func renameHit(h Hit, m map[string]string) (string, bool) {
	key := h.Key
	if key == "" {
		return "", false
	}
	to, renamed := m[canon(key, h.Infix, h.Number)]
	ref := h.Key + "-" + strconv.FormatInt(h.Number, 10)
	if h.Infix != "" {
		ref = h.Key + "-" + h.Infix + "-" + strconv.FormatInt(h.Number, 10)
	}
	if renamed {
		ref = to
	}
	// A #rule-<n> fragment names a rule of the doc's project; it follows that
	// rule when it was renumbered within the project the doc now lives in.
	fragment := ""
	switch {
	case h.Anchor != "":
		fragment = "#" + h.Anchor
	case h.RuleFragment != 0:
		n := h.RuleFragment
		if rt, ok := m[canon(key, refkind.RULE, n)]; ok {
			if rm := nodeFull.FindStringSubmatch(rt); rm != nil && rm[1] == keyOf(ref) {
				n, _ = strconv.ParseInt(rm[3], 10, 64)
				renamed = true
			}
		}
		fragment = "#rule-" + strconv.FormatInt(n, 10)
	}
	if !renamed {
		return "", false
	}
	switch {
	case h.Form != FormURL:
		return ref + fragment, true
	case h.LinkText != "":
		return "[" + renameText(h.LinkText, m) + "](" + ref + fragment + ")", true
	}
	return ref + fragment, true
}

// keyOf is the project key a ref starts with.
func keyOf(ref string) string {
	k, _, _ := strings.Cut(ref, "-")
	return k
}

var tokenRef = regexp.MustCompile(`\b` + refkind.KeyPattern + `-(?:(?:` + allInfixes + `)-)?\d+\b`)

// renameText rewrites the refs spelled in a link's text, so
// [WL-7](https://…/tasks/WL-7) keeps text and target in step.
func renameText(text string, m map[string]string) string {
	return tokenRef.ReplaceAllStringFunc(text, func(s string) string {
		if k, ok := canonRef(s); ok {
			if to, ok := m[k]; ok {
				return to
			}
		}
		return s
	})
}
