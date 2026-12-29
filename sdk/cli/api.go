package cli

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/zhangsen0/nexpanel/sdk"
)

func runPluginAPI(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: nexpanel plugin api <list|explain> [flags]")
		return 2
	}
	switch args[0] {
	case "list":
		return runAPIList(args[1:], stdout, stderr)
	case "explain":
		return runAPIExplain(args[1:], stdout, stderr)
	case "help", "-h", "--help":
		fmt.Fprintln(stdout, "usage: nexpanel plugin api list [--json]\n       nexpanel plugin api explain <capability> [--json]")
		return 0
	default:
		return failf(stderr, "unknown api command %q", args[0])
	}
}

func runAPIList(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("plugin api list", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print the raw host-api.schema.json")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "Usage: nexpanel plugin api list [--json]")
		fs.PrintDefaults()
	}
	positional, code := parseFlags(fs, args, stderr)
	if code >= 0 {
		return code
	}
	if len(positional) != 0 {
		fs.Usage()
		return 2
	}
	schema := sdk.MustHostAPISchema()
	if *asJSON {
		stdout.Write(sdk.HostAPISchemaJSON)
		if len(sdk.HostAPISchemaJSON) == 0 || sdk.HostAPISchemaJSON[len(sdk.HostAPISchemaJSON)-1] != '\n' {
			fmt.Fprintln(stdout)
		}
		return 0
	}
	fmt.Fprintf(stdout, "NexPanel Host API %s (schema %d)\n\n", schema.APIVersion, schema.SchemaVersion)
	fmt.Fprintln(stdout, "Host calls:")
	for _, c := range schema.CallForms {
		fmt.Fprintf(stdout, "  %-24s %s\n", c.Name, c.Signature)
	}
	fmt.Fprintln(stdout, "\nCapabilities:")
	tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "  CAPABILITY\tRISK\tCONFIRM\tOPERATIONS")
	for _, c := range schema.Capabilities {
		ops := make([]string, 0, len(c.Operations))
		for _, op := range c.Operations {
			ops = append(ops, op.Name)
		}
		fmt.Fprintf(tw, "  %s\t%s\t%t\t%s\n", c.ID, c.Risk, c.RequiresConfirmation, strings.Join(ops, ", "))
	}
	tw.Flush()
	fmt.Fprintln(stdout, "\nUse `nexpanel plugin api explain <capability>` for arguments, examples and errors.")
	return 0
}

func prettyRaw(raw json.RawMessage) string {
	if len(raw) == 0 {
		return "{}"
	}
	var buf bytes.Buffer
	if err := json.Indent(&buf, raw, "", "  "); err != nil {
		return string(raw)
	}
	return buf.String()
}

func runAPIExplain(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("plugin api explain", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print the capability as JSON")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "Usage: nexpanel plugin api explain <capability> [--json]")
		fs.PrintDefaults()
	}
	positional, code := parseFlags(fs, args, stderr)
	if code >= 0 {
		return code
	}
	if len(positional) != 1 {
		fs.Usage()
		return 2
	}
	schema := sdk.MustHostAPISchema()
	name := positional[0]
	if cap, ok := schema.Capability(name); ok {
		if *asJSON {
			out, _ := json.MarshalIndent(cap, "", "  ")
			fmt.Fprintln(stdout, string(out))
			return 0
		}
		fmt.Fprintf(stdout, "Capability: %s\n", cap.ID)
		fmt.Fprintf(stdout, "Title: %s\n", cap.Title)
		fmt.Fprintf(stdout, "Description: %s\n", cap.Description)
		fmt.Fprintf(stdout, "Risk: %s (requires confirmation: %t)\n", cap.Risk, cap.RequiresConfirmation)
		if cap.Provider {
			fmt.Fprintln(stdout, "Provider: plugin")
		}
		fmt.Fprintf(stdout, "Platforms: %s\n", strings.Join(cap.Platforms, ", "))
		fmt.Fprintf(stdout, "Permission: declare %q in plugin.json capabilities; declaration is a request, not a grant.\n", cap.ID)
		fmt.Fprintln(stdout, "\nOperations:")
		for _, op := range cap.Operations {
			fmt.Fprintf(stdout, "  - %s: %s\n", op.Name, op.Description)
			fmt.Fprintf(stdout, "    returns: %s\n", op.Returns)
			fmt.Fprintf(stdout, "    args_schema: %s\n", prettyRaw(op.ArgsSchema))
			fmt.Fprintf(stdout, "    example_args: %s\n", string(op.ExampleArgs))
			if len(op.Errors) > 0 {
				fmt.Fprintf(stdout, "    errors: %s\n", strings.Join(op.Errors, ", "))
			}
		}
		fmt.Fprintln(stdout, "\nExamples:")
		for _, ex := range cap.Examples {
			fmt.Fprintf(stdout, "  %s\n", ex)
		}
		return 0
	}
	for _, c := range schema.CallForms {
		if c.Name == name {
			if *asJSON {
				out, _ := json.MarshalIndent(c, "", "  ")
				fmt.Fprintln(stdout, string(out))
				return 0
			}
			fmt.Fprintf(stdout, "%s\n  signature: %s\n  %s\n", c.Name, c.Signature, c.Description)
			return 0
		}
	}
	return failf(stderr, "unknown capability or host call %q (run `nexpanel plugin api list`)", name)
}
