# 将一个数据源替换成自己的实现

先完成 [对账教程](walkthrough.md)。所有示例都以仓库根目录为起点。只用自己获准访问的测试数据。模型、MCP、Redis 和 WebSocket 地址由运营者预先绑定。客户端只给出技能名与逻辑对象标识，无法输入目标 URL、命令或主机路径。

永续合约按块检查和六项只读技能见 [导出合同与接入示例](perp.md)。这六项检查强制走确定性路径，回归集包含 16 个对应标签。

## 先分清模型来源和数据来源

| `task.data_mode` | 含义 | 本地复现 |
| --- | --- | --- |
| `example` | 代码内置观测，适合学习与自动回归 | 仅执行 `kea init` |
| `export` | 启动时装入的文档、指标、故障或文件快照 | 安装下面的样例配置 |
| `live` | 一次任务实际尝试连接配置的上游 | 指定 MCP、Redis 或专用回显端点 |
| `browser` | 由授权的单个 Chrome 文档提交的客户端观测 | [本地演练页与真实站点](browser.md) |
| `external` | 已审核文件交给受信 CLI 复核的分类回执 | [先用离线替身核验](executors.md) |

即使走真实模型，内置数据仍为 `example`。`live` 也可能连的是测试服务器，需核对回执和运行环境。`runtime.local.json`、`limits.local.json` 和可选的 [`triggers.local.json`](triggers.md) 由服务在启动时读取，修改后重启服务。仅权限文件支持 SIGHUP。单独运行 `kea step` 也必须使用同一目录、版本与配置。

```sh
go build -o bin/kea ./cmd/kea
./bin/kea init -dir var-example
install -m 600 examples/runtime.json var-example/runtime.local.json
install -m 600 examples/limits.json var-example/limits.local.json
./bin/kea serve -dir var-example -addr 127.0.0.1:8091
```

[样例配置](../examples/runtime.json) 可以直接用。每个顶层配置块替换对应技能的整组样例。未填写的技能仍保留示例，接入测试租户前移除不需要的授权。文件必须在私有目录内、仅属主可读写，最多 1 MiB。未知字段、重复字段、`null`、非法地址或指明但未设置的密钥环境变量会阻止启动。不同配置块放在同一 JSON 对象内。这里的端点密钥从当前进程环境读取。可选外部 CLI 的专用身份和快照授权另见[操作说明](executors.md)。

## 1. 模型网关

先用 `./bin/kea skills -query 对账`、`./bin/kea skills -show reconcile` 定位策略和工具。查看[输入与用量实验](skills.md)，区分本地注册、业务上下文、HTTP 请求体与实际推理 Token。

默认按最安全的固定顺序执行。只有两个以上合法动作时，模型才在当前角色的候选里选择一个。下例给本地的 Chat Completions 兼容服务使用。

```json
{
  "models": [
    {
      "url": "http://127.0.0.1:8081/v1/chat/completions",
      "model": "kea-local",
      "parallel": 1,
      "per_second": 5,
      "timeout_ms": 2000,
      "price": {"input_nano_usd": 0, "output_nano_usd": 0}
    }
  ],
  "rule_fallback": false
}
```

- 上游需要理解 `response_format.json_schema` 和 `max_completion_tokens`。示例的有效助手内容为 `{"tool":"api"}`。必须恰好一条完整候选、`finish_reason=stop`，不得混入拒答、额外动作参数或函数调用。响应正文上限 32 KiB。见 [请求和解析](../gateway/chat.go)。
- 配置 1–2 个上游，按数组顺序路由。每路独立并发和速率桶。第二路在第一路临时不可用、过载、429 或 5xx 时才可接管，切换前等待 50 毫秒。鉴权失败、结构错误、非法候选和父请求取消不切换。`rule_fallback=true` 才允许临时故障耗尽后走确定性只读路径。两路共享默认 5 秒步骤期限，每路 `timeout_ms` 为 1–4000。
- 远程地址必须是 HTTPS。鉴权时添加 `"token_env":"KEA_MODEL_TOKEN"`。禁用自动重定向与环境代理。切换供应商前，应分别确认其数据驻留与费用规则。ChatGPT 订阅和外部模型 API 的凭据在此独立配置，Kea 不读取桌面客户端凭据。
- 业务提示只包括技能、角色、合法工具、受控提示和压缩历史。一次调用的输出上限请求为 256 tokens。`price` 使用每 token 的纳美元整数。例如每百万输入 tokens 1 美元时填 1000。缺少价格或有效用量时记为未知。实付以供应商账单及其计费口径为准。

### 用本机已有模型运行 46 道题

```sh
./bin/kea eval -local-planner 127.0.0.1:8081 -model kea-local
```

该命令只允许回环 IP。它新建空目录，忽略业务运行目录和外部配置，用合成数据验证模型路由。也可以提供已校验的 llama.cpp 二进制与 GGUF 文件，由脚本临时启动两线程 CPU 模型、测试并回收进程。

```sh
python3 -B scripts/local-model.py ./bin/kea "$LLAMA_SERVER" "$MODEL_GGUF"
```

