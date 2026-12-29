// Command nexpanel is the NexPanel developer CLI: plugin scaffolding,
// compilation, testing, packaging, validation, menu preview and dev host.
// It is a development-time tool and is not deployed to target VPS hosts.
package main

import (
	"os"

	"github.com/zhangsen0/nexpanel/sdk/cli"
)

func main() {
	os.Exit(cli.Run(os.Args[1:], os.Stdout, os.Stderr))
}
