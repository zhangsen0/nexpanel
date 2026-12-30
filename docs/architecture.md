# 极小内存、跨平台 VPS 管理面板 — 总体架构设计

> 文档类型：Architecture / Engineering Handoff  
> 版本：1.2  
> 状态：开发基线（可作为多 Agent 的共同技术契约）  
> 项目名称：`NexPanel`  
> 目标读者：架构 Agent、Core Agent、Runtime Agent、OS Adapter Agent、UI Agent、Marketplace Agent、Security/Test Agent

---

## 0. 给开发 Agent 的总约束

本文件是所有开发 Agent 的共同架构基线。除非先提交并评审 ADR（Architecture Decision Record），不得自行改变以下约束：

1. **一个面板核心可执行文件**：面板安装后不要求 Docker、Node.js、Python、Java、数据库服务、反向代理或独立插件守护进程。
2. **面板不依赖第三方运行时包**：核心只使用 Go 标准库和操作系统原生能力；不引入第三方 Go module。Go 工具链只在构建阶段需要，目标机器不需要安装 Go。
3. **所有业务功能由插件提供**：核心只提供插件运行、身份认证、权限、系统能力代理、持久化、任务调度、市场和自更新等平台能力。市场/更新属于控制面基础设施，不作为普通业务插件依赖。
4. **插件不以独立进程或原生动态库运行**：插件由核心进程内嵌的轻量字节码虚拟机执行；不得加载 `.so`、`.dll`、`.dylib` 或直接执行插件附带的原生程序。
5. **系统操作只能经核心能力代理**：插件不能直接访问宿主文件系统、网络套接字、进程、注册表、服务管理器或系统调用。它只能调用核心提供、授权并审计的 Host API。
6. **跨平台不是假装所有功能完全相同**：Linux 与 Windows 通过 OS Adapter 实现统一能力接口；每个功能必须声明平台支持矩阵。底层不具备的能力必须明确返回 `UNSUPPORTED`，不能伪造成功。
7. **GitHub 地址是市场和更新源**：支持仓库地址、分支/固定 Commit、市场索引路径、发布包 URL、代理前缀、直连回退和离线缓存；下载必须校验哈希与签名。
8. **低内存优先**：插件按需加载、流式下载/解压、限并发、限缓存、限日志、任务队列有界；任何 Agent 不得为了方便引入常驻子进程或大框架。
9. **先安全再开放能力**：核心可能以 root/Administrator 运行，因此插件权限、用户权限、危险操作确认、审计、更新验签和路径校验都是 P0，不得延期到“以后再做”。
10. **功能可以分期，架构边界不可破坏**：首版不可能一次完成宝塔全部生态；先做平台内核，再按插件逐步补齐业务功能。
11. **插件开发必须有官方 SDK 和 CLI**：插件作者不得手写 NVM 字节码、不得自行实现 Host API 通信、打包签名或市场索引；统一通过 NexPanel SDK 完成脚手架、编译、调试、测试、打包和发布准备。
12. **官方市场是静态 Git 内容**：当前与插件源码同仓库（`zhangsen0/nexpanel-plugins` 根目录），只保存经过签名的市场索引、插件记录、签名和 schema；不运行市场服务、不需要数据库或常驻服务器。

### 0.1 关键现实约束

“极小内存 + 零第三方运行依赖 + HTTPS + 跨平台 + 可扩展插件沙箱”是相互牵制的目标。本设计用 Go 标准库解决 HTTP、TLS、JSON、压缩包、哈希和签名能力，避免引入额外运行库。代价是 Go 的基础内存占用通常高于手写 C/Rust 极限实现，因此**内存指标必须通过真实构建产物压测验收**，不可在没有基准测试前宣称已经达到某个数值。

本文所说“零依赖”具体指：**目标主机不需要安装面板之外的语言运行时、第三方包、数据库或容器平台**。面板使用 Go 标准库和操作系统本身提供的 API；为了让极简 Linux 系统即使没有单独安装 CA bundle 也能访问 GitHub，发行构建应内嵌受维护的公共根证书集合，并可额外合并系统信任根。根证书集合随核心安全更新，不允许关闭证书验证。系统服务/包管理工具属于可选被管理能力，不是核心启动依赖。若未来把“零依赖”解释为连 Go 标准库和操作系统系统调用都不允许使用，则 HTTPS 和跨平台系统管理在工程上不可行。

---

## 1. 产品目标与范围

### 1.1 产品目标

构建一个面向低配置 VPS 的跨平台主机管理面板：

- 交互模式参考宝塔面板：左侧功能导航、顶部状态/快捷入口、标签页、列表、搜索、筛选、分页、表单弹窗、侧边抽屉、日志终端、任务进度、Toast 通知和响应式布局。
- 功能范围以宝塔常见能力为目标，通过插件逐步实现：系统状态、文件管理、网站、数据库、FTP、SSL、计划任务、进程/服务、网络/防火墙、备份、日志、软件栈、容器管理等。
- 核心保持极小且长期稳定，功能模块可以独立升级/回滚。
- 一个核心程序控制全部插件，插件无权绕过核心与宿主系统交互。
- Linux 各主流发行版和 Windows Server 使用同一插件 API；平台差异由兼容层收敛。
- 插件市场与面板升级均通过可配置 GitHub 仓库及下载源完成。

### 1.2 非目标 / 不承诺事项

- 不承诺首个版本即具备宝塔所有插件、所有商业版功能和所有第三方生态。
- 不承诺 Linux 与 Windows 的每个功能都一一对应；例如某些 Linux 服务管理能力在 Windows 上没有等价概念。
- 不把插件设计为可脱离面板运行的通用应用平台。
- 不把任意第三方原生程序作为插件载入核心进程。
- 不在插件里直接执行任意 Shell 字符串，不允许插件直接持有 root/Administrator 进程句柄。
- 不默认依赖 Docker、Nginx、MySQL、systemd、apt、PowerShell 或其他产品。它们只能是被管理对象或可选的系统能力。
- 不复制宝塔的商标、专有图标、源代码或受保护素材；只实现相似的信息架构和交互范式，使用自己的视觉资产。

### 1.3 关键质量属性（初始目标）

| 属性 | 目标 | 验收方式 |
|---|---|---|
| 安装形态 | 单一核心可执行文件 + 内置基础插件 | 干净系统安装测试 |
| 外部运行依赖 | 0 个第三方常驻运行时/包 | 干净 VM 检查依赖 |
| 空闲内存 | 初始目标 RSS ≤ 32 MiB | Linux x86_64、无插件请求、稳定 10 分钟测量；按实现结果调整并记录 |
| 常规操作峰值 | 初始目标 RSS ≤ 64 MiB | 1 用户、5 个基础插件、并发 2、持续 API/文件浏览测试 |
| 大文件下载 | 不随文件总大小线性增加内存 | 下载/解压 1 GiB 测试包，记录峰值 RSS |
| 插件隔离 | 无直接系统调用、无任意文件/网络访问 | 恶意插件测试和 Host API 权限测试 |
| 更新可靠性 | 更新失败可自动回滚 | 断网、校验失败、启动失败注入测试 |
| 跨平台 | Linux amd64/arm64；Windows amd64 首批 | CI 构建 + OS 集成测试 |
| 恢复能力 | WAL 崩溃恢复、插件安装回滚、核心升级回滚 | 故障注入测试 |

**说明：**32/64 MiB 是设计目标，不是未经验证的事实。若 Go 基线实际无法达到，Agent 必须提交测量数据、内存剖析和权衡方案，不得通过隐藏功能或降低测试负载伪造结果。

---

## 2. 总体架构

### 2.1 逻辑架构图

```text
┌──────────────────────────── Browser ────────────────────────────┐
│  Panel Shell (HTML/CSS/Vanilla JS)                               │
│  Sidebar / Tabs / Dialogs / Tables / Toast / Task Center         │
│         │                                                        │
│         ├── Core UI API                                          │
│         └── Sandboxed Plugin UI (iframe + message bridge)       │
└───────────────────────────────┬─────────────────────────────────┘
                                │ HTTPS / HTTP(loopback only by default)
┌───────────────────────────────▼─────────────────────────────────┐
│                         NexPanel Core                          │
│                                                                  │
│  HTTP Router ── Auth/RBAC/CSRF ── Request/Audit Context          │
│       │                                                          │
│       ├── Core Control Plane: Config / Market / Self Update       │
│       │                                                          │
│       ├── Plugin Manager ── Plugin Registry ── Embedded NVM      │
│       │                                  │                       │
│       │                                  ▼                       │
│       │                           Host API Bridge                 │
│       │                                  │                       │
│       ├── Task Scheduler / Event Bus / Log Stream                │
│       │                                  │                       │
│       ├── Storage Engine (WAL + Snapshot + Namespaces)            │
│       │                                  │                       │
│       └── Capability Broker / Policy Engine / Audit              │
│                                          │                       │
│                              OS Compatibility Layer              │
│                           ┌──────────────┴──────────────┐         │
│                           │ Linux Adapter               │         │
│                           │ Windows Adapter             │         │
│                           │ Shared Safe Operations      │         │
│                           └──────────────┬──────────────┘         │
└──────────────────────────────────────────┼───────────────────────┘
                                           │
                              Native OS APIs / procfs / sysfs /
                              Service Manager / Package Manager /
                              Filesystem / Network / Processes
```

### 2.2 进程模型

- 默认只有一个 `paneld` 进程。
- HTTP 服务、插件 VM、OS Adapter、任务调度、存储、市场客户端和更新器均在同一进程中。
- 不为每个插件启动一个进程，也不为插件创建常驻线程；插件代码由受控 VM 调用。
- 下载、压缩解压和长任务使用有限 worker pool；默认并发数 1～2，可配置但有硬上限。
- 面板可作为 Linux 服务或 Windows Service 运行，也必须支持前台模式，便于容器外的手动调试。
- 核心以 root/Administrator 运行时，所有外部请求仍必须经过用户授权、插件能力授权和审计。不得把“进程是管理员”视为“插件拥有全部权限”。

### 2.3 核心模块职责

| 模块 | 职责 | 不允许承担的职责 |
|---|---|---|
| Bootstrap | 读取配置、单实例锁、初始化目录、启动服务 | 业务页面 |
| HTTP Server | 路由、静态资源、请求大小/超时限制 | 直接操作系统 |
| Auth/RBAC | 登录、会话、用户、角色、CSRF、MFA | 插件业务逻辑 |
| Plugin Manager | 安装、启停、升级、回滚、依赖关系、插件元数据 | 直接调用系统命令 |
| Plugin VM | 解释受限字节码、执行资源配额 | 任意文件/网络/系统调用 |
| Host API Bridge | 把插件调用转成受控核心 API | 信任插件传入的身份/权限 |
| Capability Broker | 权限校验、参数校验、审批、审计 | 执行业务 UI |
| OS Compatibility Layer | 统一系统能力接口、平台检测 | 插件市场逻辑 |
| Task Scheduler | 有界队列、任务重试、进度、日志 | 为每个任务创建常驻进程 |
| Storage | WAL、快照、配置、插件命名空间 | 大型 SQL 查询引擎 |
| GitHub Provider | 市场索引、包下载、代理、签名校验 | 插件安装决策之外的权限提升 |
| Self Updater | 核心版本检查、替换、回滚 | 绕过签名和健康检查 |
| UI Shell | 与宝塔相近的通用交互框架 | 内置业务功能实现 |

---

## 3. 技术选型与架构决策（ADR）

### ADR-001：核心语言采用 Go 标准库

**决定：**采用 Go，核心依赖仅允许 Go 标准库。构建目标优先 `CGO_ENABLED=0`，产出单一可执行文件。

**原因：**标准库具备 HTTP、TLS、JSON、压缩包、哈希、Ed25519、文件操作、进程启动和跨平台构建能力。能减少目标系统对额外运行时和共享库的依赖。

**约束：**

- 禁止第三方 Go module；`go.mod` 不允许出现非标准库依赖。
- 禁止 CGO；若某个 Windows/Linux 原生能力必须使用 syscall/Win32 API，应封装在平台文件中。
- 允许使用操作系统自带工具，但必须检测是否存在；缺失时报告能力不可用，不得假设必然存在。
- 必须提供 `go list -deps` 审计脚本，阻止非标准库依赖被引入。
- 禁止为便利引入大型 UI 框架、ORM、任务队列、日志框架、插件框架或 WASM 运行时。

