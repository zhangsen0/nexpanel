# 插件仓库规划（核心仓库视角）

## 唯一源码入口

所有插件集中维护在
[`zhangsen0/nexpanel-plugins`](https://github.com/zhangsen0/nexpanel-plugins)：

```text
nexpanel-plugins/
├── plugins/
│   ├── core/           core.* 内置插件源码
│   ├── examples/       example.* 示例
│   └── <category>/     后续官方插件
├── scripts/            构建、校验、同步、市场记录
├── docs/               仓库规划、发布、内置同步规则
├── keys/               发布公钥（私钥绝不入库）
└── .github/workflows/  CI、标签发布、内置同步
```

核心仓库 `builtin-plugins/` 是**同步生成的运行快照**，包含核心离线嵌入所需的
`plugin.json`、`module.nvm`、`source/`、`ui/` 和 `README.md`。它不再作为内置
插件的源码维护入口。修改内置插件的正确流程是：

1. 在 `nexpanel-plugins/plugins/core/<name>/` 修改；
2. 运行 `./scripts/sync-builtins.sh ../nexpanel`；
3. 在核心仓库运行 `go test ./...`、`go vet ./...` 和 `paneld --self-test`；
4. 提交同步 PR。

## 版本与发布

- 每个插件独立 SemVer，不要求全仓库统一版本；
- 发布标签为 `<plugin-id>-v<version>`；
- 发布包为 `.nxp`，包签名随 Release 上传；
- 发布清单/签名由插件仓库受保护环境或离线签名环境生成；
- 市场仓库只接收签名后的插件记录和索引，不直接读取插件源码；
- 私有签名私钥只存在于离线介质或受保护 CI Secret。

插件仓库的详细规则见其
[PLUGIN_REPO_PLAN.md](https://github.com/zhangsen0/nexpanel-plugins/blob/main/docs/PLUGIN_REPO_PLAN.md)。

## 核心与插件 ABI 变更

- Host API、NVM 格式、manifest、导航 schema 的变更必须先修改本仓库的
  [冻结接口](interfaces.md) 或提交 ADR；
- 插件仓库适配新 ABI 后发布新版本；
- 核心更新快照时只接受通过 `manifest`、NVM 校验和入口检查的产物；
- 核心仓库的 CI 必须同时通过 `sdk/nexscript` 对内置插件的编译一致性测试。

## 安全边界

- 源码仓库不运行任何市场服务；
- 插件包不允许原生二进制、动态库、脚本或未声明下载器；
- `core.*` 仅可由 `plugins/core/` 出品，市场发布流程拒绝 `core.*`；
- 第三方/官方新插件必须通过管理员批准 capability 后才能激活；
- 市场索引、插件记录、包摘要分别签名，不能只依赖 HTTPS 或 SHA-256。
