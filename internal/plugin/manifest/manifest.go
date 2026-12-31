// Package manifest defines the signed plugin manifest and its validation
// rules. The schema is versioned by schema_version and api_version.
package manifest

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

const (
	SchemaVersion = 1
	APIVersion    = "1"

	MaxMemoryBytes   = 4 * 1024 * 1024
	MaxFuelPerCall   = 1_000_000
	MaxTimeoutMS     = 1800000
	MaxOutputBytes   = 1 * 1024 * 1024
	MaxNavigationDep = 2
)

// OfficialGroups are the core-owned first level navigation groups. Plugins
// may contribute items to them but may never redefine their title, icon or
// order.
var OfficialGroups = map[string]NavGroup{
	"web":        {ID: "web", Title: "网站管理", Icon: "globe", Order: 100},
	"database":   {ID: "database", Title: "数据库", Icon: "database", Order: 200},
	"files":      {ID: "files", Title: "文件管理", Icon: "folder", Order: 250},
	"system":     {ID: "system", Title: "系统管理", Icon: "server", Order: 300},
	"security":   {ID: "security", Title: "安全", Icon: "shield", Order: 400},
	"monitor":    {ID: "monitor", Title: "监控", Icon: "activity", Order: 500},
	"storage":    {ID: "storage", Title: "存储", Icon: "hard-drive", Order: 600},
	"automation": {ID: "automation", Title: "计划任务", Icon: "clock", Order: 700},
	"software":   {ID: "software", Title: "软件商店", Icon: "box", Order: 800},
}

// IconWhitelist is the only set of icon names a manifest may reference. The
// Shell maps names to its own built-in SVG symbols.
var IconWhitelist = map[string]bool{
	"activity": true, "alert": true, "archive": true, "backup": true, "bell": true,
	"box": true, "boxes": true, "clock": true, "cloud": true, "code": true,
	"container": true, "cpu": true, "database": true, "disk": true, "download": true,
	"file": true, "folder": true, "globe": true, "hard-drive": true, "history": true,
	"home": true, "layers": true, "lock": true, "logs": true, "mail": true,
	"network": true, "package": true, "play": true, "plug": true, "refresh": true,
	"rocket": true, "search": true, "server": true, "settings": true, "shield": true,
	"square": true, "store": true, "task": true, "terminal": true, "trash": true,
	"upload": true, "user": true, "users": true, "wifi": true,
}

type Limits struct {
	MemoryBytes    int64  `json:"memory_bytes,omitempty"`
	FuelPerCall    uint64 `json:"fuel_per_call,omitempty"`
	TimeoutMS      int    `json:"timeout_ms,omitempty"`
	MaxOutputBytes int64  `json:"max_output_bytes,omitempty"`
}

// Effective fills zero values with core defaults, never exceeding hard caps.
func (l Limits) Effective() Limits {
	if l.MemoryBytes <= 0 || l.MemoryBytes > MaxMemoryBytes {
		l.MemoryBytes = MaxMemoryBytes
	}
	if l.FuelPerCall == 0 || l.FuelPerCall > MaxFuelPerCall {
		l.FuelPerCall = MaxFuelPerCall
	}
	if l.TimeoutMS <= 0 || l.TimeoutMS > MaxTimeoutMS {
		l.TimeoutMS = MaxTimeoutMS
	}
	if l.MaxOutputBytes <= 0 || l.MaxOutputBytes > MaxOutputBytes {
		l.MaxOutputBytes = MaxOutputBytes
	}
	return l
}

type Dependency struct {
	ID      string `json:"id"`
	Version string `json:"version"`
}

type NavGroup struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Icon  string `json:"icon"`
	Order int    `json:"order"`
}

type NavItem struct {
	ID                   string   `json:"id"`
	Title                string   `json:"title"`
	TitleKey             string   `json:"title_key,omitempty"`
	Icon                 string   `json:"icon"`
	Route                string   `json:"route"`
	Order                int      `json:"order"`
	RequiredCapabilities []string `json:"required_capabilities,omitempty"`
}

