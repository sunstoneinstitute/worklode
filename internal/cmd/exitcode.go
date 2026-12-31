package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"

	"github.com/spf13/cobra"

	"github.com/sunstoneinstitute/worklode/internal/cli"
)

// exitCodes maps each failure class to lode's exit code (WL-REQ-1965). A
// code never changes meaning; a new class takes a new code.
var exitCodes = map[string]int{
	"other":           1,
	"usage":           2,
	"unauthenticated": 3,
	"forbidden":       4,
	"not_found":       5,
	"conflict":        6,
	"unreachable":     7,
	"server_error":    8,
}

// usageError is a bad command line cobra rejected before any command ran.
type usageError struct{ error }

func (e usageError) Unwrap() error { return e.error }

// Main runs lode with os.Args and returns its exit code.
func Main() int {
	return run(os.Args[1:], os.Stdout, os.Stderr)
}

// run executes one lode command line. A child program's exit status passes
// through unchanged. Any other failure is reported and returns its class's
// code.
func run(args []string, stdout, stderr io.Writer) int {
	root := newRootCmd()
	root.SetArgs(args)
	// Most of what a command prints was written by somebody else.
	stdout, stderr = cli.Printable(stdout), cli.Printable(stderr)
	root.SetOut(stdout)
	root.SetErr(stderr)
	ran := false
	markRun(root, &ran)
	c, err := root.ExecuteC()
	if err == nil {
		return 0
	}
	if code, ok := ExitCode(err); ok {
		return code
	}
	_, code := report(c, args, err, ran, stderr)
	return code
}

// report prints a failed run's error to stderr, plus the WL-REQ-1965 JSON
// failure shape under --json, and returns its class and exit code. ran says
// whether any command's RunE started: an error before that is a usage error.
func report(c *cobra.Command, args []string, err error, ran bool, stderr io.Writer) (class string, code int) {
	if !ran {
		err = usageError{err}
	}
	fmt.Fprintln(stderr, err)
	class, status, code := failure(err)
	// A usage error can stop cobra before it parses --json.
	if jsonOut(c) || slices.Contains(args, "--json") {
		b, _ := json.Marshal(map[string]any{"error": map[string]any{
			"class": class, "status": status, "message": err.Error(),
		}})
		fmt.Fprintln(cli.JSON(stderr), string(b))
	}
	return class, code
}

// markRun sets *ran as any command's RunE starts. cobra parses flags,
// validates arguments and checks required flags before RunE, so an error
// returned while *ran is false is a usage error.
func markRun(c *cobra.Command, ran *bool) {
	if runE := c.RunE; runE != nil {
		c.RunE = func(cmd *cobra.Command, args []string) error {
			*ran = true
			return runE(cmd, args)
		}
	}
	for _, sub := range c.Commands() {
		markRun(sub, ran)
	}
}

// failure is err's class, HTTP status (0 when none) and exit code. A command
// RunRemote will not run for its caller (*cli.RemoteError) is a usage error.
func failure(err error) (class string, status, code int) {
	var ue usageError
	var re *cli.RemoteError
	if errors.As(err, &ue) || errors.As(err, &re) {
		class = "usage"
	} else {
		class, status = cli.ErrorClass(err)
	}
	return class, status, exitCodes[class]
}

// ExitCode returns the exit status of a child process error.
func ExitCode(err error) (int, bool) {
	exitErr, ok := err.(*exec.ExitError)
	if !ok {
		return 0, false
	}
	return childExitCode(exitErr), true
}