**代价：**Go 的基础 RSS 可能高于手工 C/Rust 实现。需用真实 RSS 基准验证低内存目标。若不达标，必须提交新的 ADR，而不是私自混入第三方运行库。

### ADR-002：插件采用自研受限字节码 VM（NVM）

**决定：**核心内嵌 Nano Virtual Machine（NVM），插件包只包含声明式资源和 NVM 字节码，不包含可执行原生二进制。

**原因：**原生动态库可绕开 Host API，独立进程会增加内存和进程管理开销；外置 Lua/Node/Python/WASM Runtime 会破坏零运行依赖目标。

**设计约束：**

- NVM 是解释型、无 JIT、无原生 FFI、无系统调用指令的受限指令集。
- 所有 I/O 都通过 Host API Bridge。
- VM 有指令 fuel、栈深、内存、执行时间和输出大小限制。
- 插件无法创建线程、套接字、文件描述符或子进程。
- 插件的 UI 页面运行在浏览器隔离 iframe 中，但对面板 API 的调用仍经 Shell Bridge 和核心权限系统。

**代价：**需要自行实现字节码格式、解释器、验证器和开发工具；插件开发体验不如直接使用通用语言。优先交付小而稳定的 ABI，不在首版追求完整语言特性。

### ADR-003：核心为单进程单可执行文件

**决定：**核心所有基础设施模块在一个进程，插件在同一进程 VM 内执行。

**原因：**减少进程、IPC、部署和常驻内存成本。

**风险控制：**插件 VM 必须无逃逸路径；每次 Host API 调用都重新校验插件身份、用户身份、权限和参数；VM panic/异常只能终止当前调用，不得带崩核心。对高风险系统调用设置超时与回滚。

### ADR-004：不依赖 SQLite 等外部数据库

**决定：**核心自带小型 WAL + Snapshot KV 存储。

**原因：**避免额外动态库、数据库守护进程和维护负担。

**约束：**存储仅解决面板配置、用户、插件元数据、任务、审计和索引等结构化数据；大文件仍由文件系统保存。不得把自研 KV 扩展成复杂 SQL 数据库。

### ADR-005：GitHub 下载走核心 HTTP/TLS 客户端

**决定：**通过 Go 标准库 HTTP/TLS 下载 GitHub/raw/release URL，不调用 `git clone`、`curl` 或 `wget`。

**原因：**减少目标系统依赖，同时支持代理前缀、校验、限速、断点续传和统一审计。

---

## 4. 插件平台设计

### 4.1 插件的边界

插件是由核心加载的功能模块，不是独立应用。插件包可以包含：

- `plugin.json`：插件元数据、版本、入口点、权限声明和 UI 页面声明。
- `module.nvm`：NVM 字节码模块。
- `ui/`：HTML、CSS、JavaScript 和静态图片；仅供浏览器隔离 iframe 使用。
- `assets/`：静态资源。
- `migrations/`：插件命名空间内的数据结构迁移脚本/声明。
- `README.md`：说明和兼容性信息。
- `SIGNATURE.ed25519`：离线签名或索引中指定的签名证明。

禁止插件包包含：

- `.so`、`.dll`、`.dylib`、`.exe`、ELF/Mach-O/PE 可执行文件。
- 自动执行的 Shell、PowerShell、批处理或安装后脚本。
- 未声明的额外下载器或远端脚本。
- 可直接打开文件、网络或进程的 native runtime。

确需安装 Nginx、数据库、Docker 等被管理软件时，由插件向核心提出结构化操作请求，再由 OS Adapter 的包管理/服务管理接口处理；插件本身仍不能直接启动安装脚本。

### 4.2 插件包目录规范

```text
example-plugin-1.0.0/
├── plugin.json
├── module.nvm
├── README.md
├── ui/
│   ├── index.html
│   ├── main.js
│   └── style.css
├── assets/
└── migrations/
    └── 001.json
```

插件安装目录：

```text
Linux:   /var/lib/nexpanel/plugins/<plugin_id>/<version>/
Windows: %ProgramData%\NexPanel\plugins\<plugin_id>\<version>\
```

活动版本通过核心存储中的指针记录，不直接覆盖当前目录。更新时先写入新目录，验签和自检成功后原子切换活动版本。

### 4.3 `plugin.json` 示例

```json
{
  "schema_version": 1,
  "id": "system.process-manager",
  "name": "进程管理",
  "version": "1.0.0",
  "description": "查看进程并执行受控的进程操作",
  "vendor": "example.org",
  "api_version": "1",
  "min_core_version": "1.0.0",
  "platforms": ["linux/amd64", "linux/arm64", "windows/amd64"],
  "entrypoints": {
    "on_load": "on_load",
    "on_unload": "on_unload",
    "api": "handle_api"
  },
  "ui": {
    "entry": "ui/index.html",
    "navigation": {
      "group_id": "system",
      "items": [
        {
          "id": "process-list",
          "title": "进程列表",
          "icon": "activity",
          "route": "processes",
          "order": 10,
          "required_capabilities": ["system.process.read"]
        },
        {
          "id": "process-history",
          "title": "进程记录",
          "icon": "history",
          "route": "process-history",
          "order": 20,
          "required_capabilities": ["system.process.read"]
        }
      ]
    },
    "routes": ["processes", "process-history"]
  },
  "capabilities": [
    "system.process.read",
    "system.process.signal"
  ],
  "limits": {
    "memory_bytes": 4194304,
    "fuel_per_call": 1000000,
    "timeout_ms": 5000,
    "max_output_bytes": 1048576
  }
}
```

字段规则：

- `id` 使用小写反向域名风格，安装后不可修改；`name` 可本地化。
- `version` 使用 SemVer；`api_version` 与核心 Host ABI 独立版本化。
- `platforms` 仅声明插件确实验证通过的平台。
- `capabilities` 是权限申请，不是自动授权。新插件安装后按用户策略批准。
- `limits` 是插件自我声明上限，核心可进一步收紧，不能由插件自行放大。
- `entrypoints` 只能引用 NVM 模块中通过验证的函数。

### 4.4 插件生命周期

```text
DISCOVERED
   │
   ▼
DOWNLOADING → VERIFYING → STAGED → INSTALLING → ACTIVE
                                  │                 │
                                  └── failure ──────┘
                                                    │
                    DISABLED ←──────────────────────┤
                       │                            │
                       ▼                            ▼
                    REMOVABLE                    UPDATING
                       │                            │
                       ▼                            ▼
                    REMOVED                    ROLLBACK
```

状态含义：

- `DISCOVERED`：市场索引中存在。
- `VERIFYING`：正在校验来源、签名、哈希、清单和兼容性。
- `STAGED`：已下载并安全解压到暂存目录。
- `ACTIVE`：可被核心路由和 VM 调用。
- `DISABLED`：保留文件和数据，但不允许新调用。
- `UPDATING`：新版本在暂存区准备中，旧版本仍可作为回滚点。
- `ROLLBACK`：切回上一个已知可用版本。
- `REMOVED`：可卸载插件清理代码；数据默认保留，除非管理员明确选择删除。

卸载必须先检查其他插件依赖；所有插件都按市场安装记录的权限和依赖关系进入卸载流程。

### 4.5 官方核心插件（自动预装、市场更新）

以下插件是官方核心插件。面板安装/首次启动时自动从受信任官方插件市场安装缺失的
最新稳定版；核心生产二进制不嵌入插件实现。预装后与市场插件一样可以独立升级、
回滚、禁用和卸载，已安装版本不随核心更新覆盖。

| 插件 ID | 用途 | 最小权限 |
|---|---|---|
| `core.dashboard` | 首页概览、CPU/内存/磁盘/网络摘要 | system.info.read、system.metrics.read |
| `core.file-manager` | 文件浏览、上传、下载、编辑、权限查看 | filesystem.list/read/write（按路径授权） |
| `core.process-manager` | 进程查看、发送受控信号/终止 | system.process.read、system.process.signal |
| `core.task-center` | 任务队列、实时进度、日志 | tasks.read、tasks.cancel、logs.read |
| `core.plugin-center` | 插件市场、源管理、插件安装/升级/回滚 | market.read、plugin.install、plugin.update |

说明：认证、权限、审计、插件宿主、更新器、OS Adapter 属于核心控制面，不是插件。官方核心插件通过官方市场安装，首次安装自动预装；`core.*` 命名空间只允许官方市场签名包，核心生产二进制不嵌入插件实现，已安装版本不随核心更新覆盖。核心仓库的 `builtin-plugins/` 仅作为测试夹具。

### 4.6 NVM 虚拟机规范

首版只实现足够支撑面板插件的栈式 VM，不追求通用语言完整能力。

**首版必须支持：**

- 整数、布尔、字符串、字节串、列表、Map、空值。
- 局部变量、函数调用/返回、条件跳转、有限循环。
- 字符串/列表/Map 的基本操作。
- Host API 调用。
- 错误传播、取消和超时。
- 模块静态验证与版本检查。

**首版禁止：**

- 指针、任意内存读写、FFI、动态库加载、JIT、线程、协程、socket、文件描述符。
- 插件自行读取环境变量、工作目录、主机密钥、进程参数或宿主文件。
- 未受控的递归和无限循环。

推荐核心指令类别：

| 类别 | 指令示例 | 说明 |
|---|---|---|
| 常量 | `CONST_I64`、`CONST_STR`、`CONST_BOOL`、`CONST_NULL` | 推入常量 |
| 变量 | `LOAD_LOCAL`、`STORE_LOCAL` | 局部变量 |
| 运算 | `ADD`、`SUB`、`EQ`、`LT`、`NOT` | 纯计算 |
| 容器 | `MAP_GET`、`MAP_SET`、`LIST_GET`、`LIST_PUSH` | 结构化数据 |
| 流程 | `JUMP`、`JUMP_IF_FALSE`、`CALL`、`RET` | 函数与跳转 |
| 宿主 | `HOST_CALL` | 只能调用注册过的 Host API |
| 错误 | `THROW`、`CATCH`（可选） | 错误处理 |

VM 执行循环每执行一条指令消耗 fuel；fuel 用尽返回 `PLUGIN_FUEL_EXHAUSTED`。每次调用独立创建栈和工作内存；调用结束清理。插件模块按需加载，长时间不使用可以卸载解释器对象，但保留插件元数据和磁盘文件。

**初始配额建议：**每次调用最多 4 MiB 工作内存、栈深 256、fuel 1,000,000、同步调用 5 秒、返回数据 1 MiB。数字是初始安全上限，需在真实插件基准中调整；核心可针对可信官方服务插件设置单独策略。

### 4.7 Host API ABI

插件只能调用如下抽象 Host API；API 实现必须经过 Capability Broker：

```text
panel.core.invoke(capability, operation, args) -> Result
panel.storage.get(namespace, key) -> Value
panel.storage.put(namespace, key, value) -> Result
panel.storage.delete(namespace, key) -> Result
panel.jobs.enqueue(handler, args, schedule) -> JobID
panel.events.publish(topic, payload) -> Result
panel.logs.write(level, message, fields) -> Result
panel.http.request(profile, request) -> HttpResponse   # 必须声明域名/用途权限
```

规则：

- VM Context 由核心注入 `plugin_id`、`user_id`、`request_id` 和权限快照；插件不能伪造这些字段。
- `panel.core.invoke` 的 `capability` 必须在插件签名清单声明，并由管理员/策略授权。
- 每次调用都重新检查权限，不允许只在插件加载时校验一次。
- `panel.storage.*` 自动加插件命名空间，插件不能访问其他插件的命名空间。
- `panel.jobs.enqueue` 只把任务写入核心持久化队列，任务由核心调度器执行，不为插件创建长期进程。
- `panel.http.request` 仅通过核心网络代理进行，必须限制域名、方法、请求体大小、超时和重定向；不提供原始 socket。

### 4.8 插件 UI 隔离

- 面板 Shell 使用原生 HTML/CSS/JavaScript，不引入 React/Vue 等运行时框架。
- 每个插件 UI 在 `sandbox="allow-scripts"` 的隔离 iframe 中运行，默认不授予 `allow-same-origin`、`allow-top-navigation`、`allow-popups` 和下载权限。
- 插件 UI 通过 `postMessage` 与 Shell 建立带随机 nonce 的握手，只能提交结构化的 `plugin.invoke` 请求；不能自行访问管理 API Token。
- Shell 校验 iframe 的 `contentWindow`、插件 ID、nonce、消息结构和大小，再向核心 API 发起请求。
- Content Security Policy 默认禁止插件页面加载外部脚本和任意外部连接；市场插件如确需外部资源必须走审核和显式许可。
- 插件前端代码不等于可信代码。它仍然必须按不可信输入处理，不能直接注入 Shell DOM。

