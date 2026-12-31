// Package capability is the policy-enforcing bridge between plugin host
// calls and concrete core/OS operations. It checks plugin approvals, user
// capabilities and path roots on every call.
package capability

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/jobs"
	"github.com/zhangsen0/nexpanel/internal/osadapter"
	"github.com/zhangsen0/nexpanel/internal/rbac"
	"github.com/zhangsen0/nexpanel/internal/storage"
)

// Context is the immutable security snapshot for one host call. It is created
// by the core from the authenticated session and manifest, never by a plugin.
type Context struct {
	PluginID  string
	PluginVer string
	// FileRootsPluginID identifies whose approved filesystem roots apply. It
	// defaults to PluginID. Provider service calls set it to the consumer plugin
	// that initiated the call so a service plugin cannot widen the consumer's
	// path scope.
	FileRootsPluginID string
	UserID            string
	Role              rbac.Role
	RequestID         string
	Capabilities      map[string]bool // current user capabilities
	ApprovedCaps      map[string]bool // admin-approved capabilities for this plugin
}

type PluginOps interface {
	List(ctx context.Context) (any, *errs.Error)
	Get(ctx context.Context, id string) (any, *errs.Error)
	Rollback(ctx context.Context, sc Context, id string) (any, *errs.Error)
	SetEnabled(ctx context.Context, sc Context, id string, enabled bool) (any, *errs.Error)
	Remove(ctx context.Context, id string) (any, *errs.Error)
}

type MarketOps interface {
	Sources(ctx context.Context) (any, *errs.Error)
	Plugins(ctx context.Context) (any, *errs.Error)
	Refresh(ctx context.Context, sourceID string) (any, *errs.Error)
	AddSource(ctx context.Context, raw map[string]any) (any, *errs.Error)
	RemoveSource(ctx context.Context, id string) (any, *errs.Error)
	Install(ctx context.Context, sc Context, pluginID, version string, approve []string) (any, *errs.Error)
}

type UpdateOps interface {
	Check(ctx context.Context) (any, *errs.Error)
	Apply(ctx context.Context, version string) (any, *errs.Error)
}

// ProviderRouter routes a provided capability operation to the active service
// plugin that provides it. The caller plugin and its file-root scope are
// passed through for audit and path authorization.
type ProviderRouter interface {
	InvokeProvider(ctx context.Context, capability, operation string, args map[string]any, callerPluginID, fileRootsPluginID, userID, role, requestID string) (any, *errs.Error)
}

// ServiceInvoker is implemented by core service primitives that are dispatched
// directly from the broker (container.runtime and database.client).
type ServiceInvoker interface {
	Invoke(ctx context.Context, operation string, args map[string]any) (any, *errs.Error)
}

// FileStreamService is implemented by the core streaming filesystem primitives.
// ServeHTTP serves signed transfer tokens outside panel session auth.
type FileStreamService interface {
	Invoke(ctx context.Context, capability, operation string, args map[string]any, ownerPlugin, ownerUser string) (any, *errs.Error)
	ServeHTTP(w http.ResponseWriter, r *http.Request)
}

// SSHService manages interactive SSH terminal sessions owned by one plugin and
// one panel user. Credentials stay in core memory and are never persisted.
type SSHService interface {
	Invoke(ctx context.Context, ownerPlugin, ownerUser, operation string, args map[string]any) (any, *errs.Error)
	CloseAll()
}

type Broker struct {
	Adapter osadapter.Adapter
	Store   *storage.Store
	Jobs    *jobs.Manager
	Plugins PluginOps
	Market  MarketOps
	Updates UpdateOps
	// Providers routes provider-implemented capabilities to the active service
	// plugin. Nil means no provider is available.
	Providers ProviderRouter
	// Containers and Databases are the core container.runtime and
	// database.client primitives.
	Containers ServiceInvoker
	Databases  ServiceInvoker
	// FileStream is the core filesystem.stream/archive/copy/hash/transfer
	// service and the HTTP handler for signed transfer URLs.
	FileStream FileStreamService
	// SSH manages interactive SSH terminal sessions for the ssh.session capability.
	SSH SSHService
	// LogDir is the panel log directory read by logs.read.
	LogDir string
	// FileRoots maps plugin id to approved filesystem roots. Empty means no
	// filesystem capability for that plugin.
	FileRoots           map[string][]string
	AllowPackageInstall bool
	MaxFileReadBytes    int64
	MaxFileWriteBytes   int64
}

