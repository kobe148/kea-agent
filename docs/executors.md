# 让编程代理复核一份 Go 源码

先区分四件事。开发和调试通常用前两种。后两种需要运营者独立配置、核实环境和费用。

| 需求 | 入口 | 数据会到哪里 |
| --- | --- | --- |
| 找循环内的 defer | `kea demo code_review` | Go 语法树，本地静态检查 |
| 固定一个提交的文件 | `kea snapshot` | 私有目录中的只读用途副本 |
| 让外部编程代理给一次分类建议 | `agent_review` | 获准的 Codex 或 Claude Code 进程，可能将源码发给供应商 |
| 隔离运行离线数据排查 | `make sandbox` | 禁网的临时 Linux 容器，仅运行本仓库编译的 Kea |

`agent.Provider` 只能在当前技能允许的动作里选一步。`executor.AgentProvider` 负责一次外部操作的启动、取消和等待。`agent_review` 只接受绑定过的对象，默认关闭。它没有开放终端、任意提示词、代码修改、自动合并或发布能力。

## 一、先做完全离线的验收

仓库根目录需要 Go 1.27.5、Git、Python 3.10+ 及 macOS 或 Linux。首次构建需要 Go 依赖。以下示例使用新建的私有目录。同名目标存在时拒绝覆盖。

```sh
make build
./bin/kea demo code_review
./bin/kea init -dir var-example
./bin/kea snapshot -dir var-example -repo . -commit "$(git rev-parse HEAD)" \
  -path agent/registry.go -name sample.go
python3 -B scripts/executors.py ./bin/kea
```

`snapshot` 返回完整提交、blob 对象 ID、字节数、文件名与 SHA-256。核对 `var-example/artifacts/sample.go`。输入必须是可信本地仓库内已提交的常规 Go 文件，最大 32 KiB，可解析为 Go 源码。读取对象时禁止延迟拉取，不切分支、不读取工作区改动，不执行源文件。该命令不更改账号授权，不启用外部调用。

[进程演练](../scripts/executors.py) 在另一处临时目录中创建两个本地模拟 CLI，校验源码经标准输入送达、无关环境变量被过滤、两个判定顺序执行、超时回收、异常输出拒绝和关闭适配器后历史报告仍可读取。它不验证云端认证、订阅可用性或模型判断质量。

## 二、明确允许外发后再启用

1. 审阅整份快照，确认允许交给目标供应商。固定审核过的可执行文件及其父目录，核实版本、身份、数据保留、出网和费用。CLI 运行在宿主机，须由运营者信任。请勿让互不信任的租户共享主机用户和外部凭据。
2. 在私有目录的 `runtime.local.json` 中合并以下字段。把示意路径和散列换成自己的验证值。保持目录 0700、文件 0600。一个进程最多配置 16 个绑定，同一租户内 `ref` 唯一。启动时载入快照内容，替换文件不会热更新。换版后重新审批散列并重启服务。

```json
{
  "agent_reviews": [
    {
      "tenant": "demo",
      "ref": "review-01",
      "name": "sample.go",
      "sha256": "REPLACE_WITH_SNAPSHOT_SHA256",
      "provider": "codex",
      "binary": "/opt/approved/bin/codex",
      "auth": "codex_home",
      "timeout_ms": 45000
    }
  ]
}
```

3. 仅在 `access.local.json` 对应操作员的 `read` 数组添加 `{"skill":"agent_review","ref":"review-01"}`。保留已有账号和令牌散列。访问许可、快照绑定与外部身份三者缺一不可。
4. 为选定的绑定准备一种身份。`codex_home` 使用该私有目录下的 `identities/demo/review-01/auth.json`，其中两级名称与租户和 ref 对应。由管理员在独立的 CODEX_HOME 中使用官方支持的登录方式准备。只使用专用身份，别指向日常账号目录，别把密钥复制进仓库。是否能用订阅取决于 CLI 登录状态、权限与实际用量限制。
5. 或者用 `auth=api_key`。`provider=codex` 读取服务进程的 `KEA_CODEX_API_KEY`，`provider=claude` 读取 `KEA_CLAUDE_API_KEY`。仅注入所选凭据。相同供应商的 API Key 绑定共享该服务进程中的专用密钥。不要把密钥放进 JSON、参数或 shell 历史。
6. 重启服务，使用已授权账号在控制台「单任务」提交以下对象。启用后会实际启动 CLI，可能产生费用。第一次仅用合成文件，并在供应商一侧验证请求与账单。未准备外部凭据时，到离线验收为止即可。

