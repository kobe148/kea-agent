# 用 Kea 排查 Chrome 页面

目标是让排查过程可见、可停、可复查。Kea 控制台在当前 Chrome 个人资料里新建一个普通窗口，把目标页放到绿色 **Kea 排查** 分组。侧栏提示站点和授权动作。也可以把一次性配对码贴到自己已打开的目标页侧栏。

![Kea 扩展在本机演练页上等待点击确认](assets/chrome-panel.png)

截图只含合成数据，随机端口随本地服务变化。

**怎么判断有没有在操作**　窗口顶端的绿色「Kea 排查」是 Chrome 原生标签组标题。展开的分组里只有新开的目标页，结束后保留分组供你核对。固定扩展后，工具栏鹦鹉图标旁的「待授权」表示侧栏收到申请，「进行中」表示用户已同意本次配对。过期或解除连接后清掉状态角标。每次动作仍需在侧栏确认，绿色分组本身不授予权限。

## 从零跑通一次

1. 在桌面 Chrome 打开 `chrome://extensions`，开启开发者模式，选择「加载已解压的扩展程序」，选仓库里的 [extensions/chrome](../extensions/chrome) 文件夹。建议固定鹦鹉图标。更新代码后点扩展的「重新加载」并刷新控制台。扩展没有在商店发布。
2. 在仓库根目录构建并初始化。`init` 只接受一个全新目录。已有服务请按下节增加精确授权。默认示例没有开放任何外部站点。

```sh
make build
./bin/kea init -dir var-example -workflow-examples
./bin/kea serve -dir var-example -workers 2
```

3. 在安装扩展的同一个 Chrome 个人资料中打开 `http://127.0.0.1:8090/`。点「选择令牌文件」并选 `var-example/owner.token`，进入控制台。不要把账号令牌粘到扩展。
4. 点「排查网页」，选择「本机演练页」和「演练点击并定位延迟明细」。点「生成配对码」和「打开排查窗口」。此时出现独立窗口、绿色分组和侧栏。窗口本身不代表网页已授权。
5. 在目标页点击 Chrome 拼图里的 Kea 或按 **⌥⇧K**（其他平台用 **Alt+Shift+K**）。本机演练页已有回环主机权限，可能直接显示配对表单。核对站点，点击「授权当前页并查看步骤」。按顺序确认概况、点击「显示延迟」、定位 `#latency`。页面显示合成的 500 毫秒样本，侧栏展示目标尺寸和遮挡情况。
6. 返回单任务的「证据」页签查看结果。`browser_observed` 表示已拿到本次方案的观测。任何跨域状态、后端结论或用户权限都需另证。点「停止并解除连接」、切换标签、跳转页面、关闭侧栏或按 Esc 会终止后续操作。已派发的点击无法撤销。

## 用自己已登录的页面

新建试点目录时把下面的保留示例域名换成自己有权排查的精确主机名。不填路径、端口、通配符或登录参数。只在可信站点试点，避免使用交易、支付、审批等有实际写入风险的页面。

```sh
./bin/kea init -dir var -browser-site portal.example
./bin/kea serve -dir var
```

已有服务在 `access.local.json` 的目标操作员 `read` 数组里追加单个对象，再按[运维手册](operations.md)重载访问清单。请勿覆盖现有账号。应用的站点许可只允许创建和配对该资源的任务。扩展自己还需要用户在 Chrome 的目标页操作。

```json
{"skill":"browser","ref":"portal.example"}
```