func (b *Broker) defaults() {
	if b.MaxFileReadBytes <= 0 || b.MaxFileReadBytes > 4*1024*1024 {
		b.MaxFileReadBytes = 4 * 1024 * 1024
	}
	if b.MaxFileWriteBytes <= 0 || b.MaxFileWriteBytes > 4*1024*1024 {
		b.MaxFileWriteBytes = 4 * 1024 * 1024
	}
}

// Invoke dispatches one capability/operation pair after authorization.
func (b *Broker) Invoke(ctx context.Context, sc Context, capability, operation string, args map[string]any) (any, *errs.Error) {
	b.defaults()
	if args == nil {
		args = map[string]any{}
	}
	if !rbac.IsKnown(capability) {
		return nil, errs.New(errs.CapabilityDenied, "未知的核心能力: "+capability)
	}
	if !sc.ApprovedCaps[capability] {
		return nil, errs.New(errs.CapabilityDenied, "当前插件未获得此操作权限")
	}
	if !sc.Capabilities[capability] {
		return nil, errs.New(errs.PermissionDenied, "当前用户没有该操作权限")
	}
	// Provider-implemented capabilities never touch the OS adapter directly;
	// they are routed to the active provider plugin.
	if rbac.IsProviderCapability(capability) {
		return b.invokeProvider(ctx, sc, capability, operation, args)
	}
	// Core service primitives that do not need the OS adapter are dispatched
	// before the generic adapter check below.
	switch capability {
	case "container.runtime":
		if b.Containers == nil {
			return nil, errs.New(errs.Unsupported, "容器运行时服务不可用")
		}
		return b.Containers.Invoke(ctx, operation, args)
	case "database.client":
		if b.Databases == nil {
			return nil, errs.New(errs.Unsupported, "数据库客户端服务不可用")
		}
		return b.Databases.Invoke(ctx, operation, args)
	case "filesystem.stream", "filesystem.archive", "filesystem.copy", "filesystem.hash", "filesystem.transfer":
		if b.FileStream == nil {
			return nil, errs.New(errs.Unsupported, "文件流服务不可用")
		}
		return b.FileStream.Invoke(ctx, capability, operation, args, sc.fileRootsPluginID(), sc.UserID)
	case "ssh.session":
		if b.SSH == nil {
			return nil, errs.New(errs.Unsupported, "SSH 会话服务不可用")
		}
		return b.SSH.Invoke(ctx, sc.PluginID, sc.UserID, operation, args)
	case "logs.read":
		return b.logsRead(ctx, operation, args)
	}
	if b.Adapter == nil && capabilityNeedsAdapter(capability) {
		return nil, errs.New(errs.Unsupported, "没有可用的系统适配器")
	}
	switch capability {
	case "system.info.read":
		return b.Adapter.Identity(ctx)
	case "system.capabilities.read":
		switch operation {
		case "", "list":
			return b.Adapter.Capabilities(ctx)
		default:
			return nil, errs.Invalid("未知系统能力读取操作")
		}
	case "system.metrics.read":
		return b.Adapter.Metrics(ctx)
	case "system.disk.read":
		// The disk list is the single disk read operation; accept an empty
		// operation for callers that omit it.
		switch operation {
		case "", "list", "disks":
			return b.Adapter.Disks(ctx)
		default:
			return nil, errs.Invalid("未知磁盘读取操作")
		}
	case "system.process.read":
		return b.Adapter.ProcessList(ctx, osadapter.ProcessFilter{
			Query: stringArg(args, "query", ""), Limit: intArg(args, "limit", 100),
		})
	case "system.process.signal":
		pid := intArg(args, "pid", 0)
		if pid <= 0 {
			return nil, errs.Invalid("pid 无效")
		}
		sig := stringArg(args, "signal", "TERM")
		if err := b.Adapter.ProcessSignal(ctx, pid, sig); err != nil {
			return nil, err
		}
		return map[string]any{"pid": pid, "signal": sig, "ok": true}, nil
	case "system.service.read":
		return b.Adapter.ServiceList(ctx)
	case "system.service.control":
		name := stringArg(args, "name", "")
		action := stringArg(args, "action", "")
		if action == "" || (name == "" && action != "daemon-reload") {
			return nil, errs.Invalid("服务名和操作不能为空")
		}
		if err := b.Adapter.ServiceControl(ctx, name, action); err != nil {
			return nil, err
		}
		return map[string]any{"name": name, "action": action, "ok": true}, nil
	case "system.account.read":
		switch operation {
		case "users":
			return b.Adapter.Users(ctx)
		case "groups":
			return b.Adapter.Groups(ctx)
		default:
			return nil, errs.Invalid("未知账户读取操作")
		}
	case "system.account.write":
		switch operation {
		case "user_apply":
			var change osadapter.UserChange
			if derr := decodeArg(args, "change", &change); derr != nil {
				return nil, derr
			}
			if aerr := b.Adapter.UserApply(ctx, change); aerr != nil {
				return nil, aerr
			}
			return map[string]any{"ok": true}, nil
		case "group_apply":
			var change osadapter.GroupChange
			if derr := decodeArg(args, "change", &change); derr != nil {
				return nil, derr
			}
			if aerr := b.Adapter.GroupApply(ctx, change); aerr != nil {
				return nil, aerr
			}
			return map[string]any{"ok": true}, nil
		default:
			return nil, errs.Invalid("未知账户变更操作")
		}
	case "system.network.read":
		switch operation {
		case "interfaces", "":
			return b.Adapter.NetworkInterfaces(ctx)
		case "routes":
			return b.Adapter.NetworkRoutes(ctx)
		default:
			return nil, errs.Invalid("未知网络读取操作")
		}
	case "system.network.apply":
		return b.networkApply(ctx, operation, args)
	case "system.firewall.read":
		return b.Adapter.FirewallStatus(ctx)
	case "system.firewall.apply":
		return b.firewallApply(ctx, operation, args)
	case "system.scheduler.read":
		switch operation {
		case "", "list":
			return b.Adapter.SchedulerList(ctx)
		default:
			return nil, errs.Invalid("未知计划任务读取操作")
		}
	case "system.scheduler.apply":
		switch operation {
		case "", "apply":
			var task osadapter.ScheduledTask
			if err := decodeArg(args, "task", &task); err != nil {
				return nil, err
			}
			if err := b.Adapter.SchedulerApply(ctx, task); err != nil {
				return nil, err
			}
			return map[string]any{"ok": true}, nil
		default:
			return nil, errs.Invalid("未知计划任务变更操作")
		}
	case "package.query":
		switch operation {
		case "", "query":
			name := stringArg(args, "name", "")
			if name == "" {
				return nil, errs.Invalid("包名不能为空")
			}
			return b.Adapter.PackageQuery(ctx, name)
		case "managers", "list":
			return b.Adapter.PackageManagers(ctx)
		default:
			return nil, errs.Invalid("未知软件包查询操作")
		}
	case "package.install":
		if !b.AllowPackageInstall {
			return nil, errs.New(errs.Unsupported, "管理员未启用软件安装能力")
		}
		name := stringArg(args, "name", "")
		if name == "" {
			return nil, errs.Invalid("包名不能为空")
		}
		return b.Adapter.PackageInstall(ctx, name)
	case "filesystem.list", "filesystem.stat", "filesystem.read", "filesystem.write", "filesystem.mkdir",
		"filesystem.delete", "filesystem.rename",
		"filesystem.permissions.read", "filesystem.permissions.write",
		"filesystem.acl.read", "filesystem.acl.write":
		return b.filesystem(ctx, sc, capability, operation, args)
	case "tasks.read":
		return b.tasksRead(ctx, operation, args)
	case "tasks.cancel":
		if b.Jobs == nil {
			return nil, errs.New(errs.Unsupported, "任务系统不可用")
		}
		id := stringArg(args, "id", "")
		if id == "" {
			return nil, errs.Invalid("任务 ID 不能为空")
		}
		if err := b.Jobs.Cancel(id); err != nil {
			return nil, errs.Wrap(err)
		}
		return map[string]any{"id": id, "cancelled": true}, nil
	case "market.read":
		if b.Market == nil {
			return nil, errs.New(errs.Unsupported, "市场不可用")
		}
		switch operation {
		case "sources", "":
			return b.Market.Sources(ctx)
		case "plugins":
			return b.Market.Plugins(ctx)
		default:
			return nil, errs.Invalid("未知市场读取操作")
		}
	case "market.manage":
		if b.Market == nil {
			return nil, errs.New(errs.Unsupported, "市场不可用")
		}
		switch operation {
		case "add_source":
			raw, _ := args["source"].(map[string]any)
			if raw == nil {
				return nil, errs.Invalid("缺少 source")
			}
			return b.Market.AddSource(ctx, raw)
		case "remove_source":
			return b.Market.RemoveSource(ctx, stringArg(args, "id", ""))
		default:
			return nil, errs.Invalid("未知市场管理操作")
		}
	case "market.refresh":
		if b.Market == nil {
			return nil, errs.New(errs.Unsupported, "市场不可用")
		}
		return b.Market.Refresh(ctx, stringArg(args, "source_id", ""))
	case "plugin.read":
		if b.Plugins == nil {
			return nil, errs.New(errs.Unsupported, "插件管理不可用")
		}
		switch operation {
		case "list", "":
			return b.Plugins.List(ctx)
		case "get":
			return b.Plugins.Get(ctx, stringArg(args, "id", ""))
		default:
			return nil, errs.Invalid("未知插件读取操作")
		}
	case "plugin.install":
		if b.Market == nil {
			return nil, errs.New(errs.Unsupported, "市场不可用")
		}
		approve := stringSliceArg(args, "approve_capabilities")
		return b.Market.Install(ctx, sc, stringArg(args, "plugin_id", ""), stringArg(args, "version", ""), approve)
	case "plugin.update":
		switch operation {
		case "update":
			if b.Market == nil {
				return nil, errs.New(errs.Unsupported, "市场不可用")
			}
			return b.Market.Install(ctx, sc, stringArg(args, "plugin_id", ""), stringArg(args, "version", ""), stringSliceArg(args, "approve_capabilities"))
		case "rollback":
			if b.Plugins == nil {
				return nil, errs.New(errs.Unsupported, "插件管理不可用")
			}
			return b.Plugins.Rollback(ctx, sc, stringArg(args, "plugin_id", ""))
		case "enable":
			if b.Plugins == nil {
				return nil, errs.New(errs.Unsupported, "插件管理不可用")
			}
			return b.Plugins.SetEnabled(ctx, sc, stringArg(args, "plugin_id", ""), true)
		case "disable":
			if b.Plugins == nil {
				return nil, errs.New(errs.Unsupported, "插件管理不可用")
			}
			return b.Plugins.SetEnabled(ctx, sc, stringArg(args, "plugin_id", ""), false)
		case "uninstall":
			if b.Plugins == nil {
				return nil, errs.New(errs.Unsupported, "插件管理不可用")
			}
			return b.Plugins.Remove(ctx, stringArg(args, "plugin_id", ""))
		default:
			return nil, errs.Invalid("未知插件更新操作")
		}
	case "update.read":
		if b.Updates == nil {
			return nil, errs.New(errs.Unsupported, "更新器不可用")
		}
		return b.Updates.Check(ctx)
	case "update.apply":
		if b.Updates == nil {
			return nil, errs.New(errs.Unsupported, "更新器不可用")
		}
		return b.Updates.Apply(ctx, stringArg(args, "version", ""))
	default:
		return nil, errs.New(errs.Unsupported, "不支持的插件能力: "+capability)
	}
}

