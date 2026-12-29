//go:build linux

package linux

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

const (
	systemAccountIDThreshold = 1000
	maxAccountID             = 4294967294
	maxAccountPasswordLength = 1024
	maxAccountGroupList      = 128
)

var (
	accountReadNamePattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.@$-]{0,127}$`)
	userApplyTools         = []string{"useradd", "usermod", "userdel", "chpasswd", "gpasswd"}
	groupApplyTools        = []string{"groupadd", "groupdel", "gpasswd"}
)

type passwdRecord struct {
	Name  string
	UID   uint32
	GID   uint32
	Home  string
	Shell string
}

type groupRecord struct {
	Name    string
	GID     uint32
	Members []string
}

func permissionDenied(msg string) *errs.Error {
	e := errs.New(errs.PermissionDenied, msg)
	e.Platform = platformName
	return e
}

func conflictErr(format string, args ...any) *errs.Error {
	e := errs.New(errs.Conflict, fmt.Sprintf(format, args...))
	e.Platform = platformName
	return e
}

// readAccountFile reads an account database file from inside Root. Missing
// files are reported as (nil, false, nil); symlinks are resolved only when
// the resolved target stays inside Root.
func (a *Adapter) readAccountFile(capability, virtual string) ([]byte, bool, *errs.Error) {
	physical := a.hostPath(virtual)
	if _, err := os.Lstat(physical); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, fsErr(capability, err)
	}
	resolved, e := a.resolveExisting(virtual, physical, capability)
	if e != nil {
		return nil, false, e
	}
	data, err := os.ReadFile(resolved)
	if err != nil {
		return nil, false, fsErr(capability, err)
	}
	return data, true, nil
}

func parseAccountID(raw string) (uint32, bool) {
	if !isDecimalID(raw) {
		return 0, false
	}
	v, err := strconv.ParseUint(raw, 10, 32)
	if err != nil {
		return 0, false
	}
	return uint32(v), true
}

func validAccountReadName(raw string) bool {
	return accountReadNamePattern.MatchString(raw)
}

func parsePasswdFile(data []byte) []passwdRecord {
	records := make([]passwdRecord, 0, 32)
	seen := map[string]bool{}
	for _, rawLine := range strings.Split(string(data), "\n") {
		line := strings.TrimSuffix(rawLine, "\r")
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Split(line, ":")
		if len(fields) != 7 {
			continue
		}
		name := fields[0]
		if !validAccountReadName(name) || seen[name] {
			continue
		}
		uid, okUID := parseAccountID(fields[2])
		gid, okGID := parseAccountID(fields[3])
		if !okUID || !okGID {
			continue
		}
		if hasControlChars(fields[4]) || hasControlChars(fields[5]) || hasControlChars(fields[6]) {
			continue
		}
		home, shell := fields[5], fields[6]
		if home != "" && !filepath.IsAbs(home) {
			continue
		}
		if shell != "" && !filepath.IsAbs(shell) {
			continue
		}
		seen[name] = true
		records = append(records, passwdRecord{
			Name:  name,
			UID:   uid,
			GID:   gid,
			Home:  home,
			Shell: shell,
		})
	}
	sort.Slice(records, func(i, j int) bool { return records[i].Name < records[j].Name })
	return records
}

func parseGroupFile(data []byte) []groupRecord {
	records := make([]groupRecord, 0, 32)
	seen := map[string]bool{}
	for _, rawLine := range strings.Split(string(data), "\n") {
		line := strings.TrimSuffix(rawLine, "\r")
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Split(line, ":")
		if len(fields) != 4 {
			continue
		}
		name := fields[0]
		if !validAccountReadName(name) || seen[name] {
			continue
		}
		gid, ok := parseAccountID(fields[2])
		if !ok {
			continue
		}
		members := make([]string, 0, 4)
		memberSeen := map[string]bool{}
		if fields[3] != "" {
			for _, rawMember := range strings.Split(fields[3], ",") {
				if !validAccountReadName(rawMember) || memberSeen[rawMember] {
					continue
				}
				memberSeen[rawMember] = true
				members = append(members, rawMember)
			}
		}
		sort.Strings(members)
		seen[name] = true
		records = append(records, groupRecord{Name: name, GID: gid, Members: members})
	}
	sort.Slice(records, func(i, j int) bool { return records[i].Name < records[j].Name })
	return records
}

func parseShadowFile(data []byte) map[string]string {
	out := map[string]string{}
	for _, rawLine := range strings.Split(string(data), "\n") {
		line := strings.TrimSuffix(rawLine, "\r")
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Split(line, ":")
		if len(fields) < 2 {
			continue
		}
		name := fields[0]
		if !validAccountReadName(name) {
			continue
		}
		if _, exists := out[name]; exists {
			continue
		}
		out[name] = fields[1]
	}
	return out
}

func shadowPasswordDisabled(password string) bool {
	return strings.HasPrefix(password, "!") || strings.HasPrefix(password, "*")
}

func (a *Adapter) loadPasswd(capability string) ([]passwdRecord, bool, *errs.Error) {
	data, exists, e := a.readAccountFile(capability, "/etc/passwd")
	if e != nil || !exists {
		return nil, exists, e
	}
	return parsePasswdFile(data), true, nil
}

func (a *Adapter) loadGroup(capability string) ([]groupRecord, bool, *errs.Error) {
	data, exists, e := a.readAccountFile(capability, "/etc/group")
	if e != nil || !exists {
		return nil, exists, e
	}
	return parseGroupFile(data), true, nil
}

func (a *Adapter) loadShadow(capability string) map[string]string {
	data, exists, e := a.readAccountFile(capability, "/etc/shadow")
	if e != nil || !exists {
		return nil
	}
	return parseShadowFile(data)
}

func findPasswdRecord(records []passwdRecord, name string) (passwdRecord, bool) {
	for _, record := range records {
		if record.Name == name {
			return record, true
		}
	}
	return passwdRecord{}, false
}

func findGroupRecord(records []groupRecord, name string) (groupRecord, bool) {
	for _, record := range records {
		if record.Name == name {
			return record, true
		}
	}
	return groupRecord{}, false
}

// Users lists local accounts from <Root>/etc/passwd, enriching group names
// from <Root>/etc/group and lock state from <Root>/etc/shadow when readable.
// Host NSS is never consulted. Malformed lines are skipped and results are
// sorted by username.
func (a *Adapter) Users(ctx context.Context) ([]contract.UserInfo, *errs.Error) {
	capability := contract.CapUserList
	if err := ctx.Err(); err != nil {
		return nil, a.ctxError(capability, err)
	}
	records, exists, e := a.loadPasswd(capability)
	if e != nil {
		return nil, e
	}
	if !exists {
		return nil, contract.Unsupported(platformName, capability, "passwd file not found (/etc/passwd)")
	}
	groupRecords, groupExists, e := a.loadGroup(capability)
	if e != nil {
		return nil, e
	}
	if !groupExists {
		groupRecords = nil
	}
	shadow := a.loadShadow(capability)

	groupNameByGID := map[uint32]string{}
	supplementary := map[string][]string{}
	for _, group := range groupRecords {
		if _, ok := groupNameByGID[group.GID]; !ok {
			groupNameByGID[group.GID] = group.Name
		}
		for _, member := range group.Members {
			supplementary[member] = append(supplementary[member], group.Name)
		}
	}

	out := make([]contract.UserInfo, 0, len(records))
	for _, record := range records {
		groups := make([]string, 0, len(supplementary[record.Name])+1)
		seen := map[string]bool{}
		if primary, ok := groupNameByGID[record.GID]; ok && !seen[primary] {
			seen[primary] = true
			groups = append(groups, primary)
		}
		extra := append([]string(nil), supplementary[record.Name]...)
		sort.Strings(extra)
		for _, name := range extra {
			if !seen[name] {
				seen[name] = true
				groups = append(groups, name)
			}
		}
		out = append(out, contract.UserInfo{
			Username: record.Name,
			UID:      strconv.FormatUint(uint64(record.UID), 10),
			GID:      strconv.FormatUint(uint64(record.GID), 10),
			Home:     record.Home,
			Shell:    record.Shell,
			Groups:   groups,
			System:   record.UID < systemAccountIDThreshold,
			Disabled: shadowPasswordDisabled(shadow[record.Name]),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Username < out[j].Username })
	return out, nil
}

// Groups lists local groups from <Root>/etc/group. Malformed lines are
// skipped and results are sorted by group name with sorted unique members.
func (a *Adapter) Groups(ctx context.Context) ([]contract.GroupInfo, *errs.Error) {
	capability := contract.CapGroupList
	if err := ctx.Err(); err != nil {
		return nil, a.ctxError(capability, err)
	}
	records, exists, e := a.loadGroup(capability)
	if e != nil {
		return nil, e
	}
	if !exists {
		return nil, contract.Unsupported(platformName, capability, "group file not found (/etc/group)")
	}
	out := make([]contract.GroupInfo, 0, len(records))
	for _, record := range records {
		members := make([]string, len(record.Members))
		copy(members, record.Members)
		sort.Strings(members)
		out = append(out, contract.GroupInfo{
			Name:    record.Name,
			GID:     strconv.FormatUint(uint64(record.GID), 10),
			Members: members,
			System:  record.GID < systemAccountIDThreshold,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func validateAccountName(raw, kind string) *errs.Error {
	if !accountNamePattern.MatchString(raw) {
		return invalidArg("invalid %s", kind)
	}
	return nil
}

func guardProtectedUser(name string) *errs.Error {
	if name == "root" {
		return permissionDenied("refusing to modify protected account root")
	}
	return nil
}

func guardProtectedGroup(name string) *errs.Error {
	if name == "root" {
		return permissionDenied("refusing to modify protected group root")
	}
	return nil
}

func validateAccountID(kind, raw string) (uint32, *errs.Error) {
	if !isDecimalID(raw) {
		return 0, invalidArg("invalid %s %q", kind, raw)
	}
	v, err := strconv.ParseUint(raw, 10, 32)
	if err != nil || v > maxAccountID {
		return 0, invalidArg("invalid %s %q", kind, raw)
	}
	if v == 0 {
		return 0, permissionDenied("refusing to use privileged ID 0")
	}
	return uint32(v), nil
}

func validateAccountPath(kind, raw string) *errs.Error {
	if raw == "" {
		return nil
	}
	if len(raw) > 4096 || hasControlChars(raw) || strings.IndexByte(raw, ':') >= 0 {
		return invalidArg("invalid %s path", kind)
	}
	if !filepath.IsAbs(raw) {
		return invalidArg("%s must be an absolute path", kind)
	}
	return nil
}

func validateAccountPassword(raw string, required bool) *errs.Error {
	if raw == "" {
		if required {
			return invalidArg("password must not be empty")
		}
		return nil
	}
	if len(raw) > maxAccountPasswordLength {
		return invalidArg("password exceeds maximum length")
	}
	if hasControlChars(raw) {
		return invalidArg("password must not contain control characters")
	}
	return nil
}

func validateAccountGroupList(groups []string, required bool) ([]string, *errs.Error) {
	if len(groups) == 0 {
		if required {
			return nil, invalidArg("at least one group is required")
		}
		return nil, nil
	}
	if len(groups) > maxAccountGroupList {
		return nil, invalidArg("too many groups (maximum %d)", maxAccountGroupList)
	}
	out := make([]string, 0, len(groups))
	seen := map[string]bool{}
	for _, group := range groups {
		if e := validateAccountName(group, "group name"); e != nil {
			return nil, e
		}
		if e := guardProtectedGroup(group); e != nil {
			return nil, e
		}
		if !seen[group] {
			seen[group] = true
			out = append(out, group)
		}
	}
	return out, nil
}

func (a *Adapter) missingAccountTools(tools []string) []string {
	missing := make([]string, 0, len(tools))
	for _, tool := range tools {
		if _, ok := a.lookTool(tool); !ok {
			missing = append(missing, tool)
		}
	}
	return missing
}

func accountMissingToolsReason(missing []string) string {
	return "missing required tools: " + strings.Join(missing, ", ")
}

func (a *Adapter) requireAccountTools(capability string, tools ...string) *errs.Error {
	for _, tool := range tools {
		if _, ok := a.lookTool(tool); !ok {
			return contract.Unsupported(platformName, capability, tool+" binary not found")
		}
	}
	return nil
}

func rejectPasswordOutsideCreateSet(change contract.UserChange) *errs.Error {
	if change.Password != "" {
		return invalidArg("password is only accepted by create and set_password")
	}
	return nil
}

func validateUserIdentity(username string) *errs.Error {
	if e := validateAccountName(username, "username"); e != nil {
		return e
	}
	if e := guardProtectedUser(username); e != nil {
		return e
	}
	return nil
}

func (a *Adapter) checkUserTarget(capability, username string) (*passwdRecord, *errs.Error) {
	records, exists, e := a.loadPasswd(capability)
	if e != nil {
		return nil, e
	}
	if !exists {
		return nil, nil
	}
	record, ok := findPasswdRecord(records, username)
	if !ok {
		return nil, notFoundErr("user %q not found", username)
	}
	if record.UID == 0 {
		return nil, permissionDenied("refusing to modify protected account with UID 0")
	}
	return &record, nil
}

func (a *Adapter) userCreate(ctx context.Context, change contract.UserChange) *errs.Error {
	capability := contract.CapUserApply
	if e := validateAccountName(change.Username, "username"); e != nil {
		return e
	}
	if e := guardProtectedUser(change.Username); e != nil {
		return e
	}
	if e := validateAccountPassword(change.Password, false); e != nil {
		return e
	}
	if e := validateAccountPath("home", change.Home); e != nil {
		return e
	}
	if e := validateAccountPath("shell", change.Shell); e != nil {
		return e
	}
	var uid, gid uint32
	hasUID, hasGID := false, false
	if change.UID != "" {
		v, e := validateAccountID("UID", change.UID)
		if e != nil {
			return e
		}
		uid, hasUID = v, true
	}
	if change.GID != "" {
		v, e := validateAccountID("GID", change.GID)
		if e != nil {
			return e
		}
		gid, hasGID = v, true
	}
	groups, e := validateAccountGroupList(change.Groups, false)
	if e != nil {
		return e
	}
	passwd, passwdExists, e := a.loadPasswd(capability)
	if e != nil {
		return e
	}
	if passwdExists {
		for _, record := range passwd {
			if record.Name == change.Username {
				return conflictErr("user %q already exists", change.Username)
			}
			if hasUID && record.UID == uid {
				return conflictErr("UID %s is already in use", change.UID)
			}
		}
	}
	groupRecords, groupExists, e := a.loadGroup(capability)
	if e != nil {
		return e
	}
	if groupExists {
		for _, name := range groups {
			record, ok := findGroupRecord(groupRecords, name)
			if !ok {
				return notFoundErr("group %q not found", name)
			}
			if record.GID == 0 {
				return permissionDenied("refusing to use critical group with GID 0")
			}
		}
	}
	tools := []string{"useradd"}
	if change.Password != "" {
		tools = append(tools, "chpasswd")
	}
	if e := a.requireAccountTools(capability, tools...); e != nil {
		return e
	}
	args := make([]string, 0, 16)
	if change.System {
		args = append(args, "-M")
	} else {
		args = append(args, "-m")
	}
	if change.Home != "" {
		args = append(args, "-d", change.Home)
	}
	if change.Shell != "" {
		args = append(args, "-s", change.Shell)
	}
	if hasUID {
		args = append(args, "-u", strconv.FormatUint(uint64(uid), 10))
	}
	if hasGID {
		args = append(args, "-g", strconv.FormatUint(uint64(gid), 10))
	}
	if len(groups) > 0 {
		args = append(args, "-G", strings.Join(groups, ","))
	}
	if change.System {
		args = append(args, "-r")
	}
	args = append(args, change.Username)
	if _, e := a.runCommand(ctx, capability, "useradd", args, 0); e != nil {
		return e
	}
	if change.Password != "" {
		return a.setAccountPassword(ctx, capability, change.Username, change.Password)
	}
	return nil
}

func (a *Adapter) setAccountPassword(ctx context.Context, capability, username, password string) *errs.Error {
	stdin := []byte(username + ":" + password + "\n")
	_, e := a.runCommandWithStdin(ctx, capability, "chpasswd", nil, stdin, 0)
	return e
}

func (a *Adapter) userUpdate(ctx context.Context, change contract.UserChange) *errs.Error {
	capability := contract.CapUserApply
	if e := validateUserIdentity(change.Username); e != nil {
		return e
	}
	if e := rejectPasswordOutsideCreateSet(change); e != nil {
		return e
	}
	if e := validateAccountPath("home", change.Home); e != nil {
		return e
	}
	if e := validateAccountPath("shell", change.Shell); e != nil {
		return e
	}
	hasUID, hasGID := change.UID != "", change.GID != ""
	var uid, gid uint32
	if hasUID {
		v, e := validateAccountID("UID", change.UID)
		if e != nil {
			return e
		}
		uid = v
	}
	if hasGID {
		v, e := validateAccountID("GID", change.GID)
		if e != nil {
			return e
		}
		gid = v
	}
	groups, e := validateAccountGroupList(change.Groups, false)
	if e != nil {
		return e
	}
	if !hasUID && !hasGID && change.Home == "" && change.Shell == "" && len(groups) == 0 {
		return invalidArg("update requires uid, gid, home or shell")
	}
	if _, e := a.checkUserTarget(capability, change.Username); e != nil {
		return e
	}
	passwd, passwdExists, e := a.loadPasswd(capability)
	if e != nil {
		return e
	}
	if passwdExists && hasUID {
		for _, record := range passwd {
			if record.Name != change.Username && record.UID == uid {
				return conflictErr("UID %s is already in use", change.UID)
			}
		}
	}
	if len(groups) > 0 {
		groupRecords, groupExists, e := a.loadGroup(capability)
		if e != nil {
			return e
		}
		if groupExists {
			for _, name := range groups {
				record, ok := findGroupRecord(groupRecords, name)
				if !ok {
					return notFoundErr("group %q not found", name)
				}
				if record.GID == 0 {
					return permissionDenied("refusing to use critical group with GID 0")
				}
			}
		}
	}
	if e := a.requireAccountTools(capability, "usermod"); e != nil {
		return e
	}
	args := make([]string, 0, 12)
	if hasUID {
		args = append(args, "-u", strconv.FormatUint(uint64(uid), 10))
	}
	if hasGID {
		args = append(args, "-g", strconv.FormatUint(uint64(gid), 10))
	}
	if change.Home != "" {
		args = append(args, "-d", change.Home)
	}
	if change.Shell != "" {
		args = append(args, "-s", change.Shell)
	}
	if len(groups) > 0 {
		args = append(args, "-G", strings.Join(groups, ","))
	}
	args = append(args, change.Username)
	_, e = a.runCommand(ctx, capability, "usermod", args, 0)
	return e
}

func (a *Adapter) userDelete(ctx context.Context, change contract.UserChange) *errs.Error {
	capability := contract.CapUserApply
	if e := validateUserIdentity(change.Username); e != nil {
		return e
	}
	if e := rejectPasswordOutsideCreateSet(change); e != nil {
		return e
	}
	if _, e := a.checkUserTarget(capability, change.Username); e != nil {
		return e
	}
	if e := a.requireAccountTools(capability, "userdel"); e != nil {
		return e
	}
	args := make([]string, 0, 2)
	if change.RemoveHome {
		args = append(args, "-r")
	}
	args = append(args, change.Username)
	_, e := a.runCommand(ctx, capability, "userdel", args, 0)
	return e
}

func (a *Adapter) userSetPassword(ctx context.Context, change contract.UserChange) *errs.Error {
	capability := contract.CapUserApply
	if e := validateUserIdentity(change.Username); e != nil {
		return e
	}
	if e := validateAccountPassword(change.Password, true); e != nil {
		return e
	}
	if _, e := a.checkUserTarget(capability, change.Username); e != nil {
		return e
	}
	if e := a.requireAccountTools(capability, "chpasswd"); e != nil {
		return e
	}
	return a.setAccountPassword(ctx, capability, change.Username, change.Password)
}

func (a *Adapter) userAddGroup(ctx context.Context, change contract.UserChange) *errs.Error {
	capability := contract.CapUserApply
	if e := validateUserIdentity(change.Username); e != nil {
		return e
	}
	if e := rejectPasswordOutsideCreateSet(change); e != nil {
		return e
	}
	groups, e := validateAccountGroupList(change.Groups, true)
	if e != nil {
		return e
	}
	if _, e := a.checkUserTarget(capability, change.Username); e != nil {
		return e
	}
	groupRecords, groupExists, e := a.loadGroup(capability)
	if e != nil {
		return e
	}
	if groupExists {
		for _, name := range groups {
			record, ok := findGroupRecord(groupRecords, name)
			if !ok {
				return notFoundErr("group %q not found", name)
			}
			if record.GID == 0 {
				return permissionDenied("refusing to use critical group with GID 0")
			}
		}
	}
	if e := a.requireAccountTools(capability, "usermod"); e != nil {
		return e
	}
	args := []string{"-aG", strings.Join(groups, ","), change.Username}
	_, e = a.runCommand(ctx, capability, "usermod", args, 0)
	return e
}

func (a *Adapter) userRemoveGroup(ctx context.Context, change contract.UserChange) *errs.Error {
	capability := contract.CapUserApply
	if e := validateUserIdentity(change.Username); e != nil {
		return e
	}
	if e := rejectPasswordOutsideCreateSet(change); e != nil {
		return e
	}
	groups, e := validateAccountGroupList(change.Groups, true)
	if e != nil {
		return e
	}
	if _, e := a.checkUserTarget(capability, change.Username); e != nil {
		return e
	}
	groupRecords, groupExists, e := a.loadGroup(capability)
	if e != nil {
		return e
	}
	if groupExists {
		for _, name := range groups {
			record, ok := findGroupRecord(groupRecords, name)
			if !ok {
				return notFoundErr("group %q not found", name)
			}
			if record.GID == 0 {
				return permissionDenied("refusing to use critical group with GID 0")
			}
		}
	}
	if e := a.requireAccountTools(capability, "gpasswd"); e != nil {
		return e
	}
	for _, group := range groups {
		if _, e := a.runCommand(ctx, capability, "gpasswd", []string{"-d", change.Username, group}, 0); e != nil {
			return e
		}
	}
	return nil
}

func (a *Adapter) userLock(ctx context.Context, change contract.UserChange, lock bool) *errs.Error {
	capability := contract.CapUserApply
	if e := validateUserIdentity(change.Username); e != nil {
		return e
	}
	if e := rejectPasswordOutsideCreateSet(change); e != nil {
		return e
	}
	if _, e := a.checkUserTarget(capability, change.Username); e != nil {
		return e
	}
	if e := a.requireAccountTools(capability, "usermod"); e != nil {
		return e
	}
	flag := "-U"
	if lock {
		flag = "-L"
	}
	_, e := a.runCommand(ctx, capability, "usermod", []string{flag, change.Username}, 0)
	return e
}

// UserApply performs a structured local account mutation via fixed-argv
// shadow-utils commands. Passwords are sent to chpasswd on stdin and are
// never included in argv, errors or logs. Protected root/UID 0 accounts are
// refused.
func (a *Adapter) UserApply(ctx context.Context, change contract.UserChange) *errs.Error {
	if err := ctx.Err(); err != nil {
		return a.ctxError(contract.CapUserApply, err)
	}
	switch change.Action {
	case "create":
		return a.userCreate(ctx, change)
	case "update":
		return a.userUpdate(ctx, change)
	case "delete":
		return a.userDelete(ctx, change)
	case "set_password":
		return a.userSetPassword(ctx, change)
	case "add_group":
		return a.userAddGroup(ctx, change)
	case "remove_group":
		return a.userRemoveGroup(ctx, change)
	case "lock":
		return a.userLock(ctx, change, true)
	case "unlock":
		return a.userLock(ctx, change, false)
	default:
		return invalidArg("unsupported user action %q", change.Action)
	}
}

func (a *Adapter) validateMemberTarget(ctx context.Context, capability string, change contract.GroupChange) (*groupRecord, *passwdRecord, *errs.Error) {
	if e := validateAccountName(change.Name, "group name"); e != nil {
		return nil, nil, e
	}
	if e := guardProtectedGroup(change.Name); e != nil {
		return nil, nil, e
	}
	if e := validateAccountName(change.Member, "member username"); e != nil {
		return nil, nil, e
	}
	if e := guardProtectedUser(change.Member); e != nil {
		return nil, nil, e
	}
	groupRecords, groupExists, e := a.loadGroup(capability)
	if e != nil {
		return nil, nil, e
	}
	var group *groupRecord
	if groupExists {
		record, ok := findGroupRecord(groupRecords, change.Name)
		if !ok {
			return nil, nil, notFoundErr("group %q not found", change.Name)
		}
		if record.GID == 0 {
			return nil, nil, permissionDenied("refusing to modify protected group with GID 0")
		}
		group = &record
	}
	passwdRecords, passwdExists, e := a.loadPasswd(capability)
	if e != nil {
		return nil, nil, e
	}
	var user *passwdRecord
	if passwdExists {
		record, ok := findPasswdRecord(passwdRecords, change.Member)
		if !ok {
			return nil, nil, notFoundErr("user %q not found", change.Member)
		}
		user = &record
	}
	return group, user, nil
}

func (a *Adapter) groupCreate(ctx context.Context, change contract.GroupChange) *errs.Error {
	capability := contract.CapGroupApply
	if e := validateAccountName(change.Name, "group name"); e != nil {
		return e
	}
	if e := guardProtectedGroup(change.Name); e != nil {
		return e
	}
	var gid uint32
	hasGID := false
	if change.GID != "" {
		v, e := validateAccountID("GID", change.GID)
		if e != nil {
			return e
		}
		gid, hasGID = v, true
	}
	if change.Member != "" {
		return invalidArg("member is not accepted by create")
	}
	groupRecords, groupExists, e := a.loadGroup(capability)
	if e != nil {
		return e
	}
	if groupExists {
		for _, record := range groupRecords {
			if record.Name == change.Name {
				return conflictErr("group %q already exists", change.Name)
			}
			if hasGID && record.GID == gid {
				return conflictErr("GID %s is already in use", change.GID)
			}
		}
	}
	if e := a.requireAccountTools(capability, "groupadd"); e != nil {
		return e
	}
	args := make([]string, 0, 4)
	if hasGID {
		args = append(args, "-g", strconv.FormatUint(uint64(gid), 10))
	}
	if change.System {
		args = append(args, "-r")
	}
	args = append(args, change.Name)
	_, e = a.runCommand(ctx, capability, "groupadd", args, 0)
	return e
}

func (a *Adapter) groupDelete(ctx context.Context, change contract.GroupChange) *errs.Error {
	capability := contract.CapGroupApply
	if e := validateAccountName(change.Name, "group name"); e != nil {
		return e
	}
	if e := guardProtectedGroup(change.Name); e != nil {
		return e
	}
	groupRecords, groupExists, e := a.loadGroup(capability)
	if e != nil {
		return e
	}
	if groupExists {
		record, ok := findGroupRecord(groupRecords, change.Name)
		if !ok {
			return notFoundErr("group %q not found", change.Name)
		}
		if record.GID == 0 {
			return permissionDenied("refusing to delete protected group with GID 0")
		}
	}
	if e := a.requireAccountTools(capability, "groupdel"); e != nil {
		return e
	}
	_, e = a.runCommand(ctx, capability, "groupdel", []string{change.Name}, 0)
	return e
}

func (a *Adapter) groupMember(ctx context.Context, change contract.GroupChange, add bool) *errs.Error {
	capability := contract.CapGroupApply
	if _, _, e := a.validateMemberTarget(ctx, capability, change); e != nil {
		return e
	}
	if e := a.requireAccountTools(capability, "gpasswd"); e != nil {
		return e
	}
	flag := "-d"
	if add {
		flag = "-a"
	}
	_, e := a.runCommand(ctx, capability, "gpasswd", []string{flag, change.Member, change.Name}, 0)
	return e
}

// GroupApply performs a structured local group mutation via fixed-argv
// groupadd/groupdel/gpasswd. Protected group root/GID 0 and member root are
// refused.
func (a *Adapter) GroupApply(ctx context.Context, change contract.GroupChange) *errs.Error {
	if err := ctx.Err(); err != nil {
		return a.ctxError(contract.CapGroupApply, err)
	}
	switch change.Action {
	case "create":
		return a.groupCreate(ctx, change)
	case "delete":
		return a.groupDelete(ctx, change)
	case "add_member":
		return a.groupMember(ctx, change, true)
	case "remove_member":
		return a.groupMember(ctx, change, false)
	default:
		return invalidArg("unsupported group action %q", change.Action)
	}
}
