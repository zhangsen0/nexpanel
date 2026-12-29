package github

import (
	"slices"
	"strings"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

// ResolveOptions selects a plugin version for a core/platform combination.
type ResolveOptions struct {
	// CoreVersion is the running core version. Empty skips the min core
	// version check.
	CoreVersion string
	// Platform is "linux/amd64", "linux/arm64" or "windows/amd64". Empty
	// skips the platform check.
	Platform string
	// Channel is "stable" or "beta". Empty prefers stable and falls back to
	// beta only when no stable version is compatible.
	Channel string
	// Version pins an exact SemVer version (still subject to channel,
	// platform and core compatibility checks when those are set).
	Version string
}

// VersionCompatible reports whether v supports platform and is acceptable to
// coreVersion. Empty platform/coreVersion skip the respective check.
func VersionCompatible(v RecordVersion, coreVersion, platform string) bool {
	if platform != "" && !slices.Contains(v.Platforms, platform) {
		return false
	}
	if coreVersion != "" {
		if !semverRe.MatchString(coreVersion) || !semverRe.MatchString(v.MinCoreVersion) {
			return false
		}
		if CompareSemver(coreVersion, v.MinCoreVersion) < 0 {
			return false
		}
	}
	return true
}

// ResolveVersion selects the best compatible version from a record:
//   - a pinned Version must match exactly;
//   - a requested Channel restricts selection to that channel;
//   - otherwise stable is preferred, and beta is used only when no stable
//     version is compatible;
//   - within the chosen channel the highest SemVer wins (pre-releases sort
//     below their release per SemVer).
func ResolveVersion(rec *Record, opts ResolveOptions) (*RecordVersion, error) {
	if rec == nil {
		return nil, errs.Invalid("record is nil")
	}
	if opts.Channel != "" && opts.Channel != "stable" && opts.Channel != "beta" {
		return nil, errs.Invalid("channel must be stable or beta")
	}
	if opts.Version != "" && !semverRe.MatchString(opts.Version) {
		return nil, errs.Invalid("version %q is not SemVer", opts.Version)
	}
	var bestStable, bestBeta, pinned *RecordVersion
	for i := range rec.Versions {
		v := &rec.Versions[i]
		if opts.Version != "" && v.Version != opts.Version {
			continue
		}
		if !VersionCompatible(*v, opts.CoreVersion, opts.Platform) {
			continue
		}
		if opts.Version != "" {
			// Exact version requested; channel option still applies below.
			c := *v
			pinned = &c
			continue
		}
		switch v.Channel {
		case "stable":
			if bestStable == nil || CompareSemver(v.Version, bestStable.Version) > 0 {
				c := *v
				bestStable = &c
			}
		case "beta":
			if bestBeta == nil || CompareSemver(v.Version, bestBeta.Version) > 0 {
				c := *v
				bestBeta = &c
			}
		}
	}
	if pinned != nil {
		if opts.Channel != "" && pinned.Channel != opts.Channel {
			return nil, errs.New(errs.PluginIncompatible, "version "+pinned.Version+" is not in channel "+opts.Channel)
		}
		return pinned, nil
	}
	if opts.Version != "" {
		return nil, errs.New(errs.PluginIncompatible, "no compatible version matches "+opts.Version)
	}
	switch opts.Channel {
	case "stable":
		if bestStable != nil {
			return bestStable, nil
		}
		return nil, errs.New(errs.PluginIncompatible, "no compatible stable version")
	case "beta":
		if bestBeta != nil {
			return bestBeta, nil
		}
		return nil, errs.New(errs.PluginIncompatible, "no compatible beta version")
	default:
		if bestStable != nil {
			return bestStable, nil
		}
		if bestBeta != nil {
			return bestBeta, nil
		}
		return nil, errs.New(errs.PluginIncompatible, "no compatible version for core "+opts.CoreVersion+" on "+opts.Platform)
	}
}

// IsPrerelease reports whether a SemVer string carries a pre-release suffix.
func IsPrerelease(version string) bool {
	if i := strings.IndexByte(version, '+'); i >= 0 {
		version = version[:i]
	}
	return strings.Contains(version, "-")
}
