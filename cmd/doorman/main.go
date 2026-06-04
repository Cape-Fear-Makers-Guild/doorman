// Command doorman reconciles Wix membership into Google Workspace and UniFi Access.
package main

import (
	"context"
	"fmt"
	"os"

	"github.com/cfmakers/doorman/internal/cli"
)

func main() {
	if err := cli.NewRootCmd().ExecuteContext(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}
