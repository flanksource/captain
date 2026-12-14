package main

import (
	"os"

	"github.com/flanksource/captain/pkg/rootcmd"
	"github.com/spf13/cobra"
)

var (
	version = "dev"
	commit  = "unknown"
	date    = "unknown"
	dirty   = "unknown"
)

func buildInfo() rootcmd.BuildInfo {
	return rootcmd.BuildInfo{Version: version, Commit: commit, Date: date, Dirty: dirty}
}

func main() {
	os.Exit(rootcmd.Main(buildInfo()))
}

// newRootCommand is the real command tree, for the tests in this package.
func newRootCommand() *cobra.Command {
	return rootcmd.New(buildInfo())
}
