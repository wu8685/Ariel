# 0153：Puck brain 启动协议探针

- 状态：Implemented（2026-12-03 Walk 授权后按 red → green 迁入 P2／`main`。单元测试覆盖历史精确组合、未列入白名单的 0.171 alpha 只有探针成功才启用、协议失败按版本对缓存、IPC 不可用／超时／`no rollout found` 不缓存，以及 settings 与任务写门禁不被探针放宽。对生产机已安装二进制的现场探针留待 QA。本变更不部署、不合并。）
- 日期：2026-12-03。
- 关系：收窄 [0130](0130-puck-personal-assistant.md) §4.2.2 里“只允许两条精确 Desktop／Codex 组合承载 Puck brain”的规则。行为与已在生产 Agent 分支落地的 #116（`f51fdfd`）相同，并接到 P2 现在的工具集 15、`StartBrainInteractive` 与 settings／任务门禁上。不放宽 execution settings 门禁、任务写门禁，也不改变 Q23 follower 路径的 unverified 结论。`thread/resume`、`turn/start`、`turn/completed` 与工具集 15 仍属于上线前的隔离验证，不进入本次启动门禁。`thread/resume` 要对着已经有 rollout 的会话做，不能放在空的隔离目录里。

## 背景

Desktop Agent 原先只用 `probedPuckBrainPairs` 做完整版本字符串相等的白名单。IPC profile 为 `verified` 时直接允许；`unverified` 时只有已经做过隔离写探针的精确组合允许；其余组合在进程启动时关闭 Puck brain。Desktop 自动升级后，新的 build 与 bundled Codex alpha 不在名单里，重启 Agent 就会把 brain 关掉。

把当前生产组合再加进白名单，下一次更新会再次失效。对 alpha 版本做 semver 区间同样不成立：相邻 alpha 可以改协议，不能从“大于某条已验证 alpha”推出兼容。因此不把 Desktop `26.1120.50957`／Codex `0.171.0-alpha.13.2` 或任何 `0.171` alpha 写进白名单。

P2 与 #116 所基于的 0152 Agent 有三处相关差异，本规格只说明它们，不把探针改成另一套握手：

1. 工具集版本是 `toolcontract.Version`（当前 15）。生产 brain host 用 `appserver.StartBrainInteractive`：先跑 `features list`，要求 `code_mode_host`，`thread/start` 再带 `dynamicTools`。启动探针不走这条路径，不调用 `features list`，不申报工具集。
2. execution settings 仍只认精确组合 Desktop `26.930.51102`／Codex `0.160.0`（`desktopipc.SettingsProfileSupported`）。探针成功不打开这项。
3. 任务写门禁仍按 IPC profile：`unverified`／`unsupported` 只关任务写，不关普通会话。探针成功不放宽它。

## 决定

1. 已经在白名单里的 Desktop＋CLI 精确组合保持原行为：立即允许，不跑启动探针。比较仍是去掉一个可选前缀 `v` 之后的完整字符串相等。当前名单只有：
   - Desktop `26.930.51102`／Codex `0.160.0`
   - Desktop `26.1103.60933`／Codex `0.167.0-alpha.3.2`