### 4.9 官方插件 SDK：让插件开发者不接触 VM 细节

**目标：**开发者只需要理解插件业务、Host API 和 UI 组件，不需要理解 NVM 指令编码、核心内部结构、权限代理实现或安装事务。NVM 是平台内部 ABI，不是面向开发者的主要编程接口。

#### 4.9.1 开发模型

采用三层开发模型：

1. **业务逻辑层：NexScript（暂定语言名，扩展名 `.nxs`）**。提供静态类型、结构体、函数、条件、循环、错误处理和异步任务提交等面板插件所需的基础语法；语法风格参考 Go/TypeScript，禁止动态 eval、FFI、指针、原生线程和任意系统调用。
2. **UI 层：声明式页面（可选）或 HTML + CSS + JavaScript**。简单 CRUD/配置插件可用 `ui/pages/*.json` 描述列表、表单、筛选项和操作，不必从零写页面；复杂页面使用 HTML/CSS/JS。不要求 React/Vue/Node.js；官方提供原生 Web Components 和 CSS Design Tokens，插件可直接使用统一表格、表单、弹窗、抽屉、标签页、状态标记、任务进度和日志视图。
3. **平台 API 层：类型化 Host API SDK**。由官方 Host API schema 自动生成 NexScript 声明、编辑器补全元数据、API 文档和 Mock 定义；编译期做参数和权限检查，运行期由核心再次校验。

NexScript 是开发期源语言，SDK 编译器 `nxc` 将 `.nxs` 编译成 `.nvm`。目标主机只运行核心内嵌 VM，不需要安装编译器、Node.js、Python、Go 或其他语言运行时。首版语法应刻意保持小而稳定，避免把 NexScript 做成通用编程语言。

#### 4.9.2 一条命令创建插件

SDK 必须提供独立可执行的 `nexpanel` 开发 CLI（Windows、Linux、macOS 开发环境均提供构建版本）。推荐命令：

```bash
# 创建插件脚手架
nexpanel plugin init nginx-manager --template=service-manager
cd nginx-manager

# 启动本地开发宿主：Mock OS、临时数据目录、权限模拟、热重载
nexpanel plugin dev --os=linux-debian

# 编译、静态检查、权限/API 兼容检查和单元测试
nexpanel plugin test

# 构建 NVM、校验 UI、生成可复现插件包
nexpanel plugin build --release

# 本地打包和签名前检查
nexpanel plugin pack
nexpanel plugin validate dist/nginx-manager-1.0.0.nxp

# 生成提交市场仓库的元数据/PR 内容；不在开发机器上自动暴露私钥
nexpanel market prepare-publish --market=official
```

CLI 还应提供：

```bash
nexpanel plugin doctor       # 检查 SDK、项目结构、工具链版本
nexpanel plugin api list     # 列出当前 Host API 和能力说明
nexpanel plugin api explain system.service.control
nexpanel plugin menu preview  # 本地预览一级/二级菜单
nexpanel plugin menu validate # 校验菜单结构、路由、图标和权限
nexpanel plugin test --real-os --confirm-risk  # 仅用于隔离测试机的真实系统集成测试
```

CLI/编译器属于开发工具，不属于目标 VPS 的运行依赖。发布到 VPS 的仍然只有 NexPanel 核心和插件包。CLI 本身优先使用 Go 标准库构建为单文件工具。

#### 4.9.3 插件模板

官方 SDK 至少提供以下模板，官方插件也必须使用同一套 SDK/ABI，不允许“官方插件走私有通道”：

| 模板 | 适用场景 | 默认内容 |
|---|---|---|
| `hello` | 入门 | 一个页面、一个只读 API、最小权限 |
| `read-only` | 状态展示 | 指标读取、列表、筛选、空状态和错误状态 |
| `crud` | 配置管理 | 表格、表单、校验、分页、详情抽屉、存储迁移 |
| `service-manager` | 服务管理 | 服务列表、启动/停止/重启、操作确认、任务进度 |
| `long-task` | 长耗时任务 | 任务提交、取消、SSE 进度、日志查看 |
| `scheduled-job` | 定时任务 | 计划定义、启停、执行历史和任务日志 |
| `event-listener` | 系统事件 | 事件订阅、过滤、限速和处理器 |

脚手架自动生成 `plugin.json`、NexScript 入口、UI 页面或声明式页面 schema、测试、README、权限声明和本地开发配置。对于标准列表/表单插件，开发者可先只编辑 JSON 页面定义和少量业务处理函数；需要高级交互时再编写自定义 UI。开发者只需填写插件 ID、名称、版本、平台和所需能力；权限不能因为模板方便而默认授予高危权限。

#### 4.9.4 类型化 Host API 与权限提示

- 官方维护版本化 `host-api.schema.json`，作为 ABI 的唯一事实来源。
- SDK 根据 schema 生成类型声明、文档、编辑器补全、参数校验器和 Mock 行为；禁止 SDK 私自复制/分叉 API 定义。
- 插件源代码中调用 `system.process.list()` 等高层 API；编译器检查 API 是否存在、参数类型是否匹配、manifest 是否声明对应 capability。
- 缺少权限时，开发环境提示“需要声明 `system.process.read`”；正式安装时仍由管理员审批，编译通过不代表获得授权。
- Host API 文档必须标注风险等级、平台支持矩阵、是否需要确认、可返回错误码和最小示例。
- SDK 支持按核心 API 版本生成兼容性报告，标记废弃 API，并提供迁移指南。

#### 4.9.5 本地开发宿主、Mock OS 与热重载

`nexpanel plugin dev` 必须在开发机器启动一个轻量本地开发宿主，复用与正式面板相同的插件 manifest 校验、NVM 解释器、Host API Bridge 和权限校验代码；默认接入 `MockOSAdapter`，不得默认对开发者真实电脑执行系统变更。

开发宿主功能：

- 提供临时配置、临时 KV 存储、任务队列、审计日志和测试用户。
- 提供可选的发行版模拟数据集（Debian、Ubuntu、Alpine、RHEL 系、Windows）。
- 可注入磁盘不足、权限拒绝、服务不存在、网络断开、命令超时、系统不支持等故障。
- `.nxs` 保存后自动重新编译并只重载当前插件 VM 实例；HTML/CSS/JS 保存后刷新插件 iframe；不重启整个开发宿主。
- 支持断点/调用栈（通过源代码行号映射）、Host API 调用记录、输入/输出查看、任务日志和 VM fuel/内存用量。敏感值必须脱敏。
- `--real-os` 真实系统模式必须二次确认，只允许在测试虚拟机使用，并对危险操作采用短期授权。

Mock OS 不是安全测试的替代品。发布前必须在真实目标 OS 虚拟机上运行集成测试。

#### 4.9.6 UI 组件工具包

核心 Shell 提供版本化、无第三方运行时依赖的 Web Components：

`<np-card>`、`<np-table>`、`<np-form>`、`<np-input>`、`<np-select>`、`<np-dialog>`、`<np-drawer>`、`<np-tabs>`、`<np-badge>`、`<np-empty>`、`<np-alert>`、`<np-progress>`、`<np-log-viewer>`。

组件库必须提供：

- 统一主题变量、暗色/亮色模式、间距、字体、图标和响应式断点。
- 表格排序/筛选/分页、表单验证、危险操作确认、任务状态和加载/错误/空状态。
- 可访问性要求（键盘操作、焦点管理、ARIA 标签）。
- 官方组件示例和交互规范，使不同 Agent 产出的插件 UI 不出现明显风格分裂。
- 声明式页面 schema 至少支持 table、form、detail、tabs、filters、actions 和 empty/loading/error state；按钮 action 只能映射到已声明的插件入口或核心导航，不允许表达任意脚本。
- 组件 API 版本与核心 UI ABI 分离版本化；旧插件在支持周期内保持兼容。

组件必须由核心静态资源提供，插件不允许携带一份重复的框架运行时。插件可以携带自身少量业务样式和图片。

#### 4.9.7 自动质量门禁与调试信息

`nexpanel plugin validate` 至少检查：

1. manifest schema、插件 ID、SemVer、平台声明和核心版本范围。
2. NVM 模块验证、入口函数、编译器/ABI 版本和资源上限。
3. Host API 调用与 capability 声明是否一致，有无未使用的高危权限。
4. UI 文件大小、CSP 兼容、跨 iframe 通信和外链请求。
5. 插件包路径穿越、重复文件、超限文件、禁止的原生二进制和脚本。
6. 依赖插件版本约束、迁移声明、安装/升级/卸载生命周期。
7. 包内文件清单、SHA-256、签名材料和可复现构建信息。

编译器必须生成可选 source map，将 NVM 指令偏移映射到 `.nxs` 源文件和行号；开发构建保留完整调试信息，Release 可选择移除源码，仅保留有限错误位置。插件调用错误应显示插件名、函数名、源代码位置、请求 ID 和可读错误码，不向最终用户暴露内部敏感栈数据。

#### 4.9.8 插件示意代码

下面只展示预期开发体验，具体语法以随 SDK 发布的 NexScript Language Spec 为准：

```text
import panel.system.metrics

export fn get_dashboard(ctx: RequestContext) -> Result<SystemMetrics> {
    return panel.system.metrics.read(ctx)
}
```

UI 通过官方 bridge 调用插件入口：

```javascript
const result = await NexPanel.invoke("get_dashboard", {});
renderMetrics(result.data);
```

UI bridge 只负责向核心发起结构化调用；权限检查、系统访问和任务执行仍由核心完成。

### 4.10 插件生命周期入口补充

为便于 SDK 自动生成升级/卸载流程，manifest 入口应支持以下可选事件：

- `on_install`：首次安装前的只读检查或声明式初始化请求；不能直接执行任意脚本。
- `on_enable` / `on_disable`：启用/停用时更新插件自身状态。
- `on_uninstall`：返回数据保留/删除计划，最终删除必须经管理员确认。
- `on_upgrade`：执行受限版本迁移；迁移前核心自动备份插件命名空间。
- `on_event`：处理已授权的核心事件。
- `on_schedule`：由核心任务调度器触发。

所有生命周期回调都运行在同一 NVM 沙箱和资源配额内；生命周期入口异常必须导致安装/升级事务失败并回滚。

---

### 4.11 插件菜单声明与安装后的导航行为

**产品行为：插件安装成功并启用后，菜单自动出现在面板左侧导航中。** 插件作者不需要修改核心 Shell，也不需要向核心提交前端代码。菜单由插件包内 `plugin.json` 的声明式导航配置提供，核心验证后统一注册、排序和渲染。

#### 4.11.1 菜单层级

首版固定支持两级菜单，不允许插件创建任意深度的菜单树：

- **一级菜单（Group）**：功能分组，例如“网站管理”“数据库”“系统管理”“Docker”“安全”“监控”。一级菜单可折叠/展开。
- **二级菜单（Item）**：具体功能页面，例如“网站列表”“SSL 证书”“进程管理”“镜像管理”“容器管理”。点击后在 Shell 主内容区打开插件页面。
- 单页面插件可以显示为没有子菜单的一级入口；多页面插件通常注册一个一级分组和若干二级页面。
- 首版不支持三级及更深层级，避免导航复杂、窄屏难用和不同插件的菜单风格失控。

示意：

```text
首页                         (一级直达)
网站管理                     (一级分组)
  ├─ 网站列表                (二级页面，来自 Nginx/网站插件)
  ├─ SSL 证书                (二级页面，来自 SSL 插件)
  └─ FTP                     (二级页面，来自 FTP 插件)
数据库                       (一级分组)
  ├─ 数据库列表              (二级页面)
  └─ 用户管理                (二级页面)
系统管理                     (一级分组)
  ├─ 进程管理                (二级页面)
  ├─ 服务管理                (二级页面)
  └─ 网络管理                (二级页面)
Docker                       (插件自有一级分组)
  ├─ 容器管理                (二级页面)
  ├─ 镜像管理                (二级页面)
  ├─ 网络                     (二级页面)
  └─ 数据卷                  (二级页面)
插件市场                     (一级直达/内置入口)
设置                         (一级直达/核心入口)
```

