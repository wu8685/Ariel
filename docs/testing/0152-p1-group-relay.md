# 0152 P1：本地验收入口

本轮范围为 Codex 群内接力。2026-11-28 Walk 选择方案 A，§8 链预算并入 P1，schema 14 包含 `group_relay_chains`，§14.4 与 §14.6 的链字段属于 P1 验收。P2 只剩 0138 仓库动作授权规则（§9、§14.9）；Claude 执行层属于 P3。规范依据为 `spec/0152-puck-group-relay@c9beb29`，由独立的 spec PR #99 管理，本文件只记录实现与验收入口。

## 行为与测试映射

| 规范 | 自动断言 | 测试入口 |
| --- | --- | --- |
| §5.1、§14.2(a) | 群 @ 写入持久队列，不能打断正在执行的私聊；结束后只投递一次 | `Test0152GroupMentionsQueueWithoutInterruptingConversation`；`0152-A` |
| §5.2 | 投递时现取最近 40 条群历史，带作者和消息来源，不注入私聊 memory | `Test0152GroupHistoryUsesLatestFortyWithoutDirectMemory` |
| §5.3、§14.3 | 名称最长匹配、精确 ID、自 @、重复 @、多人 @、无 @、负责人回退与开关 | `Test0152MentionBoundaries`、`Test0152MentionsUseLongestNameWithoutRequiredSpace`、`Test0152SettingsAndConversationSourceIsolation`；`0152-D` |
| §5.4、§6.1 | 未发帖的群 wake 被私聊打断后保留原 wakeId 回队；已发帖不重排；重复调用只返回第一次 receipt | `Test0152GroupPostIdempotentAndInterruptRequeue`；`0152-B`、`0152-C` |
| §5.4、§10 | 空闲时先投递 conversation inbox，再投群 wake | `Test0152ConversationInboxPrecedesGroupWake`；`0152-P` |
| §6.1 | toolset 14 才声明 `post_group`；Unicode 长度、成员资格、output 枚举校验；返回实际 wakeId | `Test0152PostGroupVersionGate`、`Test0152PostGroupBoundsAndMembership`、`Test0152TaskWakePostReturnsActualWakeID` |
| §6.3、§14.5 | 同群跨 Bot handoff 仅附链接；外群的显式引用及正文引用拒绝；跨 Bot watch / send 拒绝 | `Test0152CrossBotHandoffReadOnlyAndMembership`；`0152-F` |
| §7、§14.7 | schema 13→14 正常迁移；重建 inbox 后注入失败，version 和旧行逐字不变 | `Test0152SchemaMigrationAtomicity` |
| §8、§14.4 | 6 跳或连续 2 跳无产出停止；同时命中只发一条 @Walk；自报有产出也不能越过上限 | `Test0152ChainStopsOnceAndOwnerReplyResets`；`0152-E` |
| §8 | stopped 链不继续投递已排队的群 @；单条无歧义回复复位，多条须唯一指认 | `Test0152StoppedChainDoesNotDeliverQueuedMention`、`Test0152MultipleStoppedChainsRequireUniqueOwnerReply`；`0152-E` |
| §8 的唯一指认边界 | 完整 chainKey 优先于 issue 简写；`#1` 不匹配 `#10`，不同仓库的同号 issue 不混淆 | `Test0152OwnerReplySelectsExactChainBeforeIssueShorthand` |
| §8、§10、§14.6 | 群窗口独立于任务窗口，第 21 条延期且不丢；NotBefore 到期及重启重新布防 | `Test0152GroupWindowIndependentOfTaskWindow`、`Test0152FutureWakeRearmsAfterRestartWithFakeClock` |
| §10、§14.6 | Agent 离线入队，独立 Relay 进程退出后重启，wake 与 stopped 链字段不变，重连一次投递 | `0152-G` |
| §13、§14.7 | 基线旧 Relay 拒绝 DB14；恢复在线 DB13 备份后，旧 Relay 能读写群消息 | `0152-R` |
| §14.8 | 群回合 `start_task` 自动 watch；任务结论返回原群；同 ID 私聊消息不能导致跨来源路由 | `Test0152ExecutionWatchReturnsToGroupWithoutIDCollisionLeak`、`Test0152StartTaskSeparatesCollidingMessageSources` |
| §14.8 的持久化边界 | 执行任务与群来源证明同事务保存；来源写入失败不留下半成品 | `Test0152TaskOriginCommitsWithTask` |
| §5.4 的并发边界 | 被打断回合的延迟 tool call 不得借用新回合身份发帖 | `Test0152StaleGroupToolCallCannotPostFromNewConversation` |