// capabilityNeedsAdapter reports whether a capability is implemented through
// the OS adapter. Jobs, market, plugin management and updater capabilities do
// not require one.
func capabilityNeedsAdapter(capability string) bool {
	switch capability {
	case "tasks.read", "tasks.cancel",
		"market.read", "market.manage", "market.refresh",
		"plugin.read", "plugin.install", "plugin.update",
		"update.read", "update.apply":
		return false
	}
	return true
}

// maxProviderDepth bounds provider-to-provider capability nesting.
const maxProviderDepth = 8

// providerStackKey carries the chain of provider capabilities currently being
// invoked. Providers execute in the same process, so passing the stack through
// the context lets the broker reject cycles and excessive nesting.
type providerStackKey struct{}

// invokeProvider routes a provided capability to the active provider plugin,
// enforcing recursion protection.
func (b *Broker) invokeProvider(ctx context.Context, sc Context, capability, operation string, args map[string]any) (any, *errs.Error) {
	if b.Providers == nil {
		return nil, errs.New(errs.Unsupported, "没有可用的提供者路由")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var stack []string
	if prev, ok := ctx.Value(providerStackKey{}).([]string); ok {
		stack = prev
	}
	for _, inStack := range stack {
		if inStack == capability {
			return nil, errs.New(errs.CapabilityDenied, "检测到提供者能力循环调用: "+capability)
		}
	}
	if len(stack) >= maxProviderDepth {
		return nil, errs.New(errs.CapabilityDenied, "提供者能力调用嵌套超过上限")
	}
	next := make([]string, 0, len(stack)+1)
	next = append(next, stack...)
	next = append(next, capability)
	nextCtx := context.WithValue(ctx, providerStackKey{}, next)
	return b.Providers.InvokeProvider(nextCtx, capability, operation, args,
		sc.PluginID, sc.fileRootsPluginID(), sc.UserID, string(sc.Role), sc.RequestID)
}

// AuthorizeFilePath maps rawPath into the approved filesystem roots of
// pluginID. It is the Authorizer passed to the streaming filesystem service.
func (b *Broker) AuthorizeFilePath(pluginID, rawPath string, write bool) (string, *errs.Error) {
	roots := b.FileRoots[pluginID]
	if len(roots) == 0 {
		return "", errs.New(errs.CapabilityDenied, "当前插件未获得文件系统根目录授权")
	}
	if rawPath == "" {
		return "", errs.Invalid("path 不能为空")
	}
	if strings.IndexByte(rawPath, 0) >= 0 {
		return "", errs.Invalid("path 无效")
	}
	return b.authorizePath(roots, rawPath, write)
}

// networkApply dispatches the transactional network operations. "apply" is
// the default operation; confirm commits a pending operation and rollback
// restores its snapshot.
func (b *Broker) networkApply(ctx context.Context, operation string, args map[string]any) (any, *errs.Error) {
	switch operation {
	case "", "apply":
		var plan osadapter.NetworkPlan
		if err := decodeArg(args, "plan", &plan); err != nil {
			return nil, err
		}
		return b.Adapter.NetworkApply(ctx, plan)
	case "confirm", "rollback":
		id, err := operationIDArg(args)
		if err != nil {
			return nil, err
		}
		if operation == "confirm" {
			if aerr := b.Adapter.NetworkConfirm(ctx, id); aerr != nil {
				return nil, aerr
			}
			return map[string]any{"ok": true}, nil
		}
		if aerr := b.Adapter.NetworkRollback(ctx, id); aerr != nil {
			return nil, aerr
		}
		return map[string]any{"ok": true}, nil
	default:
		return nil, errs.Invalid("未知网络变更操作")
	}
}

// firewallApply dispatches the transactional firewall operations. "apply" is
// the default operation; confirm commits a pending operation and rollback
// restores its snapshot.
func (b *Broker) firewallApply(ctx context.Context, operation string, args map[string]any) (any, *errs.Error) {
	switch operation {
	case "", "apply":
		rules, err := decodeFirewallRuleset(args)
		if err != nil {
			return nil, err
		}
		return b.Adapter.FirewallApply(ctx, rules)
	case "confirm", "rollback":
		id, err := operationIDArg(args)
		if err != nil {
			return nil, err
		}
		if operation == "confirm" {
			if aerr := b.Adapter.FirewallConfirm(ctx, id); aerr != nil {
				return nil, aerr
			}
			return map[string]any{"ok": true}, nil
		}
		if aerr := b.Adapter.FirewallRollback(ctx, id); aerr != nil {
			return nil, aerr
		}
		return map[string]any{"ok": true}, nil
	default:
		return nil, errs.Invalid("未知防火墙变更操作")
	}
}

// decodeFirewallRuleset accepts the documented shape (args["rules"] is an
// array of rules) as well as the older nested {"rules":{"rules":[...]}} form.
func decodeFirewallRuleset(args map[string]any) (osadapter.FirewallRuleset, *errs.Error) {
	raw, ok := args["rules"]
	if !ok || raw == nil {
		return osadapter.FirewallRuleset{}, errs.Invalid("缺少参数 rules")
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return osadapter.FirewallRuleset{}, errs.Invalid("参数 rules 无效")
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		var list []osadapter.FirewallRule
		if err := json.Unmarshal(data, &list); err != nil {
			return osadapter.FirewallRuleset{}, errs.Invalid("参数 rules 无效")
		}
		return osadapter.FirewallRuleset{Rules: list}, nil
	}
	var ruleset osadapter.FirewallRuleset
	if err := json.Unmarshal(data, &ruleset); err != nil {
		return osadapter.FirewallRuleset{}, errs.Invalid("参数 rules 无效")
	}
	return ruleset, nil
}

func operationIDArg(args map[string]any) (string, *errs.Error) {
	id := strings.TrimSpace(stringArg(args, "operation_id", ""))
	if id == "" {
		return "", errs.Invalid("operation_id 不能为空")
	}
	return id, nil
}

func (b *Broker) tasksRead(ctx context.Context, operation string, args map[string]any) (any, *errs.Error) {
	if b.Jobs == nil {
		return nil, errs.New(errs.Unsupported, "任务系统不可用")
	}
	switch operation {
	case "list", "":
		items, err := b.Jobs.List(intArg(args, "limit", 100))
		if err != nil {
			return nil, errs.Wrap(err)
		}
		return items, nil
	case "get":
		id := stringArg(args, "id", "")
		if id == "" {
			return nil, errs.Invalid("任务 ID 不能为空")
		}
		item, err := b.Jobs.Get(id)
		if err != nil {
			return nil, errs.Wrap(err)
		}
		return item, nil
	case "logs":
		id := stringArg(args, "id", "")
		if id == "" {
			return nil, errs.Invalid("任务 ID 不能为空")
		}
		off := int64(intArg(args, "offset", 0))
		if off < 0 {
			off = 0
		}
		lim := int64(intArg(args, "limit", 64*1024))
		if lim <= 0 || lim > 1024*1024 {
			lim = 64 * 1024
		}
		data, err := b.Jobs.Logs(id, off, lim)
		if err != nil {
			return nil, errs.Wrap(err)
		}
		return map[string]any{"id": id, "offset": off, "content": string(data)}, nil
	default:
		return nil, errs.Invalid("未知任务读取操作")
	}
}

func (b *Broker) filesystem(ctx context.Context, sc Context, capability, operation string, args map[string]any) (any, *errs.Error) {
	roots := b.FileRoots[sc.fileRootsPluginID()]
	if len(roots) == 0 {
		return nil, errs.New(errs.CapabilityDenied, "当前插件未获得文件系统根目录授权")
	}
	path := stringArg(args, "path", "")
	if path == "" {
		return nil, errs.Invalid("path 不能为空")
	}
	write := capability == "filesystem.write" || capability == "filesystem.mkdir" ||
		capability == "filesystem.delete" || capability == "filesystem.rename" ||
		capability == "filesystem.permissions.write" || capability == "filesystem.acl.write"
	clean, err := b.authorizePath(roots, path, write)
	if err != nil {
		return nil, err
	}
	switch capability {
	case "filesystem.list":
		return b.Adapter.FilesystemList(ctx, clean)
	case "filesystem.stat":
		switch operation {
		case "", "stat":
			return b.Adapter.FilesystemStat(ctx, clean)
		default:
			return nil, errs.Invalid("未知文件状态操作")
		}
	case "filesystem.read":
		offset := int64(intArg(args, "offset", 0))
		if offset < 0 {
			return nil, errs.Invalid("offset 无效")
		}
		length := int64(intArg(args, "length", int(b.MaxFileReadBytes)))
		if length <= 0 || length > b.MaxFileReadBytes {
			length = b.MaxFileReadBytes
		}
		st, ferr := b.Adapter.FilesystemStat(ctx, clean)
		if ferr != nil {
			return nil, ferr
		}
		rc, rerr := b.Adapter.FilesystemRead(ctx, clean, offset, length)
		if rerr != nil {
			return nil, rerr
		}
		defer rc.Close()
		data, rerr2 := io.ReadAll(io.LimitReader(rc, length))
		if rerr2 != nil {
			return nil, errs.New(errs.OSOperationFailed, "读取文件失败")
		}
		out := map[string]any{
			"path": clean, "offset": offset, "read_bytes": len(data), "size": st.Size,
			"truncated": offset+int64(len(data)) < st.Size,
		}
		if utf8.Valid(data) {
			out["encoding"] = "utf-8"
			out["content"] = string(data)
		} else {
			out["encoding"] = "base64"
			out["content"] = base64.StdEncoding.EncodeToString(data)
		}
		return out, nil
	case "filesystem.write":
		var data []byte
		if enc := stringArg(args, "encoding", ""); enc == "base64" || args["data_base64"] != nil {
			s := stringArg(args, "data_base64", stringArg(args, "content", stringArg(args, "data", "")))
			d, derr := base64.StdEncoding.DecodeString(s)
			if derr != nil {
				return nil, errs.Invalid("data_base64 无效")
			}
			data = d
		} else {
			data = []byte(stringArg(args, "content", stringArg(args, "data", "")))
		}
		if int64(len(data)) > b.MaxFileWriteBytes {
			return nil, errs.New(errs.RequestTooLarge, "写入内容超过大小限制")
		}
		mode := os.FileMode(intArg(args, "mode", 0o644))
		if mode&0o7777 == 0 || mode&0o6000 != 0 {
			mode = 0o644
		}
		if err := b.Adapter.FilesystemWrite(ctx, clean, bytes.NewReader(data), mode); err != nil {
			return nil, err
		}
		return map[string]any{"path": clean, "bytes": len(data), "ok": true}, nil
	case "filesystem.mkdir":
		mode := os.FileMode(intArg(args, "mode", 0o755))
		if mode&0o7777 == 0 || mode&0o6000 != 0 {
			mode = 0o755
		}
		if err := b.Adapter.FilesystemMkdir(ctx, clean, mode); err != nil {
			return nil, err
		}
		return map[string]any{"path": clean, "ok": true}, nil
	case "filesystem.delete":
		recursive := boolArg(args, "recursive", false)
		if recursive && !boolArg(args, "confirm", false) {
			return nil, errs.New(errs.InvalidArgument, "递归删除需要 confirm=true")
		}
		if isRootPath(roots, clean) {
			return nil, errs.New(errs.InvalidArgument, "拒绝删除已授权根目录")
		}
		if err := b.Adapter.FilesystemDelete(ctx, clean, recursive); err != nil {
			return nil, err
		}
		return map[string]any{"path": clean, "ok": true}, nil
	case "filesystem.rename":
		newPath := stringArg(args, "new_path", "")
		if newPath == "" {
			return nil, errs.Invalid("new_path 不能为空")
		}
		dest, derr := b.authorizePath(roots, newPath, true)
		if derr != nil {
			return nil, derr
		}
		if err := b.Adapter.FilesystemRename(ctx, clean, dest); err != nil {
			return nil, err
		}
		return map[string]any{"path": clean, "new_path": dest, "ok": true}, nil
	case "filesystem.permissions.read":
		switch operation {
		case "", "read":
			return b.Adapter.FilesystemPermissions(ctx, clean)
		default:
			return nil, errs.Invalid("未知权限读取操作")
		}
	case "filesystem.permissions.write":
		switch operation {
		case "", "write":
			mode := strings.TrimSpace(stringArg(args, "mode", ""))
			owner := strings.TrimSpace(stringArg(args, "owner", ""))
			group := strings.TrimSpace(stringArg(args, "group", ""))
			if mode == "" && owner == "" && group == "" {
				return nil, errs.Invalid("mode、owner、group 不能同时为空")
			}
			perms := osadapter.FilePermissions{Mode: mode, Owner: owner, Group: group}
			if aerr := b.Adapter.FilesystemSetPermissions(ctx, clean, perms); aerr != nil {
				return nil, aerr
			}
			return map[string]any{"path": clean, "ok": true}, nil
		default:
			return nil, errs.Invalid("未知权限变更操作")
		}
	case "filesystem.acl.read":
		switch operation {
		case "", "read":
			return b.Adapter.FilesystemACLRead(ctx, clean)
		default:
			return nil, errs.Invalid("未知 ACL 读取操作")
		}
	case "filesystem.acl.write":
		switch operation {
		case "", "write":
			var entries []osadapter.ACLEntry
			if derr := decodeArg(args, "entries", &entries); derr != nil {
				return nil, derr
			}
			if aerr := b.Adapter.FilesystemACLWrite(ctx, clean, entries); aerr != nil {
				return nil, aerr
			}
			return map[string]any{"path": clean, "count": len(entries), "ok": true}, nil
		default:
			return nil, errs.Invalid("未知 ACL 变更操作")
		}
	}
	return nil, errs.New(errs.Unsupported, "不支持的文件操作")
}

func (sc Context) fileRootsPluginID() string {
	if sc.FileRootsPluginID != "" {
		return sc.FileRootsPluginID
	}
	return sc.PluginID
}

// authorizePath cleans a path and verifies that it (and its symlink target)
// stays within one of the approved roots. For non-existing write targets the
// nearest existing ancestor is resolved.
func (b *Broker) authorizePath(roots []string, path string, write bool) (string, *errs.Error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", errs.Invalid("路径无效")
	}
	abs = filepath.Clean(abs)
	resolved := abs
	if r, err := filepath.EvalSymlinks(abs); err == nil {
		resolved = r
	} else {
		// Resolve the nearest existing ancestor so a symlinked parent cannot
		// escape the root, while allowing new files/directories. Non-existent
		// targets are ultimately rejected by the adapter for reads.
		cur := abs
		var tail []string
		for {
			parent := filepath.Dir(cur)
			if parent == cur {
				break
			}
			tail = append([]string{filepath.Base(cur)}, tail...)
			cur = parent
			if rp, err := filepath.EvalSymlinks(cur); err == nil {
				parts := append([]string{rp}, tail...)
				resolved = filepath.Join(parts...)
				break
			}
		}
	}
	ok := false
	for _, root := range roots {
		ra, err := filepath.Abs(root)
		if err != nil {
			continue
		}
		ra = filepath.Clean(ra)
		rr, err := filepath.EvalSymlinks(ra)
		if err == nil {
			ra = rr
		}
		if pathWithin(ra, resolved) {
			ok = true
			break
		}
	}
	if !ok {
		return "", errs.New(errs.CapabilityDenied, "路径不在授权根目录内")
	}
	return resolved, nil
}