- **新窗口** 从该 HTTPS 站点根路径打开，沿用当前普通个人资料的会话。页面可被登录页或前端路由重定向。先让页面进入所需视图，再点击扩展授权。
- **已有标签页** 在控制台选同一站点生成配对码，点「复制配对码」。回到所需详情页，点 Kea、粘贴并授权。扩展不会把它移动到其他窗口，也不重组现有标签。只绑定顶层文档。
- 侧栏占用视口宽度，测量值对应侧栏打开时的实际页面布局。多个窗口共享同一站点的登录状态，彼此没有安全隔离。需要隔离就用独立测试个人资料。
- 快捷键冲突可从 `chrome://extensions/shortcuts` 设置。看不到「打开排查窗口」时，先核实 `127.0.0.1`、端口、Chrome 个人资料和扩展是否已启用，然后刷新控制台。若浏览器没有展开侧栏，直接点 Kea 图标。
- 配对码最多 2 分钟，未连接时重新生成会使旧码失效。连接后最多 5 分钟，也受任务总截止时间约束。已连接的任务不能再配对。失联时本地立即停，服务端收到停止请求后取消，未送达则由工作进程在到期后结束。重新检查要提交新任务。

## 以「页面不刷新」为例

在「查看或编辑步骤 JSON」中选用以下只读方案。先确定主区域实际存在。SPA 可能使用虚拟列表、Canvas 或普通 div。没有标准表格行不能推导出业务没有数据。

```json
[
  {"op":"inspect"},
  {"op":"count","target":"main"},
  {"op":"sample","target":"main"},
  {"op":"focus","target":"main"}
]
```

| 观察 | 下一步 |
| --- | --- |
| 首字节慢，DOM 与首屏时间一起后移 | 对齐请求窗口，核对网关、缓存和服务端耗时 |
| 历史记录约 250 条，Fetch/XHR 很少 | 资源缓冲可能已满。看实时采样并用浏览器 Network 复核 |
| 采样中 HTTP 失败或状态不可见 | 服务端按状态码、时间和路由定位。跨域不可见无法推出成功或失败 |
| 请求正常，页面无变化 | 分别检查消息序号、状态管理、视图过滤和虚拟列表。WebSocket 帧未包含在这里 |
| DOM 频繁变化，出现长任务 | 用浏览器 Performance 复核脚本、渲染、布局与主线程拥堵。DOM 次数不等于消息条数 |
| 中心遮挡、布局溢出、图片失败 | 核对视口、弹层、滚动容器和资源可访问性。中心一个点不足以判断整个元素可操作 |