2. IPC profile 为 `verified` 时仍立即允许，不跑启动探针。`unsupported`、缺失或无法解析的 profile 仍关闭 brain，且不把这次拒绝写成版本不兼容缓存。
3. 其余达到最低版本、profile 为 `unverified` 的新组合，不因版本号大小被允许或拒绝。Agent 对实际选中的 Codex 二进制做一次启动协议探针。未列入白名单的组合（例如 `0.171.0-alpha.13.2`）只有探针成功才启用 brain。
4. 探针使用新建的临时目录作为 `HOME` 与 `CODEX_HOME`，工作目录也在该临时目录内。探针结束后删除临时目录。不得读写生产 `CODEX_HOME`、生产 `~/.codex` 或已有 rollout。继承的环境里，指向生产 Codex 目录、`ipc.sock`、Desktop app-tools pipe 或 `ARIEL_IPC_SOCKET` 的变量要去掉；`TMPDIR` 与 `XDG_*` 改到同一临时目录，避免写到临时目录之外或连上 Desktop IPC。协议失败缓存如果会落到 Codex 数据目录内，则放弃缓存，不改写到别处的 Codex 目录。
5. 启动探针只做不需要 ChatGPT 登录的协议握手：`app-server` 进程起来、`initialize`／`initialized`、`thread/start`。`thread/start` 使用 brain 同一类非工具参数（`ephemeral:false`、`approvalPolicy:"never"`、`sandbox:"danger-full-access"`），以便发现这些字段被拒绝。探针不调用 `thread/resume`，不发送 `turn/start`，不等待 `turn/completed`，不申报 Puck 工具集。只做了 `thread/start`、没有 `turn/start` 的线程没有 rollout；空隔离目录里因此出现的 `no rollout found`（JSON-RPC `-32600`）不是协议不兼容，不得缓存。stdout 上无法解析成 JSON 的行（日志、banner）直接跳过。不解码 `result` 的调用遇到空结果或 JSON `null` 是成功。需要解码的 `thread/start` 缺少 thread id、cwd 不一致，或结果为空／null，才是协议错误。
6. 探针有短超时，上限 8 秒，远小于一次模型 turn。已知白名单组合不增加这段等待。新组合最多等待这段预算，然后 Agent 继续启动。
7. 探针在预算内成功：本次进程启用 Puck brain。成功结果不写进白名单。
8. 探针确认协议不兼容（method 不存在、参数被拒绝、需要解码的 `thread/start` 缺少 thread id 或 cwd 不一致，或明确的 protocol incompatible）：本次进程关闭 brain，并可以按精确版本对缓存。非 JSON 日志、不解码结果时的空／null `result`，以及 `no rollout found`，都不是协议不兼容。下一次启动看到同一缓存后不再探测该组合。
9. Desktop IPC 不可用、超时、进程被取消、登录、`no rollout found` 或其他远程错误、二进制起不来：本次进程关闭 brain，不写入版本不兼容缓存。下一次 Agent 启动必须重新探测。
10. 缓存只记录版本对，不记录路径、会话正文、thread id 或凭据。

## 不变量

- 白名单与 `verified` profile 的结果与本规格之前一致，且不调用探针。
- 新组合不能靠 semver 区间、alpha 序号相邻或 Desktop build 相邻进入 brain。`0.171` 的任何 alpha 都不在白名单里。
- 探针进程的 `HOME` 与 `CODEX_HOME` 都指向本次临时目录，不继承调用方的这两个变量，也不继承指向生产 Codex 目录或 Desktop IPC 的环境值。
- 一次超时或 IPC 不可用不会让后续启动跳过探针。
- 一次协议不兼容缓存只命中完全相同的版本对。
- execution settings 与任务写门禁仍使用各自的原规则。工具集 15 不因本探针被宣告为已验证。

## 错误处理

| 结果 | 本次 brain | 缓存 | 下次启动 |
| --- | --- | --- | --- |
| 白名单或 `verified` | 开启 | 不写 | 仍不探测 |
| 探针成功 | 开启 | 不把成功写进白名单 | 重新探测 |
| 协议不兼容 | 关闭 | 可按版本对记住 | 同一组合不再探测 |
| Desktop IPC 不可用 | 关闭 | 不写 | 重新探测 |
| `no rollout found` | 关闭 | 不写 | 重新探测 |
| 超时或探针未完成 | 关闭 | 不写 | 重新探测 |
| `unsupported` | 关闭 | 不写 | 仍拒绝 |

登录失败属于“探针未完成”，不能当成协议不兼容永久关掉 brain。

## 验收

1. 历史白名单组合与 `verified` profile 在探针会失败时仍然允许，且探针不被调用。
2. `26.1120.50957`／`0.171.0-alpha.13.2` 不在白名单内；探针成功才允许，探针不被 semver 区间取代。相邻 alpha 与更新的 Desktop build（例如 `26.1123.91003`）同样不在白名单内。明确的协议错误才关闭 brain 并按该精确版本对缓存。
3. 协议不兼容会写入版本对缓存，同一组合的下一次判定不再调用探针；另一组合不受影响。
4. IPC 不可用与超时不写入缓存，下一次判定会再次调用探针，并且超时路径在预算内返回。预算是 8 秒。
5. 假 Codex 二进制不需要实现 `thread/resume`。记录到的请求序列只有 `initialize`、`initialized`、`thread/start`。stdout banner 与不解码结果时的空／null `result` 仍算成功；`thread/start` 的 null `result` 仍是协议错误。`no rollout found` 不是协议不兼容。生产 Codex 路径、`ipc.sock` 和 Desktop pipe 不会出现在探针环境里。
6. 探针成功不改变 `SettingsProfileSupported`，也不去掉 `NATIVE_COMPATIBILITY_UNVERIFIED` 任务写门禁。
7. 现场对生产二进制的探针、`thread/resume`、模型 turn 与工具集 15 不在本规格的自动测试范围内。运行中的版本变化与 Desktop 未启动时的重新接入见 [0154](0154-desktop-headless-launch-and-version-reattach.md)。本规格的单次判定规则不变。
