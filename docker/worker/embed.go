// Package worker holds the scripts that run inside a sandbox of an unattended
// run (WL-SPEC-86). The Dockerfile beside them copies them into the worker
// image. internal/runner/sandbox embeds them too: its exporter feeds
// export.sh to a container, so the script always matches the runner that reads
// its output, and its process launcher runs them without an image.
//
// They are scripts and not an executable of their own because WL-REQ-15 closes
// the list of executables. They need bash, git and python3, nothing else.
package worker

import "embed"

// Files holds worker.sh, forward.py, result.py, services.sh, export.sh and the
// stand-in agent, standin.py.
//
//go:embed *.sh *.py
var Files embed.FS
