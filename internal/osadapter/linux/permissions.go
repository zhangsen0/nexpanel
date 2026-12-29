//go:build linux

package linux

import (
	"context"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

const maxACLEntries = 256

var (
	accountNamePattern   = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.@$-]{0,63}$`)
	aclPrincipalNamePart = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.@$-]{0,63}$`)
)

// lstatTarget maps a virtual path to a physical path without following a
// final symlink. The parent directory is symlink-resolved and must remain
// inside Root. Root itself is accepted as a target.
func (a *Adapter) lstatTarget(virtual, physical, capability string) (string, os.FileInfo, *errs.Error) {
	if virtual == "/" {
		resolved, err := filepath.EvalSymlinks(physical)
		if err != nil {
			return "", nil, fsErr(capability, err)
		}
		if !a.withinRoot(resolved) {
			return "", nil, symlinkEscape(capability)
		}
		info, err := os.Lstat(resolved)
		if err != nil {
			return "", nil, fsErr(capability, err)
		}
		return resolved, info, nil
	}
	parent, base, e := a.resolveParent(virtual, physical, capability)
	if e != nil {
		return "", nil, e
	}
	target := filepath.Join(parent, base)
	info, err := os.Lstat(target)
	if err != nil {
		return "", nil, fsErr(capability, err)
	}
	return target, info, nil
}

func userNameForID(uid uint32) string {
	if u, err := user.LookupId(strconv.FormatUint(uint64(uid), 10)); err == nil && u.Username != "" {
		return u.Username
	}
	return strconv.FormatUint(uint64(uid), 10)
}

func groupNameForID(gid uint32) string {
	if g, err := user.LookupGroupId(strconv.FormatUint(uint64(gid), 10)); err == nil && g.Name != "" {
		return g.Name
	}
	return strconv.FormatUint(uint64(gid), 10)
}

func statOwner(info os.FileInfo) (uid, gid uint32, ok bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st == nil {
		return 0, 0, false
	}
	return st.Uid, st.Gid, true
}

// FilesystemPermissions reports the mode and owner/group of a path using
// Lstat semantics: a final symlink is reported as the link itself and is not
// followed. Owner and Group are account names when lookup succeeds, otherwise
// decimal numeric IDs. Mode is four-digit octal text such as "0644".
func (a *Adapter) FilesystemPermissions(ctx context.Context, path string) (contract.FilePermissions, *errs.Error) {
	capability := contract.CapFilesystemPermissionsRead
	if err := ctx.Err(); err != nil {
		return contract.FilePermissions{}, a.ctxError(capability, err)
	}
	virtual, physical, e := a.mapPath(path)
	if e != nil {
		return contract.FilePermissions{}, e
	}
	_, info, e := a.lstatTarget(virtual, physical, capability)
	if e != nil {
		return contract.FilePermissions{}, e
	}
	out := contract.FilePermissions{Mode: modeString(info.Mode().Perm())}
	if uid, gid, ok := statOwner(info); ok {
		out.Owner = userNameForID(uid)
		out.Group = groupNameForID(gid)
	}
	return out, nil
}

func parsePermissionMode(raw string) (os.FileMode, bool) {
	if len(raw) < 3 || len(raw) > 4 {
		return 0, false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < '0' || raw[i] > '7' {
			return 0, false
		}
	}
	v, err := strconv.ParseUint(raw, 8, 32)
	if err != nil || v > 0o777 {
		return 0, false
	}
	return os.FileMode(v), true
}

func isDecimalID(raw string) bool {
	if raw == "" {
		return false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < '0' || raw[i] > '9' {
			return false
		}
	}
	return true
}

func resolveOwnerID(raw string) (int, *errs.Error) {
	if isDecimalID(raw) {
		v, err := strconv.ParseUint(raw, 10, 32)
		if err != nil {
			return 0, invalidArg("invalid owner ID %q", raw)
		}
		return int(v), nil
	}
	if !accountNamePattern.MatchString(raw) {
		return 0, invalidArg("invalid owner name %q", raw)
	}
	u, err := user.Lookup(raw)
	if err != nil {
		return 0, invalidArg("unknown user %q", raw)
	}
	v, err := strconv.Atoi(u.Uid)
	if err != nil {
		return 0, invalidArg("invalid owner lookup result for %q", raw)
	}
	return v, nil
}