## §14.4／§14.6 链预算逐条验收（P1 补验 a–g）

下表中 Go 测试均有自动断言；e2e 列使用实际场景 ID 和 JSON `checks[].name`。主验收允许由 Go 单测与 e2e 共同覆盖，不把真实模型未运行的产出类型写成已实测。

| 条目 | 自动断言与 Go 测试名 | e2e 场景 ID／check 名 |
| --- | --- | --- |
| a．§14.4 第 1 条：6 跳后禁止接棒 | `Test0152ChainBudgetSuppressesFurtherPosts/commit`：逐跳核对状态、跳数、来源与接棒次数；第 6 跳 stopped；使用新的回合身份再次 `post_group`，receipt 的 mentions 为空，所有成员均未唤醒、无 inbox／wake 残留、链字段不变；停链通知恰好 1 条且正文恰好含 1 次 `@Walk`。重复工具调用复用第一次 receipt | `0152-E`：`verdict-hop-6-delivery`、`verdict-stops`、`verdict-one-owner-notice`；停链后新的工具调用由左侧单测覆盖 |
| b．§14.4 第 2 条：连续无产出／双限同时满足 | `Test0152ChainBudgetSuppressesFurtherPosts/none`、`/both_limits_at_six`：2 次 none 停止；默认 cap=6 时第 5、6 跳 none，同时命中两个限制，仍只有 1 条含 `@Walk` 的通知。保留 `Test0152ChainStopsOnceAndOwnerReplyResets/both_limits` 的 cap=2 边界 | `0152-E`：`none-hop-2-delivery`、`none-stops`、`none-one-owner-notice` |
| c．§14.4 第 3 条：自报产出夹具 | `Test0152ChainBudgetSuppressesFurtherPosts/commit`、`/pr_state`、`/verdict`、`/alternating`：两位 Bot 交替接棒，每一跳实际存入指定 output；前 5 跳 active，第 6 跳 stopped，idle 始终为 0，只通知 Walk 一次。`/productive_resets_idle` 另证实有产出会清零 idle | `0152-E`：`verdict-hop-1-delivery` 至 `verdict-hop-6-delivery`、`verdict-stops`、`verdict-one-owner-notice`；真实 Codex 覆盖 verdict，commit／pr_state／混合自报由确定性 Go 测试覆盖 |
| d．§14.4 第 4 条：唯一指认后从当前一跳续跑 | `Test0152OwnerResumeContinuesCurrentHop/named_with_mention`、`/named_without_mention`、`/issue_without_mention`：只复位选中链，两个计数清零；有 @ 只投目标，无 @ 只投 last assistant；pending 的 source message 与 wake task key 必须属于当前 Walk 回复；下一次 post 在原链计为 hop=1、idle=1，其它 stopped 链逐字段不变。`Test0152ResumeNeverReplaysStoppedQueuedMentions` 证明旧 fanout wake 不重放；精确匹配边界仍由 `Test0152OwnerReplySelectsExactChainBeforeIssueShorthand` 覆盖 | `0152-E`：`verdict-unique-chain-reset`、`none-unique-chain-reset`；当前来源与续跑后的第 1 跳由左侧单测覆盖 |
| e．§14.4 第 5 条：不带 @ 的模糊回复 | `Test0152OwnerResumeContinuesCurrentHop/single_unmentioned`：唯一 stopped 链复位，只唤醒 last assistant。`Test0152AmbiguousOwnerReplyPromptsOnceWithoutResuming`：两条 stopped 链逐字段不变，无任何 inbox／wake／成员唤醒；恰好 1 条 `relay_clarify`，含 `@Walk` 和点名 chainKey 的提示；重复提交同一消息仍只有 1 条 | `0152-E`：`verdict-owner-reset`、`none-owner-reset`、`verdict-ambiguous-stays-stopped`、`none-ambiguous-stays-stopped` |
| f．§7.2／§8 开关（补充 §14.3） | `Test0152RelaySwitchesAllowInflightCompletionWithoutEnqueue/global`、`/group`、`/both`：先启动群回合，再关闭开关；新的用户 @ 与在途 `post_group` 都只落消息，不增加唤醒、inbox 或队列；原回合完成并持久化 receipt，无 interrupt | `0152-D`：`group-disabled`；全局开关及在途回合完成由左侧单测覆盖 |
| g．§14.6 最后一条：链字段与 stopped 状态跨进程保持 | `Test0152RestartChainChecksDetectEveryFieldChange`：分别改坏 key／hop／idle／status／last message、增删链或模拟读取失败，逐字段 check 必须失败。实际持久化由右侧独立 Relay 进程重启验收 | `0152-G`：`restart-chain-count`、`restart-chain-key`、`restart-hop-count`、`restart-idle-hops`、`restart-status`、`restart-last-message-id` 比较 active 与 stopped 两条链；保留 `stopped-chain-survives`。重连、到期推动投递并额外等待后，`stopped-after-delivery-chain-count`、`stopped-after-delivery-chain-key`、`stopped-after-delivery-hop-count`、`stopped-after-delivery-idle-hops`、`stopped-after-delivery-status`、`stopped-after-delivery-last-message-id` 再次比较 stopped 链，`stopped-wake-not-delivered` 断言该链排队 wake 被清理且 wake_log 为 0 |