## 2. 工具网关与 MCP

[官方 Go SDK](https://github.com/modelcontextprotocol/go-sdk) 用于 Streamable HTTP。先在自己有权限的只读测试服务上实现 `read_daily_amount`。服务端必须独立鉴权并限制可读租户与资源。仅依赖 `readOnlyHint` 无法保证远端行为。

```json
{
  "amounts_mcp": {
    "url": "http://127.0.0.1:8092/mcp",
    "token_env": "KEA_MCP_TOKEN"
  }
}
```

输入为四个必填字符串。`tenant` 来自令牌绑定的主体，`ref` 和 `window` 经本地授权与输入校验，`tool` 只能是 `page`、`api` 或 `ledger`。远端返回 `structuredContent`，应保留**原始来源**的租户、对象与日期。下面分别是一条请求参数与对应结构化内容。

```json
{"tenant":"demo","ref":"order-42","window":"2026-06-01","tool":"api"}
```

```json
{
  "tenant":"demo", "ref":"order-42", "window":"2026-06-01", "tool":"api",
  "source":"api/daily-v1", "values":{"amount":"200","unit":"usd_cent"}
}
```

金额为非负 int64 的规范十进制字符串。数据不存在时返回错误，不能用零补齐。每次读取独立建立会话，不声明 roots、采样或交互能力。禁用自动重连，限制单次 HTTP 响应 128 KiB、结构化结果 16 KiB。目录分页、能力漂移、同名重复、未声明只读和来源错配均会中止。远端描述无法注册新动作。`go test -run TestMCPStreamableHTTP -v ./gateway` 会实际启动两种回环 MCP 服务。

## 3. Redis 和 WebSocket

下例会覆盖对应技能的内置数据。先确认目标属于专用测试环境，再按需使用其中的配置块。

```json
{
  "redis": {
    "tenant":"demo", "ref":"cache", "address":"127.0.0.1:7000",
    "tls":false, "username":"kea-observer", "password_env":"KEA_REDIS_PASSWORD"
  },
  "websocket": {
    "tenant":"demo", "ref":"echo", "url":"ws://127.0.0.1:8093/echo",
    "token_env":"KEA_ECHO_TOKEN"
  }
}
```

- Redis 只绑定一个节点。业务命令限 `CLUSTER INFO` 和 `INFO replication`，连接涉及协议协商与账号认证。远端要求 TLS，采用受限账号与网络策略。仅凭一个节点的槽位状态不能判断完整拓扑、写入一致性或故障转移能力。
- WebSocket 只允许专用的**文本回显**服务。远端要求 WSS。每次连接串行发送 5 个带随机标识的短文本，单帧读取上限 128 字节，4 秒总期限。检查回包顺序与内容，报告中位数和最大值，最大值超过示例阈值 100 毫秒时转人工。严禁指向生产指令通道。业务推送的端到端延迟还要记录源事件、入队、扇出和客户端接收时间。
- 两个适配器都只允许配置的一个租户和对象。新增节点需要扩展运营者维护的资源表，禁止让模型动态拼接地址。只想看验证效果可以用 `make redis` 和 `go test -v -run TestEcho ./adapters`。

## 4. 源码、测试报告、快照和知识库

以下命令准备真实的只读 Go 文件和测试事件。先运行 `kea init -dir var`，在服务停止时操作。

```sh
mkdir -m 700 var/artifacts
install -m 600 agent/registry.go var/artifacts/review.go
(umask 077 && go test -count=1 -json ./agent > var/artifacts/tests.ndjson)
chmod 600 var/artifacts/tests.ndjson
```

将下列键写入私有配置文件，按需与其他键合并。`scripts/scenarios.py` 会在新的临时目录中完整演示这一过程。

```json
{
  "code":[{"tenant":"demo","ref":"batch","name":"review.go"}],
  "reports":[{
    "tenant":"demo","ref":"build-ok","name":"tests.ndjson",
    "packages":["github.com/kobe148/kea-agent/agent"]
  }]
}
```

代码和报告每类最多 32 个文件，单文件上限 512 KiB。只接受单层文件名。用 `os.OpenInRoot` 约束路径，启动时复制快照并记录散列。Go AST 规则检查循环内的 `defer`，遇到函数边界停止。CI 规则检查必测包、测试开始与结束事件，保守处理跳过、缺失、失败及不支持的事件。测试报告无法证明产物来源、提交版本或部署结果。接入 CI 时应绑定流水线编号、提交哈希、报告完整性与构建制品。

指标、故障和知识库格式见 [runtime.json](../examples/runtime.json)。指标以 UTC 日期和美分为单位。故障窗口为 UTC 对齐的 5 分钟，`symptom` 可取 `timeout`、`reset`、`none`，`change` 可取 `deployment`、`none`、`unknown`。知识库以集合为授权单位，文档 `id` 与 `edition` 以小写字母开头，正文上限 3072 字节。更换底层数据要保留可追溯版本。先维护文档 ACL 与删除策略，再评估是否需要独立向量库或重排器。