func resolveGroupID(raw string) (int, *errs.Error) {
	if isDecimalID(raw) {
		v, err := strconv.ParseUint(raw, 10, 32)
		if err != nil {
			return 0, invalidArg("invalid group ID %q", raw)
		}
		return int(v), nil
	}
	if !accountNamePattern.MatchString(raw) {
		return 0, invalidArg("invalid group name %q", raw)
	}
	g, err := user.LookupGroup(raw)
	if err != nil {
		return 0, invalidArg("unknown group %q", raw)
	}
	v, err := strconv.Atoi(g.Gid)
	if err != nil {
		return 0, invalidArg("invalid group lookup result for %q", raw)
	}
	return v, nil
}

// FilesystemSetPermissions performs a partial update: empty fields are left
// unchanged. Mode must be an octal permission string using only 0777 bits
// (setuid/setgid/sticky bits are rejected). Owner/Group accept account names
// or decimal numeric IDs. A final symlink is refused rather than followed;
// chmod/lchown are only applied to a regular file, directory or other
// non-symlink object inside Root.
func (a *Adapter) FilesystemSetPermissions(ctx context.Context, path string, perms contract.FilePermissions) *errs.Error {
	capability := contract.CapFilesystemPermissionsWrite
	if err := ctx.Err(); err != nil {
		return a.ctxError(capability, err)
	}
	if perms.Mode == "" && perms.Owner == "" && perms.Group == "" {
		return invalidArg("no permission changes specified")
	}
	var mode os.FileMode
	hasMode := false
	if perms.Mode != "" {
		parsed, ok := parsePermissionMode(perms.Mode)
		if !ok {
			return invalidArg("mode must be a 3 or 4 digit octal permission string without special bits")
		}
		mode = parsed
		hasMode = true
	}
	uid, gid := -1, -1
	if perms.Owner != "" {
		resolved, e := resolveOwnerID(perms.Owner)
		if e != nil {
			return e
		}
		uid = resolved
	}
	if perms.Group != "" {
		resolved, e := resolveGroupID(perms.Group)
		if e != nil {
			return e
		}
		gid = resolved
	}
	virtual, physical, e := a.mapPath(path)
	if e != nil {
		return e
	}
	target, info, e := a.lstatTarget(virtual, physical, capability)
	if e != nil {
		return e
	}
	if info.Mode()&os.ModeSymlink != 0 {
		e := errs.New(errs.PermissionDenied, "refusing to change permissions through a symlink")
		e.Platform = platformName
		return e
	}
	if uid >= 0 || gid >= 0 {
		if err := syscall.Lchown(target, uid, gid); err != nil {
			return fsErr(capability, err)
		}
	}
	if hasMode {
		if err := os.Chmod(target, mode); err != nil {
			return fsErr(capability, err)
		}
	}
	return nil
}

func validACLPermissions(raw string) bool {
	if len(raw) != 3 {
		return false
	}
	if raw[0] != 'r' && raw[0] != '-' {
		return false
	}
	if raw[1] != 'w' && raw[1] != '-' {
		return false
	}
	return raw[2] == 'x' || raw[2] == '-'
}

func validACLPrincipal(raw string) bool {
	switch raw {
	case "u", "g", "m", "o":
		return true
	}
	if len(raw) < 3 || raw[1] != ':' {
		return false
	}
	if raw[0] != 'u' && raw[0] != 'g' {
		return false
	}
	return aclPrincipalNamePart.MatchString(raw[2:])
}

func aclSetfaclSpec(principal, permissions string) string {
	switch principal {
	case "u", "g", "m", "o":
		return principal + "::" + permissions
	default:
		return principal + ":" + permissions
	}
}

// parseGetfacl turns getfacl's standard text output into portable ACL
// entries. Base entries become "u"/"g"/"o", the mask becomes "m", named
// entries become "u:name"/"g:name". Default ACL entries (prefixed with
// "default:") and inline "#effective:" comments are not part of the portable
// access ACL view and are skipped.
func parseGetfacl(output []byte) []contract.ACLEntry {
	entries := make([]contract.ACLEntry, 0, 8)
	for _, rawLine := range strings.Split(string(output), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "default:") {
			continue
		}
		if idx := strings.Index(line, "#"); idx >= 0 {
			line = strings.TrimSpace(line[:idx])
		}
		parts := strings.Split(line, ":")
		if len(parts) != 3 {
			continue
		}
		tag := parts[0]
		qualifier := parts[1]
		permissions := strings.TrimSpace(parts[2])
		if !validACLPermissions(permissions) {
			continue
		}
		var principal string
		switch tag {
		case "user", "u":
			if qualifier == "" {
				principal = "u"
			} else {
				principal = "u:" + qualifier
			}
		case "group", "g":
			if qualifier == "" {
				principal = "g"
			} else {
				principal = "g:" + qualifier
			}
		case "mask", "m":
			if qualifier != "" {
				continue
			}
			principal = "m"
		case "other", "o":
			if qualifier != "" {
				continue
			}
			principal = "o"
		default:
			continue
		}
		if !validACLPrincipal(principal) {
			continue
		}
		entries = append(entries, contract.ACLEntry{
			Principal:   principal,
			Type:        "allow",
			Permissions: permissions,
			Inherited:   false,
		})
	}
	return entries
}