func pathWithin(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}

func isRootPath(roots []string, clean string) bool {
	for _, r := range roots {
		ra, err := filepath.Abs(r)
		if err == nil && filepath.Clean(ra) == clean {
			return true
		}
	}
	return false
}

func stringArg(args map[string]any, key, def string) string {
	v, ok := args[key]
	if !ok || v == nil {
		return def
	}
	if s, ok := v.(string); ok {
		return s
	}
	return def
}

func boolArg(args map[string]any, key string, def bool) bool {
	v, ok := args[key]
	if !ok || v == nil {
		return def
	}
	if b, ok := v.(bool); ok {
		return b
	}
	return def
}

func intArg(args map[string]any, key string, def int) int {
	v, ok := args[key]
	if !ok || v == nil {
		return def
	}
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	case json.Number:
		i, _ := n.Int64()
		return int(i)
	case string:
		i, err := strconv.Atoi(n)
		if err == nil {
			return i
		}
	}
	return def
}

func stringSliceArg(args map[string]any, key string) []string {
	v, ok := args[key]
	if !ok || v == nil {
		return nil
	}
	switch xs := v.(type) {
	case []string:
		return append([]string(nil), xs...)
	case []any:
		out := make([]string, 0, len(xs))
		for _, x := range xs {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func decodeArg(args map[string]any, key string, dst any) *errs.Error {
	v, ok := args[key]
	if !ok || v == nil {
		return errs.Invalid("缺少参数 %s", key)
	}
	b, err := json.Marshal(v)
	if err != nil {
		return errs.Invalid("参数 %s 无效", key)
	}
	if err := json.Unmarshal(b, dst); err != nil {
		return errs.Invalid("参数 %s 无效", key)
	}
	return nil
}