```json
{"skill":"agent_review","ref":"review-01"}
```

快照工具按顺序在 `/opt/homebrew/bin`、`/usr/local/bin`、`/usr/bin`、`/bin` 查找 Git，不读取工程的 PATH。确保安装路径受控且选中的 Git 支持 `--no-lazy-fetch`。自定义安装位置需先适配。

[调用实现](../internal/executor/cli.go) 用固定参数启动，不执行 shell 拼接。曾对照 Codex CLI 0.179.0 和 Claude Code 2.1.332 的本机帮助。Codex 使用临时会话、只读沙箱和固定输出模式，关闭 shell 等能力。Claude Code 使用非交互模式、空工具列表、禁用会话持久化，传递一次调用 0.15 美元的 CLI 预算参数。升级前请检查 [Codex 非交互运行](https://learn.chatgpt.com/docs/non-interactive-mode) 与 [Claude Code 非交互运行](https://code.claude.com/docs/en/headless)，在隔离环境验证参数实际生效。CLI 标志与 Kea 预算都不能替代供应商侧的消费上限。

## 三、核对执行、异常与恢复

- 每次创建独立 `workspaces/job-<run_id>`，以该目录作为工作目录、HOME 和临时目录。运行前复核专用身份目录、凭据权限、可执行文件的身份、修改时间和大小。拒绝组或其他用户可写的程序和 set-ID 程序。`identities`、租户和绑定目录都需 0700，`auth.json` 需 0600。身份目录被替换后需重新确认并重启。该检查无法代替签名验证或受控部署。
- 源码以 JSON 字符串经标准输入传递。标准错误丢弃，标准输出最多 8 KiB，只接受一个严格 JSON 对象。`clear/none` 记为 `advisory_clear`，仅表示代理没有报告问题。`review` 只允许并发、资源、错误处理、校验或其他固定类别。`unknown/uncertain`、超时或结构错误均转人工。评论中的指令或模型误判仍需人工和自动化测试复核。
- `timeout_ms` 允许 1,000 到 90,000。外部步骤租约最多 95 秒，仍受任务总期限约束。进程组在超时或取消时收到停止信号。只有观察到进程退出并成功回收工作区，才接收成功回执。查看 `process.state` 和 `process.workspace`，不能用任务已取消推断进程已退出。
- 默认全库 2 个、单租户 1 个外部进程名额，可通过 `limits.local.json` 的 `processes` 与 `tenant_processes` 收紧。一次委托默认预留 9 单位。`usage.unpriced_delegations` 单列尝试，无法由它推出 Token 数、费用或供应商是否真正收到请求。
- 已发起的任务在崩溃恢复后不再自动重发。`external_outcome_unknown` 表示结果需要人工核对。`unknown` 仍占外部名额。先隔离有问题的工作者，检查宿主进程组、遗留工作区、供应商记录与费用。确认全部停止后，具备本地文件权限的运营者才能执行下面命令。命令只记录核对结果并释放名额，不杀进程、不删除残留文件、不修改业务判定、不重试。

```sh
./bin/kea confirm-exit -dir var-example -run "$run_id" -verified-stopped
```

## 四、用受限容器复跑离线检查

仅在可信 Docker 主机上手动运行。需要本地 `alpine:3.23` Linux 镜像、已缓存的 Go 依赖与本机 Docker socket。脚本不会拉取镜像，也不给服务进程或容器挂载 Docker socket。

```sh
make sandbox
python3 -B scripts/sandbox.py --example settled
```

[启动脚本](../scripts/sandbox.py) 启动前检查实际镜像 ID、非特权用户、只读根目录和唯一的只读二进制挂载，禁止联网与提权，清空 capabilities。限制 0.5 CPU、128 MiB 内存、48 个进程和 32 MiB 临时盘。完成后核对退出和回收。也可用 `--file` 指定一份经授权的规范化导出，通过标准输入交给容器。输出可能包含业务内容，应当妥善保存。

这项实验只覆盖固定离线工作流。外部 CLI 仍是可信宿主进程，独立目录挡不住主动读取其他文件、另开进程或访问网络的程序。执行任意第三方代码需要额外的隔离边界、文件和网络策略、资源限制、回收证明及独立安全验证。