type Navigation struct {
	GroupID string    `json:"group_id,omitempty"`
	Group   *NavGroup `json:"group,omitempty"`
	Items   []NavItem `json:"items"`
}

type UISpec struct {
	Entry      string      `json:"entry"`
	Navigation *Navigation `json:"navigation,omitempty"`
	Routes     []string    `json:"routes,omitempty"`
}

type Manifest struct {
	SchemaVersion  int                     `json:"schema_version"`
	ID             string                  `json:"id"`
	Name           string                  `json:"name"`
	Version        string                  `json:"version"`
	Description    string                  `json:"description"`
	Vendor         string                  `json:"vendor"`
	APIVersion     string                  `json:"api_version"`
	MinCoreVersion string                  `json:"min_core_version"`
	Platforms      []string                `json:"platforms"`
	Entrypoints    map[string]string       `json:"entrypoints"`
	UI             *UISpec                 `json:"ui,omitempty"`
	Capabilities   []string                `json:"capabilities"`
	Provides       []ProvidedCapability    `json:"provides,omitempty"`
	Requires       []CapabilityRequirement `json:"requires,omitempty"`
	Limits         Limits                  `json:"limits"`
	Dependencies   []Dependency            `json:"dependencies,omitempty"`
}

// ProvidedCapability declares one capability that a provider plugin exports to
// other plugins. Entrypoint names a key in the manifest's Entrypoints map.
type ProvidedCapability struct {
	Capability string   `json:"capability"`
	Version    string   `json:"version"`
	Entrypoint string   `json:"entrypoint"`
	Operations []string `json:"operations"`
}

// CapabilityRequirement declares a provider capability that a consumer plugin
// needs. Version is the minimum provider capability version (SemVer) and must
// be satisfied by the active provider.
type CapabilityRequirement struct {
	Capability string `json:"capability"`
	Version    string `json:"version"`
}

// ValidateOptions supplies context needed to validate compatibility.
type ValidateOptions struct {
	CoreVersion       string
	Platform          string
	KnownCapabilities map[string]bool
	// ProviderCapabilities is the set of capabilities that plugins are allowed
	// to export through the provider mechanism. Nil skips the membership check.
	ProviderCapabilities map[string]bool
	// Builtin is retained for embedded test fixtures.
	Builtin bool
	// AllowCoreNamespace permits the reserved core. prefix for official plugins
	// installed from the trusted official market source.
	AllowCoreNamespace bool
}

// Issue is a single manifest validation problem with a JSONPath-like location.
type Issue struct {
	Path    string `json:"path"`
	Message string `json:"message"`
}

// Issues is the list returned by validation.
type Issues []Issue

func (is Issues) Error() string {
	if len(is) == 0 {
		return ""
	}
	parts := make([]string, 0, len(is))
	for _, i := range is {
		parts = append(parts, i.Path+": "+i.Message)
	}
	return strings.Join(parts, "; ")
}

