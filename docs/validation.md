# 如何复现验收

2026-12-22 UTC，macOS arm64，Go 1.27.5。以下是本地单实例验收记录。测试用例、业务对象和评测标签均为人为构造。外部依赖的验证分成回环服务、真实的本地软件和企业系统三层，最后一层尚未接入。

## 每次改动先跑的命令

在仓库根目录执行。需要支持竞态检测的 Go 工具链、Make、Python 3.10+ 及 POSIX 环境。第一次构建下载依赖。

```sh
make verify
go test -race -count=3 -shuffle=on -timeout 150s ./...
go test -count=1 -coverpkg=./... -coverprofile=coverage.out ./...
go tool cover -func=coverage.out | tail -1
```

[代码基线 5e2afcf](https://github.com/kobe148/kea-agent/tree/5e2afcf3142acb63ffa42f4aad6f43b02724440b) 上，格式、模块校验、vet、构建及上述测试均通过。Go 测试通过 77 个顶层用例（含可执行示例），另有 67 个子用例。常规测试跳过的 `TestDisposableCluster` 单独通过。按 `-coverpkg=./...` 统计的全仓 Go 语句覆盖率为 79.0%，不含独立进程演练。另跑了 `go mod tidy -diff`、Staticcheck 和 govulncheck 的源码模式，未报告问题。检查结果只适用于当次版本和数据库。

| 验收项 | 验证方式 | 本次结果 |
| --- | --- | --- |
| 标注回归 | 两次运行同一组 [30 条标签](../internal/eval/cases.json)，先选第一个允许的动作，再选最后一个 | 两种顺序分别通过 30/30。核对状态、原因、路径、指定回执字段和离线回放 |
| 八个 HTTP 场景 | [scenarios.py](../scripts/scenarios.py) 启动编译后的程序。现场生成 Go 测试报告、读取真实 Go 源文件做 AST 检查，其他场景使用样例数据 | 6 个完成、2 个按预期转人工。审批重复提交得到同一工单，审批者的个人任务指标为空 |
| 步骤间崩溃 | [restart.py](../scripts/restart.py) 提交、补问、只执行一步、强制停止进程、重开同一数据库 | 共读取 3 次、23 条连续事件。SSE 断点、幂等重交、SIGHUP 撤权通过 |
| 调用中崩溃 | [inflight.py](../scripts/inflight.py) 等待模拟模型收到请求再强制停止 Kea。以 3 个执行者重启 | 本次约 10.21 秒后恢复，4 次领取、3 个提交步骤、预留 20 单位。保留 1 笔未知模型开销 |
| 并发审批 | [approval_test.go](../internal/control/approval_test.go) 同一审批 16 路并发重试，再模拟落单失败 | 最多 1 张工单。落单失败时审批回滚 |
| 受限计算 | [compare_test.go](../sandbox/compare_test.go) 提交损坏模块、越界内存、宿主导入和无限循环 | 错误模块被拒。25 毫秒期限中断无限循环，下一次比较可正常执行 |

## 用真实协议与本机模型复测

```sh
go test -count=1 -v -run TestMCPStreamableHTTP ./gateway
go test -count=1 -v -run TestEcho ./adapters
make redis
```

- MCP 走官方 Go SDK 和回环测试服务。覆盖 JSON、SSE、错误租户、错误单位、写能力声明、缺少指定工具和工具报错。未连接企业 MCP 服务。
- WebSocket 走真实握手和五次应用回显。对第三帧注入 120 毫秒延迟，本次采到 121.936 毫秒，并按预期转人工。乱序、二进制帧、超长内容、重定向和超时有单独用例。
- [Redis 演练](../scripts/redis-cluster.sh) 要求 Docker 和本地已有 `redis:7-alpine`。临时容器无外网、主机端口或用户卷，限制 0.5 CPU / 128 MiB。建群前读到 1 个节点、已分配槽为 0、状态 fail。三主建群后读到 3 个节点、16,384 个正常槽、状态 ok。该演练不覆盖副本故障转移。

### 模型真正参与了哪一步

使用 [llama.cpp b13504](https://github.com/ggml-org/llama.cpp/releases/tag/b13504) 和 [Qwen2.5-0.5B-Instruct Q5_K_M](https://huggingface.co/Qwen/Qwen2.5-0.5B-Instruct-GGUF/blob/9217f5db79a29953eb74d5343926648285ec7e67/qwen2.5-0.5b-instruct-q5_k_m.gguf)。GGUF 的 SHA-256 为 `041474553fcabfc2a2d67903f9d2c2e50bd92528e670da4f33b5d0ce6e59fd55`。仓库不含权重。将下列环境变量分别指向本机已验证的 llama-server 可执行文件和模型文件。

```sh
make build
python3 -B scripts/local-model.py ./bin/kea "$LLAMA_SERVER" "$MODEL_GGUF"
```

脚本使用回环地址、两线程 CPU、单通道、固定种子和零温度，结束后关闭进程。与规则路径共用同一组 30 条标签。两次复测都通过 30/30，各有 15 次模型请求，输入 1,038 tokens、输出 108 tokens、规则降级 0 次。未调用付费 API。

模型只在候选工具多于一个时参与选择。其余步骤由策略直接决定。验收只能证明这些路径和回执符合标签。固定顺序也拿到相同分数，目前没有证据表明小模型提高了业务准确率。决定是否引入模型前，应该在真实分布的盲测集上比较成功率、人工接手率、工具读取次数、时延和成本。

## 请求突发与队列取舍

[负载脚本](../scripts/load.py) 针对同一合成租户，24 个 HTTP 客户端共提交 1,000 笔不同幂等键的对账任务。每组新建数据库。全局与租户并发上限同时设为 6，工作者为 6，未完成任务上限按表调整。每笔正常任务执行 3 次本地取证。该实验不调用模型，不衡量千路同时推理。

```sh
make load
```

| 未完成上限 | 受理 | 429 | 逐笔核验完成 | HTTP 提交 P95 | 受理至完成 P95 | 所有结果核验结束 |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 128 | 128 | 872 | 128 | 4.27 ms | 357 ms | 0.41 s |
| 1,024 | 1,000 | 0 | 1,000 | 12.18 ms | 3,767 ms | 4.13 s |

提交耗时含拒绝响应。任务耗时按服务内 `updated_ms - created_ms` 计算，包含排队，只统计受理任务。每个 429 都检查了 `Retry-After: 1`，每笔已受理任务都核对 ID、最终状态、结论、尝试次数和预留量。若执行者在提交期间已完成部分请求，实际受理数可能高于队列上限。

| 上限 | 启动 RSS | 运行采样最大 RSS | 核验后 2 秒 RSS | SQLite 及附属文件 |
| ---: | ---: | ---: | ---: | ---: |
| 128 | 21,056 KiB | 30,608 KiB | 31,408 KiB | 4,914,896 B |
| 1,024 | 21,152 KiB | 34,864 KiB | 34,880 KiB | 9,424,640 B |

每 250 毫秒通过 `ps` 采样一次服务进程，不含负载生成器。短采样会漏掉瞬时峰值，回落采样也可能高于运行期最大采样。本次 2 秒内未回到起始 RSS。短测无法判定泄漏或给出生产内存上限。扩大队列可以承接更多请求，也会增加尾延迟。默认每租户仍为 128。生产选值需要结合 SLA、重试策略、真实模型限额、长任务时长和长时间多波次回落数据。

## 对抗性复核保留了哪些反例

每轮都对照错误实现能否产生错误结论或多余副作用。修复后将复现条件留在仓库中，便于以后替换模型和数据源时复跑。

| 轮次 | 尝试破坏的条件 | 验收标准和回归入口 |
| --- | --- | --- |
| 1 · 模型与工具 | 模型修改候选、输出多条指令、重复读取、账本回错对象或单位、跨线程记住旧金额 | 越权或异常结构不能启用降级。必要字段缺失时补问或转人工。[循环](../agent/engine_test.go) · [模型](../gateway/chat_test.go) · [上下文](../internal/control/memory_test.go) |
| 2 · 调度与审批 | 租约过期的执行者抢先返回、调用中撤权、同一窗口数据被更正、重复批准 | 失效执行者不能写入进度或结果。更正后的旧证据不能继续拼接或批准。[任务](../internal/control/runs_test.go) · [审批](../internal/control/approval_test.go) |
| 3 · 证据与入口 | 把接口和底账同时从 200 换成 250，保留原结论，或替换已批准的工单号。用慢 SSE 占满订阅位 | 具体回执与效果必须对应原轨迹。慢客户端不能耗尽取消入口。[回放](../internal/control/replay_test.go) · [HTTP](../internal/httpapi/server_test.go) |
| 4 · 自定义接入与部分还原 | 实际调用 B 却返回另一合法候选 A 的回执，主路由改写备用路由历史，异常账单、缺事件的历史被用于补问或记忆，适配器 panic | 调用与回执一一绑定，路由间深拷贝历史。损坏记录停止复用。同步规划或读取异常转人工，下一任务可运行，异常原文不进轨迹。[引擎](../agent/engine_test.go) · [路由](../gateway/router_test.go) · [持久层](../internal/control/replay_test.go) |

这些反例不替代独立安全审计。能重写整个数据库和所有校验值的人仍可篡改记录。Go 适配器属于可信代码，异常处理无法提供进程隔离。后续试点以 [准入条件](roadmap.md) 和 [运行手册](operations.md) 为准。
