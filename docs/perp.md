# 用 Kea 排查永续合约数据

从用户反馈开始。用户在页面看到 296.95 USDC，独立期初和期末权益只支持 296.54。先确认两个数字能否比较，再找第一笔分歧。所有示例都用合成数据。命令在仓库根目录执行，Go 1.27.5 构建，运行时无须模型、钱包、数据库或 API Key。

## 五分钟复现

```sh
make build
./bin/kea perp
./bin/kea perp -example settled
./bin/kea perp -example delayed-view -skill perp_reconcile
./bin/kea perp -example omitted -skill perp_reconcile -json
```

| 输入 | 应看到什么 | 下一项只读核验 |
| --- | --- | --- |
| 默认 `case-42` | `review / missing_entry`，H103 的 U1，净收益相差 0.41。另有一条单独的延迟告警 | 查看资金分录的原始事件、落库位点、幂等键和更正批次 |
| `settled` | `done / views_matched`，读模型、API、客户端都是 r18，均为 296.54 | 在同一窗口复核六个分支。该输入模拟更正结果，原文件保持不变 |
| `omitted` | 两份流水同时漏掉 U1，`state_gap`，现金残差 −0.41 | 查独立状态、资金流范围与导出逻辑。此时还无法把问题归给账本 |
| `gap` | `watermark_gap`，现金流仅连续至 H103，距离目标差两块 | 查空帧、轮转和断点。最大高度无法替代连续进度 |
| `mixed` | `scope_mismatch` | 核对账户、抵押池、估值和解析规则版本 |
| `stale` | `stale_at_capture`，采样已过 4,000 ms，样例预算 3,000 ms | 核时钟、队列和采集时间。该指标不能代表现在的新鲜度 |
| `delayed-view` | `mixed_revisions`，客户端为 r17，读库和 API 为 r18 | 保存同一用户当时的版本号、快照和增量序号 |
| `pending` | `perp_risk` 转 `orders_unresolved`，有 1 笔未决订单 | 找订单负责人核对已有回执，保留预占 |

### 六项检查需要按什么顺序跑

`kea perp` 适合逐项读回执，`kea workflow` 将检查组织成一张有依赖的图。用 `./bin/kea workflow -example gap` 演练水位不足。延迟分支仍完成，依赖水位与对账的四项检查都不领取。用 `./bin/kea workflow -example settled -spec` 生成控制台同款提交体。生产任务要单独授予六个资源，给所有节点绑定同一份导出与时间窗。详见[工作流实战](workflows.md)。

### 手算这笔账

合成场景采用单一 USDC 池，1 手代表 1 个单位。期初空仓且现金 2,000。H101 和 H102 各买一手，各付 1。H103 支付资金费 0.41。H104 卖出一手，实现价差 100，另付 1.05。H105 剩余一手浮盈 200。

```text
期末现金      2,000 + 100 − 3.05 − 0.41 = 2,096.54
期末权益      2,096.54 + 200            = 2,296.54
区间净收益    2,296.54 − 2,000 − 0      =   296.54
漏项试算      100 − 3.05 + 200          =   296.95
源减账本      296.54 − 296.95           =    −0.41
```

两边合计相等仍可能有正负抵消的漏项。Kea 先用独立状态核对现金和手数变化，再对两份有效分录做双向逐条比较。最后按同一发布版本核对读模型、API、客户端的**区间净收益**。`ledger_matched` 表示该输入只覆盖到账本。提供 `views` 才会核到展示端。更正过程由业务负责人控制，Kea 只读取经过授权的前后两份输入。

## 只有节点文件时