#### 4.11.2 菜单归属和合并规则

- 核心维护官方一级分组注册表，例如 `web`、`database`、`system`、`security`、`monitor`、`storage`、`automation`、`software`。不同插件可以向同一个官方分组贡献二级菜单。例如 Nginx、SSL、FTP 插件都可以向 `web` 分组贡献页面。
- 插件向官方分组贡献菜单时只能引用 `group_id`，不能覆盖官方分组的标题、图标或排序，避免插件抢占或伪造其他插件的导航身份。
- 第三方插件可以声明自有一级分组，但分组 ID 必须使用 `plugin.<plugin_id>` 命名空间，例如 `plugin.container.docker`；不能冒用 `web`、`system` 等核心保留 ID。
- 一级分组显示名、图标、排序从核心注册表或自有分组清单取得；二级页面标题、图标、排序、路由和权限来自插件 manifest。
- 菜单项唯一键为 `<plugin_id>/<item_id>`；同一插件内 `item_id`、route 不得重复。跨插件可以使用相同显示名，但 Shell 必须通过插件 ID 区分目标。
- 二级菜单默认按 `order` 升序；相同 order 使用本地化标题和稳定 ID 作为稳定排序键。插件不得通过超大/负数 order 插队覆盖核心入口。

#### 4.11.3 插件菜单 Manifest 示例

官方系统分组示例（插件向已有一级分组贡献页面）：

```json
{
  "ui": {
    "entry": "ui/index.html",
    "navigation": {
      "group_id": "system",
      "items": [
        {
          "id": "process-list",
          "title": "进程管理",
          "icon": "activity",
          "route": "processes",
          "order": 20,
          "required_capabilities": ["system.process.read"]
        },
        {
          "id": "service-list",
          "title": "服务管理",
          "icon": "server",
          "route": "services",
          "order": 30,
          "required_capabilities": ["system.service.read"]
        }
      ]
    },
    "routes": ["processes", "services"]
  }
}
```

第三方 Docker 插件声明自有一级分组：

```json
{
  "ui": {
    "entry": "ui/index.html",
    "navigation": {
      "group": {
        "id": "plugin.container.docker",
        "title": "Docker",
        "icon": "container",
        "order": 70
      },
      "items": [
        {"id": "containers", "title": "容器管理", "icon": "boxes", "route": "containers", "order": 10,
         "required_capabilities": ["container.read"]},
        {"id": "images", "title": "镜像管理", "icon": "layers", "route": "images", "order": 20,
         "required_capabilities": ["container.image.read"]},
        {"id": "networks", "title": "网络管理", "icon": "network", "route": "networks", "order": 30,
         "required_capabilities": ["container.network.read"]},
        {"id": "volumes", "title": "数据卷", "icon": "database", "route": "volumes", "order": 40,
         "required_capabilities": ["container.volume.read"]}
      ]
    },
    "routes": ["containers", "images", "networks", "volumes"]
  }
}
```

#### 4.11.4 菜单显示、权限和生命周期

- 插件完成下载、验签、manifest 验证、安装事务并进入 `ACTIVE` 后，核心将其菜单项加入导航注册表；安装但未启用、已禁用、升级暂存中、卸载中的插件不显示菜单。
- 插件卸载后移除菜单贡献；插件升级时先保留旧版本菜单，只有新版本验证并切换成功后才原子更新菜单注册表。
- 核心根据当前用户 RBAC、插件启用状态和每个菜单项的 `required_capabilities` 过滤可见菜单。没有访问权限的菜单默认隐藏；即使用户手动输入路由，核心 API 仍必须独立返回 `403`，不能把“菜单隐藏”当成权限控制。
- 插件没有 UI 或明确声明 `navigation: null` 时，可作为后台任务/事件处理插件安装，不显示菜单。
- 插件只能通过签名 manifest 声明菜单，不允许运行时任意注入 HTML、JS 或菜单项。运行时如需按配置隐藏某个子页，只能通过核心定义的受限 feature flag；不得改变路由目标或权限声明。
- 菜单标题支持 `title` 默认值和 `title_key` 国际化键；图标只允许使用核心内置图标白名单，不允许插件提交任意 SVG 或脚本。
- 路由必须是插件内部相对页面 ID（如 `processes`），Shell 最终解析为 `/plugins/<plugin_id>/<route>`，拒绝绝对 URL、协议相对 URL、路径穿越和任意外链。
- Shell 负责菜单展开状态、当前选中状态、面包屑、标签页和最近访问记录；用户的折叠偏好保存在核心用户设置中。

#### 4.11.5 插件 SDK 对菜单的开发支持

SDK 必须把菜单设计做成可视化、可验证的开发体验：

```bash
nexpanel plugin init docker-manager --template=service-manager
nexpanel plugin menu preview       # 在本地 Dev Host 预览一级/二级菜单
nexpanel plugin menu validate      # 检查分组、菜单项、图标、路由和权限声明
nexpanel plugin dev --os=linux-debian
```

模板自动提供默认一级分组和至少一个二级页面示例。Dev Host 左侧必须渲染与真实面板一致的 Sidebar；开发者保存 `plugin.json` 后自动刷新菜单预览。编译器/校验器检查核心保留分组、第三方分组命名空间、菜单深度、ID 唯一性、路由存在性、icon 白名单、order 范围和 capability 声明。菜单相关失败必须在构建阶段给出文件名、JSON 路径和可读错误信息。


## 5. 核心系统能力与兼容层

### 5.1 OS Adapter 设计

统一接口按“能力”而不是按“命令名称”设计。插件不能知道底层是 `/proc`、systemd、SCM 还是 Win32 API。

抽象能力接口建议：

```text
OSAdapter
  Identity() -> OSIdentity
  Capabilities() -> CapabilityReport
  SystemMetrics() -> SystemMetrics
  Disk.List() -> []DiskInfo
  Filesystem.List(path) -> []FileEntry
  Filesystem.Read(path, range) -> bytes
  Filesystem.Write(path, stream, mode) -> Result
  Process.List(filter) -> []ProcessInfo
  Process.Signal(pid, signal) -> Result
  Service.List() -> []ServiceInfo
  Service.Control(name, action) -> Result
  Network.Interfaces() -> []InterfaceInfo
  Network.Routes() -> []RouteInfo
  Network.Apply(plan) -> OperationID
  Firewall.Status() -> FirewallInfo
  Firewall.Apply(ruleset) -> OperationID
  Scheduler.List() -> []ScheduledTask
  Scheduler.Apply(task) -> Result
  Package.DetectManagers() -> []PackageManager
  Package.Install(request) -> OperationID
  Package.Query(request) -> PackageInfo
```

接口返回统一错误结构：`code`、`message`、`retryable`、`platform`、`native_code`。禁止把原始命令输出直接当作稳定 API 返回值。

### 5.2 平台适配策略

建议代码布局：

```text
internal/osadapter/
  adapter.go             # 平台无关接口和数据结构
  linux/
    detect.go
    procfs.go
    sysfs.go
    filesystem.go
    services.go
    network.go
    firewall.go
    packages.go
  windows/
    detect_windows.go
    process_windows.go
    services_windows.go
    network_windows.go
    filesystem_windows.go
    firewall_windows.go
    packages_windows.go
```

Linux 适配优先：

- `/etc/os-release` 识别发行版，`uname`/Go runtime 判断架构。
- `/proc` 读取进程、CPU、内存和网络统计；`/sys` 读取设备/内核暴露的指标。
- 服务管理检测 `systemd`、OpenRC、SysV init；按检测结果报告支持能力。
- 包管理器检测 `apt`、`dnf`、`yum`、`apk`、`pacman` 等；只调用已检测到的工具。
- 防火墙识别 `nftables`、`iptables`、`firewalld`、`ufw`；只实现经过验证的适配器。
- 文件权限和链接行为遵循 POSIX 语义，危险路径需要额外确认。

Windows 适配优先：

- 用 Win32 API 查询进程、服务、磁盘、网络接口、路由和防火墙状态。
- 服务管理通过 Service Control Manager。
- 文件 ACL 不强行映射为 POSIX chmod；统一权限模型要保留 ACL 信息和平台特有字段。
- 网络和防火墙通过 Windows 原生管理接口；若某功能只能调用系统命令，则由核心内部的结构化命令适配器执行，不把命令接口开放给插件。
- Windows 包管理器（如 winget）仅作为可选能力；未安装时不影响核心运行。

### 5.3 OS 能力矩阵

每个 Adapter 启动时生成能力清单，例如：

```json
{
  "os": "linux",
  "distro": "debian",
  "version": "12",
  "arch": "amd64",
  "capabilities": {
    "process.list": {"supported": true},
    "service.systemd": {"supported": true},
    "package.apt": {"supported": true},
    "firewall.nftables": {"supported": false, "reason": "nft binary not found"}
  }
}
```

插件读取能力清单后决定展示哪些控件。功能不可用时展示“当前系统不支持/未检测到所需系统能力”，并说明原因。不得把某一发行版命令硬编码为所有 Linux 的通用行为。

### 5.4 系统命令执行安全规则

核心可以通过 `exec.CommandContext` 调用操作系统现有工具，但必须遵守：

1. 不调用 `sh -c`、`bash -c`、`cmd /c` 或 PowerShell 拼接用户命令作为普通插件 API。
2. 命令名必须来自核心内部 allowlist；参数必须使用结构化参数并逐项校验。
3. 环境变量使用最小白名单，不继承不必要的敏感变量。
4. 设置工作目录、执行超时、最大 stdout/stderr 长度、进程数限制和取消机制。
5. 不把命令输出中的文本直接拼接回 HTML。
6. 所有高风险命令记录审计事件，包括调用插件、用户、参数摘要、退出码和结果。
7. 插件终端功能若将来实现，必须作为明确高风险权限插件，采用独立审批、命令审计和会话超时；不能通过普通 `command.exec` 能力绕过限制。

### 5.5 网络变更的防断连保护

修改远程 VPS 的 IP、路由、防火墙或 SSH 相关规则可能导致管理面板失联。核心必须提供网络变更事务：

```text
PREPARE → APPLY_TEMPORARY → PROBE → WAIT_USER_CONFIRM → COMMIT
                    │                       │
                    └──── timeout/error ────┴──→ AUTO_ROLLBACK
```

- 变更前备份可恢复配置。
- 通过临时配置应用变更并启动倒计时。
- 使用核心独立的本地探测确认接口/路由/面板监听仍可用。
- 用户在倒计时内明确确认才提交；否则自动回滚。
- 回滚结果写审计日志。网络变更插件不得自行省略该保护。

---

## 6. GitHub 插件市场

### 6.1 功能需求

市场必须支持：

- 添加一个或多个 GitHub 仓库地址作为市场源。
- 指定分支、Tag 或固定 Commit；可配置索引文件路径。
- 手动刷新插件列表和自动按周期刷新。
- 查看插件版本、描述、作者、平台支持、核心版本要求、权限清单、文件大小和签名状态。
- 安装、升级、禁用、启用、回滚和卸载插件。
- 使用 GitHub 原始文件 URL、Release URL 或市场仓库中的归档包。
- 配置一个或多个下载代理前缀，支持优先代理、失败回退、直连和超时。
- 离线使用最近一次成功同步的索引和已安装插件。
- 所有下载均由核心完成，不调用系统 `git`、`curl` 或 `wget`。

### 6.2 市场源配置

市场源是仓库地址 + 固定版本引用 + 索引位置：

```json
{
  "id": "official",
  "repo_url": "https://github.com/zhangsen0/nexpanel-plugins",
  "ref": "main",
  "index_path": "index.json",
  "enabled": true,
  "trust_key_id": "official-2026",
  "refresh_interval_minutes": 360
}
```

实现原则：

- 不要求安装 Git；通过 HTTPS 读取 GitHub Raw 内容或配置的索引 URL。
- 默认不通过抓取 GitHub HTML 页面解析仓库结构。
- 用户必须明确配置 `ref` 或采用源设置中记录的默认 ref，避免下载内容漂移无法追溯。
- 支持固定 Commit SHA，以获得可复现的市场视图。
- 对私有仓库，首版可使用用户明确配置的只读 Token；Token 加密保存，绝不写入日志、错误消息或插件环境。

