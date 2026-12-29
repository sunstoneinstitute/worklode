// Command lode is the Sunstone Institute work tracker CLI.
package main

import (
	"os"

	"github.com/sunstoneinstitute/worklode/internal/cmd"
)

func main() {
	os.Exit(cmd.Main())
}
