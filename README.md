<p align="center"><img src="docs/assets/kea.png" width="144" alt="Kea, a green parrot holding an orange cube"></p>

# Kea · Go Agent Runtime

**让模型提出下一步，让程序核对每条证据。**

Kea 是一个用 Go 编写的单服务 Agent 运行时。第一条业务主线是排查一笔金额差异。我们希望接手任务的人知道已核对过什么、哪些结论仍缺证据、下一个动作由谁授权。

Kea is an open-source Go runtime for evidence-driven agents. Each step has a bounded set of actions, an owner and a verifiable outcome. The project starts with a reproducible discrepancy investigation.

- [从零运行服务、补问、断点恢复与多轮检索](docs/walkthrough.md)
- [架构与信任边界](docs/architecture.md)
- [七阶段路线和验收用例](docs/roadmap.md)
- [图标与来源](docs/assets/README.md)

## 项目状态

安装 Go 1.27.5。示例使用虚构业务数据，默认无需模型或密钥。

```sh
git clone https://github.com/kobe148/kea-agent.git
cd kea-agent
go run ./cmd/kea demo
go test ./...
```

`demo` 逐行输出 JSON 事件。页面显示 400 美分，接口和底账均为 200 美分。最后一行应为 `done / page_api_gap`。这只能确定差异所在，重复消费等具体根因还需要独立证据。修改 [对账用例](skills/reconcile_test.go) 可尝试冲突、缺失和零值。

- [逐步运行与恢复接口](agent/engine.go)
- [工具注册和离线证据校验](agent/registry.go)
- [金额核对策略](skills/reconcile.go)

## 许可证与致谢

代码采用 [Apache-2.0](LICENSE)。运行循环、独立工具和会话分层的设计受 [Pi](https://pi.dev/) 与 [pigo](https://github.com/smallnest/pigo) 启发。本仓库独立实现。