### 6.3 市场索引格式与签名规则

官方市场采用第 6.7～6.8 节定义的两级静态结构：`index.json` 只列出插件 ID、分类、展示名和插件记录文件路径；`plugins/<plugin-id>.json` 保存插件版本、兼容性、下载地址、摘要和签名引用。此结构是首版唯一规范，禁止 Agent 另行设计第二套索引格式。

签名规则：

- 市场 `index.json`、插件记录文件和插件包摘要必须由受信任 Ed25519 私钥签名。
- 面板内置官方公钥；自建市场在添加时由管理员确认并固定公钥指纹（Trust On First Use），后续密钥变更必须重新确认。
- 签名覆盖规范化后的 JSON/摘要字段；实现必须定义唯一规范化规则，不能直接依赖不稳定的 JSON 字段顺序。
- SHA-256 只能验证传输完整性，不能替代来源签名。
- 未知签名、公钥变化、摘要不符、market record 与插件包 manifest 版本/ID 不一致时必须拒绝安装。
- Market 仓库结构、完整示例和 CI 校验要求以第 6.7～6.9 节为准。

### 6.4 下载代理前缀

必须支持类似下面的模式：

```text
原始地址：
https://github.com/AdguardTeam/AdGuardHome/releases/download/v0.107.43/AdGuardHome_linux_amd64.tar.gz

配置前缀：
https://gh-proxy.org/

最终尝试地址：
https://gh-proxy.org/https://github.com/AdguardTeam/AdGuardHome/releases/download/v0.107.43/AdGuardHome_linux_amd64.tar.gz
```

建议配置格式：

```json
{
  "download": {
    "max_concurrent": 1,
    "timeout_seconds": 180,
    "max_redirects": 5,
    "max_package_bytes": 536870912,
    "allow_direct_fallback": true,
    "proxies": [
      {
        "id": "gh-proxy-1",
        "prefix": "https://gh-proxy.org/",
        "enabled": true,
        "priority": 100
      },
      {
        "id": "github-direct",
        "prefix": "",
        "enabled": true,
        "priority": 10
      }
    ]
  }
}
```

URL 组合规则：

```text
candidate_url = proxy.prefix + original_url
```

注意：

- `prefix` 是管理员配置的完整前缀，不要自行删改用户输入的路径；同时必须阻止重复套用相同前缀。
- 只接受 HTTPS 原始源和 HTTPS 代理源；默认拒绝 HTTP、`file://`、`ftp://` 等 scheme。
- 默认来源 allowlist 包括管理员配置的 GitHub、`raw.githubusercontent.com`、Release 下载域名和已配置代理域名。
- 每次重定向重新执行 scheme、host、DNS/IP、大小和次数检查；默认拒绝跳转到 loopback、RFC1918 私网、链路本地和云 metadata 地址，除非管理员显式配置为可信内网源。
- TLS 必须验证证书；禁止“忽略证书错误”配置。
- 代理失败后按优先级尝试下一个源；如启用直连回退，最后尝试原始 URL。
- 下载采用流式写入暂存文件，边下载边计算 SHA-256；不把整个包读入内存。
- 代理仅改变传输路径，不改变原始包的哈希和签名校验要求。

### 6.5 包格式与安全解压

首版支持：

- `.zip`
- `.tar`
- `.tar.gz` / `.tgz`

Go 标准库可处理 ZIP、TAR 和 GZIP。解压必须：

- 拒绝绝对路径、`..` 路径穿越、盘符路径和目录外符号链接。
- 限制包总大小、解压后总大小、文件数量、单文件大小、目录深度和压缩比。
- 默认拒绝设备文件、FIFO、socket 和特殊文件。
- 仅允许清单中声明的文件类型和目录；不能执行安装脚本。
- 写入 staging 目录，完整验证后再切换活动版本。

### 6.6 插件安装事务

```text
FETCH INDEX
  → VERIFY INDEX SIGNATURE
  → SELECT VERSION / CHECK CORE & OS
  → FETCH ARCHIVE (proxy chain)
  → VERIFY SHA256 + PACKAGE SIGNATURE
  → SAFE EXTRACT TO STAGING
  → VALIDATE MANIFEST / NVM / UI / CAPABILITIES
  → ASK ADMIN TO APPROVE PERMISSIONS
  → RUN SANDBOX SELF-CHECK
  → ATOMIC ACTIVATE
  → HEALTH CHECK
  → COMMIT OR ROLLBACK
```

安装失败必须保留旧版本活动状态；不能出现插件文件已覆盖、但核心注册表尚未更新的半完成状态。

### 6.7 官方 Market：静态、无服务端（当前与插件源码同仓库）

官方插件市场是静态 Git 内容，当前实现已合并到 `zhangsen0/nexpanel-plugins`
仓库根目录，不再使用独立的 `nexpanel-market` 仓库：

- 仓库：`https://github.com/zhangsen0/nexpanel-plugins`；市场入口为根目录 `index.json`。
- 市场部分只保存市场索引、分类、插件元数据、版本引用、签名和 JSON Schema；插件源码位于同一仓库的 `plugins/core/`、`plugins/examples/` 等目录。
- 不部署 API 服务、不运行后台任务、不使用数据库、不要求用户有市场服务器。
- 插件包优先存放在插件仓库的 GitHub Releases；市场只引用可信下载 URL、版本、哈希和签名，避免市场仓库膨胀。
- 面板默认预置官方市场源，用户可以额外添加社区市场和企业私有市场。

当前市场静态文件布局（位于插件仓库根目录）：

```text
nexpanel-plugins/
├── index.json
├── categories.json
├── plugins/
│   ├── system.process-manager.json
│   ├── web.nginx-manager.json
│   ├── database.mysql-manager.json
│   └── storage.backup.json
├── channels/
│   ├── stable.json
│   └── beta.json
├── signatures/
│   ├── index.json.sig
│   └── plugins/
│       └── web.nginx-manager/
│           └── 1.2.0.json.sig
├── schemas/
│   ├── market-index.schema.json
│   └── market-plugin.schema.json
├── .github/
│   └── workflows/
│       └── validate-market.yml
└── README.md
```

注意：`plugins/<plugin-id>.json` 是市场展示/版本记录，不是插件包内的 `plugin.json`。前者决定市场展示哪些版本、从哪里下载；后者由插件包提供，声明插件实际 ABI、入口和权限。

### 6.8 Market 索引与插件记录格式

`index.json` 是市场入口，保持小而稳定：

```json
{
  "schema_version": 1,
  "market_id": "official",
  "name": "NexPanel Official Market",
  "generated_at": "2026-12-29T00:00:00Z",
  "categories": "categories.json",
  "plugins": [
    {
      "id": "web.nginx-manager",
      "name": "Nginx 管理",
      "category": "web",
      "record": "plugins/web.nginx-manager.json",
      "latest_stable": "1.2.0",
      "latest_beta": "1.3.0-beta.1"
    }
  ]
}
```

插件记录文件示例 `plugins/web.nginx-manager.json`：

```json
{
  "schema_version": 1,
  "id": "web.nginx-manager",
  "name": "Nginx 管理",
  "description": "站点、配置和服务管理插件",
  "author": "NexPanel Community",
  "repository": "https://github.com/NexPanel/nexpanel-plugin-nginx",
  "versions": [
    {
      "version": "1.2.0",
      "channel": "stable",
      "min_core_version": "1.0.0",
      "platforms": ["linux/amd64", "linux/arm64"],
      "manifest_path": "plugin.json",
      "archive_url": "https://github.com/NexPanel/nexpanel-plugin-nginx/releases/download/v1.2.0/nginx-manager-1.2.0.nxp",
      "size_bytes": 248000,
      "sha256": "<64-hex-character-digest>",
      "signature_url": "https://github.com/NexPanel/nexpanel-plugin-nginx/releases/download/v1.2.0/nginx-manager-1.2.0.sig",
      "key_id": "official-plugin-2026"
    }
  ]
}
```

市场记录中的 URL、版本和摘要必须与插件发布产物元数据一致；面板安装前还要读取插件包内 manifest 并进行二次一致性检查。插件 ID 全市场唯一，第三方市场不得静默覆盖已安装的同 ID 插件；发生冲突时显示市场来源、签名者和版本并要求管理员显式选择。

### 6.9 插件作者发布流程

官方推荐的完整插件发布流程：

```text
创建插件：nexpanel plugin init
       ↓
本地开发：nexpanel plugin dev（Mock OS + 热重载）
       ↓
质量检查：nexpanel plugin test / validate
       ↓
构建打包：nexpanel plugin build / pack
       ↓
生成签名：受保护的发布环境或离线签名工具
       ↓
发布插件仓库 GitHub Release
       ↓
生成/更新 Market 插件记录并提交 PR
       ↓
Market CI 校验 schema、版本、URL、摘要、签名和唯一 ID
       ↓
维护者审核并合并 PR
       ↓
用户刷新官方市场后可发现和安装
```

安全规则：

- 插件源代码仓库与市场仓库分离；每个插件可独立发布和回滚。
- 签名私钥不得提交到插件仓库或 Market 仓库；优先使用离线签名，或受保护的 CI 环境。
- 外部贡献者通过 Pull Request 提交市场元数据；CI 只做自动校验，不因校验成功就自动信任新签名密钥。
- 新插件签名密钥必须经过官方维护者审核并纳入信任密钥轮换流程。
- GitHub Release 不可变性不是唯一安全保证，面板始终验证已签名摘要。
- Market CI 检查 JSON Schema、插件 ID 唯一性、SemVer、HTTPS URL、平台/核心兼容声明、包大小、SHA-256 格式、签名引用和重复版本。

### 6.10 多市场源和兼容市场

Market Provider 应是核心稳定接口，GitHub 只是首选实现。接口至少包括 `FetchIndex`、`FetchPluginRecord`、`ResolveVersion`、`FetchArtifact`、`FetchSignature` 和 `VerifyTrust`。后续可增加 Gitea、自建静态 HTTPS 站点或其他兼容源，而无需修改插件 VM/Host API。

- 首版只需实现 GitHub 仓库 Provider，但索引 schema 不得写死 GitHub API 特有字段。
- 每个市场源有独立 ID、ref/commit、索引路径、代理策略、信任公钥、刷新状态和缓存。
- 同一个插件 ID 出现在多个来源时，不自动以低信任来源覆盖高信任来源。
- 市场刷新失败保留上次成功索引，并显示缓存时间、源错误和签名状态。
- 企业私有市场凭据只保存在核心安全存储中，不传入插件 VM，也不进入 URL 日志。

---

## 7. 面板自身更新

### 7.1 更新源

面板更新采用与插件市场相同的 GitHub Source 和代理下载服务，可以使用单独仓库或同一个仓库。更新元数据至少包含：

```json
{
  "schema_version": 1,
  "channel": "stable",
  "version": "1.1.0",
  "published_at": "2026-12-10T00:00:00Z",
  "min_supported_version": "1.0.0",
  "artifacts": [
    {
      "os": "linux",
      "arch": "amd64",
      "url": "https://github.com/NexPanel/nexpanel/releases/download/v1.1.0/paneld-linux-amd64",
      "size_bytes": 12000000,
      "sha256": "<64-hex-character-digest>",
      "signature": "<base64-ed25519-signature>",
      "key_id": "release-2026"
    }
  ]
}
```

### 7.2 更新事务

1. 读取更新索引并验证签名。
2. 比较版本、OS、架构和最小升级路径。
3. 下载到 `updates/staging/`，流式计算哈希。
4. 校验摘要、Ed25519 签名、文件类型、目标平台和版本信息。
5. 对新二进制执行 `--self-test`，只允许无网络、无副作用的本地自检。
6. 保存旧二进制和当前配置/存储快照。
7. Linux：利用原子 rename 替换磁盘上的可执行文件，再由服务管理器重启。Windows：当前运行文件不能直接覆盖时，由同一二进制的 updater 子命令等待主进程退出后完成替换，再启动新版本。
8. 新版本启动后执行健康检查；在规定时间内未成功则恢复旧版本并重启。
9. 成功后记录版本、摘要、更新时间和审计事件。

### 7.3 更新保护

- 更新文件不能来自未签名地址。
- 不能仅以 HTTPS 成功作为可信依据。
- 更新期间不能删除最后一个可回滚版本。
- 更新器必须防止重复更新任务和并发替换。
- 数据存储迁移必须先备份；若新版本启动失败，要有明确的数据回滚/兼容策略。
- 稳定通道和测试通道分离；测试通道不可默认打开。

