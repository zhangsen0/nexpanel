//go:build windows

package windows

import (
	"context"
	"errors"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"unsafe"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

// Local account and local group primitives built on netapi32. Passwords are
// only ever passed to NetUserAdd / NetUserSetInfo as UTF-16 buffers; they are
// never placed in command lines or error messages.

var (
	modNetapi32 = syscall.NewLazyDLL("netapi32.dll")

	procNetUserEnum             = modNetapi32.NewProc("NetUserEnum")
	procNetUserGetInfo          = modNetapi32.NewProc("NetUserGetInfo")
	procNetUserAdd              = modNetapi32.NewProc("NetUserAdd")
	procNetUserDel              = modNetapi32.NewProc("NetUserDel")
	procNetUserSetInfo          = modNetapi32.NewProc("NetUserSetInfo")
	procNetLocalGroupEnum       = modNetapi32.NewProc("NetLocalGroupEnum")
	procNetLocalGroupGetInfo    = modNetapi32.NewProc("NetLocalGroupGetInfo")
	procNetLocalGroupGetMembers = modNetapi32.NewProc("NetLocalGroupGetMembers")
	procNetLocalGroupAdd        = modNetapi32.NewProc("NetLocalGroupAdd")
	procNetLocalGroupDel        = modNetapi32.NewProc("NetLocalGroupDel")
	procNetLocalGroupAddMembers = modNetapi32.NewProc("NetLocalGroupAddMembers")
	procNetLocalGroupDelMembers = modNetapi32.NewProc("NetLocalGroupDelMembers")
	procNetApiBufferFree        = modNetapi32.NewProc("NetApiBufferFree")
)

const (
	filterNormalAccount = 0x0002
	accountPageSize     = 64 * 1024
	maxAccountEntries   = 200000
)

type localGroupMembersInfo0 struct {
	SID *syscall.SID
}

type localGroupRecord struct {
	Name       string
	GID        string
	Members    []string
	MemberSIDs []string
}

type rawUserRecord struct {
	Name  string
	Home  string
	Flags uint32
}

func netapiAvailable() bool {
	return modNetapi32.Load() == nil
}

func netapiFree(buf uintptr) {
	if buf != 0 {
		procNetApiBufferFree.Call(buf)
	}
}

func utf16StringPtr(s string) (*uint16, *errs.Error) {
	p, err := syscall.UTF16PtrFromString(s)
	if err != nil {
		return nil, invalidArg("string contains a NUL character")
	}
	return p, nil
}

func sidText(sid *syscall.SID) string {
	if sid == nil {
		return ""
	}
	if s, err := sid.String(); err == nil {
		return s
	}
	return ""
}

// lookupAccountSID resolves a literal account or group name. Use it instead
// of resolvePrincipal for names that are known not to be SID strings.
func lookupAccountSID(name string) (*syscall.SID, error) {
	sid, _, _, err := syscall.LookupSID("", name)
	if err != nil {
		return nil, err
	}
	return sid, nil
}

func accountResolveErr(capability, kind string, err error) *errs.Error {
	switch {
	case errors.Is(err, syscall.EINVAL), errnoIs(err, 87), errnoIs(err, 123), errnoIs(err, 1337):
		e := errs.New(errs.InvalidArgument, kind+" is not a valid account name or SID")
		e.Platform = platformName
		return e
	case errnoIs(err, 1332), errors.Is(err, syscall.ERROR_NOT_FOUND), errors.Is(err, syscall.ERROR_FILE_NOT_FOUND):
		e := errs.New(errs.NotFound, kind+" not found")
		e.Platform = platformName
		return e
	case errors.Is(err, syscall.ERROR_ACCESS_DENIED):
		e := errs.New(errs.PermissionDenied, "permission denied")
		e.Platform = platformName
		return e
	}
	return contract.Failed(platformName, capability, nativeError(err))
}

func netUserGetInfoBuffer(username string, level uint32) (uintptr, uint32) {
	p, err := syscall.UTF16PtrFromString(username)
	if err != nil {
		return 0, 87 // ERROR_INVALID_PARAMETER
	}
	var buf uintptr
	r1, _, _ := procNetUserGetInfo.Call(
		0,
		uintptr(unsafe.Pointer(p)),
		uintptr(level),
		uintptr(unsafe.Pointer(&buf)),
	)
	runtime.KeepAlive(p)
	return buf, uint32(r1)
}

func netUserGetFlags(username string) (uint32, *errs.Error) {
	buf, status := netUserGetInfoBuffer(username, 1)
	if status != 0 || buf == 0 {
		if buf != 0 {
			netapiFree(buf)
		}
		if status == 0 {
			return 0, contract.Failed(platformName, contract.CapUserApply, "empty_user_info")
		}
		return 0, accountStatusError(contract.CapUserApply, status)
	}
	defer netapiFree(buf)
	ui := (*userInfo1)(pointerFromUintptr(buf))
	return ui.Flags, nil
}

// netUserPrimaryGroupRID reads USER_INFO_4.primary_group_id. Failure simply
// means Users reports an empty GID.
func netUserPrimaryGroupRID(username string) (uint32, bool) {
	buf, status := netUserGetInfoBuffer(username, 4)
	if status != 0 || buf == 0 {
		if buf != 0 {
			netapiFree(buf)
		}
		return 0, false
	}
	defer netapiFree(buf)
	ui := (*userInfo4)(pointerFromUintptr(buf))
	rid := ui.PrimaryGroupID
	if rid == 0 {
		return 0, false
	}
	return rid, true
}

func netUserAdd(username, password, home string) *errs.Error {
	namePtr, e := utf16StringPtr(username)
	if e != nil {
		return e
	}
	passPtr, e := utf16StringPtr(password)
	if e != nil {
		return e
	}
	var homePtr *uint16
	if home != "" {
		homePtr, e = utf16StringPtr(home)
		if e != nil {
			return e
		}
	}
	ui := userInfo1{
		Name:     namePtr,
		Password: passPtr,
		Priv:     1, // USER_PRIV_USER
		HomeDir:  homePtr,
		Flags:    ufScript | ufNormalAccount,
	}
	var parmErr uint32
	r1, _, _ := procNetUserAdd.Call(0, 1, uintptr(unsafe.Pointer(&ui)), uintptr(unsafe.Pointer(&parmErr)))
	runtime.KeepAlive(namePtr)
	runtime.KeepAlive(passPtr)
	runtime.KeepAlive(homePtr)
	return accountStatusError(contract.CapUserApply, uint32(r1))
}

func netUserDel(username string) *errs.Error {
	p, e := utf16StringPtr(username)
	if e != nil {
		return e
	}
	r1, _, _ := procNetUserDel.Call(0, uintptr(unsafe.Pointer(p)))
	runtime.KeepAlive(p)
	return accountStatusError(contract.CapUserApply, uint32(r1))
}

func netUserSetPassword(username, password string) *errs.Error {
	namePtr, e := utf16StringPtr(username)
	if e != nil {
		return e
	}
	passPtr, e := utf16StringPtr(password)
	if e != nil {
		return e
	}
	info := userInfo1003{Password: passPtr}
	var parmErr uint32
	r1, _, _ := procNetUserSetInfo.Call(
		0,
		uintptr(unsafe.Pointer(namePtr)),
		1003,
		uintptr(unsafe.Pointer(&info)),
		uintptr(unsafe.Pointer(&parmErr)),
	)
	runtime.KeepAlive(namePtr)
	runtime.KeepAlive(passPtr)
	return accountStatusError(contract.CapUserApply, uint32(r1))
}

func netUserSetHome(username, home string) *errs.Error {
	namePtr, e := utf16StringPtr(username)
	if e != nil {
		return e
	}
	homePtr, e := utf16StringPtr(home)
	if e != nil {
		return e
	}
	info := userInfo1004{HomeDir: homePtr}
	var parmErr uint32
	r1, _, _ := procNetUserSetInfo.Call(
		0,
		uintptr(unsafe.Pointer(namePtr)),
		1004,
		uintptr(unsafe.Pointer(&info)),
		uintptr(unsafe.Pointer(&parmErr)),
	)
	runtime.KeepAlive(namePtr)
	runtime.KeepAlive(homePtr)
	return accountStatusError(contract.CapUserApply, uint32(r1))
}

func netUserSetFlags(username string, flags uint32) *errs.Error {
	namePtr, e := utf16StringPtr(username)
	if e != nil {
		return e
	}
	info := userInfo1002{Flags: flags}
	var parmErr uint32
	r1, _, _ := procNetUserSetInfo.Call(
		0,
		uintptr(unsafe.Pointer(namePtr)),
		1002,
		uintptr(unsafe.Pointer(&info)),
		uintptr(unsafe.Pointer(&parmErr)),
	)
	runtime.KeepAlive(namePtr)
	return accountStatusError(contract.CapUserApply, uint32(r1))
}

func localGroupExists(name, capability string) (bool, *errs.Error) {
	p, e := utf16StringPtr(name)
	if e != nil {
		return false, e
	}
	var buf uintptr
	r1, _, _ := procNetLocalGroupGetInfo.Call(
		0,
		uintptr(unsafe.Pointer(p)),
		0,
		uintptr(unsafe.Pointer(&buf)),
	)
	runtime.KeepAlive(p)
	if buf != 0 {
		netapiFree(buf)
	}
	status := uint32(r1)
	switch status {
	case 0:
		return true, nil
	case nerrGroupNotFound, errNoSuchAlias:
		return false, nil
	}
	return false, accountStatusError(capability, status)
}

func netLocalGroupAdd(name string) *errs.Error {
	p, e := utf16StringPtr(name)
	if e != nil {
		return e
	}
	info := localGroupInfo0{Name: p}
	var parmErr uint32
	r1, _, _ := procNetLocalGroupAdd.Call(0, 0, uintptr(unsafe.Pointer(&info)), uintptr(unsafe.Pointer(&parmErr)))
	runtime.KeepAlive(p)
	return accountStatusError(contract.CapGroupApply, uint32(r1))
}

func netLocalGroupDel(name string) *errs.Error {
	p, e := utf16StringPtr(name)
	if e != nil {
		return e
	}
	r1, _, _ := procNetLocalGroupDel.Call(0, uintptr(unsafe.Pointer(p)))
	runtime.KeepAlive(p)
	return accountStatusError(contract.CapGroupApply, uint32(r1))
}

func netLocalGroupChangeMember(capability, group string, memberSID *syscall.SID, add bool) *errs.Error {
	if memberSID == nil {
		return invalidArg("member SID is required")
	}
	p, e := utf16StringPtr(group)
	if e != nil {
		return e
	}
	info := localGroupMembersInfo0{SID: memberSID}
	var r1 uintptr
	if add {
		r1, _, _ = procNetLocalGroupAddMembers.Call(
			0,
			uintptr(unsafe.Pointer(p)),
			0, // LOCALGROUP_MEMBERS_INFO_0 (SID)
			uintptr(unsafe.Pointer(&info)),
			1,
		)
	} else {
		r1, _, _ = procNetLocalGroupDelMembers.Call(
			0,
			uintptr(unsafe.Pointer(p)),
			0,
			uintptr(unsafe.Pointer(&info)),
			1,
		)
	}
	runtime.KeepAlive(p)
	runtime.KeepAlive(memberSID)
	return accountStatusError(capability, uint32(r1))
}

func (a *Adapter) enumerateLocalUsers(ctx context.Context) ([]rawUserRecord, *errs.Error) {
	out := make([]rawUserRecord, 0, 32)
	var resume, entriesRead, totalRead uint32
	for page := 0; page < 10000; page++ {
		if err := ctx.Err(); err != nil {
			return nil, ctxError(contract.CapUserList, err)
		}
		var buf uintptr
		r1, _, _ := procNetUserEnum.Call(
			0,
			1, // USER_INFO_1
			filterNormalAccount,
			uintptr(unsafe.Pointer(&buf)),
			accountPageSize,
			uintptr(unsafe.Pointer(&entriesRead)),
			uintptr(unsafe.Pointer(&totalRead)),
			uintptr(unsafe.Pointer(&resume)),
		)
		status := uint32(r1)
		if status != 0 && status != uint32(syscall.ERROR_MORE_DATA) {
			if buf != 0 {
				netapiFree(buf)
			}
			return nil, accountStatusError(contract.CapUserList, status)
		}
		if buf != 0 && entriesRead > 0 {
			entries := unsafe.Slice((*userInfo1)(pointerFromUintptr(buf)), int(entriesRead))
			for i := range entries {
				ui := &entries[i]
				name := utf16PtrToString(ui.Name)
				if name == "" {
					continue
				}
				out = append(out, rawUserRecord{
					Name:  name,
					Home:  utf16PtrToString(ui.HomeDir),
					Flags: ui.Flags,
				})
				if len(out) > maxAccountEntries {
					netapiFree(buf)
					return nil, contract.Failed(platformName, contract.CapUserList, "too_many_entries")
				}
			}
		}
		if buf != 0 {
			netapiFree(buf)
		}
		if status == 0 || entriesRead == 0 {
			break
		}
	}
	return out, nil
}

func (a *Adapter) localGroupsSnapshot(ctx context.Context, capability string) ([]localGroupRecord, *errs.Error) {
	// Enumerate local group names first.
	names := make([]string, 0, 32)
	var resume, entriesRead, totalRead uint32
	for page := 0; page < 10000; page++ {
		if err := ctx.Err(); err != nil {
			return nil, ctxError(capability, err)
		}
		var buf uintptr
		r1, _, _ := procNetLocalGroupEnum.Call(
			0,
			0, // LOCALGROUP_INFO_0
			uintptr(unsafe.Pointer(&buf)),
			accountPageSize,
			uintptr(unsafe.Pointer(&entriesRead)),
			uintptr(unsafe.Pointer(&totalRead)),
			uintptr(unsafe.Pointer(&resume)),
		)
		status := uint32(r1)
		if status != 0 && status != uint32(syscall.ERROR_MORE_DATA) {
			if buf != 0 {
				netapiFree(buf)
			}
			return nil, accountStatusError(capability, status)
		}
		if buf != 0 && entriesRead > 0 {
			entries := unsafe.Slice((*localGroupInfo0)(pointerFromUintptr(buf)), int(entriesRead))
			for i := range entries {
				name := utf16PtrToString(entries[i].Name)
				if name == "" {
					continue
				}
				names = append(names, name)
				if len(names) > maxAccountEntries {
					netapiFree(buf)
					return nil, contract.Failed(platformName, capability, "too_many_entries")
				}
			}
		}
		if buf != 0 {
			netapiFree(buf)
		}
		if status == 0 || entriesRead == 0 {
			break
		}
	}

	groups := make([]localGroupRecord, 0, len(names))
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return nil, ctxError(capability, err)
		}
		rec := localGroupRecord{Name: name}
		if sid, err := lookupAccountSID(name); err == nil && sid != nil {
			rec.GID = sidText(sid)
		}
		namePtr, e := utf16StringPtr(name)
		if e != nil {
			return nil, e
		}
		memberResume := uint32(0)
		for page := 0; page < 10000; page++ {
			if err := ctx.Err(); err != nil {
				return nil, ctxError(capability, err)
			}
			var buf uintptr
			var membersRead, membersTotal uint32
			r1, _, _ := procNetLocalGroupGetMembers.Call(
				0,
				uintptr(unsafe.Pointer(namePtr)),
				0, // LOCALGROUP_MEMBERS_INFO_0 (SID)
				uintptr(unsafe.Pointer(&buf)),
				accountPageSize,
				uintptr(unsafe.Pointer(&membersRead)),
				uintptr(unsafe.Pointer(&membersTotal)),
				uintptr(unsafe.Pointer(&memberResume)),
			)
			status := uint32(r1)
			if status == nerrGroupNotFound || status == errNoSuchAlias {
				if buf != 0 {
					netapiFree(buf)
				}
				rec = localGroupRecord{}
				break
			}
			if status != 0 && status != uint32(syscall.ERROR_MORE_DATA) {
				if buf != 0 {
					netapiFree(buf)
				}
				runtime.KeepAlive(namePtr)
				return nil, accountStatusError(capability, status)
			}
			if buf != 0 && membersRead > 0 {
				members := unsafe.Slice((*localGroupMembersInfo0)(pointerFromUintptr(buf)), int(membersRead))
				for i := range members {
					if members[i].SID == nil {
						continue
					}
					sidStr := sidText(members[i].SID)
					if sidStr == "" {
						continue
					}
					memberName := sidToPrincipal(members[i].SID)
					if memberName == "" {
						memberName = sidStr
					}
					rec.MemberSIDs = append(rec.MemberSIDs, sidStr)
					rec.Members = append(rec.Members, memberName)
				}
			}
			if buf != 0 {
				netapiFree(buf)
			}
			if status == 0 || membersRead == 0 {
				break
			}
		}
		runtime.KeepAlive(namePtr)
		if rec.Name == "" {
			continue
		}
		groups = append(groups, rec)
	}
	return groups, nil
}

