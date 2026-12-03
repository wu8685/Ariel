# 0154：Desktop 无头启动与版本对重新接入

- 状态：Implemented（2026-12-03 Walk 授权后按 red → green 实现。2026-12-03 QA 要求补上 IPC 抖动滞回、brain turn 结束前不切换，以及按 mtime 重读版本。不部署、不合并。不修改用户的 Magpie／Sparkle 配置，不使用 AppleScript 或辅助功能，不依赖 Docker。）
- 日期：2026-12-03。
- 关系：接在 [0153](0153-puck-brain-startup-protocol-probe.md) 之后。0153 规定某一次判定怎么做；本规格规定运行中的 Agent 何时必须重新做那一次判定，以及 launchd／安装路径不得拉起 Desktop GUI。

## 背景

仓库里的安装入口 `scripts/ariel.sh` 不安装 launchd，也不执行 `open`。本机历史 launchd 单元（标签 `chat.kan.ariel.desktop-agent`）不在仓库中。若该单元的程序参数包含 `open -gja`（或 `open -a`、AppleScript）去打开 ChatGPT／Codex Desktop，进程会把 GUI 叫到前台。

P2 的 Agent 在进程启动时读一次 Desktop／Codex 版本，做一次 brain 判定，然后一直用这次结果。会出现两种卡住：

1. Agent 先起来、Desktop 还没起来：IPC socket 不存在。brain 被允许时，进程以没有 Desktop service 的方式挂上 Relay，之后 socket 出现也不再接入。brain 未被允许时，`Run` 立刻失败；外层循环会重试连接，但版本判定不会重做。
2. Desktop 自动更新换了 build 或 bundled Codex：正在运行的 Agent 仍拿着旧版本对和旧二进制。白名单或上一次探针的结论会过期。低于最低版本的组合今天会在启动时直接退出；读不到版本也会直接退出，更新过程中的短暂失败会把整个 Agent 打掉。

## 决定

1. 支持的 launchd 单元只运行 Desktop Agent 可执行文件。`ProgramArguments` 里不得出现 `open`、`-gja`、`osascript`、`.app` 或 Magpie。模板是 `deploy/macos/chat.kan.ariel.desktop-agent.plist`，二进制位置用占位符，不写本机绝对路径、口令或用户目录。`scripts/ariel.sh` 与 `scripts/deploy-ecs.sh` 继续不调用 `open -gja`。
2. Agent 启动和这套安装路径都不为了“让 Codex 就绪”去启动或聚焦 Desktop GUI。用户稍后自己打开 Desktop。已经存在的会话深链 `codex://threads/...` 只在用户显式要 Desktop 接管某个 thread 时使用，启动和 launchd 不调用它。
3. 非 manager-only 的 Agent 在进程内轮询已安装的 Desktop 版本、选中的 Codex 二进制和 IPC socket。默认间隔 5 秒。Desktop `Info.plist` 和选中的 Codex 二进制的 mtime 都没变时，不重新执行版本读取（不跑 PlistBuddy，也不跑 `codex --version`），沿用上一次读到的版本对和二进制路径。mtime 变化，或还没有成功读过，才重新读取。若设置了显式 Codex 二进制且该路径是符号链接，缓存键同时包含符号链接自身（`Lstat` 的 mtime 和 `readlink` 目标）以及解析后文件的 mtime。符号链接改指另一个文件后，即使两个目标文件的 mtime 相同，也要重新读取版本。轮询失败（bundle 暂时读不到、更新写到一半）视为不可用：保持当前接入，不把这次失败写成协议不兼容，也不退出进程。
4. Desktop 在启动时没运行，但版本能从已安装的 bundle 读到：照 [0153](0153-puck-brain-startup-protocol-probe.md) 做 brain 判定。IPC 不在且 brain 未开启时，进程保持存活、不调用会立刻失败的 Desktop `Run`。IPC 不在且 brain 已开启时，可以先以 brain-only 接入。socket 随后出现后，同一进程取消当前接入并用 Desktop service 重新接入，不要求用户重启 Agent。已经接上 Desktop 之后，IPC 从有到无要连续失败 3 次才降级；一次健康检查超时只记一次失败，不重启会话。从无到有仍立即重新接入。
5. 版本对或选中的二进制变化时，丢掉这一进程里的旧判定。新的精确版本对重新走白名单、`verified` 或 0153 的隔离探针，并用新二进制重建 brain host 和 Desktop service。不允许继续信任变化前的结论。低于最低版本、无法解析的组合仍使进程退出，与原来的启动失败一样，且不写入协议缓存。
6. 探针的成功不写入白名单。同一进程里，对同一精确版本对：允许，或已经缓存的协议失败，是终态，不再探针。超时、Desktop IPC 不可用、登录或其他未完成错误不缓存；本进程至少隔 30 秒再探一次，避免紧循环。版本对一旦变化，立即重新判定，不等这 30 秒。进程重启之后，成功的组合仍按 0153 重新探针。
7. execution settings 与任务写门禁在每次接入时按当前版本对重算。探针成功不打开 settings，也不去掉 `NATIVE_COMPATIBILITY_UNVERIFIED`。用户显式关闭 settings 时保持关闭。
8. 重新接入会断开当前 Relay 连接并新建 brain host。进行中的 turn 不自动重放。若 brain turn 仍在进行，先等它结束，再取消当前会话；进程本身要退出时不等。这次等待最长 10 分钟，测试可以注入更短的值。到点 turn 还在，就记一条 warning 日志，然后照常切换；若当时已经判定版本不受支持，到点后照常退出进程。turn 提前结束则立即切换，不等满这段时间。一次 IPC 失败不会走到这一步。
9. 自动更新：Ariel 不修改 Desktop、Magpie 或 Sparkle 的配置，不用 AppleScript 或辅助功能，也不依赖 Docker。更新继续由 Desktop 自己决定。Ariel 只在观察到新的版本对之后重新做兼容判定。若要固定某一版，由用户在 Desktop 里关闭自动更新。

