// Package prompt writes what an agent of an unattended run is told
// (WL-SPEC-86). It says how to work alone and how to report. The task and its
// rules come from `lode` inside the sandbox, and the way of working from the
// repository itself, so neither is repeated here.
package prompt

import (
	_ "embed"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"text/template"
	"unicode"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/run"
)

//go:embed agent.tmpl
var agentTemplate string

var agent = template.Must(template.New("agent").Option("missingkey=error").Parse(agentTemplate))

// maxLog is how much of a failed check's log an agent gets: its end, where the
// failure is.
const maxLog = 16_000

// Input is what one launch is about.
type Input struct {
	Purpose model.AgentPurpose
	Task    string
	Branch  string
	// DefaultBranch is the default branch as the workspace names it, such as
	// origin/main.
	DefaultBranch string
	// Check is the check that failed. Only a repair has one, unless it is for what
	// a reviewer asked for in Worklode.
	Check *run.Check
	// Requests are what people wrote on the pull request that the task goes on
	// with. Only a build or a resume is told, except of what comes from Worklode's
	// review gate (run.Requests.Reviewers), which every launch is.
	Requests *run.Requests
}

// For returns the prompt for one launch, for runner.Spec.
func For(in Input) (string, error) {
	switch in.Purpose {
	case model.AgentBuild, model.AgentResume, model.AgentRepair, model.AgentRebase:
	default:
		return "", fmt.Errorf("no prompt for purpose %q", in.Purpose)
	}
	if in.Task == "" || in.Branch == "" || in.DefaultBranch == "" {
		return "", errors.New("a prompt needs the task, the branch and the default branch")
	}
	view := struct {
		Input
		Purpose    string
		Fence, Log string
		Asked      string // what people wrote, ready to read
		AskedFence string
		Change     bool // whether all there is to do is what they ask for
	}{Input: in, Purpose: string(in.Purpose)}
	if r := in.Requests; r != nil && len(r.Comments) > 0 && (r.Reviewers || in.Purpose == model.AgentBuild || in.Purpose == model.AgentResume) {
		view.Asked = quote(r)
	}
	if in.Purpose == model.AgentRepair && in.Check != nil {
		view.Log = tail(in.Check.Log)
		view.Fence = fence(view.Log)
	} else if in.Purpose == model.AgentRepair && view.Asked == "" {
		return "", errors.New("a repair needs the check that failed, or what a reviewer asks for")
	}
	view.AskedFence = fence(view.Asked + "\n" + view.Fence) // another one than that of the log
	view.Change = view.Asked != "" && (in.Purpose == model.AgentBuild || in.Purpose == model.AgentRepair && in.Check == nil)
	var b strings.Builder
	if err := agent.Execute(&b, view); err != nil {
		return "", err
	}
	return b.String(), nil
}

// quote returns what people wrote, each under a line that says who and when.
// Every line of theirs is marked, so that none passes for such a line.
func quote(r *run.Requests) string {
	var out []string
	if r.Left > 0 {
		out = append(out, fmt.Sprintf("(%d older comments are left out.)", r.Left))
	}
	for _, c := range r.Comments {
		head := c.By + " wrote on " + c.At.UTC().Format("2006-01-02 15:04 UTC")
		if c.Where != "" {
			head += " about " + c.Where
		}
		out = append(out, head+":\n> "+strings.ReplaceAll(c.Text, "\n", "\n> "))
	}
	return strings.Join(out, "\n\n")
}

// ansi matches terminal colour and cursor codes, which logs are full of.
var ansi = regexp.MustCompile("\x1b\\[[0-9;?]*[ -/]*[@-~]")

// tail returns the end of a log as plain text, from the start of a line.
func tail(log string) string {
	log = ansi.ReplaceAllString(strings.ToValidUTF8(log, "?"), "")
	log = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, log)
	log = strings.TrimSpace(log)
	if len(log) <= maxLog {
		return log
	}
	log = strings.ToValidUTF8(log[len(log)-maxLog:], "")
	if _, rest, ok := strings.Cut(log, "\n"); ok {
		log = rest
	}
	return "(the beginning is left out)\n" + log
}

// fence returns a line of equals signs that is longer than any in the log, so
// the log cannot pretend to end early.
func fence(log string) string {
	line := "====="
	for strings.Contains(log, line) {
		line += "====="
	}
	return line
}
