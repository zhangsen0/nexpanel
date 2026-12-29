// Package cli implements the NexPanel developer CLI (nexpanel / nexpanelectl).
// It is a development-time tool that uses only the Go standard library plus
// other NexPanel packages.
package cli

import (
	"fmt"
	"io"
	"runtime"
)

// Version is the developer tooling version. It is intentionally independent
// from the panel core version, though MinCoreVersion defaults to CoreVersion.
const Version = "0.1.0"

// CoreVersion is the core version the SDK currently targets when validating
// manifest min_core_version declarations.
const CoreVersion = "0.1.0"

// Run executes the CLI with the given arguments (excluding argv[0]). It
// returns a process exit code.
func Run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		usage(stdout)
		return 0
	}
	switch args[0] {
	case "help", "-h", "--help":
		usage(stdout)
		return 0
	case "version", "-version", "--version":
		fmt.Fprintf(stdout, "nexpanel developer CLI %s (core target %s, %s)\n", Version, CoreVersion, runtime.Version())
		return 0
	case "plugin":
		return runPlugin(args[1:], stdout, stderr)
	case "market":
		return runMarket(args[1:], stdout, stderr)
	case "user":
		return runUser(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "nexpanel: unknown command %q\n\n", args[0])
		usage(stderr)
		return 2
	}
}

func usage(w io.Writer) {
	fmt.Fprintln(w, `NexPanel developer CLI

Usage:
  nexpanel plugin init <name> [--template=hello] [--dir=.] [--id=...]
  nexpanel plugin dev [--dir=.] [--addr=127.0.0.1:8090] [--os=linux-debian] [--builtin]
  nexpanel plugin test [--dir=.] [--builtin]
  nexpanel plugin build [--dir=.] [--release] [--builtin]
  nexpanel plugin pack [--dir=.] [--release] [--builtin]
  nexpanel plugin validate <dir|package.nxp> [--builtin]
  nexpanel plugin menu validate [--dir=.] [--builtin]
  nexpanel plugin menu preview [--dir=.] [--builtin] [--html] [--no-serve] [--addr=...]
  nexpanel plugin api list [--json]
  nexpanel plugin api explain <capability> [--json]
  nexpanel plugin doctor [--dir=.] [--builtin]
  nexpanel market prepare-publish [--market=official] [--dir=.] [--repository=URL]
                                  [--out=FILE] [--channel=stable] [--key-id=ID] [--key-file=FILE]
  nexpanel user create --data-dir DIR --username USER --password PASS --role ROLE
  nexpanel version

Development tools are not part of the target VPS install: only the core binary
and plugin packages are deployed.`)
}

func flagError(stderr io.Writer, err error) int {
	if err == nil {
		return 0
	}
	if err.Error() == "flag: help requested" {
		return 0
	}
	fmt.Fprintf(stderr, "nexpanel: %v\n", err)
	return 2
}
