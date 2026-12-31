package run

import (
	"slices"
	"strings"
	"time"
)

// Requests are what people want of a change, written on its pull request.
type Requests struct {
	Number int64 `json:"number"` // of the pull request
	// By requested changes last, and At is when. Both are empty when nobody
	// did, and a person had the task taken up again in another way.
	By string    `json:"by,omitempty"`
	At time.Time `json:"at,omitzero"`
	// Comments are what they wrote, oldest first. Left is how many older ones
	// did not fit.
	Comments []Comment `json:"comments,omitempty"`
	Left     int       `json:"left,omitempty"`
	// Reviewers is whether some are from Worklode's review gate, where a reviewer
	// can be an agent. Every agent is told of those, whatever it begins for.
	Reviewers bool `json:"reviewers,omitempty"`
}

// Comment is what one person wrote at one place.
type Comment struct {
	By    string    `json:"by"`
	At    time.Time `json:"at"`
	Where string    `json:"where,omitempty"` // the file and line; empty for one on all of it
	Text  string    `json:"text"`
}

// maxRequests is how much of what people wrote an agent is given, in bytes.
const maxRequests = 16_000

// SetComments takes what people wrote. It drops what no reader of the page
// sees, so that nothing is asked of an agent that the people do not know of,
// and keeps the newest of what is too long.
func (r *Requests) SetComments(all []Comment) {
	all = slices.Clone(all)
	slices.SortStableFunc(all, func(a, b Comment) int { return a.At.Compare(b.At) })
	r.Comments, r.Left = nil, 0
	room := maxRequests
	for i := len(all) - 1; i >= 0; i-- {
		c := all[i]
		c.By, c.Where = oneLine(clean(c.By)), oneLine(clean(c.Where))
		if c.Text = strings.TrimSpace(clean(visible(clean(c.Text)))); c.Text == "" {
			continue
		}
		size := len(c.Text) + len(c.Where) + len(c.By)
		switch {
		case size <= room:
		case len(r.Comments) == 0:
			c.Text = cut(c.Text, max(room-len(c.Where)-len(c.By), 0)) + cutMarker
		default:
			r.Left++
			room = 0 // what is older than one that is left out is left out too
			continue
		}
		room -= size
		r.Comments = append(r.Comments, c)
	}
	slices.Reverse(r.Comments)
}

// Say names who wants something of the change, in a few words.
func (r Requests) Say() string {
	who := r.Who()
	switch {
	case r.By != "":
		return r.By + " requested changes"
	case who != "":
		return who + " wrote on its pull request"
	}
	return ""
}

// Who names everybody who wrote.
func (r Requests) Who() string {
	var who []string
	for _, c := range r.Comments {
		if !slices.Contains(who, c.By) {
			who = append(who, c.By)
		}
	}
	return strings.Join(who, " and ")
}

const noteHeader = "The agent's note for the reviewer:"

// NoteIn returns the note for the reviewer that PRText put into the text of a
// pull request, or nothing.
func NoteIn(body string) string {
	body = strings.ReplaceAll(body, "\r\n", "\n")
	// The last one: only the agent's own text comes before it.
	i := strings.LastIndex(body, "\n"+noteHeader+"\n\n")
	if i < 0 {
		return ""
	}
	var out []string
	for l := range strings.Lines(body[i+len(noteHeader)+3:]) {
		text, quoted := strings.CutPrefix(strings.TrimRight(l, "\n"), ">")
		if !quoted {
			break
		}
		out = append(out, strings.TrimPrefix(text, " "))
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}
