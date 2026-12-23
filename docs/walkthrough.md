# 从空目录跑完一次诊断

需要 Go 1.27.5、POSIX 终端、curl 和 jq。第一次构建下载 Go 模块。默认模型关闭，业务样例都在本地。黑盒演练另需 Python 3.10+ 标准库。把生成的数据目录放在可信的本地文件系统，拒绝共享目录、符号链接和外部可写的父目录。

想直接从永续合约的资金费差异开始，可以先运行 [六项只读排查](perp.md)。需要图形界面时可以先看[控制台入口](desktop.md)和[工作流实战](workflows.md)。下文仍使用通用支付对账案例，不用安装扩展。

## 1. 看一遍最短执行路径

```sh
go build -o bin/kea ./cmd/kea
./bin/kea demo
```

最后一行应出现 `page_api_gap`。沿 [CLI](../cmd/kea/main.go) 进入 [Engine.Advance](../agent/engine.go)。先用 [规则](../skills/reconcile.go) 算出合法动作。只有多个候选动作时才有规划问题。只剩一项就直连工具。每轮输出规划、读取和核验事件，最终结论由三个来源的关系决定。

执行 `go test -v -count=1 -run 'TestReconcile|TestPageFirstStopsOnConflict' ./skills`，对比 [测试](../skills/reconcile_test.go) 中的两个冲突案例。用户描述为 200 时走默认路径，先读 API，第二步才发现页面与描述冲突。用户描述为 399 时先读页面，一步即可停下。两条轨迹都得到 `report_conflict`。还可以直接运行 `go test -v -run ExampleEngine_Run ./agent`，阅读 [可嵌入的 Go 示例](../agent/example_test.go)，观察读取失败后的检查点。

## 2. 启动一个可恢复的服务

```sh
./bin/kea init -dir var
./bin/kea serve -dir var -addr 127.0.0.1:8090 -workers 2
```

`init` 只创建新目录。第二次启动只用 `serve`。`var/owner.token` 和 `var/reviewer.token` 分别给发起人和审批人使用，服务端读取 `var/access.local.json` 中的高熵令牌 SHA-256 摘要及精确授权。把令牌当作密码管理。不要把整个目录打包、提交或发给其他人。示例服务只接受回环地址，`/healthz` 表示进程在响应，无法证明上游可用。

第二个终端执行下列命令。令牌经标准输入交给 curl，避免出现在命令行参数中。不要开启 shell 调试输出。

```sh
base=http://127.0.0.1:8090
kea_request() {
  printf 'Authorization: Bearer %s\n' "$(cat var/owner.token)" |
    curl --noproxy '*' --fail-with-body --silent --show-error --no-buffer \
      -H @- -H 'Content-Type: application/json' "$@"
}
run=$(kea_request -H 'Idempotency-Key: issue-42' \
  -d '{"skill":"reconcile","ref":"order-42","thread":"case-42"}' \
  "$base/v1/runs")
printf '%s\n' "$run" | jq '.next'
id=$(printf '%s\n' "$run" | jq -r .task.id)
kea_request -d '{"version":1,"window":"2026-06-01","reported":400}' \
  "$base/v1/runs/$id/input" | jq '.next'
kea_request "$base/v1/runs/$id/events"
kea_request "$base/v1/runs/$id" | jq '{version,attempts,next,steps:.task.steps}'
```

这个例子默认金额单位为美分，日期代表 UTC 全天。补问只补缺失字段。修改已绑定的金额需要新建任务。重复用同一幂等键和原请求会返回当前进度。如果上次已完成，从读取事件和结果继续。用 `order-43` 可看到接口与底账的差异，`order-44` 转人工，`order-45` 用零值，`order-46` 验证大整数。处理大整数的客户端需保留 int64 精度。

## 3. 验证多轮记忆和检索

```sh
kea_request -H 'Idempotency-Key: follow-42' \
  -d '{"skill":"reconcile","ref":"order-42","thread":"case-42","reuse_window":true,"reported":400}' \
  "$base/v1/runs" | jq '.task | {input,window_source,memory}'
kb=$(kea_request -H 'Idempotency-Key: docs-1' \
  -d '{"skill":"knowledge","ref":"runbooks","question":"Redis 复制延迟"}' \
  "$base/v1/runs" | jq -r .task.id)
kea_request "$base/v1/runs/$kb/events"
kea_request "$base/v1/runs/$kb" | jq .next
```