`inspect` 使用已有资源记录，`sample` 在约 2 秒内用 PerformanceObserver 独立观察页面新完成的 Fetch/XHR 和主线程长任务。DOM 采样只统计前 100 个可见匹配项的子树节点与文本变化。两组测量时间不同。扩展不清空、不扩大网站缓冲区。参见 [MDN 资源计时缓冲](https://developer.mozilla.org/en-US/docs/Web/API/Performance/setResourceTimingBufferSize)。

## 可执行动作与边界

- 1 到 6 步，第一步固定 `inspect`。支持 `count`、`sample`、`focus`、`click`。后两者要求目标唯一。选择器仅支持单个 ID、类、少数元素、role 和 data-testid，见[服务端契约](../internal/browser/browser.go)与[隔离环境探针](../extensions/chrome/probe.js)。
- 点击目标仅限显式 `type="button"` 的按钮或 `div/span/li` 实现的 `role="tab"`。必须文案精确、可见、未被遮挡且不属于表单、标签、链接、弹出层命令等控件。授权和执行分别要求侧栏收到用户输入，脚本调用 `.click()` 无效。网站能给任何控件绑定副作用，文案和 DOM 过滤无法证明操作只读。不确信就停止。服务端不自动重试点击。
- 任务没有网页文本、输入框内容、Cookie、请求 URL、响应体、截图、剪贴板读取或任意脚本执行接口。控制台可将配对码写入剪贴板。服务端保存授权主机名、动作中的临时目标和有界数字回执。任务完成时临时计划从当前行移除，原始页面内容不交给模型。数据库、备份、剪贴板仍按敏感资料治理。
- 页面回执来自客户端。服务端校验步骤及数值约束，无法证明浏览器一定真实执行过。成功不能替代审批或后台核验。工作流依赖只表达先后与分支控制。
- [侧栏协议](../extensions/chrome/protocol.mjs)会核对站点、步骤顺序、指令白名单、授权期限和一次性凭证。只接收本机 Kea 返回的有长度、未压缩、最多 4 KiB 的 JSON 响应。安装升级后在 `chrome://extensions` 重新加载扩展，重新发起配对。
- Chrome 扩展使用 [activeTab](https://developer.chrome.com/docs/extensions/develop/concepts/activeTab)、scripting、[sidePanel](https://developer.chrome.com/docs/extensions/reference/api/sidePanel)、[tabGroups](https://developer.chrome.com/docs/extensions/reference/api/tabGroups) 和 storage。仅配置回环主机 `http://127.0.0.1/*`。该主机权限涵盖所有本地端口，信任这台机器上的本地服务是使用前提。没有全站权限、cookies、debugger 或 tabs 权限。停止会清除 Kea 的执行会话，Chrome 自身对同源 activeTab 的临时权限由浏览器管理。
- 只有顶层本机控制台的真实按钮点击会触发[新建普通窗口](https://developer.chrome.com/docs/extensions/reference/api/windows)。企业禁用扩展、无痕模式、浏览器内置页、跨源 iframe 和办公网代理限制需要按实际环境处理，不会自动绕过。

### 请求与状态

| 步骤 | 接口 | 校验 |
| --- | --- | --- |
| 提交 | `POST /v1/runs` | 账号 Bearer、幂等键、精确 `browser + ref`，进入 `browser_required` |
| 配对 | `POST /v1/runs/{id}/browser` | 所有者、版本、计划、工作流状态，生成一次性随机码 |
| 交换 | `POST /v1/browser/connect` | 扩展 Origin 格式、一次性能力码、站点，交换为独立会话 |
| 执行 | `POST /v1/browser/take` 和 `/ack` | 每步重新校验授权与索引，确认后才允许下一步 |
| 停止 | `POST /v1/browser/stop` | 会话失效，未完成的任务取消 |
| 回放 | `GET /v1/runs/{id}/replay` | 核对事件链和回执，不访问网页 |

扩展向本机发送 `Authorization: KeaTab <secret>`。Origin 格式仅作辅助检查，无法认证任意自制客户端。工作进程只在收到最终观测后执行一次核验，等待用户期间不占执行槽。控制台读取 `browser.phase`、`completed` 和 `in_flight`，不会返回活动凭据。

## 可复现的自动验收

默认只通过已连接的扩展使用当前 Chrome，缺少连接、站点授权或目标页时停止。不要自行启用调试端口、复制个人资料、重启浏览器或改走独立浏览器。只验证协议可运行 `node scripts/tab-protocol.mjs`，核对已导出的 PC 样本见[离线检查](checks.md)。

下面的命令会启动**独立的测试浏览器**，仅供明确选择这种测试的开发者使用。旧入口 `make chrome` 和 `make pc-check` 始终拒绝启动。父进程传下来的 `MAKEFLAGS` 可能包含变量赋值，因此每次独立演练都要明确选择专用目标。

基础服务不依赖 Node。开发测试使用 Playwright 和独立 Chrome for Testing。示例把依赖装进临时目录，不读取日常浏览器资料。

```sh
tools_dir="$(mktemp -d)"
npm install --prefix "$tools_dir" playwright@1.66.1
export PLAYWRIGHT_BROWSERS_PATH="$tools_dir/browsers"
"$tools_dir/node_modules/.bin/playwright" install --no-shell chromium
NODE_PATH="$tools_dir/node_modules" make chrome-isolated
```

[浏览器测试](../scripts/chrome.cjs) 覆盖独立普通窗口、绿色分组、侧栏、合成会话继承、确认点击后定位、资源缓冲受限时仍捕获 404、显式停止、Esc、换标签、刷新、采样中止和未授权站点。另外覆盖配对到期时清除角标，以及用户确认后目标被遮挡、出现同名控件、按钮关联外部表单、嵌在标签内或变成命令按钮时拒绝点击。测试只在本机演练页完成授权，并验证合成 HTTPS 站点仍无读取权限。真实用户个人资料、企业 SSO 和真实页面的手动授权需要单独验收。
