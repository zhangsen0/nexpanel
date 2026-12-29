// Command nxc compiles a NexScript (.nxs) source file into an NVM (.nvm)
// module. It is a development-time tool: target hosts only run the core's
// embedded VM and never need nxc installed.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/zhangsen0/nexpanel/internal/plugin/nvm"
	"github.com/zhangsen0/nexpanel/sdk/nexscript"
)

const version = "0.1.0"

func main() {
	os.Exit(run(os.Args[1:]))
}

// canonicalSourceName returns the path persisted in the NVM source map. For
// files inside a plugin project (the nearest ancestor with plugin.json) it is
// the project-relative path such as "source/main.nxs", so building the same
// plugin via nxc or via `nexpanel plugin build` produces identical modules.
func canonicalSourceName(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		return filepath.Base(path)
	}
	dir := filepath.Dir(abs)
	for {
		if _, err := os.Stat(filepath.Join(dir, "plugin.json")); err == nil {
			if rel, err := filepath.Rel(dir, abs); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return filepath.ToSlash(rel)
			}
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return filepath.Base(path)
}

func run(args []string) int {
	fs := flag.NewFlagSet("nxc", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	out := fs.String("o", "", "output .nvm file (default: input with .nvm extension)")
	check := fs.Bool("check", false, "compile and validate without writing output")
	showVersion := fs.Bool("version", false, "print version and exit")
	quiet := fs.Bool("quiet", false, "suppress success summary")
	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, "Usage: nxc [-o module.nvm] [-check] [-quiet] <source.nxs>\n\n")
		fmt.Fprintf(os.Stderr, "Compile NexScript into a NexPanel VM module.\n\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *showVersion {
		fmt.Printf("nxc %s\n", version)
		return 0
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return 2
	}
	src := fs.Arg(0)
	if !strings.EqualFold(filepath.Ext(src), ".nxs") {
		fmt.Fprintf(os.Stderr, "nxc: input must be a .nxs file: %s\n", src)
		return 2
	}
	srcBytes, err := os.ReadFile(src)
	if err != nil {
		fmt.Fprintf(os.Stderr, "nxc: %v\n", err)
		return 1
	}
	mod, err := nexscript.Compile(srcBytes, canonicalSourceName(src))
	if err != nil {
		fmt.Fprintf(os.Stderr, "nxc: %s\n", nexscript.FormatError(err))
		return 1
	}
	if verr := nvm.Validate(mod); verr != nil {
		fmt.Fprintf(os.Stderr, "nxc: generated module failed NVM validation: %s\n", verr.Error())
		return 1
	}
	if *check {
		if !*quiet {
			fmt.Printf("%s: ok (%d function(s), %d constant(s), %d bytecode bytes)\n", src, len(mod.Functions), len(mod.Constants), codeSize(mod))
		}
		return 0
	}
	raw, err := nvm.Encode(mod)
	if err != nil {
		fmt.Fprintf(os.Stderr, "nxc: encode failed: %v\n", err)
		return 1
	}
	dst := *out
	if dst == "" {
		dst = strings.TrimSuffix(src, filepath.Ext(src)) + ".nvm"
	}
	if dir := filepath.Dir(dst); dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			fmt.Fprintf(os.Stderr, "nxc: %v\n", err)
			return 1
		}
	}
	if err := os.WriteFile(dst, raw, 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "nxc: %v\n", err)
		return 1
	}
	if !*quiet {
		fmt.Printf("compiled %s -> %s (%d function(s), %d constant(s), %d bytes)\n", src, dst, len(mod.Functions), len(mod.Constants), len(raw))
	}
	return 0
}

func codeSize(m *nvm.Module) int {
	n := 0
	for i := range m.Functions {
		n += len(m.Functions[i].Code)
	}
	return n
}
