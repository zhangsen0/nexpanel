# 插件仓库规划（核心仓库视角）

## 唯一源码入口

所有插件集中维护在
[`zhangsen0/nexpanel-plugins`](https://github.com/zhangsen0/nexpanel-plugins)：

```text
nexpanel-plugins/
├── plugins/
│   ├── core/           官方插件源码（core.*，由官方市场发布）
│   ├── examples/       example.* 示例
│   └── <category>/     后续官方插件
├── scripts/            构建、校验、市场记录
├── docs/               仓库规划、发布规则
├── keys/               发布公钥（私钥绝不入库）
└── .github/workflows/  CI、标签发布
```

核心生产二进制**不嵌入也不自动加载任何插件实现**。所有插件（含 `core.*`
官方插件）都以签名包发布到官方市场；面板安装/首次启动时自动从受信任官方市场
安装缺失的核心插件最新稳定版，之后从市场独立升级、回滚和卸载。每个核心插件只
自动预装一次，已安装版本不会被核心更新覆盖。核心 `builtin-plugins/` 仅保留为
单元/集成测试夹具，不参与发布二进制链接；同步脚本只用于更新测试夹具。修改
官方插件的正确流程是：

1. 在 `nexpanel-plugins/plugins/core/<name>/` 修改；
2. 通过标签 `<plugin-id>-v<version>` 触发插件发布流水线；
3. 将签名包、包签名和市场记录发布到官方市场；
4. 在核心仓库仅同步测试夹具（如需要）并运行测试。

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
- 官方市场发布 `core.*` 包时仍须通过 `manifest`、NVM 校验和入口检查；
- 核心仓库的 CI 使用测试夹具验证插件编译一致性，测试夹具不进入发布二进制。

## 安全边界

- 源码仓库不运行任何市场服务；
- 插件包不允许原生二进制、动态库、脚本或未声明下载器；
- `core.*` 仅可由 `plugins/core/` 出品，官方市场允许来自受信任官方源的 `core.*` 签名包，第三方市场不得提供 `core.*`；
- 第三方/官方新插件必须通过管理员批准 capability 后才能激活；
- 市场索引、插件记录、包摘要分别签名，不能只依赖 HTTPS 或 SHA-256。
