package cli

import "errors"

// What a lode command run for a caller on another machine (the MCP lode
// tool, WL-REQ-1862) reports when it does not run. internal/cmd returns these
// and internal/mcp reads them; neither imports the other.

// ErrNoProject is what a command that needs a project returns when nothing
// named one. The MCP lode tool answers it with project_required (WL-REQ-1828).
var ErrNoProject = errors.New(`no project: pass --project or --repo, set current_project in .worklode/config.toml or ~/.config/worklode/config.toml, or map this repo with "lode project repo add"`)

// RemoteErrorKind says why a remote caller's command did not run.
type RemoteErrorKind int

const (
	// RemoteRefused: the command needs the caller's machine (WL-REQ-1863).
	RemoteRefused RemoteErrorKind = iota + 1
	// RemoteInvalid: a flag names a path on the caller's machine, or a value
	// the server cannot use (WL-REQ-1862).
	RemoteInvalid
	// RemoteOtherProject: --project or --repo names a project other than the
	// one the caller confirmed (WL-REQ-1828).
	RemoteOtherProject
)

// RemoteError is why a remote caller's command did not run.
type RemoteError struct {
	Kind RemoteErrorKind
	Msg  string
	// Project is what --project or --repo named, for RemoteOtherProject.
	Project string
}

func (e *RemoteError) Error() string { return e.Msg }
