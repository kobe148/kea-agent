<p align="center"><img src="docs/assets/kea.png" width="144" alt="Kea, a green parrot holding an orange cube"></p>

# Kea · Go Agent Runtime

**让模型提出下一步，让程序核对每条证据。**

Kea 是一个用 Go 编写的单服务 Agent 运行时。第一条业务主线是排查一笔金额差异。我们希望接手任务的人知道已核对过什么、哪些结论仍缺证据、下一个动作由谁授权。

Kea is an open-source Go runtime for evidence-driven agents. Each step has a bounded set of actions, an owner and a verifiable outcome. The project starts with a reproducible discrepancy investigation.

- [架构与信任边界](docs/architecture.md)
- [七阶段路线和验收用例](docs/roadmap.md)
- [图标与来源](docs/assets/README.md)

## 项目状态

按阶段提交。当前提交建立设计基线，代码与可复现的验收记录会随对应阶段合入。工具链基线为 Go 1.27.5。示例使用虚构业务数据。

## 许可证与致谢

代码采用 [Apache-2.0](LICENSE)。运行循环、独立工具和会话分层的设计受 [Pi](https://pi.dev/) 与 [pigo](https://github.com/smallnest/pigo) 启发。本仓库独立实现。