§8 的“不再 @ 别人也计跳”另由 `Test0152UnmentionedPostConsumesChainBudget` 覆盖。§14.6 的队列持久化、离线重连与限频验收保持原断言：`Test0152GroupWindowIndependentOfTaskWindow`、`Test0152FutureWakeRearmsAfterRestartWithFakeClock`，以及 `0152-G` 的 `offline-durable`、`process-exit-preserves-wake`、`not-before-blocks-early`、`reconnected-exactly-once`。

本轮补验的群链实现已存在，新增断言首次直接通过；随后临时取消预算、制造重复通知、破坏恢复复位／多链判定／提示／开关，实际运行并确认对应测试失败，再还原实现。停链再次发帖同时检查持久 receipt，避免“先错误入队再被投递层清除”掩盖问题。重启 check 先有红测再实现，并在隔离 e2e 中注入错误 reactivation 验证投递后的状态断言。故障注入不进入提交，生产实现保持原样；原始失败、还原后的绿测与最终 HEAD 门禁分别留证。

## 全量门禁

在仓库根目录执行：

```sh
go test -count=1 ./...
go test -race -count=1 ./...
go vet ./...
```

前端：

```sh
cd web
npm ci
npm test
npm run build
```

无头集成验收：

```sh
sh scripts/e2e/puck-e2e.sh -fake -json /tmp/0152-fake.json
sh scripts/e2e/puck-e2e.sh -llm-retries 2 -json /tmp/0152-real.json
```

两个命令都运行完整场景列表。`-ui` 是可选的无头 Chromium 验收；未指定时 `UI` 明确标记为 `skipped`。真实验收使用无头 Codex app-server，不连接 Desktop IPC，不打开图形窗口。模型相关软场景可能产生 `soft_fail`；应保留原始结果，不能改成通过。`-llm-retries` 沿用现有 runner 对场景 D 的重试规则，不自动重试 0152 的硬断言。

仅复现本轮场景：

```sh
sh scripts/e2e/puck-e2e.sh -fake \
  -only 0152-A,0152-B,0152-C,0152-P,0152-D,0152-E,0152-F,0152-G,0152-R \
  -json /tmp/0152-only-fake.json
sh scripts/e2e/puck-e2e.sh -llm-retries 2 \
  -only 0152-A,0152-B,0152-C,0152-P,0152-D,0152-E,0152-F,0152-G,0152-R \
  -json /tmp/0152-only-real.json
```

`-only` 支持单个 ID。fake 门禁必须全量运行。P1 补验经 Walk 授权：本轮只修改群／链代码、测试和 0152 场景时，真实 Codex 可运行上述 9 个场景及新增的全部 `0152-*`；若改到 module 通用路径、watcher、store 通用部分、bridge、fakecodex 公共部分或 desktopagent，真实 Codex 必须全量。提交后的 HEAD 重跑门禁，逐项保存命令、开始时间、耗时、退出码与 HEAD；没有 Web 改动时，明确沿用上一轮 Web 单测和构建结果。

每个场景结束后即写一次 JSON 进度，进程结束后写最终结果。结果中的 `checks` 是自动断言，不需要从消息正文猜测是否成功。补验的 focused 单测入口：

```sh
go test -count=1 ./internal/puck -run Test0152 -v
go test -count=1 ./cmd/puck-e2e -run Test0152RestartChainChecksDetectEveryFieldChange -v
```