---

## 8. Web UI 与交互规范

### 8.1 Shell 信息架构

建议采用接近宝塔的通用管理后台布局：

```text
┌──────────────────────────────────────────────────────────────┐
│ Logo / 主机标识   全局搜索       通知 任务 账户                 │
├───────────────┬──────────────────────────────────────────────┤
│ 首页          │ 面包屑 / 页面标题 / 操作区                    │
│ 网站          │                                              │
│ FTP           │ 卡片 / 数据表格 / 表单 / 日志 / 状态           │
│ 数据库        │                                              │
│ 文件          │                                              │
│ 监控          │                                              │
│ 安全          │                                              │
│ 计划任务      │                                              │
│ 软件商店      │                                              │
│ 插件管理      │                                              │
│ 设置          │                                              │
└───────────────┴──────────────────────────────────────────────┘
```

### 8.2 必须统一的交互组件

- 左侧可折叠分组导航，支持插件动态注册菜单。
- 顶部全局搜索、主机信息、用户菜单、任务入口和通知入口。
- 标签页/最近访问页面；刷新后可恢复当前路由。
- 统一表格：排序、搜索、筛选、分页、批量操作、空态、错误态、加载态。
- 统一弹窗和侧边抽屉：表单校验、取消/确认、危险操作二次确认。
- Toast、任务进度和可展开日志；长任务不阻塞 HTTP 请求。
- 文件管理器：目录树、列表、面包屑、上传下载、编辑、权限、压缩解压入口。
- 日志/任务页面支持分段读取与 SSE（Server-Sent Events）流，不一次加载完整日志。
- 适配桌面和窄屏，不要求首版达到完整移动端 App 体验。

### 8.3 UI 与插件的契约

插件只通过签名 manifest 声明：一级分组归属、二级导航项、路由、页面入口、权限提示和图标标识。Shell 负责统一布局、菜单聚合、权限过滤、面包屑、错误处理和任务通知。插件 UI 不得自己创建第二套全局导航或伪造系统状态。完整的菜单层级、合并和生命周期规则见 4.11 与 8.4。

UI API 通过版本化消息协议传递，例如：

```json
{
  "protocol": 1,
  "type": "plugin.invoke",
  "request_id": "random-id",
  "plugin_id": "system.process-manager",
  "method": "list_processes",
  "args": {"sort": "memory", "limit": 50}
}
```

Shell 只接受已注册插件和路由；不能接收任意 URL 后代为请求。

---

### 8.4 左侧一级/二级菜单的统一渲染规则

侧边栏采用“一级功能分组 + 二级页面”的固定信息架构，与传统服务器面板的使用习惯保持一致。菜单注册来自所有已启用插件 manifest 的合并结果，而不是由前端写死业务菜单。

| 层级 | 组成 | 行为 |
|---|---|---|
| 一级 | 首页、网站管理、数据库、系统管理、Docker 等 | 可直达页面，或折叠/展开二级菜单 |
| 二级 | 网站列表、SSL 证书、进程管理、镜像管理等 | 点击后在主内容区打开对应插件路由 |

渲染规则：

1. 固定核心入口（首页、插件市场、设置等）由 Shell 提供，不能被插件覆盖、删除或伪造。
2. 插件可以向核心一级分组添加二级页面，也可以创建带 `plugin.<plugin_id>` 命名空间的自有一级分组。
3. 侧边栏自动合并插件菜单；一级和二级均按稳定顺序排序，图标使用内置白名单。
4. 当前路由对应的一级分组自动展开，二级页面高亮；顶部展示由一级菜单、二级菜单和页面标题组成的面包屑。
5. 支持折叠侧边栏、展开/收起分组、记住用户偏好、窄屏抽屉式导航、菜单搜索。
6. 若一个插件安装成功并启用，其有权限的菜单立即可见；禁用/卸载后对应菜单自动消失。只隐藏菜单不等于授权，后端 API 每次仍然鉴权。
7. 当前用户无权限访问的二级菜单不显示；如果通过 URL 直接访问，核心仍返回无权限错误并记录审计事件。
8. 插件菜单配置必须在安装/升级时验证；菜单配置错误不得导致整个面板无法启动，应隔离该插件菜单并在插件中心显示错误。

菜单视觉示例（侧边栏）：

```text
NexPanel
├─ 首页
├─ 网站管理                         [折叠/展开]
│  ├─ 网站列表
│  ├─ SSL 证书
│  └─ FTP
├─ 数据库                           [折叠/展开]
│  ├─ 数据库列表
│  └─ 用户管理
├─ 系统管理                         [折叠/展开]
│  ├─ 进程管理
│  ├─ 服务管理
│  └─ 网络管理
├─ Docker                           [折叠/展开]
│  ├─ 容器管理
│  ├─ 镜像管理
│  ├─ 网络管理
│  └─ 数据卷
├─ 插件市场
└─ 设置
```


## 9. 核心 HTTP API 约定

### 9.1 通用规则

- API 前缀：`/api/v1/`。
- Content-Type：`application/json; charset=utf-8`，文件内容走流式端点。
- 每个请求生成 `request_id`，响应、任务和审计日志共享该 ID。
- 默认请求体最大 4 MiB；上传文件使用独立流式接口和独立大小限制。
- 所有写请求检查认证、RBAC、CSRF 和权限。
- 错误码稳定，不把系统命令原始错误直接作为 API 合约。

统一成功响应：

```json
{"ok": true, "data": {}, "request_id": "req-..."}
```

统一失败响应：

```json
{
  "ok": false,
  "error": {
    "code": "CAPABILITY_DENIED",
    "message": "当前插件未获得此操作权限",
    "retryable": false
  },
  "request_id": "req-..."
}
```

### 9.2 核心路由

| 方法 | 路径 | 用途 | 权限 |
|---|---|---|---|
| GET | `/api/v1/bootstrap` | Shell 启动所需公开配置 | 公开有限字段 |
| POST | `/api/v1/auth/login` | 登录 | 未登录 |
| POST | `/api/v1/auth/logout` | 注销 | 已登录 |
| GET | `/api/v1/auth/session` | 当前用户/角色 | 已登录 |
| GET | `/api/v1/system/identity` | OS/面板信息 | system.info.read |
| GET | `/api/v1/system/capabilities` | 系统能力清单 | system.info.read |
| GET | `/api/v1/plugins` | 已安装插件 | plugin.read |
| POST | `/api/v1/plugins/{id}/invoke/{method}` | 调用插件 NVM 入口 | plugin.invoke + 插件能力 |
| GET | `/api/v1/tasks` | 任务列表 | tasks.read |
| GET | `/api/v1/tasks/{id}` | 任务详情 | tasks.read |
| POST | `/api/v1/tasks/{id}/cancel` | 取消任务 | tasks.cancel |
| GET | `/api/v1/market/sources` | 市场源列表 | market.read |
| POST | `/api/v1/market/sources` | 添加市场源 | market.manage |
| POST | `/api/v1/market/refresh` | 刷新市场索引 | market.refresh |
| GET | `/api/v1/market/plugins` | 市场插件目录 | market.read |
| POST | `/api/v1/market/plugins/{id}/install` | 安装插件 | plugin.install |
| POST | `/api/v1/plugins/{id}/update` | 更新插件 | plugin.update |
| POST | `/api/v1/plugins/{id}/rollback` | 回滚插件 | plugin.update |
| GET | `/api/v1/system/update/check` | 检查面板更新 | update.read |
| POST | `/api/v1/system/update/apply` | 应用面板更新 | update.apply |
| GET | `/api/v1/events/stream` | 任务/通知 SSE | events.read |

插件动态页面路由不应直接暴露 OS Adapter 的原始方法。插件请求先进 `Plugin Manager`，再进入 VM Host Bridge 和 Capability Broker。

### 9.3 建议稳定错误码

`AUTH_REQUIRED`、`AUTH_INVALID`、`AUTH_RATE_LIMITED`、`CSRF_INVALID`、`PERMISSION_DENIED`、`CAPABILITY_DENIED`、`UNSUPPORTED`、`INVALID_ARGUMENT`、`NOT_FOUND`、`CONFLICT`、`TASK_TIMEOUT`、`TASK_CANCELLED`、`PLUGIN_INVALID`、`PLUGIN_SIGNATURE_INVALID`、`PLUGIN_INCOMPATIBLE`、`DOWNLOAD_FAILED`、`CHECKSUM_MISMATCH`、`UPDATE_FAILED`、`ROLLBACK_FAILED`、`OS_OPERATION_FAILED`、`STORAGE_CORRUPTED`。

---

## 10. 身份认证、权限和安全模型

### 10.1 默认部署安全

- 首次安装只监听 `127.0.0.1`；远程开放由管理员完成显式配置。
- 提供一次性 CLI bootstrap token/密码创建管理员；不设置通用默认账号密码。
- 若允许远程访问，必须配置有效 HTTPS 证书；核心不得在公网明文提供管理登录。未配置证书时，远程监听配置应拒绝启动。
- 本地首次启动可生成仅供 loopback 使用的自签名证书或使用 HTTP loopback；该证书不能被视为公网可信证书。
- TLS 最低版本为 TLS 1.2，优先 TLS 1.3；禁止跳过证书校验。
- 登录 Cookie 使用 `HttpOnly`、`Secure`（HTTPS 时）、`SameSite=Strict`；写请求使用 CSRF token。
- 登录失败限速、会话空闲超时、主动注销和管理员撤销会话。
- 支持 TOTP MFA（由核心实现），作为公网管理建议项。
- 默认不允许跨域；CORS 仅允许管理员明确设置的来源。

### 10.2 角色模型

最小角色：

| 角色 | 能力 |
|---|---|
| Owner | 全部管理能力、用户/密钥/更新和危险操作批准 |
| Admin | 系统管理、插件管理；敏感安全设置可要求 Owner 二次确认 |
| Operator | 被授权的日常系统和业务操作 |
| Auditor | 查看状态、任务、日志和审计，不可修改 |
| ReadOnly | 只读页面与数据 |

每个插件可以额外定义细粒度权限，但不能扩展用户角色本身。

### 10.3 Capability 权限命名

权限命名格式：`domain.resource.action`，例如：

- `system.info.read`
- `system.metrics.read`
- `filesystem.list`
- `filesystem.read`
- `filesystem.write`
- `system.process.read`
- `system.process.signal`
- `system.service.read`
- `system.service.control`
- `system.network.read`
- `system.network.apply`
- `system.firewall.read`
- `system.firewall.apply`
- `package.query`
- `package.install`
- `tasks.read`
- `tasks.cancel`
- `market.read`
- `market.manage`
- `plugin.install`
- `plugin.update`
- `update.apply`

对于文件写入、网络配置、防火墙、用户账户、软件安装等危险操作，还要做**参数范围授权**，不能只有一个全局布尔权限。例如文件插件虽然获准 `filesystem.write`，但默认只允许用户批准的目录。

### 10.4 审计事件

每个系统变更事件至少记录：

- 时间、事件 ID、request ID、用户 ID、角色、插件 ID、插件版本。
- 操作能力和操作名。
- 脱敏后的参数摘要、目标资源、平台 Adapter。
- 结果、错误码、系统返回码、耗时。
- 是否经过二次确认、审批人和审批时间。

密码、Token、私钥、Cookie、完整 Authorization Header 和敏感文件内容严禁写入日志。

### 10.5 文件与网络安全

- 所有文件路径先规范化，再进行根目录约束检查；防止 `..`、符号链接逃逸和 Windows 盘符/UNC 绕过。
- 写文件采用临时文件 + fsync + 原子替换；敏感文件默认保留权限和 ACL。
- HTTP 出站默认仅允许 HTTPS；限制重定向和目标 IP，防止 SSRF。
- 下载包大小、解压后大小、文件数和压缩比都必须限制。
- 管理 API 不对插件直接暴露管理 Token；插件 UI 通过 Shell Bridge。
- 插件每次升级都重新检查权限差异；若新版本申请更多权限，必须重新管理员批准。

---

## 11. 配置、存储、任务和日志

### 11.1 数据目录

