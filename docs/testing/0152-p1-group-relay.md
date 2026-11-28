# 0152 P1：本地验收入口

本轮范围为 Codex 群内接力，包含 2026-11-28 批准后明确纳入 P1 的链预算。不包含仓库动作授权和 Claude 执行层。规范由独立的 spec PR #99 管理，本文件只记录实现与验收入口。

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

## 全量门禁

在仓库根目录执行：

```sh
go test ./...
go test -race ./...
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
sh scripts/e2e/puck-e2e.sh \
  -only 0152-A,0152-B,0152-C,0152-P,0152-D,0152-E,0152-F,0152-G,0152-R \
  -json /tmp/0152-only-real.json
```

`-only` 支持单个 ID。单场景运行不能替代全量门禁。每个场景结束后即写一次 JSON 进度，进程结束后写最终结果。结果中的 `checks` 是自动断言，不需要从消息正文猜测是否成功。

## 夹具设计

- `0152-A/B/C/P` 通过包装实际 PuckBridge，单次暂停指定工具回执，确定性地制造忙碌或打断窗口。Brain 和工具调用仍经真实 Agent 协议。fake 与真实 Codex 使用同一个场景及断言。
- `0152-P` 在隔离库中同时准备 conversation inbox 与群 wake，释放正在执行的回合后核对实际投递顺序、wake_log 和 inbox 归属。
- `0152-E` 逐跳给两位 Bot 提供明确的发帖参数，核对每跳的自动接棒唤醒，直到预算阻止下一位。`verdict` 分支由 Bot 自报新结论，仍受 6 跳上限限制；`none` 分支在第二跳停止。单测另以连续自报 `commit` 覆盖虚报产出。多 stopped 链用隔离库 fixture 准备，恢复动作经 Web 请求和实际 Brain 回合完成。
- `0152-F` 的执行线程和目标目录均在临时 fixture。退出群成员和无关 Bot 都要对 `read_thread`、`watch_thread`、`send_turn`、`start_task(referenceThreads)` 获得 `UNAUTHORIZED`。
- `0152-G` 启动真正的 `cmd/relay` 子进程，两次打开同一临时 SQLite。构建完成后才设置未来 NotBefore；Agent 重连时必须仍在截止时间前，队列仍存在且尚未投递，然后由 timer 到期投递。限频窗口的时间推进另由 Go fake clock 单测证明，不用等待真实一分钟。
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