## 不变量

- 0153 的探针序列、8 秒预算、隔离 `HOME`／`CODEX_HOME`、只缓存明确协议错误、`no rollout found` 不缓存、白名单不含任何 `0.171` alpha，全部保持。
- launchd 模板和安装脚本不包含会启动 GUI 的命令。
- 一次版本读取失败不会关掉已经接上的 brain，也不会把该版本对写成永久不兼容。
- 白名单组合在版本没变时不会因为轮询而跑探针。

## 错误处理

| 观察 | 本次接入 | 探针 | 进程 |
| --- | --- | --- | --- |
| 版本暂时读不到，已有接入 | 保持 | 不跑 | 继续 |
| 版本暂时读不到，还没有接入 | 等待 | 不跑 | 继续 |
| IPC 从无到有，版本对未变 | 立即重新接入 Desktop service | 终态判定不重跑 | 继续 |
| 已接入后单次 IPC 失败 | 保持当前会话 | 不跑 | 继续 |
| 已接入后连续 3 次 IPC 失败 | 降级；brain 仍允许时改为 brain-only | 终态判定不重跑 | 继续 |
| 版本对变化，探针成功或命中白名单 | 用新二进制重新接入，brain 开 | 新组合按 0153 | 继续 |
| 版本对变化，明确协议错误 | 重新接入，brain 关，并缓存该组合 | 同一组合不再探 | 继续 |
| 超时或探针未完成 | brain 关，不缓存 | 至少 30 秒后重试 | 继续 |
| 低于最低版本 | 停止接入 | 不缓存 | 退出 |

## 验收

1. 支持的 launchd 单元和 `scripts/ariel.sh`、`scripts/deploy-ecs.sh` 不含 `open -gja`、`osascript`、`.app` 或 Magpie。`open -gja`、`open -a` 和 AppleScript 会被判定为在启动 GUI。
2. Desktop 启动时 IPC 不在，随后变为在：同一 supervisor 会再调用一次接入，且进程不退出。白名单组合这次不等待探针。
3. 版本对从白名单变成未列出的 `0.171` alpha：会跑探针；探针成功则用新二进制把 brain 打开并重新接入。明确协议错误则关掉 brain 并缓存；同一组合下一轮不再探针。
4. 探针超时不写缓存。未到重试间隔时不再探针；过了间隔后的成功结果会把 brain 打开并重新接入。
5. 上述重新接入都不要求用户重启 Agent 进程。
6. 不在本规格里改本机正在运行的 launchd 单元，也不关闭 Desktop 自动更新。
7. IPC 序列为在、在、不在、在、在时，会话只启动一次。连续 3 次不在才多启动一次降级后的会话。
8. 版本对已经变化但 brain turn 还在进行时不切换；turn 结束后立即用新二进制重新接入。turn 一直不结束时，最长等 10 分钟，然后记 warning 并切换；不受支持的版本到点后退出。
9. plist 与 Codex 二进制的 mtime 不变时，版本读取只发生一次；mtime 变化后会再读。IPC 检查仍按间隔做。显式二进制是符号链接时，链接改指新文件后会重读版本。
