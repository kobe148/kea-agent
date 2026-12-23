# 技能选择与 Token 预算

Kea 的业务技能由 Go 策略、受控工具和[本地清单](../skills/policies)组成。服务启动会校验所有绑定。**模型只收到当前决策所需的字段**。没有配置模型，或某一步只有一个合法动作时，直接按策略处理。

## 先查名字，再看一个清单

```sh
make build
./bin/kea skills -query "页面 DOM" -limit 3
./bin/kea skills -show browser
./bin/kea skills -query 对账
./bin/kea skills -show reconcile
```

第一步在本地搜索中英文名称和说明，多词同时匹配。默认最多 5 项，上限 20。精确名称直接读取一个内嵌文件。`-show` 显示对应版本、角色和可用工具。两个命令都不读取运行目录、不连接模型、不授予权限。生产入口仍检查当前身份能访问的 `skill + ref`。如果有多个候选，核对业务含义再选，不会把最相似的技能直接执行。

[Claude Code 的技能文档](https://code.claude.com/docs/en/skills)说明技能正文在使用时载入。[Codex CLI 的技能文档](https://learn.chatgpt.com/docs/build-skills)区分技能索引与选中后的说明。Kea 的实现独立，当前由调用方选定技能，未实现对任意自然语言请求的全库自动路由。若上层另起模型做检索或运行外部编程代理，需单独核算那一层的上下文与费用。

## 一笔对账的实际输入

`order-42` 需要读页面、接口与底账。首步可从两个工具中选择。以下是模型请求中业务消息的完整内容，不含业务 ID、原始问题、其他技能说明、原始金额或底账数据。

```json
{"skill":"reconcile","role":"investigator","allowed":["api","page"],"hint":"Compare page and API. Either read is safe. Prefer the API baseline.","history":[]}
```

第二步只剩另一个来源。两者不一致时，第三步核对底账。后两步均不请求模型。固定步骤减少了开销，也使底账访问条件可直接测试。[上下文构造](../agent/context.go)默认限制业务消息为 512 字节，保留当前动作和历史步骤，最多读取 16 个已完成轮次。历史超限时把较早结果聚合为计数，再按需丢弃聚合。强制字段仍超限则停止。[网关](../gateway/chat.go)另加固定系统消息和只包含当前合法工具名的 JSON Schema。

## 扩充目录会增加多少 Token

[回归测试](../gateway/skill_budget_test.go) 固定上述输入，每次增加带独立角色、长说明和工具的合成技能。通过真实 HTTP 传输层捕获请求体并逐字节比较。所有数据均为合成样本，未使用付费接口。下表来自本地 llama.cpp b13504 和 [Qwen2.5-0.5B-Instruct Q5_K_M](validation.md) 的实际调用。

| 注册技能总数 | 业务提示词 B | HTTP 请求体 B | 模型调用 | 输入 Token | 输出 Token |
| ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 158 | 624 | 1 | 70 | 6 |
| 10 | 158 | 624 | 1 | 70 | 6 |
| 100 | 158 | 624 | 1 | 70 | 6 |
| 1,000 | 158 | 624 | 1 | 70 | 6 |

四组请求体 SHA-256 均为 `c1bdd8ea0129adb65f12435246e8b7ed52e9d4563be1ad884356063367b17853`。单机真实模型另跑 46 个带标签场景，全部通过，共 15 次调用、1,038 个输入和 108 个输出 Token，规则回退 0 次。上述 4 次对比不在 46 个场景统计内。

**适用范围** 是技能已选定、合法动作与历史一致。目录增长仍会影响二进制大小、启动校验和搜索。若某一技能在当前一步开放数十个工具，工具名将同时出现在业务消息和 Schema，成本仍会增长。应优先收窄角色和可选动作，再比较历史压缩与模型路由。其他模型的分词、聊天模板、缓存和计价均可能不同。

## 重跑和排障

```sh
# 默认测试使用本机 HTTP 桩，比较请求体和调用次数。桩的返回值不能用作真实 Token 测量。
go test -v -count=1 -run '^TestSkillCatalogIsolation$' ./gateway

# 可选验证。需提供自己已校验过的本地二进制和 GGUF 权重。
python3 -B scripts/local-model.py ./bin/kea "$LLAMA_SERVER" "$MODEL_GGUF" --skill-check
```

控制台「用量」、`GET /v1/runs/{id}/replay` 与 `GET /v1/metrics` 分开统计以下口径。历史记录没有采集的数据无法回填。

| 字段 | 解释 |
| --- | --- |
| `prompt_bytes` | 生成业务消息时实际序列化的长度。每次逻辑规划计一次 |
| `request_bytes` | Chat 传输层准备的 JSON 请求体字节数，按路由尝试累加，不含请求头和响应。无法证明上游已经收到 |
| `input_tokens` / `output_tokens` | 供应商已报告的用量，不能从请求体字节数直接换算 |
| `model_attempts` / `rule_fallbacks` | 发起的模型尝试与回退次数。模型未配置、强制动作都不需要调用 |
| `unsettled_plans` / `unpriced_attempts` / `unpriced_delegations` | 缺少结果、无法估价或独立外部执行费用，不能作为免费调用 |

诊断时先看调用次数和重试，再比较业务消息与完整请求体。若业务消息稳定而请求体增长，检查重复注入的工具定义、路由模型名和模板。两项都稳定但 Token 变化时，核对模型版本、分词器和供应商用量口径。
