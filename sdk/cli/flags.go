package cli

import (
	"flag"
	"fmt"
	"io"
	"strings"
)

// reorderFlags allows flags to appear before or after positional arguments,
// matching common CLI usage such as `plugin init my-plugin --template=crud`.
// It returns the flag tokens (in original order) and the positional arguments.
func reorderFlags(fs *flag.FlagSet, args []string) (flags []string, positional []string) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			positional = append(positional, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") && a != "-" {
			flags = append(flags, a)
			name := strings.TrimLeft(a, "-")
			if idx := strings.Index(name, "="); idx >= 0 {
				continue
			}
			f := fs.Lookup(name)
			if f == nil {
				continue
			}
			if bf, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && bf.IsBoolFlag() {
				continue
			}
			if i+1 < len(args) {
				flags = append(flags, args[i+1])
				i++
			}
			continue
		}
		positional = append(positional, a)
	}
	return flags, positional
}

// parseFlags parses flags anywhere in args. It returns the positional
// arguments or an exit code (0 for -h/--help, 2 for a parse error).
func parseFlags(fs *flag.FlagSet, args []string, stderr io.Writer) ([]string, int) {
	flagArgs, positional := reorderFlags(fs, args)
	if err := fs.Parse(flagArgs); err != nil {
		if err == flag.ErrHelp {
			return nil, 0
		}
		return nil, 2
	}
	return positional, -1
}

func failf(stderr io.Writer, format string, args ...any) int {
	fmt.Fprintf(stderr, "nexpanel: "+format+"\n", args...)
	return 1
}