// Users enumerates local Windows users. UID is the account SID string, GID is
// the primary group name/SID when derivable (USER_INFO_4 primary_group_id),
// Home is usri1_home_dir, Shell is always empty (Windows has no login shell),
// and Groups are the local groups containing the account. Built-in accounts
// (RID 500-504 / well-known system SIDs) are flagged System. Results are
// sorted case-insensitively by username.
func (a *Adapter) Users(ctx context.Context) ([]contract.UserInfo, *errs.Error) {
	if err := ctx.Err(); err != nil {
		return nil, ctxError(contract.CapUserList, err)
	}
	if !netapiAvailable() {
		return nil, contract.Unsupported(platformName, contract.CapUserList, "netapi32.dll unavailable")
	}
	groups, e := a.localGroupsSnapshot(ctx, contract.CapUserList)
	if e != nil {
		return nil, e
	}
	userGroups := map[string][]string{}
	for _, g := range groups {
		for _, sid := range g.MemberSIDs {
			userGroups[sid] = append(userGroups[sid], g.Name)
		}
	}
	raws, e := a.enumerateLocalUsers(ctx)
	if e != nil {
		return nil, e
	}
	out := make([]contract.UserInfo, 0, len(raws))
	for _, raw := range raws {
		info := contract.UserInfo{
			Username: raw.Name,
			Home:     raw.Home,
			Disabled: raw.Flags&ufAccountDisable != 0,
		}
		if sid, err := lookupAccountSID(raw.Name); err == nil && sid != nil {
			uid := sidText(sid)
			info.UID = uid
			info.System = sidIsBuiltinUser(uid)
			if rid, ok := netUserPrimaryGroupRID(raw.Name); ok {
				n := sid.Len()
				if n > 0 {
					sidBytes := unsafe.Slice((*byte)(unsafe.Pointer(sid)), n)
					if newBytes, ok := replaceSIDLastSubAuthority(sidBytes, rid); ok {
						groupSID := (*syscall.SID)(unsafe.Pointer(&newBytes[0]))
						info.GID = sidToPrincipal(groupSID)
						runtime.KeepAlive(newBytes)
					}
				}
			}
			if names := userGroups[uid]; len(names) > 0 {
				info.Groups = append([]string(nil), names...)
				sort.SliceStable(info.Groups, func(i, j int) bool {
					a, b := strings.ToLower(info.Groups[i]), strings.ToLower(info.Groups[j])
					if a != b {
						return a < b
					}
					return info.Groups[i] < info.Groups[j]
				})
			}
		}
		out = append(out, info)
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := strings.ToLower(out[i].Username), strings.ToLower(out[j].Username)
		if a != b {
			return a < b
		}
		return out[i].Username < out[j].Username
	})
	return out, nil
}

