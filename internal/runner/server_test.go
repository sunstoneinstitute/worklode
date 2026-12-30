package runner_test

import (
	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/runner"
)

// The client of the API is what a runner drives the server with.
var _ runner.Server = (*cli.Client)(nil)
