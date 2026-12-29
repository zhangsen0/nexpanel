//go:build windows

package windows

import (
	"context"
	"errors"
	"os"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

// File permission and ACL support. Windows ACLs are the authoritative model;
// the POSIX Mode field is only a read-only projection of the read-only file
// attribute (see README.md).

var (
	procGetNamedSecurityInfoW = modAdvapi32.NewProc("GetNamedSecurityInfoW")
	procSetNamedSecurityInfoW = modAdvapi32.NewProc("SetNamedSecurityInfoW")
	procSetEntriesInAclW      = modAdvapi32.NewProc("SetEntriesInAclW")
	procGetAclInformation     = modAdvapi32.NewProc("GetAclInformation")
	procGetAce                = modAdvapi32.NewProc("GetAce")
	procInitializeAcl         = modAdvapi32.NewProc("InitializeAcl")
)

const (
	seFileObject                     = 1
	ownerSecurityInformation         = 0x00000001
	groupSecurityInformation         = 0x00000002
	daclSecurityInformation          = 0x00000004
	protectedDaclSecurityInformation = 0x80000000
	aclSizeInformationClass          = 2
	aclRevision                      = 2
)

type aclSizeInfo struct {
	AceCount      uint32
	AclBytesInUse uint32
	AclBytesFree  uint32
}

func winFileErr(capability string, err error) *errs.Error {
	switch {
	case errors.Is(err, syscall.ERROR_ACCESS_DENIED), errnoIs(err, 1314): // ERROR_PRIVILEGE_NOT_HELD
		e := errs.New(errs.PermissionDenied, "permission denied")
		e.Platform = platformName
		return e
	case errors.Is(err, syscall.ERROR_FILE_NOT_FOUND), errors.Is(err, syscall.ERROR_PATH_NOT_FOUND):
		e := errs.New(errs.NotFound, "path not found")
		e.Platform = platformName
		return e
	}
	return contract.Failed(platformName, capability, nativeError(err))
}

// principalLookupErr distinguishes an unknown/invalid principal from an
// operating-system failure while resolving it.
func principalLookupErr(capability, kind string, err error) *errs.Error {
	if errors.Is(err, syscall.EINVAL) ||
		errors.Is(err, syscall.ERROR_FILE_NOT_FOUND) ||
		errors.Is(err, syscall.ERROR_NOT_FOUND) ||
		errnoIs(err, 87) || errnoIs(err, 123) ||
		errnoIs(err, 1332) || errnoIs(err, 1337) {
		e := errs.New(errs.InvalidArgument, kind+" account or SID could not be resolved")
		e.Platform = platformName
		return e
	}
	return contract.Failed(platformName, capability, nativeError(err))
}

// getNamedSecurityInfo returns pointers owned by the returned security
// descriptor. The caller must release sd with freeSecurityDescriptor after it
// has finished using the SIDs, gateways and DACL.
func getNamedSecurityInfo(path string, info uint32) (owner, group *syscall.SID, dacl, sd uintptr, err error) {
	p, e := syscall.UTF16PtrFromString(path)
	if e != nil {
		return nil, nil, 0, 0, e
	}
	var o, g, d, s uintptr
	r1, _, _ := procGetNamedSecurityInfoW.Call(
		uintptr(unsafe.Pointer(p)),
		seFileObject,
		uintptr(info),
		uintptr(unsafe.Pointer(&o)),
		uintptr(unsafe.Pointer(&g)),
		uintptr(unsafe.Pointer(&d)),
		0,
		uintptr(unsafe.Pointer(&s)),
	)
	if r1 != 0 {
		return nil, nil, 0, 0, syscall.Errno(r1)
	}
	if o != 0 {
		owner = (*syscall.SID)(pointerFromUintptr(o))
	}
	if g != 0 {
		group = (*syscall.SID)(pointerFromUintptr(g))
	}
	return owner, group, d, s, nil
}

func freeSecurityDescriptor(sd uintptr) {
	if sd != 0 {
		_, _ = syscall.LocalFree(syscall.Handle(sd))
	}
}

func setNamedSecurityInfo(path string, info uint32, owner, group *syscall.SID, dacl uintptr) error {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	var o, g uintptr
	if owner != nil {
		o = uintptr(unsafe.Pointer(owner))
	}
	if group != nil {
		g = uintptr(unsafe.Pointer(group))
	}
	r1, _, _ := procSetNamedSecurityInfoW.Call(
		uintptr(unsafe.Pointer(p)),
		seFileObject,
		uintptr(info),
		o,
		g,
		dacl,
		0,
	)
	runtime.KeepAlive(owner)
	runtime.KeepAlive(group)
	if r1 != 0 {
		return syscall.Errno(r1)
	}
	return nil
}

func sidToPrincipal(sid *syscall.SID) string {
	if sid == nil {
		return ""
	}
	if account, _, _, err := sid.LookupAccount(""); err == nil && account != "" {
		return account
	}
	if s, err := sid.String(); err == nil {
		return s
	}
	return ""
}

// resolvePrincipal accepts an account name (optionally DOMAIN\name) or a SID
// string. The returned SID is a Go-heap copy owned by the caller.
func resolvePrincipal(principal string) (*syscall.SID, error) {
	p := strings.TrimSpace(principal)
	if len(p) >= 2 && (p[0] == 'S' || p[0] == 's') && p[1] == '-' {
		if p[0] == 's' {
			p = "S" + p[1:]
		}
		return syscall.StringToSid(p)
	}
	sid, _, _, err := syscall.LookupSID("", p)
	if err != nil {
		return nil, err
	}
	return sid, nil
}

func sameSID(a, b *syscall.SID) bool {
	if a == nil || b == nil {
		return false
	}
	as, ea := a.String()
	bs, eb := b.String()
	return ea == nil && eb == nil && as == bs
}

// FilesystemPermissions reports the owner and group (account names, falling
// back to SID strings) and a read-only Mode projection from Go's os.FileMode
// (0444/0666 for files, 0555/0777 for directories). A final symlink is not
// followed for the Mode/stat check.
func (a *Adapter) FilesystemPermissions(ctx context.Context, path string) (contract.FilePermissions, *errs.Error) {
	capability := contract.CapFilesystemPermissionsRead
	if err := ctx.Err(); err != nil {
		return contract.FilePermissions{}, ctxError(capability, err)
	}
	clean, e := a.resolvePath(path)
	if e != nil {
		return contract.FilePermissions{}, e
	}
	info, err := os.Lstat(clean)
	if err != nil {
		return contract.FilePermissions{}, fsFailed(capability, err)
	}
	owner, group, _, sd, err := getNamedSecurityInfo(clean, ownerSecurityInformation|groupSecurityInformation)
	if err != nil {
		return contract.FilePermissions{}, winFileErr(capability, err)
	}
	defer freeSecurityDescriptor(sd)
	return contract.FilePermissions{
		Mode:  modeString(info.Mode()),
		Owner: sidToPrincipal(owner),
		Group: sidToPrincipal(group),
	}, nil
}

// FilesystemSetPermissions applies a partial update (empty fields are left
// unchanged):
//
//   - Mode is an octal string. Windows has no POSIX group/other/execute bits;
//     the adapter maps "no write bit (0222)" to the read-only file attribute
//     and "any write bit" to clearing it. No other mode bit is representable.
//   - Owner and Group accept an account name or SID and are applied with
//     SetNamedSecurityInfoW. Changing ownership requires WRITE_OWNER or
//     SeTakeOwnershipPrivilege/SeRestorePrivilege; failures are reported, not
//     hidden.
//
// This method never changes ACL entries; use FilesystemACLWrite for that.
func (a *Adapter) FilesystemSetPermissions(ctx context.Context, path string, perms contract.FilePermissions) *errs.Error {
	capability := contract.CapFilesystemPermissionsWrite
	if err := ctx.Err(); err != nil {
		return ctxError(capability, err)
	}
	modeText := strings.TrimSpace(perms.Mode)
	ownerText := strings.TrimSpace(perms.Owner)
	groupText := strings.TrimSpace(perms.Group)
	if modeText == "" && ownerText == "" && groupText == "" {
		return invalidArg("no permission changes specified")
	}
	hasMode := modeText != ""
	wantReadOnly := false
	if hasMode {
		ro, _, e := normalizeWindowsMode(modeText)
		if e != nil {
			return e
		}
		wantReadOnly = ro
	}
	var ownerSID, groupSID *syscall.SID
	if ownerText != "" {
		if e := validatePrincipal(ownerText); e != nil {
			return e
		}
		sid, err := resolvePrincipal(ownerText)
		if err != nil {
			return principalLookupErr(capability, "owner", err)
		}
		ownerSID = sid
	}
	if groupText != "" {
		if e := validatePrincipal(groupText); e != nil {
			return e
		}
		sid, err := resolvePrincipal(groupText)
		if err != nil {
			return principalLookupErr(capability, "group", err)
		}
		groupSID = sid
	}

	clean, e := a.resolvePath(path)
	if e != nil {
		return e
	}
	info, err := os.Lstat(clean)
	if err != nil {
		return fsFailed(capability, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		e := errs.New(errs.PermissionDenied, "refusing to change permissions through a symlink")
		e.Platform = platformName
		return e
	}

	needOwner, needGroup := false, false
	if ownerSID != nil || groupSID != nil {
		curOwner, curGroup, _, sd, err := getNamedSecurityInfo(clean, ownerSecurityInformation|groupSecurityInformation)
		if err != nil {
			return winFileErr(capability, err)
		}
		if ownerSID != nil && !sameSID(ownerSID, curOwner) {
			needOwner = true
		}
		if groupSID != nil && !sameSID(groupSID, curGroup) {
			needGroup = true
		}
		freeSecurityDescriptor(sd)
	}
	if needOwner || needGroup {
		var info uint32
		var ownerArg, groupArg *syscall.SID
		if needOwner {
			info |= ownerSecurityInformation
			ownerArg = ownerSID
		}
		if needGroup {
			info |= groupSecurityInformation
			groupArg = groupSID
		}
		if err := setNamedSecurityInfo(clean, info, ownerArg, groupArg, 0); err != nil {
			return winFileErr(capability, err)
		}
	}
	if hasMode {
		p, err := syscall.UTF16PtrFromString(clean)
		if err != nil {
			return winFileErr(capability, err)
		}
		attrs, err := syscall.GetFileAttributes(p)
		if err != nil {
			return winFileErr(capability, err)
		}
		want := attrs
		if wantReadOnly {
			want |= syscall.FILE_ATTRIBUTE_READONLY
		} else {
			want &^= syscall.FILE_ATTRIBUTE_READONLY
		}
		if want != attrs {
			if err := syscall.SetFileAttributes(p, want); err != nil {
				return winFileErr(capability, err)
			}
		}
	}
	return nil
}

// FilesystemACLRead returns the basic allow/deny ACEs of the object's DACL in
// DACL order. Permissions use the documented icacls-style token mapping in
// parse.go. A NULL DACL (unrestricted) is represented as Everyone (S-1-1-0)
// allow F; an empty DACL returns an empty slice. Basic ACEs only: object,
// callback, audit and label ACEs are skipped.
func (a *Adapter) FilesystemACLRead(ctx context.Context, path string) ([]contract.ACLEntry, *errs.Error) {
	capability := contract.CapFilesystemACLRead
	if err := ctx.Err(); err != nil {
		return nil, ctxError(capability, err)
	}
	clean, e := a.resolvePath(path)
	if e != nil {
		return nil, e
	}
	if _, err := os.Lstat(clean); err != nil {
		return nil, fsFailed(capability, err)
	}
	_, _, dacl, sd, err := getNamedSecurityInfo(clean, daclSecurityInformation)
	if err != nil {
		return nil, winFileErr(capability, err)
	}
	defer freeSecurityDescriptor(sd)
	if dacl == 0 {
		return []contract.ACLEntry{{
			Principal:   "S-1-1-0",
			Type:        "allow",
			Permissions: "F",
		}}, nil
	}

	var sizeInfo aclSizeInfo
	r1, _, e1 := procGetAclInformation.Call(
		dacl,
		uintptr(unsafe.Pointer(&sizeInfo)),
		uintptr(unsafe.Sizeof(sizeInfo)),
		aclSizeInformationClass,
	)
	if r1 == 0 {
		return nil, contract.Failed(platformName, capability, nativeError(errnoOf(0, e1)))
	}
	entries := make([]contract.ACLEntry, 0, sizeInfo.AceCount)
	for i := uint32(0); i < sizeInfo.AceCount; i++ {
		var acePtr uintptr
		r1, _, e1 := procGetAce.Call(dacl, uintptr(i), uintptr(unsafe.Pointer(&acePtr)))
		if r1 == 0 {
			return nil, contract.Failed(platformName, capability, nativeError(errnoOf(0, e1)))
		}
		if acePtr == 0 {
			continue
		}
		base := pointerFromUintptr(acePtr)
		hdr := (*aceHeader)(base)
		if hdr.AceSize < 8 {
			continue
		}
		aceBytes := unsafe.Slice((*byte)(base), int(hdr.AceSize))
		aceType, flags, mask, sidBytes, ok := parseACE(aceBytes)
		if !ok || (aceType != aceTypeAllowed && aceType != aceTypeDenied) {
			continue
		}
		sid := (*syscall.SID)(unsafe.Pointer(&sidBytes[0]))
		principal := sidToPrincipal(sid)
		if principal == "" {
			continue
		}
		entryType := "allow"
		if aceType == aceTypeDenied {
			entryType = "deny"
		}
		entries = append(entries, contract.ACLEntry{
			Principal:   principal,
			Type:        entryType,
			Permissions: accessMaskToTokens(mask),
			Inherited:   flags&aceFlagInherited != 0,
		})
	}
	return entries, nil
}

// FilesystemACLWrite replaces the object's DACL with the supplied entries.
//
// Semantics are explicit rather than inherited: the new ACEs carry no
// inheritance flags (no OI/CI), and SE_DACL_PROTECTED is set so the parent's
// inheritable ACEs are not merged in. Entries appear in the supplied order;
// place deny entries before allow entries for predictable evaluation. Windows
// may merge explicit entries that target the same trustee. An empty list
// writes an empty DACL (deny all; the owner can still restore it through
// WRITE_DAC). Inherited entries in the input are rejected.
//
// A final symlink is refused. No DACL is modified until every principal and
// permission has been validated and resolved.
func (a *Adapter) FilesystemACLWrite(ctx context.Context, path string, entries []contract.ACLEntry) *errs.Error {
	capability := contract.CapFilesystemACLWrite
	if err := ctx.Err(); err != nil {
		return ctxError(capability, err)
	}
	normalized, e := validateACLEntries(entries)
	if e != nil {
		return e
	}
	clean, e := a.resolvePath(path)
	if e != nil {
		return e
	}
	info, err := os.Lstat(clean)
	if err != nil {
		return fsFailed(capability, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		e := errs.New(errs.PermissionDenied, "refusing to change ACL through a symlink")
		e.Platform = platformName
		return e
	}

	sids := make([]*syscall.SID, 0, len(normalized))
	for _, n := range normalized {
		sid, err := resolvePrincipal(n.Principal)
		if err != nil {
			return principalLookupErr(capability, "ACL", err)
		}
		sids = append(sids, sid)
	}

	if len(normalized) == 0 {
		// Build a valid empty ACL (ACL header only).
		aclBuf := make([]byte, 16)
		r1, _, e1 := procInitializeAcl.Call(
			uintptr(unsafe.Pointer(&aclBuf[0])),
			uintptr(len(aclBuf)),
			aclRevision,
		)
		if r1 == 0 {
			return contract.Failed(platformName, capability, nativeError(errnoOf(0, e1)))
		}
		if err := setNamedSecurityInfo(clean, daclSecurityInformation|protectedDaclSecurityInformation,
			nil, nil, uintptr(unsafe.Pointer(&aclBuf[0]))); err != nil {
			return winFileErr(capability, err)
		}
		runtime.KeepAlive(aclBuf)
		return nil
	}

	explicit := make([]explicitAccessW, len(normalized))
	for i, n := range normalized {
		accessMode := uint32(accessModeGrant)
		if n.Type == "deny" {
			accessMode = accessModeDeny
		}
		explicit[i] = explicitAccessW{
			AccessPermissions: n.Mask,
			AccessMode:        accessMode,
			Inheritance:       aclInheritanceNone,
			Trustee: trusteeW{
				TrusteeForm: trusteeFormSID,
				TrusteeType: trusteeTypeUnknown,
				Name:        unsafe.Pointer(sids[i]),
			},
		}
	}
	var newACL uintptr
	r1, _, _ := procSetEntriesInAclW.Call(
		uintptr(len(explicit)),
		uintptr(unsafe.Pointer(&explicit[0])),
		0,
		uintptr(unsafe.Pointer(&newACL)),
	)
	if r1 != 0 {
		return winFileErr(capability, syscall.Errno(r1))
	}
	if newACL == 0 {
		return contract.Failed(platformName, capability, "empty_acl")
	}
	defer syscall.LocalFree(syscall.Handle(newACL))
	if err := setNamedSecurityInfo(clean, daclSecurityInformation|protectedDaclSecurityInformation,
		nil, nil, newACL); err != nil {
		return winFileErr(capability, err)
	}
	runtime.KeepAlive(sids)
	runtime.KeepAlive(explicit)
	return nil
}
