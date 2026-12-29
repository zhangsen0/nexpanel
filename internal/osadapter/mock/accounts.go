package mock

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

const (
	maxMockAccountID       = 4294967294
	maxMockPasswordLength  = 1024
	maxMockAccountGroupLen = 128
	maxMockAccountPathLen  = 4096
)

var mockUserAccountPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.@$-]{0,127}$`)

func cloneMockUsers(in []contract.UserInfo) []contract.UserInfo {
	out := make([]contract.UserInfo, len(in))
	for i, u := range in {
		out[i] = u
		out[i].Groups = append([]string(nil), u.Groups...)
	}
	return out
}

func cloneMockGroups(in []contract.GroupInfo) []contract.GroupInfo {
	out := make([]contract.GroupInfo, len(in))
	for i, g := range in {
		out[i] = g
		out[i].Members = append([]string(nil), g.Members...)
	}
	return out
}

func defaultLinuxAccounts() ([]contract.UserInfo, []contract.GroupInfo) {
	users := []contract.UserInfo{
		{Username: "root", UID: "0", GID: "0", Home: "/root", Shell: "/bin/bash", System: true},
		{Username: "alice", UID: "1000", GID: "1000", Home: "/home/alice", Shell: "/bin/bash"},
	}
	groups := []contract.GroupInfo{
		{Name: "root", GID: "0", System: true},
		{Name: "wheel", GID: "10", System: true},
		{Name: "users", GID: "1000"},
		{Name: "staff", GID: "1001", Members: []string{"alice"}},
	}
	return users, groups
}

func defaultWindowsAccounts() ([]contract.UserInfo, []contract.GroupInfo) {
	users := []contract.UserInfo{
		{
			Username: "Administrator", UID: "S-1-5-21-1000-500", GID: "S-1-5-32-544",
			Home: `C:\Users\Administrator`, System: true,
		},
		{
			Username: "alice", UID: "S-1-5-21-1000-1001", GID: "S-1-5-32-545",
			Home: `C:\Users\alice`,
		},
	}
	groups := []contract.GroupInfo{
		{Name: "Administrators", GID: "S-1-5-32-544", Members: []string{"Administrator"}, System: true},
		{Name: "Users", GID: "S-1-5-32-545", Members: []string{"alice"}, System: true},
	}
	return users, groups
}

// seedAccountState uses profile-supplied accounts when present and otherwise
// synthesizes a small deterministic set for the profile platform.
func seedAccountState(p *profile) ([]contract.UserInfo, []contract.GroupInfo) {
	if len(p.users) > 0 || len(p.groups) > 0 {
		return cloneMockUsers(p.users), cloneMockGroups(p.groups)
	}
	if p.identity.OS == "windows" {
		return defaultWindowsAccounts()
	}
	return defaultLinuxAccounts()
}

func (a *Adapter) windowsPlatform() bool { return a.platform == "windows" }

func (a *Adapter) accountKey(name string) string {
	if a.windowsPlatform() {
		return strings.ToLower(name)
	}
	return name
}

func (a *Adapter) accountNamesEqual(left, right string) bool {
	return a.accountKey(left) == a.accountKey(right)
}

func hasMockAccountControlChars(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) {
			return true
		}
	}
	return false
}

func (a *Adapter) accountInvalid(format string, args ...any) *errs.Error {
	return a.errf(errs.InvalidArgument, fmt.Sprintf(format, args...))
}

func (a *Adapter) accountConflict(format string, args ...any) *errs.Error {
	return a.errf(errs.Conflict, fmt.Sprintf(format, args...))
}

func (a *Adapter) accountNotFound(format string, args ...any) *errs.Error {
	return a.errf(errs.NotFound, fmt.Sprintf(format, args...))
}

func (a *Adapter) accountDenied(message string) *errs.Error {
	return a.errf(errs.PermissionDenied, message)
}

func (a *Adapter) accountUnsupported(message string) *errs.Error {
	return a.errf(errs.Unsupported, message)
}

func isBuiltinWindowsUser(name string) bool {
	switch strings.ToLower(name) {
	case "administrator", "guest", "defaultaccount", "wdagutilityaccount", "system":
		return true
	}
	return false
}

func isBuiltinWindowsGroup(name string) bool {
	switch strings.ToLower(name) {
	case "administrators", "users", "guests", "power users",
		"remote desktop users", "network", "system":
		return true
	}
	return false
}

func (a *Adapter) validateAccountName(kind, raw string) *errs.Error {
	if a.windowsPlatform() {
		if raw == "" {
			return a.accountInvalid("%s is required", kind)
		}
		if raw != strings.TrimSpace(raw) {
			return a.accountInvalid("%s must not have surrounding whitespace", kind)
		}
		maxRunes := 256
		if kind == "username" || kind == "member username" {
			maxRunes = 20
		}
		if utf8.RuneCountInString(raw) > maxRunes {
			return a.accountInvalid("%s is too long", kind)
		}
		if hasMockAccountControlChars(raw) {
			return a.accountInvalid("%s must not contain control characters", kind)
		}
		if strings.ContainsAny(raw, "\"/\\[]:;|=,+*?<>@") {
			return a.accountInvalid("%s contains characters that are not allowed in a Windows account name", kind)
		}
		if strings.HasSuffix(raw, ".") || strings.Trim(raw, ". ") == "" {
			return a.accountInvalid("invalid %s", kind)
		}
		return nil
	}
	if !mockUserAccountPattern.MatchString(raw) {
		return a.accountInvalid("invalid %s", kind)
	}
	return nil
}

func (a *Adapter) validateAccountPassword(raw string, required bool) *errs.Error {
	if raw == "" {
		if required {
			return a.accountInvalid("password is required")
		}
		return nil
	}
	if !utf8.ValidString(raw) {
		return a.accountInvalid("password is not valid UTF-8")
	}
	if len(raw) > maxMockPasswordLength {
		return a.accountInvalid("password exceeds maximum length")
	}
	if hasMockAccountControlChars(raw) {
		return a.accountInvalid("password must not contain control characters")
	}
	return nil
}

func (a *Adapter) validateAccountPath(kind, raw string) *errs.Error {
	if raw == "" {
		return nil
	}
	if len(raw) > maxMockAccountPathLen || hasMockAccountControlChars(raw) {
		return a.accountInvalid("invalid %s path", kind)
	}
	if a.windowsPlatform() {
		if raw != strings.TrimSpace(raw) {
			return a.accountInvalid("%s path must not have surrounding whitespace", kind)
		}
		return nil
	}
	if strings.Contains(raw, ":") || !filepath.IsAbs(raw) {
		return a.accountInvalid("%s must be an absolute path", kind)
	}
	return nil
}

func (a *Adapter) validateAccountID(kind, raw string) (string, *errs.Error) {
	if raw == "" {
		return "", a.accountInvalid("invalid %s", kind)
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < '0' || raw[i] > '9' {
			return "", a.accountInvalid("invalid %s", kind)
		}
	}
	value, err := strconv.ParseUint(raw, 10, 32)
	if err != nil || value > maxMockAccountID {
		return "", a.accountInvalid("invalid %s", kind)
	}
	if value == 0 {
		return "", a.accountDenied("refusing to use privileged ID 0")
	}
	return strconv.FormatUint(value, 10), nil
}

func (a *Adapter) guardProtectedUserName(name string) *errs.Error {
	if a.accountNamesEqual(name, "root") {
		return a.accountDenied("refusing to modify protected account root")
	}
	if a.windowsPlatform() && isBuiltinWindowsUser(name) {
		return a.accountDenied("refusing to modify built-in account " + name)
	}
	return nil
}

func (a *Adapter) guardProtectedGroupName(name string) *errs.Error {
	if a.accountNamesEqual(name, "root") {
		return a.accountDenied("refusing to modify protected group root")
	}
	if a.windowsPlatform() && isBuiltinWindowsGroup(name) {
		return a.accountDenied("refusing to modify built-in group " + name)
	}
	return nil
}

func (a *Adapter) guardMembershipGroupName(name string) *errs.Error {
	if a.accountNamesEqual(name, "root") {
		return a.accountDenied("refusing to use critical group root")
	}
	return nil
}

func (a *Adapter) validateGroupList(groups []string, required bool) ([]string, *errs.Error) {
	if len(groups) == 0 {
		if required {
			return nil, a.accountInvalid("at least one group is required")
		}
		return nil, nil
	}
	if len(groups) > maxMockAccountGroupLen {
		return nil, a.accountInvalid("too many groups (maximum %d)", maxMockAccountGroupLen)
	}
	out := make([]string, 0, len(groups))
	seen := map[string]bool{}
	for _, raw := range groups {
		if e := a.validateAccountName("group name", raw); e != nil {
			return nil, e
		}
		if e := a.guardMembershipGroupName(raw); e != nil {
			return nil, e
		}
		key := a.accountKey(raw)
		if !seen[key] {
			seen[key] = true
			out = append(out, raw)
		}
	}
	return out, nil
}

func (a *Adapter) findUserIndexLocked(name string) int {
	for i := range a.users {
		if a.accountNamesEqual(a.users[i].Username, name) {
			return i
		}
	}
	return -1
}

func (a *Adapter) findGroupIndexLocked(name string) int {
	for i := range a.groups {
		if a.accountNamesEqual(a.groups[i].Name, name) {
			return i
		}
	}
	return -1
}

func (a *Adapter) memberIndex(members []string, name string) int {
	for i := range members {
		if a.accountNamesEqual(members[i], name) {
			return i
		}
	}
	return -1
}

func (a *Adapter) removeMemberFromGroupsLocked(username string) {
	for i := range a.groups {
		if idx := a.memberIndex(a.groups[i].Members, username); idx >= 0 {
			members := a.groups[i].Members
			a.groups[i].Members = append(members[:idx], members[idx+1:]...)
		}
	}
}

func (a *Adapter) setUserGroupsLocked(username string, groups []string) {
	a.removeMemberFromGroupsLocked(username)
	for _, name := range groups {
		idx := a.findGroupIndexLocked(name)
		if idx < 0 {
			continue
		}
		if a.memberIndex(a.groups[idx].Members, username) < 0 {
			a.groups[idx].Members = append(a.groups[idx].Members, username)
		}
	}
}

func (a *Adapter) nextAccountIDLocked(kind string, system bool) string {
	used := map[string]bool{}
	if kind == "UID" {
		for _, u := range a.users {
			if u.UID != "" {
				used[u.UID] = true
			}
		}
	} else {
		for _, g := range a.groups {
			if g.GID != "" {
				used[g.GID] = true
			}
		}
	}
	start := 1000
	if system {
		start = 100
	}
	for id := start; id < start+1000000; id++ {
		candidate := strconv.Itoa(id)
		if a.windowsPlatform() {
			if kind == "UID" {
				candidate = fmt.Sprintf("S-1-5-21-0-0-0-%d", id)
			} else {
				candidate = fmt.Sprintf("S-1-5-32-%d", id)
			}
		}
		if !used[candidate] {
			return candidate
		}
	}
	return ""
}

// Users returns deterministic local accounts with group memberships derived
// from the mock group database. Passwords are never part of the result.
func (a *Adapter) Users(ctx context.Context) ([]contract.UserInfo, *errs.Error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.ctxOrFaultLocked(ctx, contract.CapUserList); e != nil {
		return nil, e
	}
	groups := append([]contract.GroupInfo(nil), a.groups...)
	sort.Slice(groups, func(i, j int) bool { return groups[i].Name < groups[j].Name })
	groupNameByGID := map[string]string{}
	supplementary := map[string][]string{}
	for _, group := range groups {
		if group.GID != "" {
			key := a.accountKey(group.GID)
			if _, ok := groupNameByGID[key]; !ok {
				groupNameByGID[key] = group.Name
			}
		}
		for _, member := range group.Members {
			key := a.accountKey(member)
			supplementary[key] = append(supplementary[key], group.Name)
		}
	}
	out := make([]contract.UserInfo, 0, len(a.users))
	for _, user := range a.users {
		item := user
		item.Groups = make([]string, 0)
		seen := map[string]bool{}
		if name, ok := groupNameByGID[a.accountKey(user.GID)]; ok {
			seen[a.accountKey(name)] = true
			item.Groups = append(item.Groups, name)
		}
		extras := append([]string(nil), supplementary[a.accountKey(user.Username)]...)
		sort.Strings(extras)
		for _, name := range extras {
			key := a.accountKey(name)
			if !seen[key] {
				seen[key] = true
				item.Groups = append(item.Groups, name)
			}
		}
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Username < out[j].Username })
	return out, nil
}

// Groups returns deterministic local groups with sorted unique members.
func (a *Adapter) Groups(ctx context.Context) ([]contract.GroupInfo, *errs.Error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.ctxOrFaultLocked(ctx, contract.CapGroupList); e != nil {
		return nil, e
	}
	out := make([]contract.GroupInfo, 0, len(a.groups))
	for _, group := range a.groups {
		item := group
		item.Members = make([]string, 0, len(group.Members))
		seen := map[string]bool{}
		for _, member := range group.Members {
			key := a.accountKey(member)
			if !seen[key] {
				seen[key] = true
				item.Members = append(item.Members, member)
			}
		}
		sort.Strings(item.Members)
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// UserApply performs a structured local account mutation in memory.
func (a *Adapter) UserApply(ctx context.Context, change contract.UserChange) *errs.Error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.ctxOrFaultLocked(ctx, contract.CapUserApply); e != nil {
		return e
	}
	switch strings.ToLower(strings.TrimSpace(change.Action)) {
	case "create":
		return a.userCreateLocked(change)
	case "update":
		return a.userUpdateLocked(change)
	case "delete":
		return a.userDeleteLocked(change)
	case "set_password":
		return a.userSetPasswordLocked(change)
	case "add_group":
		return a.userGroupChangeLocked(change, true)
	case "remove_group":
		return a.userGroupChangeLocked(change, false)
	case "lock":
		return a.userLockLocked(change, true)
	case "unlock":
		return a.userLockLocked(change, false)
	default:
		return a.accountInvalid("unsupported user action %q", change.Action)
	}
}

func (a *Adapter) userCreateLocked(change contract.UserChange) *errs.Error {
	if e := a.validateAccountName("username", change.Username); e != nil {
		return e
	}
	if e := a.guardProtectedUserName(change.Username); e != nil {
		return e
	}
	if a.windowsPlatform() {
		if change.System {
			return a.accountUnsupported("creating built-in/system accounts is not supported")
		}
		if change.UID != "" || change.GID != "" {
			return a.accountUnsupported("Windows assigns account IDs automatically; uid/gid cannot be set")
		}
		if change.Shell != "" {
			return a.accountUnsupported("Windows local accounts do not have a login shell field; shell cannot be set")
		}
		if change.RemoveHome {
			return a.accountUnsupported("removing a user's home directory is not supported; use filesystem.delete")
		}
	}
	if e := a.validateAccountPassword(change.Password, false); e != nil {
		return e
	}
	if e := a.validateAccountPath("home", change.Home); e != nil {
		return e
	}
	if e := a.validateAccountPath("shell", change.Shell); e != nil {
		return e
	}
	uid := ""
	if change.UID != "" {
		normalized, e := a.validateAccountID("UID", change.UID)
		if e != nil {
			return e
		}
		uid = normalized
	}
	gid := ""
	if change.GID != "" {
		normalized, e := a.validateAccountID("GID", change.GID)
		if e != nil {
			return e
		}
		gid = normalized
	}
	groups, e := a.validateGroupList(change.Groups, false)
	if e != nil {
		return e
	}
	if a.findUserIndexLocked(change.Username) >= 0 {
		return a.accountConflict("user %q already exists", change.Username)
	}
	if uid != "" {
		for _, user := range a.users {
			if a.accountNamesEqual(user.UID, uid) {
				return a.accountConflict("UID %s is already in use", uid)
			}
		}
	}
	groupIndexes := make([]int, 0, len(groups))
	for _, name := range groups {
		idx := a.findGroupIndexLocked(name)
		if idx < 0 {
			return a.accountNotFound("group %q not found", name)
		}
		if a.groups[idx].GID == "0" {
			return a.accountDenied("refusing to use critical group with GID 0")
		}
		groupIndexes = append(groupIndexes, idx)
	}
	if uid == "" {
		uid = a.nextAccountIDLocked("UID", change.System)
	}
	a.users = append(a.users, contract.UserInfo{
		Username: change.Username,
		UID:      uid,
		GID:      gid,
		Home:     change.Home,
		Shell:    change.Shell,
		System:   change.System,
	})
	for _, idx := range groupIndexes {
		if a.memberIndex(a.groups[idx].Members, change.Username) < 0 {
			a.groups[idx].Members = append(a.groups[idx].Members, change.Username)
		}
	}
	if change.Password != "" {
		if a.passwords == nil {
			a.passwords = map[string]bool{}
		}
		a.passwords[a.accountKey(change.Username)] = true
	}
	return nil
}

func (a *Adapter) userUpdateLocked(change contract.UserChange) *errs.Error {
	if e := a.validateAccountName("username", change.Username); e != nil {
		return e
	}
	if e := a.guardProtectedUserName(change.Username); e != nil {
		return e
	}
	if change.Password != "" {
		return a.accountInvalid("password is only accepted by create and set_password")
	}
	if a.windowsPlatform() {
		if change.UID != "" || change.GID != "" {
			return a.accountUnsupported("Windows account SIDs are immutable; uid/gid cannot be set")
		}
		if change.Shell != "" {
			return a.accountUnsupported("Windows local accounts do not have a login shell field; shell cannot be set")
		}
		if len(change.Groups) > 0 {
			return a.accountUnsupported("use add_group/remove_group to change group membership")
		}
		if change.Home == "" {
			return a.accountInvalid("update requires a home path")
		}
		if e := a.validateAccountPath("home", change.Home); e != nil {
			return e
		}
		idx := a.findUserIndexLocked(change.Username)
		if idx < 0 {
			return a.accountNotFound("user %q not found", change.Username)
		}
		if a.users[idx].UID == "0" {
			return a.accountDenied("refusing to modify protected account with UID 0")
		}
		a.users[idx].Home = change.Home
		return nil
	}
	if e := a.validateAccountPath("home", change.Home); e != nil {
		return e
	}
	if e := a.validateAccountPath("shell", change.Shell); e != nil {
		return e
	}
	uid := ""
	if change.UID != "" {
		normalized, e := a.validateAccountID("UID", change.UID)
		if e != nil {
			return e
		}
		uid = normalized
	}
	gid := ""
	if change.GID != "" {
		normalized, e := a.validateAccountID("GID", change.GID)
		if e != nil {
			return e
		}
		gid = normalized
	}
	groups, e := a.validateGroupList(change.Groups, false)
	if e != nil {
		return e
	}
	if uid == "" && gid == "" && change.Home == "" && change.Shell == "" && len(groups) == 0 {
		return a.accountInvalid("update requires uid, gid, home or shell")
	}
	idx := a.findUserIndexLocked(change.Username)
	if idx < 0 {
		return a.accountNotFound("user %q not found", change.Username)
	}
	if a.users[idx].UID == "0" {
		return a.accountDenied("refusing to modify protected account with UID 0")
	}
	if uid != "" {
		for i, user := range a.users {
			if i != idx && a.accountNamesEqual(user.UID, uid) {
				return a.accountConflict("UID %s is already in use", uid)
			}
		}
	}
	for _, name := range groups {
		gidx := a.findGroupIndexLocked(name)
		if gidx < 0 {
			return a.accountNotFound("group %q not found", name)
		}
		if a.groups[gidx].GID == "0" {
			return a.accountDenied("refusing to use critical group with GID 0")
		}
	}
	user := &a.users[idx]
	if uid != "" {
		user.UID = uid
	}
	if gid != "" {
		user.GID = gid
	}
	if change.Home != "" {
		user.Home = change.Home
	}
	if change.Shell != "" {
		user.Shell = change.Shell
	}
	if len(groups) > 0 {
		a.setUserGroupsLocked(change.Username, groups)
	}
	return nil
}

func (a *Adapter) userDeleteLocked(change contract.UserChange) *errs.Error {
	if e := a.validateAccountName("username", change.Username); e != nil {
		return e
	}
	if e := a.guardProtectedUserName(change.Username); e != nil {
		return e
	}
	if change.Password != "" {
		return a.accountInvalid("password is only accepted by create and set_password")
	}
	if a.windowsPlatform() && change.RemoveHome {
		return a.accountUnsupported("removing a user's home directory is not supported; use filesystem.delete")
	}
	idx := a.findUserIndexLocked(change.Username)
	if idx < 0 {
		return a.accountNotFound("user %q not found", change.Username)
	}
	if a.users[idx].UID == "0" {
		return a.accountDenied("refusing to modify protected account with UID 0")
	}
	a.removeMemberFromGroupsLocked(a.users[idx].Username)
	delete(a.passwords, a.accountKey(a.users[idx].Username))
	a.users = append(a.users[:idx], a.users[idx+1:]...)
	return nil
}

func (a *Adapter) userSetPasswordLocked(change contract.UserChange) *errs.Error {
	if e := a.validateAccountName("username", change.Username); e != nil {
		return e
	}
	if e := a.guardProtectedUserName(change.Username); e != nil {
		return e
	}
	if e := a.validateAccountPassword(change.Password, true); e != nil {
		return e
	}
	idx := a.findUserIndexLocked(change.Username)
	if idx < 0 {
		return a.accountNotFound("user %q not found", change.Username)
	}
	if a.users[idx].UID == "0" {
		return a.accountDenied("refusing to modify protected account with UID 0")
	}
	if a.passwords == nil {
		a.passwords = map[string]bool{}
	}
	a.passwords[a.accountKey(a.users[idx].Username)] = true
	return nil
}

func (a *Adapter) userGroupChangeLocked(change contract.UserChange, add bool) *errs.Error {
	if e := a.validateAccountName("username", change.Username); e != nil {
		return e
	}
	if e := a.guardProtectedUserName(change.Username); e != nil {
		return e
	}
	if change.Password != "" {
		return a.accountInvalid("password is only accepted by create and set_password")
	}
	groups, e := a.validateGroupList(change.Groups, true)
	if e != nil {
		return e
	}
	idx := a.findUserIndexLocked(change.Username)
	if idx < 0 {
		return a.accountNotFound("user %q not found", change.Username)
	}
	if a.users[idx].UID == "0" {
		return a.accountDenied("refusing to modify protected account with UID 0")
	}
	groupIndexes := make([]int, 0, len(groups))
	for _, name := range groups {
		gidx := a.findGroupIndexLocked(name)
		if gidx < 0 {
			return a.accountNotFound("group %q not found", name)
		}
		if a.groups[gidx].GID == "0" {
			return a.accountDenied("refusing to use critical group with GID 0")
		}
		groupIndexes = append(groupIndexes, gidx)
	}
	username := a.users[idx].Username
	for _, gidx := range groupIndexes {
		pos := a.memberIndex(a.groups[gidx].Members, username)
		if add {
			if pos < 0 {
				a.groups[gidx].Members = append(a.groups[gidx].Members, username)
			}
			continue
		}
		if pos >= 0 {
			members := a.groups[gidx].Members
			a.groups[gidx].Members = append(members[:pos], members[pos+1:]...)
		}
	}
	return nil
}

func (a *Adapter) userLockLocked(change contract.UserChange, lock bool) *errs.Error {
	if e := a.validateAccountName("username", change.Username); e != nil {
		return e
	}
	if e := a.guardProtectedUserName(change.Username); e != nil {
		return e
	}
	if change.Password != "" {
		return a.accountInvalid("password is only accepted by create and set_password")
	}
	idx := a.findUserIndexLocked(change.Username)
	if idx < 0 {
		return a.accountNotFound("user %q not found", change.Username)
	}
	if a.users[idx].UID == "0" {
		return a.accountDenied("refusing to modify protected account with UID 0")
	}
	a.users[idx].Disabled = lock
	return nil
}

// GroupApply performs a structured local group mutation in memory.
func (a *Adapter) GroupApply(ctx context.Context, change contract.GroupChange) *errs.Error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.ctxOrFaultLocked(ctx, contract.CapGroupApply); e != nil {
		return e
	}
	switch strings.ToLower(strings.TrimSpace(change.Action)) {
	case "create":
		return a.groupCreateLocked(change)
	case "delete":
		return a.groupDeleteLocked(change)
	case "add_member":
		return a.groupMemberLocked(change, true)
	case "remove_member":
		return a.groupMemberLocked(change, false)
	default:
		return a.accountInvalid("unsupported group action %q", change.Action)
	}
}

func (a *Adapter) groupCreateLocked(change contract.GroupChange) *errs.Error {
	if e := a.validateAccountName("group name", change.Name); e != nil {
		return e
	}
	if e := a.guardProtectedGroupName(change.Name); e != nil {
		return e
	}
	if change.Member != "" {
		return a.accountInvalid("member is not accepted by create")
	}
	if a.windowsPlatform() && change.System {
		return a.accountUnsupported("creating built-in/system groups is not supported")
	}
	gid := ""
	if change.GID != "" {
		if a.windowsPlatform() {
			return a.accountUnsupported("Windows assigns group SIDs automatically; gid cannot be set")
		}
		normalized, e := a.validateAccountID("GID", change.GID)
		if e != nil {
			return e
		}
		gid = normalized
	}
	if a.findGroupIndexLocked(change.Name) >= 0 {
		return a.accountConflict("group %q already exists", change.Name)
	}
	if gid != "" {
		for _, group := range a.groups {
			if a.accountNamesEqual(group.GID, gid) {
				return a.accountConflict("GID %s is already in use", gid)
			}
		}
	}
	if gid == "" {
		gid = a.nextAccountIDLocked("GID", change.System)
	}
	a.groups = append(a.groups, contract.GroupInfo{
		Name:    change.Name,
		GID:     gid,
		Members: []string{},
		System:  change.System,
	})
	return nil
}

func (a *Adapter) groupDeleteLocked(change contract.GroupChange) *errs.Error {
	if e := a.validateAccountName("group name", change.Name); e != nil {
		return e
	}
	if e := a.guardProtectedGroupName(change.Name); e != nil {
		return e
	}
	idx := a.findGroupIndexLocked(change.Name)
	if idx < 0 {
		return a.accountNotFound("group %q not found", change.Name)
	}
	if a.groups[idx].GID == "0" {
		return a.accountDenied("refusing to delete protected group with GID 0")
	}
	a.groups = append(a.groups[:idx], a.groups[idx+1:]...)
	return nil
}

func (a *Adapter) groupMemberLocked(change contract.GroupChange, add bool) *errs.Error {
	if e := a.validateAccountName("group name", change.Name); e != nil {
		return e
	}
	if e := a.guardMembershipGroupName(change.Name); e != nil {
		return e
	}
	if e := a.validateAccountName("member username", change.Member); e != nil {
		return e
	}
	if e := a.guardProtectedUserName(change.Member); e != nil {
		return e
	}
	gidx := a.findGroupIndexLocked(change.Name)
	if gidx < 0 {
		return a.accountNotFound("group %q not found", change.Name)
	}
	if a.groups[gidx].GID == "0" {
		return a.accountDenied("refusing to modify protected group with GID 0")
	}
	uidx := a.findUserIndexLocked(change.Member)
	if uidx < 0 {
		return a.accountNotFound("user %q not found", change.Member)
	}
	if a.users[uidx].UID == "0" {
		return a.accountDenied("refusing to modify protected account with UID 0")
	}
	member := a.users[uidx].Username
	pos := a.memberIndex(a.groups[gidx].Members, member)
	if add {
		if pos < 0 {
			a.groups[gidx].Members = append(a.groups[gidx].Members, member)
		}
		return nil
	}
	if pos >= 0 {
		members := a.groups[gidx].Members
		a.groups[gidx].Members = append(members[:pos], members[pos+1:]...)
	}
	return nil
}