自建节点开启 [按块写出](https://github.com/hyperliquid-dex/node#readme) 后，选一份已封存、未压缩的 JSONL 副本。先确认启动参数与流的空块语义。`--batch-by-block` 按块写行，`--stream-with-block-info` 在处理时输出，可能在同一高度出现多条记录。两者的外层字段相同。首末高度从独立归档清单获得，**两端均包含**。

```sh
./bin/kea perp scan -file perp/examples/blocks.jsonl -from 101 -to 105 -strict
./bin/kea perp scan -file - -from 101 -to 105 -json < perp/examples/blocks.jsonl
```

[五帧样例](../perp/examples/blocks.jsonl) 有两帧空、六条事件行。H103 没有成交，另一条资金流恰好在该块记了 U1。扫描器要求每个高度恰好一行，四个顶层字段为 `local_time`、`block_time`、`block_number`、`events`。前两个为非空短字符串，时间同步须另验。事件必须为对象或数组，内容保持不透明。每次最多 100,000 块、1 GiB、单行含换行最多 8 MiB。文件尾缺换行转人工。按完整帧边界分片并独立保留起止清单。

出现 `frame_gap`、`repeated_height`、`height_regressed`、`short_window` 或 `unterminated_frame` 时，核对首个异常行与原始文件。统计量只含异常前的连续前缀。`frames_contiguous` 只说明文件帧通过检查。不得将其自动转换为 `coverage.proof`，也无法据此确认账户流水完整、全市场成交量或协议最终性。

## 有业务导出时

先在本地运行 [合成输入](../perp/examples/missing-funding.json)。命令行只读单份文件或标准输入，不读取服务配置。`-template` 输出与样例相同的 JSON。实际导出应放在受控私有目录中，用代号替换所有身份信息。原始文件、报告、路径、日志和密钥不要提交到仓库。

```sh
./bin/kea perp -file perp/examples/missing-funding.json -skill perp_reconcile
./bin/kea perp -template | ./bin/kea perp -file - -skill perp_latency -codes
./bin/kea perp -file perp/examples/missing-funding.json -json
```

- 不传 `-skill` 时运行全部六项，共享阻塞原因在终端只显示一次。`-json` 包含逐步证据和输入文件摘要，按敏感数据管理。摘要用于区分输入版本，不能证明来源真实性。
- `-codes` 仅输出固定的来源类型、技能名、状态和原因码。与 `-json` 互斥。它仍可能泄露异常类别。仅在制度允许的环境中把此结果交给模型。诊断码无法还原金额或用户身份。
- `-strict` 让选中检查的任何 `review` 在输出报告后返回非零。格式错误同样退出失败，须先确认是否有完整报告。默认退出成功只代表命令执行完成。
- `example` 表示内置样本，`export` 表示显式输入。文件也可以来自模拟环境。`network` 来自输入声明。任何一种模式都不证明实时联网。

| 业务问题 | 技能 | 成功时能说什么 |
| --- | --- | --- |
| 这份数据能否继续核算 | `perp_quality` | 范围、声明的连续进度和采集时效通过检查 |
| 0.41 差在哪里 | `perp_reconcile` | 独立快照和逐笔账本一致，提供三端收益时进一步核对 |
| 什么时候反手 | `perp_position` | 展示期初、期末手数、绝对峰值和单笔跨零次数，具体时刻需查原始分录 |
| 区间收益从哪里来 | `perp_trader` | 已实现价差、费用、资金费、浮盈变化，剔除外部净流入。没有排名或交易建议 |
| 有没有未决风险 | `perp_risk` | 只核期末手数阈值与未决订单数。不会判断保证金、强平价或交易许可 |
| 哪一段慢 | `perp_latency` | 只诊断一条已校时事件，独立于账本核对。最长段提示下一步排查方向 |

## 最小输入合同

`kea.perp/v1` 接收单个规范化 JSON 对象。上限 512 KiB，两份流水各至多 1,024 条。拒绝未知字段、重复键、`null`、多份拼接文档和跨账户输入。标识符为 1–64 位，首字符为 ASCII 字母或数字，其余可用字母、数字和 `._:-`。所有证据须来自同一授权案例。完整字段以 [结构定义](../perp/format.go) 和 [测试](../perp/diagnosis_test.go) 为准。

| 字段 | 导出方负责什么 |
| --- | --- |
| `scope` | `tenant`、`ref` 固定租户与调查对象。`account_alias` 固定实际交易账户代号。`pool` 固定真实抵押池。`network` 取 `simulation`、`hyperliquid-mainnet` 或 `hyperliquid-testnet`。单一 `market`，`mode=standard`，`asset=USDC` |
| 时间与版本 | 事件区间 `(from_height, height]`。锚点大于零，结束高度小于 2⁵³。`window` 为对应切点的规范 UTC RFC3339 时间，末尾 Z，小数秒省去末尾零。`mark_version` 标识该对期初期末估值，`rules_version` 固定市场、手数和舍入规则 |
| `coverage` | `head` 与 `fills_through`、`cash_through`、`projection_through` 必须来自同一次观测。三路进度均自锚点连续，不能超过节点头。`proof=continuous` 为上游证明后的声明，`conflict` 阻断。`captured_at` 减 `window` 对照 `max_age_ms`，预算为 1 至 86,400,000 毫秒 |
| `source`、`book` | 节点侧有效分录与内部有效分录。各自从原数据获得 `scope`，记录独立的 `origin`。`rows: []` 明确表示核过且无事件。缺少整份输入会阻断相关分支 |
| `state` | 另一个有独立生成路径的 `origin`，自己的 `scope` 和 `open/close`。端点均给不含浮盈的 `cash`、带符号的 `unrealized`、`debt` 与整数 `lots`。两端债务必须明确为零，空仓不得有浮盈 |
| `views` | 可选。独立的 `scope` 和 `storage / api / client` 各自的 `revision`、`profit`。只比较同币种同窗口的精确净收益，先统一舍入方式。保留客户端实际看到的版本 |
| `timing` | 该案例内同一条 `trace`，`aligned=true`，从零开始的六个单调偏移 `offsets_ms`，依次为节点观测、采集、计算、落库、发布、客户端可见。`target_ms` 为单样本预算。缺失时间或校时证明时不猜测 |
| `risk` | 对应切点的 `pending_orders` 和 `max_abs_lots`。必须显式给出未决数，缺失不等于零。观察上限取正数，单位同仓位 |

每条分录有跨表稳定的 `id`、区间内的 `height`、正整数块内位置 `index` 和经济类型 `kind`。分录键与块内位置在一侧各自唯一。迟到重放后仍使用原位置。先在上游合并更正链、消除传输重复，再导出有效分录。相同总额不能替代逐条核对。

| `kind` | `amount` 与 `lots` |
| --- | --- |
| `fill` | 已实现价差，不含手续费。`lots` 是带符号、非零的整数手数变化。买入为正，卖出为负 |
| `fee` | 扣费为负，返佣为正。成交和手续费使用不同分录键，避免在已扣费的金额上再次扣费 |
| `funding` | 该账户实际收取为正、支付为负。市场费率或汇总事件不能替代账户实收实付 |
| `transfer` | 相对本核算边界，转入为正，转出为负。池内划转不得重复计入 |

金额使用带符号的十进制字符串，每项绝对值不超过 10 亿 USDC，最多 6 位小数。禁止浮点、科学计数法、负零、无依据截断。端点和单笔手数绝对值上限为 10¹²。非成交行省略 `lots` 或填 0。遇到不同精度、组合保证金、跨市场共享抵押、借贷、特殊清算或不明资金腿，保留原始记录，先扩展数据合同和测试。不得拆出一份表面可对平的虚构单市场余额。

## 交给本地服务持续排查

临时测试目录与现有实例隔离。以下只安装公开合成样例。演示用户仅有内置场景逐项授权，`demo` 不能绑定真实网络。私有服务的 `artifacts` 目录限属主访问，使用普通文件、单层文件名，不跟随符号链接。每次配置至多 32 份。`perp` 缺省时提供内置案例，显式 `[]` 清空，配置后不会混入演示案例。

```sh
work="$(mktemp -d)"
state="$work/kea"
./bin/kea init -dir "$state"
mkdir -m 700 "$state/artifacts"
install -m 600 perp/examples/missing-funding.json "$state/artifacts/sample.json"
printf '%s\n' '{"perp":[{"tenant":"demo","ref":"case-42","name":"sample.json"}]}' > "$state/runtime.local.json"
chmod 600 "$state/runtime.local.json"
./bin/kea serve -dir "$state" -addr 127.0.0.1:8090 -workers 2
```

按 [服务教程](walkthrough.md) 在另一个终端使用该私有目录中的 owner.token 完成鉴权。提交 `POST /v1/runs`，每个新调查给独立的 `Idempotency-Key`，重试沿用原键。路径只出现在受控配置中。请求体如下。

```json
{"skill":"perp_reconcile","ref":"case-42","window":"2026-06-01T12:00:00Z"}
```

真实试点先建独立租户、身份与目录。在 `access.local.json` 对每个 `skill + ref` 明确授权。权限会覆盖该对象下所有已绑定的窗口，需隔离的账户或时间段使用不同 `ref`。服务启动时绑定 `tenant + ref + window`，每步回执还绑定文件字节摘要。替换导出后重启所有读取该目录的进程。仍在运行的旧进程持有旧快照。新进程遇到版本已变的未完任务会停在 `source_changed`。旧任务可按原授权回放，新版另起任务。SQLite、备份、导出与输出均按内部财务数据保护。

## 接入工作流

在本仓库使用 [Codex 技能](../.agents/skills/kea-perp-check/SKILL.md)，可输入「请用 $kea-perp-check 演示资金费漏记，再说明如果两边同时漏记该怎么验证」。需要排查真实数据时，先在受控环境运行 `-codes` 并遵守内部数据政策。该选项只约束 Kea 的输出，无法限制调用方记录命令行或另行读取文件。

接入前请数据、业务和风控一起确认一个账户、一个资金池、一段区间、独立状态的来源、价格规则及允许展示的误差。先用脱敏历史事件影子运行。每个误判做成可复验的标签。进入 [评测集](../internal/eval/cases.json) 的公开样例只用合成值。执行 `python3 -B scripts/perp.py ./bin/kea` 可复现真实进程重启、权限、换版、回放与零模型调用验证。