var (
	idRe        = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,127}$`)
	semverRe    = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$`)
	capRe       = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z0-9_]+)+$`)
	fnRe        = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	routeRe     = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
	itemIDRe    = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
	entrypoint  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	operationRe = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
)

// Validate parses and validates raw manifest bytes. Unknown JSON fields are
// rejected to avoid silent typos in security-relevant declarations.
func Validate(raw []byte, opts ValidateOptions) (*Manifest, Issues) {
	var m Manifest
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return nil, Issues{{Path: "$", Message: "invalid JSON: " + err.Error()}}
	}
	return &m, m.Validate(opts)
}

// Validate checks all manifest rules and returns every issue found.
func (m *Manifest) Validate(opts ValidateOptions) Issues {
	var is Issues
	add := func(path, format string, args ...any) {
		is = append(is, Issue{Path: path, Message: fmt.Sprintf(format, args...)})
	}
	if m.SchemaVersion != SchemaVersion {
		add("$.schema_version", "must be %d", SchemaVersion)
	}
	if !idRe.MatchString(m.ID) || strings.Contains(m.ID, "..") {
		add("$.id", "must be a lower-case reverse-domain style identifier")
	}
	if opts.Builtin {
		if !strings.HasPrefix(m.ID, "core.") {
			add("$.id", "builtin plugins must use the core. namespace")
		}
	} else if strings.HasPrefix(m.ID, "core.") && !opts.AllowCoreNamespace {
		add("$.id", "core. namespace is reserved for official market plugins")
	}
	if strings.TrimSpace(m.Name) == "" {
		add("$.name", "is required")
	}
	if !semverRe.MatchString(m.Version) {
		add("$.version", "must be SemVer")
	}
	if strings.TrimSpace(m.Description) == "" {
		add("$.description", "is required")
	}
	if strings.TrimSpace(m.Vendor) == "" {
		add("$.vendor", "is required")
	}
	if m.APIVersion != APIVersion {
		add("$.api_version", "unsupported API version %q", m.APIVersion)
	}
	if !semverRe.MatchString(m.MinCoreVersion) {
		add("$.min_core_version", "must be SemVer")
	} else if opts.CoreVersion != "" && CompareSemver(opts.CoreVersion, m.MinCoreVersion) < 0 {
		add("$.min_core_version", "core %s does not satisfy %s", opts.CoreVersion, m.MinCoreVersion)
	}
	if len(m.Platforms) == 0 {
		add("$.platforms", "must declare at least one verified platform")
	}
	seenPlatform := map[string]bool{}
	for i, p := range m.Platforms {
		if !validPlatform(p) {
			add(fmt.Sprintf("$.platforms[%d]", i), "unsupported platform %q", p)
		}
		if seenPlatform[p] {
			add(fmt.Sprintf("$.platforms[%d]", i), "duplicate platform")
		}
		seenPlatform[p] = true
	}
	if opts.Platform != "" && !seenPlatform[opts.Platform] {
		add("$.platforms", "plugin does not support current platform %s", opts.Platform)
	}
	if len(m.Entrypoints) == 0 {
		add("$.entrypoints", "must declare at least one entrypoint")
	}
	for name, fn := range m.Entrypoints {
		if name == "" {
			add("$.entrypoints", "entrypoint name must not be empty")
		}
		if !entrypoint.MatchString(fn) {
			add("$.entrypoints."+name, "must name an NVM function")
		}
		if fn == "" {
			add("$.entrypoints."+name, "function name is empty")
		}
	}
	seenCaps := map[string]bool{}
	for i, c := range m.Capabilities {
		if !capRe.MatchString(c) {
			add(fmt.Sprintf("$.capabilities[%d]", i), "invalid capability name %q", c)
		}
		if seenCaps[c] {
			add(fmt.Sprintf("$.capabilities[%d]", i), "duplicate capability %q", c)
		}
		seenCaps[c] = true
		if opts.KnownCapabilities != nil && !opts.KnownCapabilities[c] {
			add(fmt.Sprintf("$.capabilities[%d]", i), "unknown capability %q", c)
		}
	}
	is = append(is, m.validateProviders(opts)...)
	if m.Limits.MemoryBytes < 0 || m.Limits.MemoryBytes > MaxMemoryBytes {
		add("$.limits.memory_bytes", "must be between 0 and %d", MaxMemoryBytes)
	}
	if m.Limits.FuelPerCall > MaxFuelPerCall {
		add("$.limits.fuel_per_call", "must not exceed %d", MaxFuelPerCall)
	}
	if m.Limits.TimeoutMS < 0 || m.Limits.TimeoutMS > MaxTimeoutMS {
		add("$.limits.timeout_ms", "must be between 0 and %d", MaxTimeoutMS)
	}
	if m.Limits.MaxOutputBytes < 0 || m.Limits.MaxOutputBytes > MaxOutputBytes {
		add("$.limits.max_output_bytes", "must not exceed %d", MaxOutputBytes)
	}
	for i, d := range m.Dependencies {
		if !idRe.MatchString(d.ID) {
			add(fmt.Sprintf("$.dependencies[%d].id", i), "invalid plugin id")
		}
		if d.Version == "" {
			add(fmt.Sprintf("$.dependencies[%d].version", i), "version constraint is required")
		}
	}
	is = append(is, m.validateUI()...)
	return is
}

// validateProviders checks the provider declaration and consumer requirement
// sections. Both sections are optional so existing manifests remain valid.
func (m *Manifest) validateProviders(opts ValidateOptions) Issues {
	var is Issues
	add := func(path, format string, args ...any) {
		is = append(is, Issue{Path: path, Message: fmt.Sprintf(format, args...)})
	}
	provided := map[string]bool{}
	for i, p := range m.Provides {
		base := fmt.Sprintf("$.provides[%d]", i)
		if !capRe.MatchString(p.Capability) {
			add(base+".capability", "invalid capability name %q", p.Capability)
		}
		if provided[p.Capability] {
			add(base+".capability", "duplicate provided capability %q", p.Capability)
		}
		provided[p.Capability] = true
		if !semverRe.MatchString(p.Version) {
			add(base+".version", "must be SemVer")
		}
		if p.Entrypoint == "" {
			add(base+".entrypoint", "is required")
		} else if _, ok := m.Entrypoints[p.Entrypoint]; !ok {
			add(base+".entrypoint", "entrypoint %q is not declared in entrypoints", p.Entrypoint)
		}
		if len(p.Operations) == 0 {
			add(base+".operations", "must declare at least one operation")
		}
		seenOp := map[string]bool{}
		for j, op := range p.Operations {
			if !operationRe.MatchString(op) {
				add(fmt.Sprintf("%s.operations[%d]", base, j), "invalid operation name %q", op)
			}
			if seenOp[op] {
				add(fmt.Sprintf("%s.operations[%d]", base, j), "duplicate operation %q", op)
			}
			seenOp[op] = true
		}
		if opts.ProviderCapabilities != nil && !opts.ProviderCapabilities[p.Capability] {
			add(base+".capability", "capability %q is not a provider capability", p.Capability)
		}
	}
	required := map[string]bool{}
	for i, r := range m.Requires {
		base := fmt.Sprintf("$.requires[%d]", i)
		if !capRe.MatchString(r.Capability) {
			add(base+".capability", "invalid capability name %q", r.Capability)
		}
		if required[r.Capability] {
			add(base+".capability", "duplicate required capability %q", r.Capability)
		}
		required[r.Capability] = true
		if !semverRe.MatchString(r.Version) {
			add(base+".version", "must be SemVer minimum provider capability version")
		}
		if !seenCapabilities(m.Capabilities, r.Capability) {
			add(base+".capability", "capability %q must also be declared in capabilities for approval", r.Capability)
		}
		if provided[r.Capability] {
			add(base+".capability", "plugin cannot require capability %q that it provides itself", r.Capability)
		}
		if opts.ProviderCapabilities != nil && !opts.ProviderCapabilities[r.Capability] {
			add(base+".capability", "capability %q is not a provider capability", r.Capability)
		}
	}
	if opts.ProviderCapabilities != nil {
		for i, c := range m.Capabilities {
			if opts.ProviderCapabilities[c] && !required[c] {
				add(fmt.Sprintf("$.capabilities[%d]", i), "provider capability %q must also be declared in requires", c)
			}
		}
	}
	return is
}

// CapabilitySatisfies reports whether a provider's capability version meets a
// consumer's minimum required version. A required version of "" is satisfied
// by any valid provider version. Invalid versions never satisfy a non-empty
// requirement.
func CapabilitySatisfies(providerVersion, requiredVersion string) bool {
	if requiredVersion == "" {
		return true
	}
	if !semverRe.MatchString(providerVersion) || !semverRe.MatchString(requiredVersion) {
		return false
	}
	return CompareSemver(providerVersion, requiredVersion) >= 0
}

// Provided returns the provider declaration for capability, if present.
func (m *Manifest) Provided(capability string) (ProvidedCapability, bool) {
	if m == nil {
		return ProvidedCapability{}, false
	}
	for _, p := range m.Provides {
		if p.Capability == capability {
			return p, true
		}
	}
	return ProvidedCapability{}, false
}

func (m *Manifest) validateUI() Issues {
	var is Issues
	add := func(path, format string, args ...any) {
		is = append(is, Issue{Path: path, Message: fmt.Sprintf(format, args...)})
	}
	if m.UI == nil {
		return is
	}
	if m.UI.Entry == "" {
		add("$.ui.entry", "is required when ui is present")
	} else if !safeRelativePath(m.UI.Entry) {
		add("$.ui.entry", "must be a relative path inside the package")
	}
	n := m.UI.Navigation
	if n == nil {
		if len(m.UI.Routes) > 0 {
			add("$.ui.routes", "routes require a navigation declaration")
		}
		return is
	}
	if len(n.Items) == 0 {
		add("$.ui.navigation.items", "must contain at least one page")
	}
	groupID := n.GroupID
	if n.Group != nil {
		if groupID != "" {
			add("$.ui.navigation", "group_id and group are mutually exclusive")
		}
		groupID = n.Group.ID
		if !strings.HasPrefix(groupID, "plugin."+m.ID) {
			add("$.ui.navigation.group.id", "third-party groups must use plugin.%s", m.ID)
		}
		if strings.TrimSpace(n.Group.Title) == "" {
			add("$.ui.navigation.group.title", "is required")
		}
		if !IconWhitelist[n.Group.Icon] {
			add("$.ui.navigation.group.icon", "icon %q is not in the whitelist", n.Group.Icon)
		}
		if n.Group.Order < 0 || n.Group.Order > 10000 {
			add("$.ui.navigation.group.order", "must be between 0 and 10000")
		}
	} else {
		if groupID == "" {
			add("$.ui.navigation.group_id", "is required unless group is declared")
		} else if _, ok := OfficialGroups[groupID]; !ok {
			add("$.ui.navigation.group_id", "unknown official group %q", groupID)
		}
	}
	seenID := map[string]bool{}
	seenRoute := map[string]bool{}
	seenOrder := map[int]string{}
	for i, it := range n.Items {
		p := fmt.Sprintf("$.ui.navigation.items[%d]", i)
		if !itemIDRe.MatchString(it.ID) {
			add(p+".id", "invalid item id")
		}
		if seenID[it.ID] {
			add(p+".id", "duplicate item id %q", it.ID)
		}
		seenID[it.ID] = true
		if strings.TrimSpace(it.Title) == "" && it.TitleKey == "" {
			add(p+".title", "title or title_key is required")
		}
		if !IconWhitelist[it.Icon] {
			add(p+".icon", "icon %q is not in the whitelist", it.Icon)
		}
		if !routeRe.MatchString(it.Route) {
			add(p+".route", "route must be a relative page id")
		}
		if seenRoute[it.Route] {
			add(p+".route", "duplicate route %q", it.Route)
		}
		seenRoute[it.Route] = true
		if it.Order < 0 || it.Order > 10000 {
			add(p+".order", "must be between 0 and 10000")
		}
		if prev, ok := seenOrder[it.Order]; ok {
			add(p+".order", "order %d already used by %q (use stable tie breaking)", it.Order, prev)
		}
		seenOrder[it.Order] = it.ID
		for j, c := range it.RequiredCapabilities {
			if !seenCapabilities(m.Capabilities, c) {
				add(fmt.Sprintf("%s.required_capabilities[%d]", p, j), "capability %q is not declared by the plugin", c)
			}
		}
	}
	declaredRoutes := map[string]bool{}
	for i, r := range m.UI.Routes {
		if !routeRe.MatchString(r) {
			add(fmt.Sprintf("$.ui.routes[%d]", i), "invalid route")
		}
		if declaredRoutes[r] {
			add(fmt.Sprintf("$.ui.routes[%d]", i), "duplicate route")
		}
		declaredRoutes[r] = true
		if !seenRoute[r] {
			add(fmt.Sprintf("$.ui.routes[%d]", i), "route %q is not present in navigation items", r)
		}
	}
	for r := range seenRoute {
		if !declaredRoutes[r] {
			add("$.ui.routes", "navigation route %q is not declared in ui.routes", r)
		}
	}
	return is
}

func seenCapabilities(caps []string, want string) bool {
	for _, c := range caps {
		if c == want {
			return true
		}
	}
	return false
}

func validPlatform(p string) bool {
	switch p {
	case "linux/amd64", "linux/arm64", "windows/amd64":
		return true
	}
	return false
}

// safeRelativePath rejects absolute paths, traversal and platform special
// prefixes. It is deliberately strict because it is used for archive entries
// as well as manifest UI paths.
func safeRelativePath(p string) bool {
	if p == "" || strings.HasPrefix(p, "/") || strings.HasPrefix(p, "\\") {
		return false
	}
	if len(p) >= 2 && p[1] == ':' {
		return false
	}
	clean := strings.ReplaceAll(p, "\\", "/")
	for _, part := range strings.Split(clean, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

// CompareSemver compares two SemVer strings including pre-release ordering.
// It returns -1, 0 or 1. Invalid versions compare as less than valid ones.
func CompareSemver(a, b string) int {
	am, bm := semverRe.FindStringSubmatch(a), semverRe.FindStringSubmatch(b)
	if am == nil || bm == nil {
		if a == b {
			return 0
		}
		return strings.Compare(a, b)
	}
	for i := 1; i <= 3; i++ {
		if c := compareNum(am[i], bm[i]); c != 0 {
			return c
		}
	}
	ap, bp := am[4], bm[4]
	if ap == bp {
		return 0
	}
	if ap == "" {
		return 1
	}
	if bp == "" {
		return -1
	}
	ap, bp = strings.TrimPrefix(ap, "-"), strings.TrimPrefix(bp, "-")
	as, bs := strings.Split(ap, "."), strings.Split(bp, ".")
	for i := 0; i < len(as) && i < len(bs); i++ {
		if as[i] == bs[i] {
			continue
		}
		an, aok := parseUint(as[i])
		bn, bok := parseUint(bs[i])
		if aok && bok {
			if an < bn {
				return -1
			}
			return 1
		}
		if aok != bok {
			if aok {
				return -1
			}
			return 1
		}
		return strings.Compare(as[i], bs[i])
	}
	if len(as) < len(bs) {
		return -1
	}
	if len(as) > len(bs) {
		return 1
	}
	return 0
}

func compareNum(a, b string) int {
	an, _ := parseUint(a)
	bn, _ := parseUint(b)
	if an < bn {
		return -1
	}
	if an > bn {
		return 1
	}
	return 0
}

func parseUint(s string) (uint64, bool) {
	var n uint64
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, false
		}
		n = n*10 + uint64(c-'0')
	}
	return n, true
}

// SortNavigationItems provides the stable order used by the Shell.
func SortNavigationItems(items []NavItem) {
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Order != items[j].Order {
			return items[i].Order < items[j].Order
		}
		if items[i].Title != items[j].Title {
			return items[i].Title < items[j].Title
		}
		return items[i].ID < items[j].ID
	})
}
