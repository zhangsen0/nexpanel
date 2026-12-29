package mock

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

const maxMockACLEntries = 256

var (
	mockAccountNamePattern   = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.@$-]{0,63}$`)
	mockACLPrincipalNamePart = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.@$-]{0,63}$`)
)

// accessPathLocked resolves an existing mock path to its canonical virtual
// path and metadata. Permission and ACL state is keyed by the canonical virtual
// path so symlink aliases share the same entry.
func (a *Adapter) accessPathLocked(p, capability string) (string, os.FileInfo, *errs.Error) {
	virtual, physical, e := a.mapPath(p)
	if e != nil {
		return "", nil, e
	}
	resolved, e := a.resolveExisting(virtual, physical, capability)
	if e != nil {
		return "", nil, e
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", nil, a.mockFailed(capability, err)
	}
	if rel, err := filepath.Rel(a.root, resolved); err == nil {
		switch {
		case rel == ".":
			virtual = "/"
		case rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)):
			virtual = path.Clean("/" + filepath.ToSlash(rel))
		}
	}
	return virtual, info, nil
}

// lstatPathLocked resolves an existing mock path without following a final
// symlink, matching the Linux adapter's Lstat-style permission targets.
func (a *Adapter) lstatPathLocked(p, capability string) (string, os.FileInfo, *errs.Error) {
	virtual, physical, e := a.mapPath(p)
	if e != nil {
		return "", nil, e
	}
	var target string
	if virtual == "/" {
		resolved, err := filepath.EvalSymlinks(physical)
		if err != nil {
			return "", nil, a.mockFailed(capability, err)
		}
		if !withinRoot(resolved, a.root) {
			return "", nil, a.symlinkEscape()
		}
		target = resolved
	} else {
		parent, base, pe := a.resolveParent(virtual, physical, capability)
		if pe != nil {
			return "", nil, pe
		}
		target = filepath.Join(parent, base)
	}
	info, err := os.Lstat(target)
	if err != nil {
		return "", nil, a.mockFailed(capability, err)
	}
	if rel, err := filepath.Rel(a.root, target); err == nil {
		switch {
		case rel == ".":
			virtual = "/"
		case rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)):
			virtual = path.Clean("/" + filepath.ToSlash(rel))
		}
	}
	return virtual, info, nil
}

func (a *Adapter) defaultPermissionsLocked(info os.FileInfo) contract.FilePermissions {
	return contract.FilePermissions{
		Mode:  modeString(info.Mode()),
		Owner: a.profile.owners[0],
		Group: a.profile.owners[1],
	}
}

func (a *Adapter) effectivePermissionsLocked(virtual string, info os.FileInfo) contract.FilePermissions {
	if perms, ok := a.filePermissions[virtual]; ok {
		return perms
	}
	return a.defaultPermissionsLocked(info)
}

func (a *Adapter) normalizePermissionMode(raw string) (string, *errs.Error) {
	s := strings.TrimSpace(raw)
	if len(s) < 3 || len(s) > 4 {
		return "", a.invalidPath("mode must be 3 or 4 octal digits")
	}
	for _, r := range s {
		if r < '0' || r > '7' {
			return "", a.invalidPath("mode must be octal")
		}
	}
	value, err := strconv.ParseUint(s, 8, 32)
	if err != nil || value > 0o777 {
		return "", a.invalidPath("mode must be a 3 or 4 digit octal permission string without special bits")
	}
	return fmt.Sprintf("%04o", value), nil
}

func (a *Adapter) validateAccount(field, raw string) (string, *errs.Error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", a.invalidPath(field + " is invalid")
	}
	if a.platform == "windows" {
		if len(s) > 256 {
			return "", a.invalidPath(field + " is invalid")
		}
		for _, r := range s {
			if r < 0x20 || r == 0x7f {
				return "", a.invalidPath(field + " is invalid")
			}
		}
		return s, nil
	}
	if !mockAccountNamePattern.MatchString(s) {
		return "", a.invalidPath(field + " is invalid")
	}
	return s, nil
}