// Groups enumerates local Windows groups with their SID, members and
// built-in/system classification. Members are sorted case-insensitively.
func (a *Adapter) Groups(ctx context.Context) ([]contract.GroupInfo, *errs.Error) {
	if err := ctx.Err(); err != nil {
		return nil, ctxError(contract.CapGroupList, err)
	}
	if !netapiAvailable() {
		return nil, contract.Unsupported(platformName, contract.CapGroupList, "netapi32.dll unavailable")
	}
	groups, e := a.localGroupsSnapshot(ctx, contract.CapGroupList)
	if e != nil {
		return nil, e
	}
	out := make([]contract.GroupInfo, 0, len(groups))
	for _, g := range groups {
		members := append([]string(nil), g.Members...)
		sort.SliceStable(members, func(i, j int) bool {
			a, b := strings.ToLower(members[i]), strings.ToLower(members[j])
			if a != b {
				return a < b
			}
			return members[i] < members[j]
		})
		out = append(out, contract.GroupInfo{
			Name:    g.Name,
			GID:     g.GID,
			Members: members,
			System:  sidIsBuiltinGroup(g.GID),
		})
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := strings.ToLower(out[i].Name), strings.ToLower(out[j].Name)
		if a != b {
			return a < b
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

func resolveGroupChangeName(change contract.GroupChange) (string, *errs.Error) {
	if change.Name != "" {
		return change.Name, nil
	}
	gid := change.GID
	if strings.HasPrefix(gid, "s-") {
		gid = "S" + gid[1:]
	}
	sid, err := syscall.StringToSid(gid)
	if err != nil {
		return "", accountResolveErr(contract.CapGroupApply, "group", err)
	}
	name, _, _, err := sid.LookupAccount("")
	if err != nil {
		return "", accountResolveErr(contract.CapGroupApply, "group", err)
	}
	if name == "" {
		e := errs.New(errs.NotFound, "group not found")
		e.Platform = platformName
		return "", e
	}
	return name, nil
}

func builtinUserTarget(username string) (string, bool) {
	sid, err := lookupAccountSID(username)
	if err != nil || sid == nil {
		return "", false
	}
	s := sidText(sid)
	if s == "" {
		return "", false
	}
	return s, sidIsBuiltinUser(s)
}

// UserApply performs local account mutations through netapi32 account APIs.
// Passwords are written only through NetUserAdd / NetUserSetInfo buffers.
// Built-in/system accounts cannot be deleted or locked, and the built-in
// Administrator cannot be removed from Administrators.
func (a *Adapter) UserApply(ctx context.Context, change contract.UserChange) *errs.Error {
	if err := ctx.Err(); err != nil {
		return ctxError(contract.CapUserApply, err)
	}
	norm, e := normalizeUserChange(change)
	if e != nil {
		return e
	}
	if !netapiAvailable() {
		return contract.Unsupported(platformName, contract.CapUserApply, "netapi32.dll unavailable")
	}
	if e := a.requireAdmin(contract.CapUserApply); e != nil {
		return e
	}
	switch norm.Action {
	case "create":
		return a.userCreate(norm)
	case "update":
		return netUserSetHome(norm.Username, norm.Home)
	case "delete":
		if _, builtin := builtinUserTarget(norm.Username); builtin {
			e := errs.New(errs.PermissionDenied, "refusing to delete a built-in/system user account")
			e.Platform = platformName
			return e
		}
		return netUserDel(norm.Username)
	case "set_password":
		return netUserSetPassword(norm.Username, norm.Password)
	case "add_group", "remove_group":
		return a.userChangeGroups(norm, norm.Action == "add_group")
	case "lock", "unlock":
		return a.userSetLocked(norm.Username, norm.Action == "lock")
	}
	return invalidArg("unsupported user action")
}

func (a *Adapter) userCreate(change contract.UserChange) *errs.Error {
	for _, group := range change.Groups {
		exists, e := localGroupExists(group, contract.CapUserApply)
		if e != nil {
			return e
		}
		if !exists {
			e := errs.New(errs.NotFound, "local group not found")
			e.Platform = platformName
			return e
		}
	}
	if e := netUserAdd(change.Username, change.Password, change.Home); e != nil {
		return e
	}
	if len(change.Groups) == 0 {
		return nil
	}
	sid, err := lookupAccountSID(change.Username)
	if err != nil || sid == nil {
		_ = netUserDel(change.Username)
		if err != nil {
			return accountResolveErr(contract.CapUserApply, "user", err)
		}
		return contract.Failed(platformName, contract.CapUserApply, "user_sid_unavailable")
	}
	for _, group := range change.Groups {
		if e := netLocalGroupChangeMember(contract.CapUserApply, group, sid, true); e != nil {
			_ = netUserDel(change.Username)
			return e
		}
	}
	return nil
}

func (a *Adapter) userChangeGroups(change contract.UserChange, add bool) *errs.Error {
	userSID, err := lookupAccountSID(change.Username)
	if err != nil {
		return accountResolveErr(contract.CapUserApply, "user", err)
	}
	if userSID == nil {
		return contract.Failed(platformName, contract.CapUserApply, "user_sid_unavailable")
	}
	userSIDStr := sidText(userSID)
	type groupTarget struct {
		name string
		sid  string
	}
	targets := make([]groupTarget, 0, len(change.Groups))
	for _, group := range change.Groups {
		exists, e := localGroupExists(group, contract.CapUserApply)
		if e != nil {
			return e
		}
		if !exists {
			e := errs.New(errs.NotFound, "local group not found")
			e.Platform = platformName
			return e
		}
		gt := groupTarget{name: group}
		if sid, err := lookupAccountSID(group); err == nil && sid != nil {
			gt.sid = sidText(sid)
		}
		targets = append(targets, gt)
	}
	if !add && sidIsBuiltinAdministrator(userSIDStr) {
		for _, t := range targets {
			if t.sid == builtinAdministratorsSID {
				e := errs.New(errs.PermissionDenied, "refusing to remove the built-in Administrator from Administrators")
				e.Platform = platformName
				return e
			}
		}
	}
	done := make([]string, 0, len(targets))
	for _, t := range targets {
		if e := netLocalGroupChangeMember(contract.CapUserApply, t.name, userSID, add); e != nil {
			for _, d := range done {
				_ = netLocalGroupChangeMember(contract.CapUserApply, d, userSID, !add)
			}
			return e
		}
		done = append(done, t.name)
	}
	return nil
}

func (a *Adapter) userSetLocked(username string, lock bool) *errs.Error {
	if lock {
		if _, builtin := builtinUserTarget(username); builtin {
			e := errs.New(errs.PermissionDenied, "refusing to lock a built-in/system user account")
			e.Platform = platformName
			return e
		}
	}
	flags, e := netUserGetFlags(username)
	if e != nil {
		return e
	}
	newFlags := flags
	if lock {
		newFlags |= ufAccountDisable
	} else {
		newFlags &^= ufAccountDisable
	}
	if newFlags == flags {
		return nil
	}
	return netUserSetFlags(username, newFlags)
}

// GroupApply performs local group mutations through netapi32 local group
// APIs. Built-in/system groups cannot be deleted, and the built-in
// Administrator cannot be removed from Administrators.
func (a *Adapter) GroupApply(ctx context.Context, change contract.GroupChange) *errs.Error {
	if err := ctx.Err(); err != nil {
		return ctxError(contract.CapGroupApply, err)
	}
	norm, e := normalizeGroupChange(change)
	if e != nil {
		return e
	}
	if !netapiAvailable() {
		return contract.Unsupported(platformName, contract.CapGroupApply, "netapi32.dll unavailable")
	}
	if e := a.requireAdmin(contract.CapGroupApply); e != nil {
		return e
	}
	switch norm.Action {
	case "create":
		return netLocalGroupAdd(norm.Name)
	case "delete":
		name, e := resolveGroupChangeName(norm)
		if e != nil {
			return e
		}
		if sid, err := lookupAccountSID(name); err == nil && sid != nil && sidIsBuiltinGroup(sidText(sid)) {
			e := errs.New(errs.PermissionDenied, "refusing to delete a built-in/system local group")
			e.Platform = platformName
			return e
		}
		return netLocalGroupDel(name)
	case "add_member", "remove_member":
		name, e := resolveGroupChangeName(norm)
		if e != nil {
			return e
		}
		memberSID, err := resolvePrincipal(norm.Member)
		if err != nil {
			return accountResolveErr(contract.CapGroupApply, "member", err)
		}
		if memberSID == nil {
			return contract.Failed(platformName, contract.CapGroupApply, "member_sid_unavailable")
		}
		if norm.Action == "remove_member" {
			groupSID, _ := lookupAccountSID(name)
			if groupSID != nil && sidText(groupSID) == builtinAdministratorsSID &&
				sidIsBuiltinAdministrator(sidText(memberSID)) {
				e := errs.New(errs.PermissionDenied, "refusing to remove the built-in Administrator from Administrators")
				e.Platform = platformName
				return e
			}
		}
		return netLocalGroupChangeMember(contract.CapGroupApply, name, memberSID, norm.Action == "add_member")
	}
	return invalidArg("unsupported group action")
}
