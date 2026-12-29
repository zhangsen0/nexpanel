package containers

import (
	"encoding/json"
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

const (
	maxObjectNameLen  = 128
	maxImageRefLen    = 512
	maxHostnameLen    = 253
	maxUserLen        = 128
	maxPathLen        = 4096
	maxCommandArgs    = 1024
	maxCommandArgLen  = 64 * 1024
	maxCommandBytes   = 1 << 20
	maxEnvEntries     = 256
	maxEnvKeyLen      = 256
	maxEnvValueLen    = 8192
	maxLabelEntries   = 256
	maxLabelKeyLen    = 253
	maxLabelValueLen  = 4096
	maxPorts          = 128
	maxVolumes        = 128
	maxListLimit      = 10000
	maxTailLines      = 10000
	maxTimeoutSeconds = 86400
	maxMemoryMB       = 1 << 20 // 1 TiB
	maxCPUs           = 4096.0
)

// containerSpec is the validated create/run specification.
type containerSpec struct {
	image      string
	name       string
	command    []string
	env        map[string]string
	ports      []portSpec
	volumes    []volumeSpec
	labels     map[string]string
	network    string
	restart    string
	privileged bool
	memoryMB   int
	cpus       float64
	hostname   string
	user       string
	workDir    string
}

type portSpec struct {
	host      int
	container int
	protocol  string
}

type volumeSpec struct {
	source   string
	target   string
	readOnly bool
}

// allowArgs rejects any argument key outside the allowed set. It never echoes
// the key back because keys are caller-controlled text.
func allowArgs(operation string, args map[string]any, allowed ...string) *errs.Error {
	if len(args) == 0 {
		return nil
	}
	set := make(map[string]struct{}, len(allowed))
	for _, key := range allowed {
		set[key] = struct{}{}
	}
	for key := range args {
		if _, ok := set[key]; !ok {
			return errs.Invalid("unknown argument for %s", operation)
		}
	}
	return nil
}

func hasUnknownKeys(obj map[string]any, allowed ...string) bool {
	set := make(map[string]struct{}, len(allowed))
	for _, key := range allowed {
		set[key] = struct{}{}
	}
	for key := range obj {
		if _, ok := set[key]; !ok {
			return true
		}
	}
	return false
}

func requiredString(args map[string]any, key string) (string, *errs.Error) {
	v, ok := args[key]
	if !ok {
		return "", errs.Invalid("missing required argument %q", key)
	}
	s, ok := v.(string)
	if !ok {
		return "", errs.Invalid("argument %q must be a string", key)
	}
	return s, nil
}

func optionalString(args map[string]any, key string) (string, bool, *errs.Error) {
	v, ok := args[key]
	if !ok {
		return "", false, nil
	}
	s, ok := v.(string)
	if !ok {
		return "", false, errs.Invalid("argument %q must be a string", key)
	}
	return s, true, nil
}

func optionalBool(args map[string]any, key string) (bool, bool, *errs.Error) {
	v, ok := args[key]
	if !ok {
		return false, false, nil
	}
	b, ok := v.(bool)
	if !ok {
		return false, false, errs.Invalid("argument %q must be a boolean", key)
	}
	return b, true, nil
}

func optionalInt(args map[string]any, key string) (int, bool, *errs.Error) {
	v, ok := args[key]
	if !ok {
		return 0, false, nil
	}
	n, ok := asInt(v)
	if !ok {
		return 0, false, errs.Invalid("argument %q must be an integer", key)
	}
	return n, true, nil
}

const maxIntValue = int(^uint(0) >> 1)

func asInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int8:
		return int(n), true
	case int16:
		return int(n), true
	case int32:
		return int(n), true
	case int64:
		if n < int64(-maxIntValue-1) || n > int64(maxIntValue) {
			return 0, false
		}
		return int(n), true
	case uint:
		if uint64(n) > uint64(maxIntValue) {
			return 0, false
		}
		return int(n), true
	case uint8:
		return int(n), true
	case uint16:
		return int(n), true
	case uint32:
		if uint64(n) > uint64(maxIntValue) {
			return 0, false
		}
		return int(n), true
	case uint64:
		if n > uint64(maxIntValue) {
			return 0, false
		}
		return int(n), true
	case float32:
		return floatToInt(float64(n))
	case float64:
		return floatToInt(n)
	case json.Number:
		f, err := n.Float64()
		if err != nil {
			return 0, false
		}
		return floatToInt(f)
	default:
		return 0, false
	}
}