## 夹具设计

- `0152-A/B/C/P` 通过包装实际 PuckBridge，单次暂停指定工具回执，确定性地制造忙碌或打断窗口。Brain 和工具调用仍经真实 Agent 协议。fake 与真实 Codex 使用同一个场景及断言。
- `0152-P` 在隔离库中同时准备 conversation inbox 与群 wake，释放正在执行的回合后核对实际投递顺序、wake_log 和 inbox 归属。
- `0152-E` 逐跳给两位 Bot 提供明确的发帖参数，核对每跳的自动接棒唤醒，直到预算阻止下一位。`verdict` 分支由 Bot 自报新结论，仍受 6 跳上限限制；`none` 分支在第二跳停止。单测以 `commit`、`pr_state`、`verdict` 三种连续自报及混合自报覆盖虚报产出。多 stopped 链用隔离库 fixture 准备，恢复动作经 Web 请求和实际 Brain 回合完成。
- `0152-F` 的执行线程和目标目录均在临时 fixture。退出群成员和无关 Bot 都要对 `read_thread`、`watch_thread`、`send_turn`、`start_task(referenceThreads)` 获得 `UNAUTHORIZED`。
- `0152-G` 启动真正的 `cmd/relay` 子进程，两次打开同一临时 SQLite。构建完成后才设置未来 NotBefore；Agent 重连时必须仍在截止时间前，队列仍存在且尚未投递，然后由 timer 到期投递。停机前准备非零 hop／idle 的 active 链和 stopped 链，逐字段比较重启前后值；另给 stopped 链准备过期后可被泵处理的旧 wake，证明重连、投递和额外等待不会使其自动恢复。限频窗口的时间推进另由 Go fake clock 单测证明，不用等待真实一分钟。
- 临时认证材料由 harness 自行生成，仅用于 loopback fixture。不读取生产部署凭据。默认结束后清理临时目录；需要保留备份核验时加 `-keep`。

## Schema 与回滚

schema 和 toolset 都是 14，但分别计数。

迁移在一个事务内重建 `bot_inbox`，主键为 `(assistant_id, source, message_id)`；旧行标记为 `conversation`。任务来源同样被区分，防止群消息与私聊消息 ID 撞车导致 `start_task` 幂等键或执行结果串线。内部辅助表：

| 表 | 用途 |
| --- | --- |
| `group_relay_chains` | 链预算、当前状态与最后发言者 |
| `group_message_context` | 群消息与链的关联 |
| `group_posts` | 按 wakeId 持久化第一次成功发帖的 receipt |
| `task_group_context` | 群内启动的执行任务回到原群的来源证明 |
| `puck_settings` | 群接力总开关 |

`brain_wakes` 仍是持久队列。运行中的群回合被私聊打断时，用原 wakeId 和 DedupeKey 回队；`group_posts` 已有成功 receipt 的回合不回队。群投递使用独立窗口和可注入时钟，最早的可投递 `NotBefore` 只设置一个 timer。回合结束和设备上线负责事件驱动投递。

真实回滚入口：

```sh
sh scripts/e2e/puck-e2e.sh -fake -only 0152-R -keep \
  -json /tmp/0152-rollback.json
```

此场景从 Git 对象 `1a8612adaedffa05317fccfcf20c48608648251d` 导出源码并构建旧 Relay，不需要 fetch 或访问远端。演练顺序：

1. 启动旧 Relay，在运行期间使用 SQLite `VACUUM INTO` 生成 DB13 备份。
2. 记录备份 SHA-256，停止旧进程，用当前 Relay 将工作库升级为 14。
3. 停止当前进程，再用旧 Relay 尝试打开 DB14；验证 Puck 返回 `PUCK_UNAVAILABLE`，库版本和文件 SHA-256 不变。
4. 停止旧进程，恢复 DB13 备份，确认版本为 13，重新启动旧 Relay。
5. 在旧 Relay 下发送并读回隔离群消息。

旧 Relay 的 HTTP 服务可以继续启动，但 Puck 模块拒绝 DB14；不能把“HTTP 端口能连接”误判为兼容。没有就地 14→13 降级迁移。

加 `-keep` 后，备份位于结果 `isolation.root` 下的 `rollback/db13-backup.db`，校验和在 `online-backup13` check 中。恢复会丢弃备份点之后的 DB14 写入，这是规定的回滚语义。演练只操作临时目录，不部署或重启任何已有 Ariel 服务。