// FilesystemPermissions returns the in-memory permissions for an existing
// path, falling back to the underlying mock file metadata.
func (a *Adapter) FilesystemPermissions(ctx context.Context, p string) (contract.FilePermissions, *errs.Error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	const capability = contract.CapFilesystemPermissionsRead
	if e := a.ctxOrFaultLocked(ctx, capability); e != nil {
		return contract.FilePermissions{}, e
	}
	virtual, info, e := a.lstatPathLocked(p, capability)
	if e != nil {
		return contract.FilePermissions{}, e
	}
	return a.effectivePermissionsLocked(virtual, info), nil
}

// FilesystemSetPermissions updates the in-memory mode, owner and/or group for
// an existing path. Omitted fields are left unchanged.
func (a *Adapter) FilesystemSetPermissions(ctx context.Context, p string, perms contract.FilePermissions) *errs.Error {
	a.mu.Lock()
	defer a.mu.Unlock()
	const capability = contract.CapFilesystemPermissionsWrite
	if e := a.ctxOrFaultLocked(ctx, capability); e != nil {
		return e
	}
	mode := strings.TrimSpace(perms.Mode)
	owner := strings.TrimSpace(perms.Owner)
	group := strings.TrimSpace(perms.Group)
	if mode == "" && owner == "" && group == "" {
		return a.invalidPath("at least one of mode, owner or group is required")
	}
	normalizedMode := ""
	if mode != "" {
		var ne *errs.Error
		normalizedMode, ne = a.normalizePermissionMode(mode)
		if ne != nil {
			return ne
		}
	}
	normalizedOwner := ""
	if owner != "" {
		var ne *errs.Error
		normalizedOwner, ne = a.validateAccount("owner", owner)
		if ne != nil {
			return ne
		}
	}
	normalizedGroup := ""
	if group != "" {
		var ne *errs.Error
		normalizedGroup, ne = a.validateAccount("group", group)
		if ne != nil {
			return ne
		}
	}
	virtual, info, e := a.lstatPathLocked(p, capability)
	if e != nil {
		return e
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return a.errf(errs.PermissionDenied, "refusing to change permissions through a symlink")
	}
	current := a.effectivePermissionsLocked(virtual, info)
	if normalizedMode != "" {
		current.Mode = normalizedMode
	}
	if normalizedOwner != "" {
		current.Owner = normalizedOwner
	}
	if normalizedGroup != "" {
		current.Group = normalizedGroup
	}
	if a.filePermissions == nil {
		a.filePermissions = map[string]contract.FilePermissions{}
	}
	a.filePermissions[virtual] = current
	return nil
}

// FilesystemACLRead returns the explicit in-memory ACL for an existing path.
// Paths without an explicit ACL expose a deterministic default derived from
// the effective mode and account names.
func (a *Adapter) FilesystemACLRead(ctx context.Context, p string) ([]contract.ACLEntry, *errs.Error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	const capability = contract.CapFilesystemACLRead
	if e := a.ctxOrFaultLocked(ctx, capability); e != nil {
		return nil, e
	}
	virtual, info, e := a.accessPathLocked(p, capability)
	if e != nil {
		return nil, e
	}
	if entries, ok := a.fileACLs[virtual]; ok {
		return cloneACLEntries(entries), nil
	}
	return a.defaultACLLocked(a.effectivePermissionsLocked(virtual, info)), nil
}

// FilesystemACLWrite replaces the in-memory ACL for an existing path. An empty
// list clears explicit entries.
func (a *Adapter) FilesystemACLWrite(ctx context.Context, p string, entries []contract.ACLEntry) *errs.Error {
	a.mu.Lock()
	defer a.mu.Unlock()
	const capability = contract.CapFilesystemACLWrite
	if e := a.ctxOrFaultLocked(ctx, capability); e != nil {
		return e
	}
	normalized, ne := a.normalizeACLEntries(entries)
	if ne != nil {
		return ne
	}
	virtual, info, e := a.lstatPathLocked(p, capability)
	if e != nil {
		return e
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return a.errf(errs.PermissionDenied, "refusing to change ACL through a symlink")
	}
	if a.fileACLs == nil {
		a.fileACLs = map[string][]contract.ACLEntry{}
	}
	a.fileACLs[virtual] = normalized
	return nil
}

