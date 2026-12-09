// Command t3aw is the T3 Code Agentic Worker.
package main

import (
	"context"
	"fmt"
	"os"
	"runtime/debug"

	"github.com/u-nik/t3-code-agentic-worker/internal/cli"
)

// Set by GoReleaser via -ldflags.
var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

func main() {
	if version == "dev" {
		if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
			version = info.Main.Version // go install …@vX.Y.Z
		}
	}
	root := cli.New(cli.BuildInfo{Version: version, Commit: commit, Date: date})
	if err := root.ExecuteContext(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}
