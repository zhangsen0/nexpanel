package osadapter

import "time"

// Options are the platform independent construction options passed to New.
//
// DataDir is the panel data directory. Adapters may use it as the working
// directory for spawned tools; the mock uses it as its confined filesystem
// root.
//
// AllowPackageInstall enables the narrow package.install implementation (Linux
// apt-get only). It is false by default and high-risk: installation must still
// be approved and audited by the core.
//
// CommandTimeout bounds external commands. Zero selects the adapter default.
type Options struct {
	DataDir             string
	AllowPackageInstall bool
	CommandTimeout      time.Duration
}