```text
Linux:   /etc/nexpanel/                 # 主配置
         /var/lib/nexpanel/             # WAL、快照、插件、更新暂存、密钥
         /var/log/nexpanel/             # 轮转日志

Windows: %ProgramData%\NexPanel\config\
         %ProgramData%\NexPanel\data\
         %ProgramData%\NexPanel\logs\
```

目录和文件权限必须最小化；Linux 数据/密钥默认 root-only，Windows 使用受限 ACL。

### 11.2 KV 存储

建议实现：

- `state.wal`：追加式写前日志，每条记录包含长度、序号、类型、payload、校验和。
- `snapshot.dat`：周期性快照，通过临时文件写入、fsync、原子 rename 替换。
- 启动时先加载快照，再按序回放 WAL；遇到最后一条不完整记录可截断恢复，遇到中间校验失败则进入只读保护并提示修复。
- 支持事务批次：用户/权限、插件状态、市场索引指针和更新状态等必须原子提交。
- 支持按命名空间隔离插件数据。
- 定期压缩 WAL，保留最近快照和一个已知良好备份。
- 不提供任意 SQL；查询需求通过少量索引实现。

### 11.3 任务系统

任务是核心级持久化对象：

```json
{
  "id": "job-...",
  "plugin_id": "web.nginx-manager",
  "handler": "reload_service",
  "state": "RUNNING",
  "progress": 35,
  "created_at": "2026-12-29T10:00:00Z",
  "updated_at": "2026-12-29T10:00:10Z",
  "request_id": "req-...",
  "log_ref": "job-..."
}
```

状态：`QUEUED`、`RUNNING`、`WAITING_CONFIRMATION`、`SUCCEEDED`、`FAILED`、`CANCELLED`、`ROLLING_BACK`、`ROLLED_BACK`。

- 任务队列持久化；核心重启后恢复可恢复任务。
- 默认全局并发 1～2，单插件并发 1；支持管理员配置硬上限。
- 长任务必须返回 Job ID，前端轮询或 SSE 获取进度。
- 任务取消通过 context 传播；不可中断操作必须明确标记。
- 失败重试必须有限次数，并区分可重试错误。
- 任务日志分片写入，不在内存中无限累计。

### 11.4 日志系统

- 核心日志结构化输出，支持控制台和文件。
- 文件按大小/日期轮转，默认保留有限数量和总容量。
- 任务日志按需读取分段；禁止一次性把大型日志读入内存。
- 插件日志自动带 `plugin_id`，并限制单条长度和每插件速率。
- 不默认接入外部日志平台。

---

## 12. 内存与性能设计

### 12.1 设计原则

- 插件惰性加载：只有打开页面或触发任务时加载 VM 模块。
- VM 工作内存按调用分配，用完即释放；不为每个插件保留长期运行状态。
- HTTP 下载和上传必须流式读写，禁止 `io.ReadAll` 处理未知大小文件。
- ZIP/TAR/GZIP 解压按条目流式进行；先验证路径和文件数，再写磁盘。
- 限制 HTTP 请求体、SSE 缓冲、日志缓存、市场索引缓存、任务历史和并发数。
- 监控采样采用按需/低频策略，默认 5 秒或更慢，不创建每秒全系统扫描任务。
- UI 静态资源尽可能嵌入可执行文件并使用压缩传输；大型插件资源放磁盘，不全部载入内存。
- 优先使用固定大小缓冲池，但必须避免池化造成内存长期滞留。

### 12.2 初始预算（需基准测试校准）

| 子系统 | 目标常驻/峰值预算 |
|---|---:|
| Core + HTTP + Auth | 12 MiB |
| Plugin Manager + metadata cache | 3 MiB |
| NVM 基础运行时 | 2 MiB |
| 单次插件调用额外工作内存 | ≤ 4 MiB |
| 下载/解压缓冲 | ≤ 1 MiB（不含 OS page cache） |
| 任务/日志缓存 | ≤ 2 MiB |
| 额外余量 | 8 MiB |

这是一份分配预算，不代表运行时一定能自然达到。Go runtime、TLS 状态、编译器生成代码、内存分配器和操作系统页面缓存都需要在测试中实测。

### 12.3 运行参数

建议默认：

- `GOMAXPROCS=1`（允许管理员在多核机器上提高，但默认低内存优先）。
- `debug.SetGCPercent(50)` 起步，后续以 RSS/CPU 基准调优。
- `debug.SetMemoryLimit` 使用管理员配置的软内存上限；内存上限不是安全沙箱，不能代替每插件 VM 配额。
- 全局 worker pool 默认 2，下载并发 1，插件同步调用默认 1。
- 空闲时不做高频全量扫描。

当内存压力触发时：拒绝新插件调用、清空可重建缓存、取消低优先级后台任务，并保留登录、任务状态、审计和必要系统监控能力。不能因内存压力丢失 WAL 或正在执行的变更事务。

---

## 13. 错误处理与恢复原则

1. **能力缺失**：返回 `UNSUPPORTED`，附平台和原因；UI 呈现不可用状态。
2. **权限不足**：返回 `CAPABILITY_DENIED`，不尝试降级执行。
3. **插件崩溃**：隔离当前调用，记录堆栈/插件版本/请求 ID；核心继续运行。
4. **插件升级失败**：继续使用旧版本；不覆盖旧文件。
5. **市场同步失败**：保留最后一次成功索引，标记索引过期，不清空本地插件列表。
6. **下载源失败**：按代理链重试；每次尝试记录 URL 的脱敏形式和错误，不泄露 Token。
7. **核心更新失败**：保留并恢复上一个核心可执行文件。
8. **存储校验失败**：停止危险写操作，进入只读恢复模式，防止进一步破坏数据。
9. **网络变更失联风险**：未收到确认即自动回滚。
10. **系统命令超时**：终止进程树（平台能力允许时），记录退出码和截断输出。

---

## 14. 建议代码仓库结构与 GitHub 仓库规划

建议项目从第一天按职责拆分 GitHub 仓库：

| 仓库 | 职责 | 是否运行服务 |
|---|---|---|
| `NexPanel/nexpanel` | 核心程序、SDK 源码、开发 CLI、官方插件、文档和构建流程 | 否；发布核心二进制 |
| `nexpanel-plugins` 根目录市场文件 | 官方市场索引、分类、插件版本元数据和签名（与插件源码同仓库） | 否；静态 GitHub 内容 |
| `NexPanel/nexpanel-plugin-*` | 官方/维护者负责的独立插件源代码和 GitHub Releases | 否；发布插件包 |
| `NexPanel/nexpanel-docs` | 用户手册、运维指南、插件开发者文档、API 参考 | 否；静态文档 |

首版可以先把核心与 SDK 放在 `nexpanel` 单一代码仓库中；官方市场静态元数据与插件源码合并使用 `nexpanel-plugins` 仓库。插件项目达到一定数量后再拆独立插件仓库。不要为了仓库拆分引入运行时服务或跨仓库强耦合。

```text
nexpanel/
├── go.mod
├── go.sum                    # 应为空/不包含第三方 module；CI 检查
├── cmd/
│   ├── paneld/
│   │   └── main.go
│   └── nexpanelectl/
│       └── main.go          # 开发 CLI；构建期工具，不要求部署到 VPS
├── internal/
│   ├── bootstrap/
│   ├── config/
│   ├── httpserver/
│   ├── auth/
│   ├── rbac/
│   ├── audit/
│   ├── plugin/
│   │   ├── manager/
│   │   ├── manifest/
│   │   ├── packagefmt/
│   │   ├── verifier/
│   │   └── nvm/
│   ├── hostapi/
│   ├── capability/
│   ├── osadapter/
│   │   ├── linux/
│   │   └── windows/
│   ├── market/
│   │   ├── github/
│   │   ├── proxy/
│   │   ├── archive/
│   │   └── signature/
│   ├── updater/
│   ├── storage/
│   ├── jobs/
│   ├── events/
│   ├── logging/
│   └── webui/
│       └── static/
├── builtin-plugins/
│   ├── dashboard/
│   ├── file-manager/
│   ├── process-manager/
│   ├── task-center/
│   └── plugin-center/
├── sdk/
│   ├── nvm-format.md
│   ├── plugin-spec.md
│   ├── nexscript-language-spec.md
│   ├── host-api.schema.json  # Host API 唯一事实来源
│   ├── ui-components.md
│   └── templates/
│       ├── hello/
│       ├── read-only/
│       ├── crud/
│       ├── service-manager/
│       ├── long-task/
│       ├── scheduled-job/
│       └── event-listener/
├── tools/
│   ├── nxc/                  # NexScript -> NVM 编译器（构建期工具）
│   ├── nexpanelectl/         # 插件开发/测试/打包 CLI
│   └── devhost/              # Mock OS、本地宿主、热重载
├── examples/
│   ├── hello-plugin/
│   ├── nginx-manager/
│   └── scheduled-backup/
├── docs/
│   ├── architecture.md
│   ├── security.md
│   ├── plugin-api.md
│   ├── os-capabilities.md
│   └── adr/
├── scripts/
│   ├── check-stdlib-only.sh
│   └── package-release.sh
└── tests/
    ├── integration/
    ├── security/
    ├── compatibility/
    └── fixtures/
```

目录结构可以按实际实现微调，但依赖方向不可反转：`plugin -> Host API -> Capability Broker -> OS Adapter`。OS Adapter 不得反向依赖插件包或 UI。

---

## 15. 多 Agent 分工与开发依赖

建议采用以下分工。每个 Agent 只负责其模块，不得私自改变公共接口；跨模块变更先修改本文件对应接口或提交 ADR。

### Agent A — Core / Bootstrap / HTTP

交付：
- 单一程序入口、配置管理、目录初始化、单实例锁。
- HTTP Server、路由、统一响应、静态 UI 分发、SSE。
- 启动/关闭生命周期和健康检查。

不得：引入第三方 HTTP 框架、ORM、DI 框架。

### Agent B — Plugin Runtime / NVM

交付：
- `plugin.json` 验证器。
- NVM 字节码格式、模块验证器、解释器、资源计量和异常隔离。
- Host API ABI 和调用上下文。
- 插件生命周期管理接口。

依赖：先与 Agent A/Core 约定调用接口；不要直接实现系统操作。

### Agent C — OS Compatibility

交付：
- OSAdapter 公共接口和 Linux Adapter。
- Windows Adapter 的接口骨架与能力检测，随后补齐原生 API。
- 系统能力矩阵、统一错误码、网络变更保护。

不得：让插件直接调用 `exec.Command`；不得依赖第三方 syscall 包。

### Agent D — Marketplace / Updater

交付：
- GitHub Source 配置、Raw/Release URL 解析。
- 代理前缀链、TLS 下载、流式哈希、索引/包签名验证。
- ZIP/TAR/GZIP 安全解压。
- 插件安装事务和核心自更新/回滚。

依赖：Agent B 的 manifest/插件生命周期接口；不得自行改插件目录格式。

### Agent E — UI Shell / Built-in Plugins

交付：
- 面板 Shell 的交互框架和统一组件。
- iframe 插件隔离和 message bridge。
- Dashboard、File Manager、Process Manager、Task Center、Plugin Center 基础插件。

不得：在前端直接执行系统命令或把核心 Token 传给插件 iframe。

### Agent F — Security / QA / Release

交付：
- 依赖扫描、威胁建模、恶意插件测试、路径穿越/SSRF/签名测试。
- Linux/Windows CI、跨架构构建、内存与并发基准。
- 故障注入、升级回滚和恢复测试。
- 发布包和版本签名流程。

### Agent G — Plugin SDK / Developer Experience

交付：
- NexScript 语言规范、编译器 `nxc`、源代码到 NVM 的可复现构建和 source map。
- `nexpanel plugin init/dev/test/build/pack/validate` CLI。
- Mock Host、Mock OS Adapter、本地开发宿主、热重载和调试信息。
- Host API 类型生成、权限静态检查、API 文档和编辑器补全元数据。
- 官方插件模板、示例插件、UI Web Components 使用文档和插件开发者指南。

依赖：Agent B 冻结 NVM 格式与 VM ABI；Agent A 提供本地核心调用契约；Agent E 提供 UI Shell/组件 API。Agent G 不得自行修改 Host API 或 NVM ABI，应通过 schema 和 ADR 变更。

### 推荐集成顺序