func (a *Adapter) readACLAt(ctx context.Context, capability, target string) ([]contract.ACLEntry, *errs.Error) {
	res, e := a.runCommand(ctx, capability, "getfacl", []string{"-p", "--absolute-names", target}, 0)
	if e != nil {
		return nil, e
	}
	return parseGetfacl(res.Stdout), nil
}

// FilesystemACLRead reads the POSIX access ACL of a path via getfacl. Symlinks
// are resolved only when the resolved target stays inside Root, matching
// FilesystemRead; an escaping symlink is rejected with PERMISSION_DENIED.
func (a *Adapter) FilesystemACLRead(ctx context.Context, path string) ([]contract.ACLEntry, *errs.Error) {
	capability := contract.CapFilesystemACLRead
	if err := ctx.Err(); err != nil {
		return nil, a.ctxError(capability, err)
	}
	if _, ok := a.lookTool("getfacl"); !ok {
		return nil, contract.Unsupported(platformName, capability, "getfacl binary not found")
	}
	virtual, physical, e := a.mapPath(path)
	if e != nil {
		return nil, e
	}
	target, e := a.resolveExisting(virtual, physical, capability)
	if e != nil {
		return nil, e
	}
	entries, e := a.readACLAt(ctx, capability, target)
	if e != nil {
		return nil, e
	}
	return entries, nil
}

func validateACLEntries(entries []contract.ACLEntry) *errs.Error {
	if len(entries) > maxACLEntries {
		return invalidArg("too many ACL entries (maximum %d)", maxACLEntries)
	}
	for _, entry := range entries {
		if !validACLPrincipal(entry.Principal) {
			return invalidArg("invalid ACL principal %q", entry.Principal)
		}
		entryType := strings.ToLower(strings.TrimSpace(entry.Type))
		if entryType != "" && entryType != "allow" {
			return invalidArg("unsupported ACL entry type %q; Linux supports allow entries only", entry.Type)
		}
		if !validACLPermissions(entry.Permissions) {
			return invalidArg("invalid ACL permissions %q; expected rwx-style text", entry.Permissions)
		}
	}
	return nil
}

func (a *Adapter) applyACL(ctx context.Context, capability, target string, entries []contract.ACLEntry) *errs.Error {
	if _, e := a.runCommand(ctx, capability, "setfacl", []string{"-b", target}, 0); e != nil {
		return e
	}
	for _, entry := range entries {
		spec := aclSetfaclSpec(entry.Principal, entry.Permissions)
		if _, e := a.runCommand(ctx, capability, "setfacl", []string{"-m", spec, target}, 0); e != nil {
			return e
		}
	}
	return nil
}

// FilesystemACLWrite replaces the extended POSIX ACL of a path. Entries are
// validated before any command runs. The extended ACL is cleared with
// `setfacl -b`, then one `setfacl -m <spec>` is issued per entry using fixed
// argv. If getfacl is available the previous ACL is snapshotted first and is
// restored best-effort when applying a later entry fails. A final symlink is
// refused.
func (a *Adapter) FilesystemACLWrite(ctx context.Context, path string, entries []contract.ACLEntry) *errs.Error {
	capability := contract.CapFilesystemACLWrite
	if err := ctx.Err(); err != nil {
		return a.ctxError(capability, err)
	}
	if e := validateACLEntries(entries); e != nil {
		return e
	}
	if _, ok := a.lookTool("setfacl"); !ok {
		return contract.Unsupported(platformName, capability, "setfacl binary not found")
	}
	virtual, physical, e := a.mapPath(path)
	if e != nil {
		return e
	}
	target, info, e := a.lstatTarget(virtual, physical, capability)
	if e != nil {
		return e
	}
	if info.Mode()&os.ModeSymlink != 0 {
		e := errs.New(errs.PermissionDenied, "refusing to change ACL through a symlink")
		e.Platform = platformName
		return e
	}

	var snapshot []contract.ACLEntry
	haveSnapshot := false
	if _, ok := a.lookTool("getfacl"); ok {
		current, e := a.readACLAt(ctx, capability, target)
		if e != nil {
			return e
		}
		snapshot = current
		haveSnapshot = true
	}
	if e := a.applyACL(ctx, capability, target, entries); e != nil {
		if haveSnapshot {
			_ = a.applyACL(context.Background(), capability, target, snapshot)
		}
		return e
	}
	return nil
}
