# 从一笔差异到一张可恢复的工作流

某个账户收益突然偏低。能否直接计算收益差额？先确认各数据流覆盖了同一时刻，再核对分录。账本有缺口时，仓位、收益和风险检测都应停下来。链路延迟可以独立测量。以下三个案例只用合成数据，不依赖外部账号。

```mermaid
flowchart LR
  S[同一份导出] --> Q[quality 水位]
  S --> L[latency 延迟]
  Q --> R[reconcile 对账]
  R --> P[position 仓位]
  R --> T[trader 收益]
  R --> K[risk 风险]
```

## 第一轮，先在终端读懂结果

```sh
make build
./bin/kea workflow -example settled -strict
./bin/kea workflow -example case-42
./bin/kea workflow -example gap
./bin/kea workflow -example gap -spec
```

每次执行都会在临时私有目录里创建 SQLite 队列，用一个工作者逐步执行并输出最终快照，随后移除目录。`-spec` 只打印可提交的 JSON。`-strict` 在结果未达到 `done` 时返回非零退出码。真实导出格式与[永续数据指南](perp.md)相同，可用 `-file -` 从标准输入读入一份规范化导出。

| 案例 | 应当看到 | 从未领取的节点 | 预留单位 |
| --- | --- | ---: | ---: |
| `settled` | 六个节点都完成 | 0 | 18 |
| `case-42` | `missing_entry` 和独立的 `latency_over_budget` | 3 | 5 |
| `gap` | `watermark_gap`，延迟检查仍完成 | 4 | 2 |

关注 `attempts`。`dependency_failed` 的子节点处于 `review` 且尝试数为零。上游失败时，服务没有向下游数据源请求任何内容。单位按领取次数计算，这三个案例均没有模型调用。

## 第二轮，在控制台复盘

用新目录初始化一次。`-workflow-examples` 仅为演示账号补齐三份合成导出的权限。已有实例请按需逐项授权，切勿重建原目录。

```sh
./bin/kea init -dir var-example -workflow-examples
./bin/kea serve -dir var-example -workers 2
```

1. 在 [本机控制台](http://127.0.0.1:8090/) 选择 `var-example/owner.token`，点「新建工作流」并提交「缺失分录排查」。若首页直接展示模板，可点对应卡片。
2. 点开对账节点，在「执行轨迹」中核对每次读取，再查「证据」。点收益节点，看「上游消息」中的原因码与轨迹摘要。切换「用量」核实下游没有消费读取额度。
3. 等终态后点「下载报告」。浏览器先算 SHA-256 并比对 ETag，接着保存 `kea.workflow/v1` JSON。仅保留节点名、依赖、技能、模式、内部 ID、状态、原因码、尝试数、用量和事件摘要。报告仍有业务关联性，节点名请使用中性短名。
4. 再提交「故障排查与审批」。换另一个浏览器窗口，用 `var-example/reviewer.token` 登录「审批中心」，先看对象、时间窗和动作，演练确认后再批准。原窗口的后继节点将查询手册。拒绝时后继不会运行。审批只创建本地工单。演示令牌在同一台机器上，企业试点需要独立身份。

下图对应另一张「水位缺口排查」模板。水位缺两块，延迟节点已完成，四个下游节点均未读取数据。

![Kea 工作流控制台示例](assets/console.png)

## 第三轮，用接口重试、恢复和校验

在服务运行时另开终端，需要 curl、jq。以下函数只向本机请求，令牌经标准输入传递。选择 `settled`，检查两次提交的 ID 相同。

```sh
kea_flow_request() {
  printf 'Authorization: Bearer %s\n' "$(cat var-example/owner.token)" |
    curl --noproxy '*' --fail-with-body --silent --show-error \
      -H @- -H 'Content-Type: application/json' "$@"
}
flows=http://127.0.0.1:8090/v1/workflows
spec="$(./bin/kea workflow -example settled -spec)"
flow="$(kea_flow_request -H 'Idempotency-Key: settled-01' -d "$spec" "$flows" | jq -er .id)"
kea_flow_request -H 'Idempotency-Key: settled-01' -d "$spec" "$flows" | jq -e --arg id "$flow" '.id==$id'
kea_flow_request "$flows/$flow" | jq '{status,revision,in_flight,reserved_units,tasks:[.tasks[]|{name,status,attempts}]}'
```

- `GET /v1/workflows` 返回当前主体最近 30 个候选中的可见索引，详情用 ID 获取。终态后用 `GET /v1/workflows/{id}/artifact` 取报告。节点可单独通过 `GET /v1/runs/{run_id}/replay` 校验。每次都会按当前权限检查。
- 暂停演练可用 `-workers 0` 启动服务后新提交一张图，另开终端运行 `./bin/kea step -dir var-example` 处理一次。向 `/v1/workflows/{id}/pause` 提交 `{"revision":1}`。暂停会阻止新领取、补充输入和审批。已有在途读取可以完成，截止时间照常流逝。
- 重新启动同一目录的服务。`resume` 和 `cancel` 同样使用 POST，提交详情里最新的 `revision`。这是控制命令的版本，区别于节点补参或审批使用的 `version`。陈旧版本、已终态图、同键改请求返回 409。取消会让未完成节点的迟到结果失效，不能撤回已发生的点击、外部调用或既有工单。
- `python3 -B scripts/workflows.py ./bin/kea` 在一次性目录中完成暂停、强制中断、重启、拒绝旧版本、续跑、报告核对和审批重投，无需中断自己的服务。

## 如何设计自己的图

每张图 1 到 16 个节点，规范化请求上限 16 KiB。`name` 唯一，`needs` 只引用图内的名称。先检测循环、错误引用与重复依赖，再在一个事务中校验全图授权、预留队列位置、固定数据版本并写入子任务。任一节点无效则整图回滚。每个节点都占队列位置，等待依赖时不占工作者，也不扣尝试额度。

```json
{
  "tasks": [
    {"name":"tests","input":{"skill":"delivery","ref":"build-ok"}},
    {"name":"review","needs":["tests"],"input":{"skill":"code_review","ref":"batch"}}
  ]
}
```

每个节点都有私有检查点，禁止传 `thread` 和 `reuse_window`。上游只有 `done` 才放行后继。请先定义每个技能的成功语义，例如对账中的 `done` 可以表示已定位到差异，未必意味着金额一致。需要拦截下游的业务结论应返回 `review`。上游原文、提示词、金额和模型自由文本不会自动流到下游。`inbox` 只从已经核验的前置轨迹派生，不能用作任意参数替换。并行度同时受工作者、租约和租户限制。

| 位置 | 重点 |
| --- | --- |
| [图校验](../internal/orchestration/graph.go) | 稳定拓扑排序、阻塞、放行与终止 |
| [持久化](../internal/control/workflow.go) | 幂等、权限、节点与图的双向绑定、上游证据校验 |
| [状态与命令](../internal/control/workflow_view.go) | 从一致快照汇总状态，独立分支和人工等待仍计入 |
| [报告](../internal/control/artifact.go) | 先重验权限、版本和事件，再按字段清单导出 |
| [事件与定时投递](triggers.md) | 将经过审核的模板接入已有调度器或本机 CI 适配器 |