func floatToInt(f float64) (int, bool) {
	if math.IsNaN(f) || math.IsInf(f, 0) || f != math.Trunc(f) {
		return 0, false
	}
	if f < -float64(maxIntValue)-1 || f >= float64(maxIntValue) {
		return 0, false
	}
	return int(f), true
}

func asFloat(v any) (float64, bool) {
	var f float64
	switch n := v.(type) {
	case int:
		f = float64(n)
	case int8:
		f = float64(n)
	case int16:
		f = float64(n)
	case int32:
		f = float64(n)
	case int64:
		f = float64(n)
	case uint:
		f = float64(n)
	case uint8:
		f = float64(n)
	case uint16:
		f = float64(n)
	case uint32:
		f = float64(n)
	case uint64:
		f = float64(n)
	case float32:
		f = float64(n)
	case float64:
		f = n
	case json.Number:
		parsed, err := n.Float64()
		if err != nil {
			return 0, false
		}
		f = parsed
	default:
		return 0, false
	}
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}

func asStringSlice(v any) ([]string, bool) {
	switch x := v.(type) {
	case []string:
		return append([]string(nil), x...), true
	case []any:
		out := make([]string, 0, len(x))
		for _, item := range x {
			s, ok := item.(string)
			if !ok {
				return nil, false
			}
			out = append(out, s)
		}
		return out, true
	default:
		return nil, false
	}
}

func asStringMap(v any) (map[string]string, bool) {
	switch m := v.(type) {
	case map[string]string:
		out := make(map[string]string, len(m))
		for key, val := range m {
			out[key] = val
		}
		return out, true
	case map[string]any:
		out := make(map[string]string, len(m))
		for key, val := range m {
			s, ok := val.(string)
			if !ok {
				return nil, false
			}
			out[key] = s
		}
		return out, true
	default:
		return nil, false
	}
}

func asMapSlice(v any) ([]map[string]any, bool) {
	switch x := v.(type) {
	case []map[string]any:
		out := make([]map[string]any, 0, len(x))
		out = append(out, x...)
		return out, true
	case []any:
		out := make([]map[string]any, 0, len(x))
		for _, item := range x {
			m, ok := item.(map[string]any)
			if !ok {
				return nil, false
			}
			out = append(out, m)
		}
		return out, true
	default:
		return nil, false
	}
}

