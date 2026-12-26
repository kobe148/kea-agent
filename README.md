<p align="center"><img src="docs/assets/kea.png" width="144" alt="Kea 衔着一个橙色方块"></p>

# Kea · Go Agent Runtime

**模型选择下一步，程序核对每条证据。**

Kea 是一个模块化的 Go Agent 服务。你可以嵌入执行循环，也可以启动 HTTP 服务，跨进程重启继续任务、查看每次工具调用的证据、把高风险动作交给人确认。名字来自新西兰的高山鹦鹉 Kea。

[English](README.en.md) · [从零运行](docs/walkthrough.md) · [架构](docs/architecture.md) · [建设路线](docs/roadmap.md) · [验收报告](docs/validation.md) · [贡献指南](CONTRIBUTING.md)

## 启动控制台

[Go 1.27.5](https://go.dev/dl/) 将运行时、界面和本地示例编译到一个可执行文件中。第一次构建下载依赖。下列示例无需模型密钥、数据库服务或 Docker。

```sh
git clone https://github.com/kobe148/kea-agent.git
cd kea-agent
go build -trimpath -o bin/kea ./cmd/kea
```

**macOS** 可以直接双击 [Kea.command](Kea.command)，首次启动自动创建私有的 `var-ui` 目录。启动器只显示控制台地址，浏览器保持原状。也可在终端用下列命令启动，已有目录时跳过第一行。

```sh
./bin/kea init -dir var-ui -workflow-examples
./bin/kea serve -dir var-ui -workers 2
```

打开 [本机控制台](http://127.0.0.1:8090/)，选择 `var-ui/owner.token`。提交「水位缺口排查」，点开数据质量节点查看缺失的区块，再点账本核对节点确认它为什么没有执行。等终态后下载报告。

![Kea 控制台中的依赖关系、证据与运行轨迹](docs/assets/console.png)

| 想做的事 | 实战入口 |
| --- | --- |
| 追一条跨多个检查的差异，暂停、重启并回放 | [工作流、依赖和审批](docs/workflows.md) |
| 用登录中的 Chrome 排查页面性能和布局 | [独立窗口、绿色「Kea 排查」标签组与逐页授权](docs/browser.md) |
| 搜索技能和核对实际 Token 开销 | [本地索引与 1,000 个技能的对照实验](docs/skills.md) |
| 从 Git 提取只读快照，或交给指定编程代理复核 | [工作目录、外部 CLI 与离线容器](docs/executors.md) |
| 让现有 CI 或调度器投递已审核的任务 | [单模板凭据、时间窗口和重复投递](docs/triggers.md) |
| 评估 Bot 和后台任务，控制模型费用 | [六组实测、低成本巡检与待实现能力](docs/bots.md) |
| 核对权限、来源、敏感文件和执行边界 | [安全说明](SECURITY.md) · [扫描与回归记录](docs/security.md) |
| 用规格验收 PC 推送和必测 Go 包 | [离线检查与反例](docs/checks.md) · 无需浏览器或模型 |
| 在命令行、日常控制台和桌面应用之间选择 | [桌面使用指南与选型](docs/desktop.md) |

## 在命令行查一笔差额

不启动服务也能在仓库根目录运行。`workflow` 使用临时队列，退出后自动清理。

```sh
./bin/kea demo
./bin/kea workflow -example gap
./bin/kea skills -query "页面 DOM" -limit 3
```

第一条命令演示订单对账。页面显示 **400 美分**。Kea 读取同一天的 API 汇总和页面采样，发现不一致后才查底账。API 和底账都返回 **200 美分**。终端逐行输出规划、工具调用和核验事件，最后一行是决策。

```json
{"status":"done","reason":"page_api_gap","answer":"页面与接口不一致，接口与底账一致。仍需核对页面缓存和聚合过程。"}
```

页面金额恰好是接口的两倍。现有证据只能把调查范围缩小到页面和接口之间，无法确定是否发生了重复消费。另一个 [用例](skills/reconcile_test.go) 把用户描述设为 399，优先核对页面，第一步就能发现冲突并转人工。

## 换个场景

```sh
./bin/kea demo -list
./bin/kea demo incident
./bin/kea demo knowledge
```

`demo -list` 输出以下 14 个本地示例的完整业务输入。另有 `browser` 和 `agent_review` 两项能力，需要单独授权。将下表的技能名传给 `./bin/kea demo` 即可逐个执行。所有演示均不读取工作目录内的业务配置。

| 技能 | 本地案例 | 怎样验证结果 |
| --- | --- | --- |
| [reconcile](skills/reconcile.go) | 对账，`order-42` | 区分用户描述、页面、API、底账，出现冲突时停止归因 |
| [analytics](skills/analytics.go) | 数据分析，`payments` | 只比较已结算的相邻 UTC 日期，Wasm 计算方向，Go 复核 |
| [incident](skills/incident.go) | 故障诊断，`checkout` | 两个角色交接信号和变更线索，停在 `approval`，等待独立审批人 |
| [redis](skills/redis.go) | 集群诊断，`cache-gap` | 发现正常槽数不足，要求交叉核对其他节点 |
| [websocket](skills/websocket.go) | 延迟分析，`slow-echo` | 从五次回显区分中位和长尾，保留测量范围 |
| [knowledge](skills/knowledge.go) | 内部知识库，`runbooks` | 用稀疏向量匹配中文或英文段落，给出版本出处，无匹配则转人工 |
| [code_review](skills/artifact.go) | 代码审查，`batch` | 解析只读 Go 文件，在第 4 行定位循环内的 `defer`，全程不执行源码 |
| [delivery](skills/delivery.go) | 研发效能，`build-partial` | 检查 Go 测试事件，指出缺失的必测包，避免将残缺报告当成通过 |
| [perp_quality](docs/perp.md) | 资金流落后两块 | 核对账户范围、连续进度、采样时效 |
| [perp_reconcile](docs/perp.md) | 资金费漏记 0.41 USDC | 先核独立状态，再逐笔比账和核对展示版本 |
| [perp_position](docs/perp.md) | 两次买入，一次卖出 | 按块内顺序回放净手数、峰值与反手 |
| [perp_trader](docs/perp.md) | 区间收益 296.54 USDC | 剔除外部净流入，拆分价差、费用、资金费和浮盈变化 |
| [perp_risk](docs/perp.md) | 还有一笔未决订单 | 只核对订单计数和仓位观察阈值，转人工复核 |
| [perp_latency](docs/perp.md) | 端到端 2,000 ms | 用一条已校时事件定位发布段 1,460 ms |

## 只读排查永续合约数据

```sh
./bin/kea perp
./bin/kea perp -example settled
./bin/kea perp scan -file perp/examples/blocks.jsonl -from 101 -to 105
```

[实战指南](docs/perp.md) 从缺失的资金费讲到自建节点文件、私有导出和历史回放。六项检查由 Go 代码完成，不调用模型。接入 [Codex 技能](.agents/skills/kea-perp-check/SKILL.md) 时，可用 `-codes` 仅输出诊断码和状态。仓库中的输入均为合成案例。

## 用 HTTP 调试单任务

以下是另一条独立教程。先停止 8090 端口上的演练服务，或选择其他端口并同步修改请求地址。

```sh
./bin/kea init -dir var
./bin/kea serve -dir var -addr 127.0.0.1:8090 -workers 2
```

`init` 只运行一次。换一个终端按 [主线教程](docs/walkthrough.md) 提交请求、补齐日期和金额、订阅 SSE、续接历史。演练审批时按 [运行手册](docs/operations.md) 用另一个身份签批。`var` 含本地凭据和 SQLite 数据，保持私有。

| 要了解的问题 | 从哪里开始 |
| --- | --- |
| 自己手写循环，失败后从哪一步继续 | [可执行 Go 示例](agent/example_test.go) · [Advance / Run](agent/engine.go) · [注册与证据校验](agent/registry.go) |
| 模型怎么选工具，怎么防止历史撑爆窗口 | [提示压缩](agent/context.go) · [多轮快照](internal/control/memory.go) · [模型路由](gateway/router.go) |
| 如何调用自己的只读服务、MCP、Redis 或回显端点 | [接入与配置](docs/gateways.md) · [配置示例](examples/runtime.json) · [权限清单](skills/policies) |
| 多个租户如何排队，进程重启如何阻止迟到的写入 | [架构与时序图](docs/architecture.md) · [调度与预算](internal/control/schedule.go) · [租约与提交](internal/control/worker.go) |
| 轨迹能否重算，如何验证模型有没有帮助 | [离线回放](internal/control/replay.go) · [独立标签](internal/eval/cases.json) · [复现实验](docs/validation.md) |

## 验收与适用范围

```sh
make verify
```

需要 Make、Python 3.10+ 和支持竞态检测的工具链。该命令覆盖格式、模块、vet、竞态、两种规划顺序各 46 条回归，以及九个独立进程测试脚本。Chrome 扩展、真实 Redis 建群、受限容器、本地模型和突发负载单独验证，见 [验收报告](docs/validation.md)。

**当前适合单机开发和受控试点。** 默认使用规则选路。配置模型后，只有多种合法动作可选时才向模型提问。审批只生成本地排查工单。内置 Wasm 只运行固定函数。可选容器只运行离线工作流。外部 CLI 属于可信宿主进程，显式启用后可能产生费用。企业身份、真实数据口径、多机高可用、任意代码隔离及线上容量仍需按 [试点清单](docs/roadmap.md) 验证。

## 许可证与图标

Kea 独立开发，代码采用 [Apache-2.0](LICENSE) 许可证。[图标和生成提示词](docs/assets/README.md)。