- `window_source` 指向上一笔已完成任务。只有同一租户、用户、技能、对象和线程才可复用日期。显式日期优先。金额永不继承。前一轮有冲突或尚未完成时停止沿用。
- [线程快照](../internal/control/memory.go) 在创建时固定，最多取最近 16 轮连续匹配的结果。发生更正时截断。只把动作名和结论代码送入 [上下文构建器](../agent/context.go)。默认 512 字节，放不下先把较旧记录变成分组计数，再移除计数。必要字段仍超限则停止。这是业务 JSON 字节预算，模型账单还涉及协议包装和具体分词器。
- [知识检索](../skills/knowledge.go) 按集合先隔离再建索引。英文单词、中文相邻字对生成稀疏 TF-IDF 向量，用余弦相似度选择短段落。每个集合最多 256 段。空结果或接近并列转人工。`knowledge/replica@v1` 指向版本化原文。该实现没有调用远程 Embedding。删除或替换原文会使受影响的旧证据校验失败。

## 4. 中断、重试、撤权

```sh
python3 -B scripts/restart.py ./bin/kea
go test -count=1 -run 'TestExpiredWorker|TestCancellationDuringIO|TestCorruption' ./internal/control
```

[黑盒脚本](../scripts/restart.py) 使用全新临时目录与随机回环端口。先启动没有后台执行者的 API，补齐资料，再单独运行 `kea step`。强制关闭 API 后重新打开同一个数据库，核对旧证据、任务版本、事件游标和重复提交，最后更换权限文件并向测试进程发 SIGHUP。该脚本中断发生在**两步之间**。租约内崩溃、旧执行者迟到和撤权期间的读操作另有 [控制层测试](../internal/control/runs_test.go)。

运维时用完整的新权限文件原子替换旧文件，保持 0600，再向运行中的服务发 SIGHUP。`[]` 会撤销所有账号。格式有误保留旧配置，需检查进程输出。每个服务进程都需要重载。令牌轮换立即阻止旧交互会话。已提交任务按当前主体权限执行，撤销业务权限需移除其对象授权。

## 5. 接口约定

| 方法与路径 | 输入 | 行为 |
| --- | --- | --- |
| `POST /v1/runs` | `Idempotency-Key` 和业务输入 | 创建返回 201，同键同参返回 200，同键异参返回 409 |
| `GET /v1/runs/{id}` | 当前令牌 | 重新验证证据，返回检查点、下一步和版本 |
| `POST /v1/runs/{id}/input` | `version`、缺失的 `window` 和 `reported` | 仅补齐等待中的任务，旧版本冲突 |
| `POST /v1/runs/{id}/cancel` | `{"version":2}` | 使在途读取的提交权失效，已发出的外部读可能继续 |
| `GET /v1/runs/{id}/events` | 可选 `Last-Event-ID` | SSE 按序发送后续事件，等用户操作或进入终态时关闭 |

同一个 `id` 只允许原主体访问。未认证返回 401，无对象权限提交返回 403，跨主体读取已有任务返回 404。JSON 请求上限 16 KiB，重复键、额外字段和越权的身份字段都会被拒绝。`review` 表示应交给人复核，`done` 只表示达到了该技能的证据标准。客户端应根据 `next.status` 判断状态。

`GET /v1/session` 查询本人的授权摘要。`GET /v1/runs`、`GET /v1/workflows` 和 `GET /v1/approvals` 对应单任务、工作流和待办索引。前端展示的按钮无法代替每次服务端授权。更多例子见 [故障审批与运维](operations.md)、[工作流接口](workflows.md)、[定时与事件入口](triggers.md)、[单页授权](browser.md)和[替换数据源](gateways.md)。

## 6. 从练习走向真实接入

先在本地改一个 [Reader](../skills/reconcile.go)，返回上游原始的对象、日期、币种、单位和版本。不要把请求字段补到缺失的上游回执里。再写对象错配、单位错误、空响应、超时和撤权测试。确认对账口径后用只读测试数据跑双轨比对。真实凭据、网络、数据保留与容量规划见 [试点前置条件](roadmap.md)。