```text
1. 接口/数据结构冻结（所有 Agent 参与）
2. Core Bootstrap + Storage + HTTP skeleton
3. Capability Broker + OS Adapter 接口
4. NVM + Host API + Mock OS Adapter
5. NexScript 编译器最小闭环 + SDK CLI `plugin init/build/test`
6. 本地 Dev Host、Mock OS、UI bridge 和热重载
7. GitHub 下载/验签/安全解压 + 官方 Market 仓库骨架
8. 插件生命周期与安装事务
9. UI Shell + 官方 Web Components
10. 使用 SDK 开发官方插件（验证官方/第三方插件走同一 ABI，并全部通过官方市场安装/更新）
11. Linux 系统操作集成
12. Windows 系统操作集成
13. 自更新/回滚
14. 安全测试、内存压测、发行版兼容测试
```

### Agent 提交要求

每个模块提交必须包含：

- 模块 README：职责、依赖方向、启动/调用方式。
- 接口定义与错误码。
- 单元测试和至少一个集成测试。
- 内存/并发相关代码的基准测试。
- 不依赖第三方 module 的证明（或明确解释新增依赖并等待 ADR 批准）。
- 至少一个失败场景测试，不只验证 happy path。

---

## 16. 分阶段交付路线图

### P0 — 技术验证（必须最先做）

目标：尽早验证最大风险，避免在错误技术栈上投入全部功能。

- Go 单文件、无第三方依赖、`CGO_ENABLED=0` 构建。
- Linux amd64 与 Windows amd64 启动、HTTP、HTTPS、内存测量。
- GitHub Raw/Release 通过代理前缀下载一个测试包。
- ZIP/TAR.GZ 流式安全解压和 SHA-256/Ed25519 校验。
- 迷你 NVM 执行一个只读 Host API 调用。
- NexScript 最小编译器把 Hello 插件源文件编译为 NVM，并由同一 VM 运行。
- `nexpanel plugin init` 能生成可编译、可测试的 Hello 插件。

退出条件：有可复现的二进制、内存数据、下载测试、NVM 沙箱测试和完整 Hello 插件开发闭环。

### P1 — 核心骨架

- Bootstrap、配置、存储 WAL、日志、HTTP、认证和 RBAC。
- OS 能力检测和只读 System Info。
- 任务中心、审计和健康检查。

### P2 — 插件运行与基础插件

- NVM/Manifest/Host ABI。
- NexScript SDK、CLI、Mock OS、Dev Host、热重载和基础调试。
- 官方 UI Web Components 和插件模板。
- 官方核心插件（必须由 SDK 构建，首次安装自动预装最新稳定版，之后通过官方市场更新）。
- UI Shell 和 iframe bridge。
- 插件启停、故障隔离、资源限额。

### P3 — 市场与面板更新

- GitHub 源管理、索引刷新、代理链。
- 在插件仓库根目录提供官方静态市场（`index.json`、记录、签名）、schema 和 CI。
- 插件作者发布流程：插件 Release、签名、市场元数据 PR 和 CI 校验。
- 包下载/签名/安全解压/安装/升级/回滚。
- 核心自更新和失败恢复。

### P4 — Linux 系统管理

- 文件、进程、服务、磁盘、网络、防火墙、计划任务。
- Debian/Ubuntu、RHEL 系、Alpine 的能力检测与适配测试。

### P5 — Windows 系统管理

- 进程、服务、磁盘、文件 ACL、网络、防火墙、计划任务。
- Windows Server 的服务安装、升级和恢复测试。

### P6 — 宝塔功能插件生态

按业务优先级逐个开发网站、数据库、FTP、SSL、备份、软件栈、Docker 管理等插件。每个插件独立版本、签名和兼容性声明。

### P7 — 稳定性与生态

- 多用户角色、MFA、审计导出。
- NexScript 语言规范稳定版、插件 SDK/CLI 完整版、市场发布检查器和兼容性测试套件。
- 编辑器语法高亮/补全扩展、第三方市场接入指南和插件示例库。
- ARM64 和更多 Linux 发行版扩展。

---

## 17. 验收测试清单

### 17.1 零外部依赖

- [ ] 在没有 Docker、Node、Python、Java、SQLite、Git、curl、wget 的干净系统上能启动核心。
- [ ] 核心构建不含第三方 Go module。
- [ ] `CGO_ENABLED=0` 目标构建成功；检查动态依赖列表，确认没有额外运行时库要求（OS 基础系统库除外）。
- [ ] 没有安装插件时核心仍可登录、展示首页和插件市场入口。

### 17.2 插件隔离

- [ ] 插件无法直接读取宿主任意文件。
- [ ] 插件无法打开 socket 或连接任意网络。
- [ ] 插件无法启动子进程、加载动态库或执行原生二进制。
- [ ] 插件无法越权调用未批准的 Host API。
- [ ] fuel、内存、栈深、超时、输出大小限制有效。
- [ ] 插件崩溃不影响核心及其他插件。
- [ ] 插件 UI 无法读取 Shell Cookie/Token 或任意修改 Shell DOM。
- [ ] 所有插件（含 `core.*` 官方插件）可按权限和依赖关系安全卸载；官方核心插件首次安装自动预装最新稳定版，已安装版本不随核心更新覆盖。

### 17.3 插件开发体验 / SDK

- [ ] 开发者可通过一条 `nexpanel plugin init` 命令创建完整、可编译的插件项目。
- [ ] 插件作者不需要手写 NVM 字节码；SDK 能从 NexScript 源码生成有效 NVM。
- [ ] `nexpanel plugin dev` 默认运行 Mock OS，不会修改开发机器真实系统。
- [ ] 修改 `.nxs`、HTML、CSS、JS 后能局部热重载，不需要重启整个开发宿主。
- [ ] Host API 有类型声明、参数校验、权限提示、版本兼容说明和可查询文档。
- [ ] 至少提供 hello、read-only、crud、service-manager、long-task、scheduled-job 模板。
- [ ] SDK 可以显示 NVM 错误对应的源文件和行号。
- [ ] `nexpanel plugin menu preview` 能预览一级/二级菜单，`menu validate` 能检查分组命名空间、菜单深度、路由、图标和权限声明。
- [ ] 插件安装并启用后菜单自动出现；禁用/卸载后菜单消失；升级失败时保留旧版菜单。
- [ ] 多个插件可以向同一个官方一级分组贡献二级菜单，且不能覆盖分组标题/图标/排序。
- [ ] 用户没有菜单所需权限时菜单隐藏，直接访问插件路由仍被后端拒绝。
- [ ] `test/validate/pack` 能检查 manifest、权限、UI、ABI、包路径、大小、签名和兼容性。
- [ ] 官方插件使用与外部插件相同的 SDK、Host API、市场签名和安装包校验流程。
- [ ] SDK 工具仅为开发期依赖，不会被安装到目标 VPS 或增加目标 VPS 常驻内存。

### 17.4 GitHub 市场/更新

- [ ] 支持添加 GitHub 仓库、指定 ref/index path。
- [ ] 支持刷新列表、缓存和离线状态。
- [ ] 支持 `prefix + original_url` 代理模式，包括用户提供的 `https://gh-proxy.org/` 形式。
- [ ] 支持代理优先、代理失败回退、可选直连。
- [ ] 支持 ZIP、TAR、TAR.GZ；拒绝路径穿越和压缩炸弹。
- [ ] 错误摘要、签名或公钥不匹配时拒绝安装。
- [ ] 插件升级失败保留旧版本。
- [ ] 核心更新失败自动恢复旧二进制。
- [ ] 重定向不能绕过 HTTPS/host/IP 限制。

### 17.5 系统兼容

- [ ] Linux Adapter 在至少 Debian/Ubuntu、RHEL 系、Alpine 上有集成测试。
- [ ] Windows Adapter 在目标 Windows Server 版本上有集成测试。
- [ ] 缺少 systemd/apt/nftables/winget 等工具时正确报告 capability unsupported。
- [ ] 文件路径、符号链接、权限和 ACL 行为不会跨平台误映射。
- [ ] 网络配置失败或未确认时自动回滚。

### 17.6 内存和稳定性

- [ ] 记录空闲 RSS、登录后 RSS、插件页面 RSS、市场刷新 RSS、最大包下载/解压 RSS。
- [ ] 并发请求达到上限后排队或明确拒绝，不无限创建 goroutine。
- [ ] 1 GiB 下载/解压测试内存峰值不随包大小线性增长。
- [ ] 长日志读取采用分页/流式接口。
- [ ] 运行 72 小时无明显 goroutine、内存或文件描述符泄漏。
- [ ] 杀进程/断电故障注入后 WAL 能恢复，危险操作不会处于无记录的半完成状态。

---

## 18. 首版必须冻结的接口

在多个 Agent 并行开发前，必须先冻结以下接口并放入 `docs/`：

1. `PluginManifest` 结构及字段校验规则。
2. NVM 文件头、版本号、指令编码、验证器规则和错误码。
3. Host API 请求/响应结构。
4. Capability 名称、参数 schema、风险等级和审批策略。
5. `OSAdapter` 接口、统一平台数据结构和 `UNSUPPORTED` 语义。
6. 市场索引、插件签名和核心更新签名规范化规则。
7. 插件目录、暂存目录、活动版本指针和回滚状态机。
8. API 统一响应、认证会话和 SSE 消息格式。
9. 任务状态、取消/超时/重试语义。
10. KV WAL 记录格式和快照兼容策略。
11. NexScript 语法子集、编译器版本、NVM 映射和 source map 格式。
12. SDK CLI 命令/参数、模板结构、Mock Host 行为和调试协议。
13. UI Web Components API、主题 token 和 UI ABI 版本。
14. Market 仓库目录、索引 schema、插件记录 schema 和 PR 校验规则。
15. 插件导航 schema：一级分组注册表、二级菜单项结构、路由格式、排序、图标白名单、权限过滤和升级原子切换行为。

任何字段重命名或含义变更都必须更新版本号或提供兼容迁移，禁止仅在某个 Agent 内部悄悄修改。

---

## 19. 仍需产品方确认的参数（开发可先采用默认值）

为避免阻塞开发，Agent 可以先按下列默认值实现，后续由产品配置调整：

| 参数 | 默认建议 |
|---|---|
| 首批 OS | Linux amd64/arm64、Windows amd64 |
| Linux 发行版 | Debian/Ubuntu、RHEL/Rocky/Alma、Alpine |
| 默认监听 | `127.0.0.1` |
| Web 端口 | `7800`（可配置） |
| 空闲 RSS 目标 | ≤ 32 MiB，实测后冻结 |
| 常规峰值 RSS 目标 | ≤ 64 MiB，实测后冻结 |
| 插件 VM 单次内存 | 4 MiB 初始值 |
| 插件 VM fuel | 1,000,000 指令/调用初始值 |
| 插件 VM 超时 | 5 秒同步调用初始值 |
| 下载并发 | 1 |
| 默认下载包上限 | 512 MiB，可按市场源调整但有硬上限 |
| 市场刷新 | 手动 + 每 6 小时一次 |
| 核心更新通道 | stable |
| 数据库 | 不使用外置数据库；核心 KV 存储 |
| 前端框架 | 不使用第三方 UI 框架；原生 HTML/CSS/JS |
| 插件源语言 | NexScript（`.nxs`），编译为 NVM；语法首版保持最小子集 |
| 插件 UI | HTML/CSS/JS + 核心提供的 Web Components |
| 开发工具 | 独立 `nexpanel` CLI；仅开发期需要 |
| 默认开发 OS | MockOS，默认禁止操作真实主机 |
| 插件菜单 | 自动注册，一级分组 + 二级页面，首版最多两级 |
| 菜单权限 | 按当前用户 RBAC 和菜单 capability 过滤；API 仍独立鉴权 |
| 热重载 | 源码/静态资源局部热重载，不重启整个 Dev Host |
| 官方市场 | 静态市场元数据位于 `nexpanel-plugins` 仓库根目录（与插件源码同仓） |

---

## 20. 最终架构原则（一句话版）

**NexPanel 是一个低内存、单二进制、无第三方运行时依赖的系统管理内核；业务能力全部以受限插件形式运行，插件通过官方 SDK 编写并编译为 NVM，经版本化 Host API 请求核心，再由权限代理和跨平台 OS Adapter 操作系统；插件通过 manifest 自动贡献一级/二级导航；官方插件市场是独立静态 GitHub 仓库，插件市场与核心更新通过可配置 GitHub 源、代理前缀、哈希与数字签名完成。**