func (a *Adapter) defaultACLLocked(perms contract.FilePermissions) []contract.ACLEntry {
	if a.platform == "windows" {
		entries := make([]contract.ACLEntry, 0, 2)
		if owner := strings.TrimSpace(perms.Owner); owner != "" {
			entries = append(entries, contract.ACLEntry{
				Principal: owner, Type: "allow", Permissions: "F",
			})
		}
		if group := strings.TrimSpace(perms.Group); group != "" && group != strings.TrimSpace(perms.Owner) {
			entries = append(entries, contract.ACLEntry{
				Principal: group, Type: "allow", Permissions: "RX",
			})
		}
		return entries
	}
	var bits uint64
	if parsed, err := strconv.ParseUint(strings.TrimSpace(perms.Mode), 8, 32); err == nil {
		bits = parsed
	}
	return []contract.ACLEntry{
		{Principal: "u", Type: "allow", Permissions: rwxString((bits >> 6) & 7)},
		{Principal: "g", Type: "allow", Permissions: rwxString((bits >> 3) & 7)},
		{Principal: "o", Type: "allow", Permissions: rwxString(bits & 7)},
	}
}

func rwxString(bits uint64) string {
	out := []byte{'-', '-', '-'}
	if bits&4 != 0 {
		out[0] = 'r'
	}
	if bits&2 != 0 {
		out[1] = 'w'
	}
	if bits&1 != 0 {
		out[2] = 'x'
	}
	return string(out)
}

func cloneACLEntries(in []contract.ACLEntry) []contract.ACLEntry {
	out := make([]contract.ACLEntry, len(in))
	copy(out, in)
	return out
}

func (a *Adapter) normalizeACLEntries(entries []contract.ACLEntry) ([]contract.ACLEntry, *errs.Error) {
	if len(entries) > maxMockACLEntries {
		return nil, a.invalidPath(fmt.Sprintf("too many acl entries (maximum %d)", maxMockACLEntries))
	}
	windows := a.platform == "windows"
	out := make([]contract.ACLEntry, 0, len(entries))
	for _, entry := range entries {
		principal := strings.TrimSpace(entry.Principal)
		if principal == "" {
			return nil, a.invalidPath("acl principal is required")
		}
		if windows {
			if !validWindowsPrincipal(principal) {
				return nil, a.invalidPath("invalid acl principal")
			}
		} else if !validLinuxPrincipal(principal) {
			return nil, a.invalidPath("invalid acl principal")
		}
		typ := strings.ToLower(strings.TrimSpace(entry.Type))
		switch typ {
		case "", "allow":
		case "deny":
			if !windows {
				return nil, a.invalidPath("deny acl entries are not supported on linux")
			}
		default:
			return nil, a.invalidPath("invalid acl entry type")
		}
		permissions := strings.TrimSpace(entry.Permissions)
		if permissions == "" {
			return nil, a.invalidPath("acl permissions are required")
		}
		if windows {
			if !validWindowsPermissions(permissions) {
				return nil, a.invalidPath("invalid acl permissions")
			}
		} else if !validLinuxPermissions(permissions) {
			return nil, a.invalidPath("invalid acl permissions")
		}
		out = append(out, contract.ACLEntry{
			Principal:   principal,
			Type:        typ,
			Permissions: permissions,
			Inherited:   entry.Inherited,
		})
	}
	return out, nil
}

func validLinuxPrincipal(principal string) bool {
	switch principal {
	case "u", "g", "o", "m":
		return true
	}
	for _, prefix := range []string{"u:", "g:"} {
		if !strings.HasPrefix(principal, prefix) {
			continue
		}
		name := principal[len(prefix):]
		return mockACLPrincipalNamePart.MatchString(name)
	}
	return false
}

func validWindowsPrincipal(principal string) bool {
	if principal == "" || len(principal) > 256 {
		return false
	}
	for _, r := range principal {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func validLinuxPermissions(permissions string) bool {
	if len(permissions) != 3 {
		return false
	}
	if permissions[0] != 'r' && permissions[0] != '-' {
		return false
	}
	if permissions[1] != 'w' && permissions[1] != '-' {
		return false
	}
	return permissions[2] == 'x' || permissions[2] == '-'
}

func validWindowsPermissions(permissions string) bool {
	fields := strings.FieldsFunc(permissions, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t'
	})
	if len(fields) == 0 {
		return false
	}
	for _, field := range fields {
		upper := strings.ToUpper(field)
		if len(upper) == 0 || len(upper) > 4 {
			return false
		}
		for _, r := range upper {
			if !strings.ContainsRune("NFRMWDX", r) {
				return false
			}
		}
	}
	return true
}
