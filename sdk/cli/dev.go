package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"

	"github.com/zhangsen0/nexpanel/tools/devhost"
)

func runPluginDev(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("plugin dev", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("dir", ".", "plugin project directory")
	addr := fs.String("addr", "127.0.0.1:8090", "loopback address for the local dev host")
	osName := fs.String("os", "linux-debian", "mock OS profile (for example linux-debian, ubuntu, alpine, rhel, windows)")
	builtin := fs.Bool("builtin", false, "treat the plugin as a builtin core.* plugin")
	realOS := fs.Bool("real-os", false, "not supported by this dev host: it never performs real system changes")
	confirmRisk := fs.Bool("confirm-risk", false, "confirmation flag for --real-os (unused by the safe mock host)")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "Usage: nexpanel plugin dev [--dir=.] [--addr=127.0.0.1:8090] [--os=linux-debian] [--builtin]")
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
	if *realOS {
		return failf(stderr, "--real-os is not supported by this SDK build; plugin dev always uses deterministic Mock Host data and never modifies the developer machine%s", func() string {
			if *confirmRisk {
				return " (even with --confirm-risk)"
			}
			return ""
		}())
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	err := devhost.Serve(ctx, devhost.Options{
		ProjectDir: *dir,
		Addr:       *addr,
		OS:         *osName,
		Builtin:    *builtin,
		Stdout:     stdout,
	})
	if err != nil {
		return failf(stderr, "%v", err)
	}
	return 0
}