func hasControl(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

func isASCIIAlnum(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

func isASCIIHex(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func validObjectName(s string) bool {
	if len(s) == 0 || len(s) > maxObjectNameLen {
		return false
	}
	if !isASCIIAlnum(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if isASCIIAlnum(c) || c == '.' || c == '_' || c == '-' {
			continue
		}
		return false
	}
	return true
}

// validContainerRef accepts full/short hexadecimal container IDs as well as
// container names. Both forms are a subset of the object-name grammar.
func validContainerRef(s string) bool {
	if isASCIIHex(s) && len(s) <= 64 {
		return true
	}
	return validObjectName(s)
}

// validImageRef allows registry/path:tag@digest references without accepting
// whitespace, control characters, a leading dash or shell metacharacters.
func validImageRef(s string) bool {
	if len(s) == 0 || len(s) > maxImageRefLen {
		return false
	}
	if !isASCIIAlnum(s[0]) {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if isASCIIAlnum(c) || c == '.' || c == '_' || c == '-' || c == '/' || c == ':' || c == '@' || c == '+' {
			continue
		}
		return false
	}
	if strings.Contains(s, "//") {
		return false
	}
	if strings.HasSuffix(s, "/") || strings.HasSuffix(s, ":") || strings.HasSuffix(s, "@") {
		return false
	}
	return true
}

func validHostname(s string) bool {
	if len(s) == 0 || len(s) > maxHostnameLen {
		return false
	}
	if !isASCIIAlnum(s[0]) || s[len(s)-1] == '-' || s[len(s)-1] == '.' {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if isASCIIAlnum(c) || c == '.' || c == '-' {
			continue
		}
		return false
	}
	return true
}

func validUserPart(s string) bool {
	if len(s) == 0 {
		return false
	}
	if !(isASCIIAlnum(s[0]) || s[0] == '_') {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if isASCIIAlnum(c) || c == '_' || c == '.' || c == '-' {
			continue
		}
		return false
	}
	return true
}

func validUser(s string) bool {
	if len(s) == 0 || len(s) > maxUserLen {
		return false
	}
	parts := strings.Split(s, ":")
	if len(parts) > 2 {
		return false
	}
	for _, part := range parts {
		if !validUserPart(part) {
			return false
		}
	}
	return true
}

func validWorkingDir(s string) bool {
	if len(s) == 0 || len(s) > maxPathLen || s[0] == '-' {
		return false
	}
	return !hasControl(s)
}

func validRestartPolicy(s string) bool {
	switch s {
	case "no", "always", "unless-stopped", "on-failure":
		return true
	}
	if strings.HasPrefix(s, "on-failure:") {
		n := strings.TrimPrefix(s, "on-failure:")
		if n == "" || len(n) > 7 {
			return false
		}
		for i := 0; i < len(n); i++ {
			if n[i] < '0' || n[i] > '9' {
				return false
			}
		}
		v, err := strconv.Atoi(n)
		return err == nil && v >= 1 && v <= 1000000
	}
	return false
}

func validEnvKey(s string) bool {
	if len(s) == 0 || len(s) > maxEnvKeyLen {
		return false
	}
	c := s[0]
	if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_') {
		return false
	}
	for i := 1; i < len(s); i++ {
		c = s[i]
		if isASCIIAlnum(c) || c == '_' {
			continue
		}
		return false
	}
	return true
}

func validLabelKey(s string) bool {
	if len(s) == 0 || len(s) > maxLabelKeyLen {
		return false
	}
	if !isASCIIAlnum(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if isASCIIAlnum(c) || c == '.' || c == '_' || c == '-' || c == '/' {
			continue
		}
		return false
	}
	return true
}

func validVolumeSource(s string) bool {
	if len(s) == 0 || len(s) > maxPathLen || s[0] == '-' {
		return false
	}
	if hasControl(s) || strings.ContainsAny(s, ":,") {
		return false
	}
	for _, seg := range strings.Split(s, "/") {
		if seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

func validVolumeTarget(s string) bool {
	if len(s) == 0 || len(s) > maxPathLen || s[0] != '/' {
		return false
	}
	if s == "/" || hasControl(s) || strings.ContainsAny(s, ":,") {
		return false
	}
	for _, seg := range strings.Split(s, "/") {
		if seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

func parsePorts(v any) ([]portSpec, *errs.Error) {
	raw, ok := asMapSlice(v)
	if !ok {
		return nil, errs.Invalid("invalid \"ports\": must be a list of objects")
	}
	if len(raw) > maxPorts {
		return nil, errs.Invalid("invalid \"ports\": too many entries")
	}
	out := make([]portSpec, 0, len(raw))
	for _, item := range raw {
		if hasUnknownKeys(item, "host", "container", "protocol") {
			return nil, errs.Invalid("invalid \"ports\": unknown field")
		}
		hostVal, ok := item["host"]
		if !ok {
			return nil, errs.Invalid("invalid \"ports\": missing \"host\"")
		}
		host, ok := asInt(hostVal)
		if !ok {
			return nil, errs.Invalid("invalid \"ports\": \"host\" must be an integer")
		}
		if host < 1 || host > 65535 {
			return nil, errs.Invalid("invalid \"ports\": \"host\" must be between 1 and 65535")
		}
		containerVal, ok := item["container"]
		if !ok {
			return nil, errs.Invalid("invalid \"ports\": missing \"container\"")
		}
		container, ok := asInt(containerVal)
		if !ok {
			return nil, errs.Invalid("invalid \"ports\": \"container\" must be an integer")
		}
		if container < 1 || container > 65535 {
			return nil, errs.Invalid("invalid \"ports\": \"container\" must be between 1 and 65535")
		}
		protocol := "tcp"
		if protoVal, ok := item["protocol"]; ok {
			proto, ok := protoVal.(string)
			if !ok {
				return nil, errs.Invalid("invalid \"ports\": \"protocol\" must be a string")
			}
			if proto != "tcp" && proto != "udp" {
				return nil, errs.Invalid("invalid \"ports\": \"protocol\" must be tcp or udp")
			}
			protocol = proto
		}
		out = append(out, portSpec{host: host, container: container, protocol: protocol})
	}
	return out, nil
}

func parseVolumes(v any) ([]volumeSpec, *errs.Error) {
	raw, ok := asMapSlice(v)
	if !ok {
		return nil, errs.Invalid("invalid \"volumes\": must be a list of objects")
	}
	if len(raw) > maxVolumes {
		return nil, errs.Invalid("invalid \"volumes\": too many entries")
	}
	out := make([]volumeSpec, 0, len(raw))
	for _, item := range raw {
		if hasUnknownKeys(item, "source", "target", "read_only") {
			return nil, errs.Invalid("invalid \"volumes\": unknown field")
		}
		sourceVal, ok := item["source"]
		if !ok {
			return nil, errs.Invalid("invalid \"volumes\": missing \"source\"")
		}
		source, ok := sourceVal.(string)
		if !ok {
			return nil, errs.Invalid("invalid \"volumes\": \"source\" must be a string")
		}
		if !validVolumeSource(source) {
			return nil, errs.Invalid("invalid \"volumes\": \"source\" is not a valid volume name or path")
		}
		targetVal, ok := item["target"]
		if !ok {
			return nil, errs.Invalid("invalid \"volumes\": missing \"target\"")
		}
		target, ok := targetVal.(string)
		if !ok {
			return nil, errs.Invalid("invalid \"volumes\": \"target\" must be a string")
		}
		if !validVolumeTarget(target) {
			return nil, errs.Invalid("invalid \"volumes\": \"target\" must be an absolute, clean path")
		}
		readOnly := false
		if roVal, ok := item["read_only"]; ok {
			ro, ok := roVal.(bool)
			if !ok {
				return nil, errs.Invalid("invalid \"volumes\": \"read_only\" must be a boolean")
			}
			readOnly = ro
		}
		out = append(out, volumeSpec{source: source, target: target, readOnly: readOnly})
	}
	return out, nil
}

func parseEnv(v any) (map[string]string, *errs.Error) {
	env, ok := asStringMap(v)
	if !ok {
		return nil, errs.Invalid("invalid \"env\": must be a map of strings")
	}
	if len(env) > maxEnvEntries {
		return nil, errs.Invalid("invalid \"env\": too many entries")
	}
	keys := make([]string, 0, len(env))
	for key := range env {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if !validEnvKey(key) {
			return nil, errs.Invalid("invalid \"env\": invalid variable name")
		}
		val := env[key]
		if len(val) > maxEnvValueLen || hasControl(val) {
			return nil, errs.Invalid("invalid \"env\": invalid variable value")
		}
	}
	return env, nil
}

func parseLabels(v any) (map[string]string, *errs.Error) {
	labels, ok := asStringMap(v)
	if !ok {
		return nil, errs.Invalid("invalid \"labels\": must be a map of strings")
	}
	if len(labels) > maxLabelEntries {
		return nil, errs.Invalid("invalid \"labels\": too many entries")
	}
	keys := make([]string, 0, len(labels))
	for key := range labels {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if !validLabelKey(key) {
			return nil, errs.Invalid("invalid \"labels\": invalid label name")
		}
		val := labels[key]
		if len(val) > maxLabelValueLen || hasControl(val) {
			return nil, errs.Invalid("invalid \"labels\": invalid label value")
		}
	}
	return labels, nil
}

func parseCommand(v any) ([]string, *errs.Error) {
	command, ok := asStringSlice(v)
	if !ok {
		return nil, errs.Invalid("invalid \"command\": must be a list of strings")
	}
	if len(command) > maxCommandArgs {
		return nil, errs.Invalid("invalid \"command\": too many arguments")
	}
	total := 0
	for _, arg := range command {
		if len(arg) > maxCommandArgLen || hasControl(arg) {
			return nil, errs.Invalid("invalid \"command\": argument contains a control character or is too long")
		}
		total += len(arg)
		if total > maxCommandBytes {
			return nil, errs.Invalid("invalid \"command\": arguments are too large")
		}
	}
	return command, nil
}

// parseContainerSpec strictly validates every field of the create/run spec.
func parseContainerSpec(operation string, args map[string]any) (containerSpec, *errs.Error) {
	if err := allowArgs(operation, args,
		"image", "name", "command", "env", "ports", "volumes", "labels",
		"network", "restart", "privileged", "memory_limit_mb", "cpus",
		"hostname", "user", "working_dir",
	); err != nil {
		return containerSpec{}, err
	}
	var spec containerSpec

	image, err := requiredString(args, "image")
	if err != nil {
		return containerSpec{}, err
	}
	if !validImageRef(image) {
		return containerSpec{}, errs.Invalid("invalid \"image\": must be a valid image reference")
	}
	spec.image = image

	if name, present, err := optionalString(args, "name"); err != nil {
		return containerSpec{}, err
	} else if present {
		if !validObjectName(name) {
			return containerSpec{}, errs.Invalid("invalid \"name\": must be a valid container name")
		}
		spec.name = name
	}
	if v, ok := args["command"]; ok {
		command, e := parseCommand(v)
		if e != nil {
			return containerSpec{}, e
		}
		spec.command = command
	}
	if v, ok := args["env"]; ok {
		env, e := parseEnv(v)
		if e != nil {
			return containerSpec{}, e
		}
		spec.env = env
	}
	if v, ok := args["ports"]; ok {
		ports, e := parsePorts(v)
		if e != nil {
			return containerSpec{}, e
		}
		spec.ports = ports
	}
	if v, ok := args["volumes"]; ok {
		volumes, e := parseVolumes(v)
		if e != nil {
			return containerSpec{}, e
		}
		spec.volumes = volumes
	}
	if v, ok := args["labels"]; ok {
		labels, e := parseLabels(v)
		if e != nil {
			return containerSpec{}, e
		}
		spec.labels = labels
	}
	if network, present, err := optionalString(args, "network"); err != nil {
		return containerSpec{}, err
	} else if present {
		if !validObjectName(network) {
			return containerSpec{}, errs.Invalid("invalid \"network\": must be a valid network name")
		}
		spec.network = network
	}
	if restart, present, err := optionalString(args, "restart"); err != nil {
		return containerSpec{}, err
	} else if present {
		if !validRestartPolicy(restart) {
			return containerSpec{}, errs.Invalid("invalid \"restart\": unsupported restart policy")
		}
		spec.restart = restart
	}
	if privileged, present, err := optionalBool(args, "privileged"); err != nil {
		return containerSpec{}, err
	} else if present {
		spec.privileged = privileged
	}
	if memory, present, err := optionalInt(args, "memory_limit_mb"); err != nil {
		return containerSpec{}, err
	} else if present {
		if memory < 1 || memory > maxMemoryMB {
			return containerSpec{}, errs.Invalid("invalid \"memory_limit_mb\": must be between 1 and %d", maxMemoryMB)
		}
		spec.memoryMB = memory
	}
	if v, ok := args["cpus"]; ok {
		cpus, ok := asFloat(v)
		if !ok {
			return containerSpec{}, errs.Invalid("invalid \"cpus\": must be a number")
		}
		if cpus <= 0 || cpus > maxCPUs {
			return containerSpec{}, errs.Invalid("invalid \"cpus\": must be greater than 0 and at most %g", maxCPUs)
		}
		spec.cpus = cpus
	}
	if hostname, present, err := optionalString(args, "hostname"); err != nil {
		return containerSpec{}, err
	} else if present {
		if !validHostname(hostname) {
			return containerSpec{}, errs.Invalid("invalid \"hostname\": must be a valid hostname")
		}
		spec.hostname = hostname
	}
	if user, present, err := optionalString(args, "user"); err != nil {
		return containerSpec{}, err
	} else if present {
		if !validUser(user) {
			return containerSpec{}, errs.Invalid("invalid \"user\": must be a valid user or user:group")
		}
		spec.user = user
	}
	if workDir, present, err := optionalString(args, "working_dir"); err != nil {
		return containerSpec{}, err
	} else if present {
		if !validWorkingDir(workDir) {
			return containerSpec{}, errs.Invalid("invalid \"working_dir\": must be a valid path")
		}
		spec.workDir = workDir
	}
	return spec, nil
}

func validateContainerID(operation string, args map[string]any) (string, *errs.Error) {
	if err := allowArgs(operation, args, "id"); err != nil {
		return "", err
	}
	id, err := requiredString(args, "id")
	if err != nil {
		return "", err
	}
	if !validContainerRef(id) {
		return "", errs.Invalid("invalid \"id\": must be a valid container id or name")
	}
	return id, nil
}

func validateResourceName(operation string, args map[string]any) (string, *errs.Error) {
	if err := allowArgs(operation, args, "name"); err != nil {
		return "", err
	}
	name, err := requiredString(args, "name")
	if err != nil {
		return "", err
	}
	if !validObjectName(name) {
		return "", errs.Invalid("invalid \"name\": must be a valid name")
	}
	return name, nil
}
