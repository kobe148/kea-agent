# 企业事件与定时投递

适合已有 CI、告警中心或企业调度器的场景。系统管理员维护固定任务模板，受信任的本机适配器只传事件编号或原定执行时间。服务不会安装定时器或轮询外部系统。未配置时所有触发名称都不可用。

## 在隔离目录试一次

使用全新目录。以下操作只启动本地服务，演示输入均为合成数据。请勿用样例覆盖已有配置。

```sh
make build
./bin/kea init -dir var-example
install -m 600 examples/triggers.json var-example/triggers.local.json
./bin/kea serve -dir var-example
```

另开终端，以下函数只向本机发一个请求，账号令牌由标准输入交给 curl。

```sh
deliver_kea_event() {
  printf 'Authorization: Bearer %s\n' "$(cat var-example/owner.token)" |
    curl --noproxy '*' --fail-with-body --silent --show-error \
      -H @- -H 'Content-Type: application/json' -d "$2" \
      "http://127.0.0.1:8090/v1/triggers/$1"
}

deliver_kea_event ci '{"event_id":"ci.job-27"}'
deliver_kea_event ci '{"event_id":"ci.job-27"}'
slot="$(date -u '+%Y-%m-%dT%H:%M:%SZ')"
deliver_kea_event health "{\"scheduled_for\":\"$slot\"}"
deliver_kea_event health "{\"scheduled_for\":\"$slot\"}"
```

每组两次投递应拿到相同的 `id`。第一组先校验测试报告，再对 Go 代码做静态检查。内置 `batch` 会发现循环内 defer，因此转人工。第二组并行检查 Redis 槽位与 WebSocket 回显，使用示例数据。在控制台工作流标题旁核对来源名称和 UTC 窗口，查看实际执行的节点。也可用 `GET /v1/workflows/{id}` 获取授权详情。

## 接入契约

- [示例配置](../examples/triggers.json) 最多 64 条。`owner` 固定租户和调用者，`name` 在此范围内唯一。`workflow` 与[手动工作流](workflows.md)使用同一校验、资源权限、队列、预算、审批和回放。修改规则要重启服务，SIGHUP 只重载账号授权。单条规则错误会阻止启动。
- `POST /v1/triggers/{name}` 要求当前 Bearer 身份。首次成功为 201，幂等命中为 200。`Location` 指向工作流。回执只返回 ID、状态与触发来源。授权主体不匹配或名称未配置返回 404，已撤销资源返回 403，非法输入返回 400，时间或模板冲突返回 409，队列满返回 429。
- `kind=event` 只接收 `event_id`，要求 1 到 128 个字符，以英文字母或数字开头，后续还允许点、下划线、冒号和短横线。用来源稳定 ID 重投，不传告警正文或敏感标识。任务库的幂等键只保留编号摘要。相同来源、编号与身份的模板变化会产生冲突。
- `kind=interval` 要求 `every_minutes` 在 1 到 1440 之间，只接收秒精度 UTC 时间 `scheduled_for`。以 Unix 纪元为起点划分固定窗口。首次投递必须属于当前窗口且不能晚于服务时钟。重试复用原时间，旧窗口已接收则返回原工作流，从未接收则拒绝补跑。变更周期时应使用新规则名，并明确旧调度器的停用时间。
- 时间只用于去重，业务窗口仍由模板声明。示例不会替业务系统推断账期、查找最新报告或解释原始告警。需要动态业务输入时，先明确字段、来源校验、版本、授权和幂等语义。
- 禁止向接口传入任务、命令、URL、任意参数和身份。模板不能派发浏览器或外部编程代理，首步也不能缺少必填参数。人工审批仍须独立审批者。使用配置过模型或真实只读源的原生技能可能产生调用和费用。

## 上线前检查

本机适配器需要自行校验上游的来源、时间戳、重放窗口和签名。不要把 Kea 账号令牌交给外部 webhook 服务。当前账号仍有其授权范围内的普通 API 权限，正式试点需要专用主体、最小授权、独立密钥管理和外部入口限流。数据库恢复点、保留期限和队列拥堵会影响去重，仍需与消息系统核对。接收成功表示工作流已入库，后续失败、人工等待和报告处理需另外跟踪。

[进程测试](../scripts/triggers.py) 会在一次性目录中绑定真实 `go test -json` 输出和 Go 源码快照，入库后强制终止该测试进程，重启重投相同事件，再验证原工作流、时间窗口和配置变更。另见[并发与时钟边界用例](../internal/control/trigger_test.go)。

```sh
python3 -B scripts/triggers.py ./bin/kea
go test -race -count=3 -run '^TestTrigger' ./internal/control
```
