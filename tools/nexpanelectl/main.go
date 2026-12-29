// Command nexpanelectl is the historical name of the NexPanel developer CLI.
// It shares its implementation with cmd/nexpanel (sdk/cli).
package main

import (
	"os"

	"github.com/zhangsen0/nexpanel/sdk/cli"
)

func main() {
	os.Exit(cli.Run(os.Args[1:], os.Stdout, os.Stderr))
}
