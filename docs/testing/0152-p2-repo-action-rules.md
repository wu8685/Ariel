# 0152 P2：仓库动作授权验收

规范依据为 `docs/specs/0152-p2-repo-action-rules.md` 的 Approved rev 4。D1–D7 均按已批准方案实现。基线为 `e1c4ad3`，本轮将 schema 与工具集从 14 升到 15。所有测试仅使用隔离 Bot、隔离群、临时数据库和本地 fake `gh`／`git`，不操作真实 GitHub 仓库。

## 验收 ID 与测试映射

以下 Go 测试名均为实际存在的顶层测试名；表中子场景由对应测试的 table／subtest 验证。`internal/puck` 为默认包，契约测试位于 `internal/puck/toolcontract`，G16 位于 `internal/relay`。

### 规则与判定

| ID | 自动断言 | Go 测试 | e2e 场景／check |
| --- | --- | --- | --- |
| R1 | ask 无规则只有一张卡，无自动记录 | `Test0152P2RepoActionAlwaysCardsWithoutRule` | — |
| R2 | full 的 merge 与 tag 同样弹卡 | `Test0152P2RepoActionAlwaysCardsWithoutRule` | `0152-P2-LaurenFlow/full-merge-card`、`tag-still-card-after-merge-rule` |
| R3 | once 不二次弹卡，approved 与一次带后缀唤醒，接受后删除 | `Test0152P2DecisionWakesBrainExactlyOnce` | `0152-P2-LaurenFlow/merge-used-and-ledger-once` |
| R4 | always 的 Bot＋动作＋repo 规则、空设备目录、host、规则签发落库与自动记录 | `Test0152P2RepoRuleMatchesBotActionRepoOnly`、`Test0152P2RuleIssuedAuthorizationPersisted`、`Test0152P2DecisionWakesBrainExactlyOnce` | `0152-P2-LaurenFlow/merge-rule-auto-record` |
| R5 | URL、SSH、PR 链接及大小写规范化，拒绝其它主机与用户信息 | `TestNormalizeRepoTable` | — |
| R6 | 换 Bot 或仓库重新弹卡 | `Test0152P2RepoRuleMatchesBotActionRepoOnly` | — |
| R7 | merge 规则不放行 tag | `Test0152P2RepoRuleMatchesBotActionRepoOnly` | `0152-P2-LaurenFlow/tag-still-card-after-merge-rule`、`second-tag-still-card` |
| R8 | 撤销后恢复弹卡 | `Test0152P2RepoRuleMatchesBotActionRepoOnly` | `0152-P2-LaurenFlow/revocation-restores-card` |
| R9 | 旧设备＋目录 merge 规则不放行仓库动作 | `Test0152P2LegacyCWDRuleNeverApprovesRepoAction` | — |
| R10 | 决定接口忽略伪造作用域，使用冻结对象并复算 action_hash | `Test0152P2DecideIgnoresForgedScope`、`Test0152P2FrozenActionHashChecked` | — |
| R11 | reject 一次唤醒且不建规则 | `Test0152P2DecisionWakesBrainExactlyOnce` | — |
| R12 | expired 一次唤醒 | `Test0152P2DecisionWakesBrainExactlyOnce` | — |
| R13 | 精确别名黑名单报 `REPO_ACTION_UNSUPPORTED` | `Test0152P2ActionWhitelistExactMatch` | — |
| R13b | 普通动作名保持 0138 语义 | `Test0152P2ActionWhitelistExactMatch` | — |
| R14 | 14 无 repo 弹卡，always 拒绝，once 可用，旧解码器与旧措辞不接受新字段 | `Test0152P2LegacyToolsetRepoActionScopeInvalid`、`TestDecodeAuthorizationByToolsetVersion`、`Test0152P2Toolset14EnvelopeOmitsRepoAuthorization` | — |
| R15 | 普通 request_authorization 也是纯决策，无二次卡 | `Test0152P2DecisionWakesBrainExactlyOnce` | — |
| R16 | 旧 start_task、send_turn、deploy 设备目录规则仍自动放行 | `Test0152P2LegacyRulesStillAutoApprove` | 既有 A–K 和 0152 场景继续运行 |
| R17 | 同一来源不同动作两张卡，相同动作幂等 | `Test0152P2SameTurnTwoActionsTwoCards` | — |
| R18 | PR、SHA、tag、target 的类型与边界 | `Test0152P2RepoActionAlwaysCardsWithoutRule`、`TestDecodeAuthorizationByToolsetVersion` | — |

### 状态机与领用

| ID | 自动断言 | Go 测试 | e2e 场景／check |
| --- | --- | --- | --- |
| A1 | 合法迁移与终态拒绝 | `Test0152P2AuthorizationStateMachine` | — |
| A2 | 规则授权在返回前持久化，冻结对象与 TTL，重新布防 | `Test0152P2RuleIssuedAuthorizationPersisted`、`Test0152P2ExpiryTimerPersistsAcrossRestart` | `0152-P2-LaurenFlow/merge-rule-auto-record` |
| A3 | 32 个并发调用只有一个 Forward，其余均 `AUTHORIZATION_USED` | `Test0152P2ConcurrentClaimForwardsOnce` | —；必须带 `-race` |
| A4 | Bot、动作、repo、PR、SHA、tag、target 逐项不符不转发；终态错误无卡，mismatch 建独立 B7 卡 | `Test0152P2ClaimConditions` | — |
| A5 | Forward 前 used 已持久化 | `Test0152P2ClaimBeforeForward` | — |
| A6 | 六种确定未送达码释放，期限不变且能再次领用 | `Test0152P2ReleaseWhitelist` | — |
| A7 | 未知、空码及非白名单码保留 used，返回授权 id 并要求先在 GitHub 核实结果 | `Test0152P2ReleaseWhitelist` | — |
| A8 | fake clock 的截止时刻前 1ms 与相等边界，批准就地过期 | `Test0152P2ExpiryBoundaryFakeClock` | — |
| A9 | 撤销使未用授权过期，撤销／领用并发只有两种合法次序 | `Test0152P2RevokeBetweenIssueAndUse` | —；必须带 `-race` |
| A10 | release 仅匹配本次 claim_token | `Test0152P2ReleaseOwnTokenOnly` | — |
| A11 | 原始空码经 fromResult 映射后仍不释放 | `Test0152P2ReleaseWhitelist`、`Test0152P2ClaimBeforeForward` | — |

### 唤醒、时钟与群来源

| ID | 自动断言 | Go 测试 | e2e 场景／check |
| --- | --- | --- | --- |
| W1 | 五个事务注入点整体回滚，卡／规则／唤醒均不变，5 秒超时，重试一次唤醒 | `Test0152P2DecideFaultInjectionRollsBackAll` | — |
| W2 | 提交后、pump 前崩溃仍投递一次 | `Test0152P2CrashAfterDecideRedelivers` | `0152-P2-WakeRestart/restart-wake-exactly-once` |
| W3 | 拒绝只 UPDATE 原行，以 2、4、8、16、30 秒退避，接受后删除，无文本回退 | `Test0152P2BrainTurnRejectedKeepsWake` | — |
| W4 | 离线保留，上线投递一次 | `Test0152P2WakeWhileBrainOffline` | `0152-P2-WakeRestart/wake-retained-across-process-exit` |
| W5 | 专用 authorizationEnvelope，无 taskId，按工具集选择措辞 | `Test0152P2AuthorizationEnvelopeTemplate`、`Test0152P2Toolset14EnvelopeOmitsRepoAuthorization` | — |
| W6 | pending／approved 的到期与重启补扫，更早的新行重新布防，不重启时 alarm 队列就地过期 | `Test0152P2ExpiryTimerPersistsAcrossRestart`、`Test0152P2ExpiryTimerAlarmExpiresWithoutRestart` | `0152-P2-ExpiryTimer`；fake clock |
| W7 | 批准与过期竞争只有一条有效结论唤醒 | `Test0152P2ApproveVsExpireRace` | —；fake clock＋`-race` |
| W8 | 25 次授权唤醒旁路所有窗口，不写 wake_log | `Test0152P2AuthorizationWakeBypassesRateLimit` | — |
| W9 | 状态后缀避免丢过期结论，删除未投递批准唤醒 | `Test0152P2WakeKeyStateSuffixKeepsExpiry` | — |
| W10 | 接受后、删除前过期；下次投递过期结论，不能领用或转发 | `Test0152P2ExpiryAfterAcceptedTurnBeforeWakeDelete` | —；fake clock＋`-race` |
| W11 | 在途失败回队时原批准行已删除，不能 INSERT 复活 | `Test0152P2ExpiryDuringInFlightRejectedTurn` | —；fake clock＋`-race` |
| W12 | 批准已投递、领用前过期，直接报过期，无新卡或 Forward | `Test0152P2ExpiryAfterDeliveryBeforeClaim` | —；fake clock＋`-race` |
| G-X1 | 仓库、普通及规则签发授权冻结群／链／消息来源 | `Test0152P2AuthorizationFreezesGroupContext`、`Test0152P2RuleIssuedAuthorizationPersisted` | `0152-P2-LaurenFlow` 的授权与群产物 |
| G-X2 | stopped 链仍投递；发消息，无 @、无新链、无 hop／idle_hops 增量 | `Test0152P2AuthorizationWakeOnStoppedChain` | `0152-P2-LaurenFlow/stopped-chain-wake-delivered`、`stopped-chain-message-without-hop-or-chain` |
| G-X3 | 不并入同群另一条 active 链 | `Test0152P2AuthorizationWakeDoesNotJoinUnrelatedChain` | — |

### 执行层 B7

| ID | 自动断言 | Go 测试 | e2e 场景／check |
| --- | --- | --- | --- |
| G1 | full 无 id 时不 Forward，生成 B7 卡 | `Test0152P2ExecutionGuardRequiresRepoAuthorization` | `0152-P2-LedgerInvariant/b7-card-before-execution` |
| G2 | 一致授权只转发一次且变 used | `Test0152P2ExecutionGuardRequiresRepoAuthorization` | `0152-P2-LaurenFlow/merge-used-and-ledger-once`、`tag-used-and-ledger-once` |
| G3 | 第二次使用报 USED、原 id、零新卡／转发 | `Test0152P2UsedAuthReturnsErrorNotB7Card` | — |
| G4 | merge 授权不能运行 tag／release | `Test0152P2ExecutionGuardRequiresRepoAuthorization`、`Test0152P2ClaimConditions` | — |
| G5 | send_turn、自动并入、目标重建与现有任务幂等路径 | `Test0152P2ExecutionGuardRequiresRepoAuthorization` | — |
| G6 | 普通 prompt 的 0138 回归，handoff 历史不参与 B7 | `Test0152P2ExecutionGuardRequiresRepoAuthorization`、`TestB7HistoricalPromptsFalsePositiveRate` | 既有全量场景 |
| G7 | 跨 PR、repo、Bot 复用不能执行 | `Test0152P2CrossAuthorizationReuse`、`Test0152P2ClaimConditions` | — |
| G8 | 命令族与 shell 切分表；仅明确形态可满足；附件只拒绝（含命令串联）；拒绝有歧义的重复 repo、PR、SHA、HTTP 方法参数 | `TestB7CommandParserTable` | —；必须带 `-race` |
| G9 | 动词＋对象正反例，testdata 历史负例误报为零 | `TestB7NaturalLanguageIntents`、`TestB7HistoricalPromptsFalsePositiveRate` | — |
| G10 | B7 不查目录规则，always 被拒 | `Test0152P2GuardSkipsDeviceDirRules` | — |
| G11 | 冻结 JSON 保留 repoAuthorization | `Test0152P2FrozenArgumentsKeepRepoAuthorization` | — |
| G12 | 每条 mutation 与不同的 used 授权一一对应，cwd 在隔离 workspace，含普通 repo 与 B7 | `TestRepoLedgerMatchesEachUsedAuthorizationOnce`、`TestRepositoryCommandsRunOnlyInExecutionThreads` | `0152-P2-LedgerInvariant/every-mutation-has-used-auth`、`b7-used-and-ledger-once` |
| G13 | 无意图词的改写仍可绕过，固定已知限制 | `TestB7KnownBypassPinned` | — |
| G14 | 重复 start_task 同一已用 id，USED 且不新建卡 | `Test0152P2UsedAuthReturnsErrorNotB7Card` | — |
| G15 | B7 批准仅使用新卡，不领用冻结参数里的原 id | `Test0152P2B7ApprovalDoesNotReclaimOriginal` | `0152-P2-LedgerInvariant/b7-used-and-ledger-once` |
| G16 | 无当前用户决定不能 respond_interaction | `Test0152P2RespondInteractionRequiresUserDecision` | — |
| G17 | release 正式发布说明，附件无批准按钮 | `Test0152P2ReleaseCreateCardCopyAndAttachments`；Web 用例 | 手机 Chromium 回归与截图 |

### Schema 与回滚

| ID | 自动断言 | Go 测试 | e2e 场景／check |
| --- | --- | --- | --- |
| S1 | 107 行回填、旧规则不变、CHECK、consumed→used、完整性 | `TestMigrate14To15PreservesRulesAndEnforcesCheck` | — |
| S2 | 基线拒绝 DB15，文件 digest 不变，恢复 DB14 后旧 Relay 读写成功 | — | `0152-P2-Rollback/db14-online-backup`、`db15-created`、`baseline-rejects-db15-without-rewrite`、`restore-db14-baseline-read-write` |
| S3 | 独立 Relay 进程退出／再启动，保留唤醒，Agent 重连后 Brain 接受一次 | `Test0152P2CrashAfterDecideRedelivers` | `0152-P2-WakeRestart/wake-retained-across-process-exit`、`restart-wake-exactly-once` |
| S4 | fresh、13→15、14→15 的全库 sqlite_master、index_list、FK 完全一致；13 fixture 不含 14 的群接力表 | `TestSchemaFreshEqualsMigrated15` | — |
| S5 | 每个迁移注入点含 DROP／RENAME 之间整体回滚，重开可迁移 | `TestMigrate14To15FaultInjection` | — |
| S6 | 在途 pending／approved 过期，decision 写 schema_upgrade，删除 Bot／execution 无唤醒 | `TestMigrate14To15ExpiresInFlightAuthorizations` | — |

`Test0152P2ExecutionDecisionCrashDoesNotReplay` 另固定 §12.7：执行卡决定与领用提交后崩溃，启动标注「已批准，未执行」，不自动重放。

额外防御回归：`Test0152P2ExecutionGuardRequiresRepoAuthorization/terminal_status_before_same_target_idempotency` 保证已用授权不被同目标任务的幂等分支吞掉；`Test0152P2RejectedExecutionAuthorizationNeverForwards` 保证拒绝执行卡零 Forward。`TestMigrate14To15ExpiresInFlightAuthorizations` 还实际启动 Module，确认 schema_upgrade 不会被启动扫描再写一条 pending_expired。

`Test0152P2DecisionDoesNotDeadlockDelete` 与 `Test0152P2DecisionDoesNotDeadlockClose` 在占用唯一 SQLite 连接后排入写者，覆盖 decide 异步投递与 lifecycle 写锁的交错；二者都有 5 秒超时并必须在 `-race` 下通过。`Test0152P2AuthorizationWakeDoesNotReuseReviewTask` 固定「先 review、后批准 merge」：授权唤醒使用独立来源 id，领用、bootstrap、turn.start 各发生一次，重放不再次转发。对应 fake／真实场景为 `0152-P2-ReviewThenMerge`。场景接受 spec §5.4 路径 1 的独立 task，以及路径 6 在 review task 上的 `send_turn`；两者都要求授权 used 且 mutation 账本恰好一次，独立 task 数不是路径 6 的验收条件。`TestP2ReviewMergeAcceptsAuthorizedStartTaskOrSendTurn` 固定这一分流。

## 工具契约与 Web

QA 阶段 6 的群聊兜底由 `Test0152P2AuthorizationTurnGroupNoticeSurvivesBrainReply` 覆盖空正文、占位正文、普通正文和 `PUCK_SILENT`。提示使用 `authorization-notice:<id>` 独立消息，重复处理仍只有一条；`Test0152P2AuthorizationTurnGroupNoticeUsesFrozenOrigin` 验证只投到授权行冻结的群，不新开链、不产生唤醒。fake 场景 `0152-P2-ApprovedWithoutExecution` 的 `unclaimed-group-notice-visible-once` 检查回合结束后这条提示仍在群内。

- `Test0152P2ToolsetDefinitionSnapshots` 固定每个版本完整动态工具定义的 SHA-256，包含描述与 schema。1–14 的值直接来自本地 Git 对象 `e1c4ad3` 的独立源码构建；15 为本实现的新快照。不是用 15 的定义覆盖旧版本。
- `TestDecodeAuthorizationByToolsetVersion` 验证新字段与正式 repoAuthorization；14 的未知字段仍被严格拒绝。`Test0152P2Toolset14EnvelopeOmitsRepoAuthorization` 验证旧系统上下文与授权信封。
- `web/src/puck/PuckWorkspace.test.tsx` 验证仓库与 B7 字段、固定说明、批准等待执行、附件按钮、规则主机／创建时间／旧规则标记。
- `web/e2e/puck-repo-authorization.spec.ts` 使用隔离 WebSocket、390×844 viewport、touch 的无头 Chromium；同时验证按钮行为、实际决定参数、卡片不溢出和截图基线。这是浏览器 viewport／touch 验收，物理 iPhone／Safari 留待复验。
- `npm run generate:protocol` 同时生成通用协议与 `puck-authorization.d.ts`。授权 cardJSON／规则仍通过原 response 传输，不虚构新的 WebSocket 事件。

## e2e 运行方式

P2 场景均在 UI 场景前按下表顺序串行执行。原有四个规格场景之外，增加 QA 要求的执行路径、未执行提示与故障注入回归；fake 和真实档使用相同的不变量。

| 场景 | 核对内容 |
| --- | --- |
| `0152-P2-LaurenFlow` | 隔离 Dev-P2／QA-P2 与群；merge always、tag once、第二个 PR 命中规则、第二个 tag 仍弹卡、撤销后重新弹卡，以及 stopped 链投递。 |
| `0152-P2-ReviewThenMerge` | 先 review 再批准合并；允许独立 start_task 或同一 review task 的合法 send_turn，均要求授权 used、merge 恰好一次。 |
| `0152-P2-ReviewThenSendTurn` | 明确走 send_turn，验证统一转发漏斗领用授权，账本恰好一次且批准唤醒已删除。 |
| `0152-P2-ApprovedWithoutExecution` | 授权回合不发起执行；卡片及独立群提示可见，授权仍 approved、账本无新增、无自动重试。 |
| `0152-P2-LedgerInvariant` | B7 批准与重放、未批准执行负控制，以及整个隔离栈账本与 used 授权一一匹配；一行授权不能覆盖两次执行。 |
| `0152-P2-ClaimRevocation` | 对已有 used 回执和签发规则消失的授权做负控制，领用被拒绝且无额外账本条目。 |
| `0152-P2-ReleaseRecovery` | DEVICE_OFFLINE 后可重试；OUTCOME_UNKNOWN 后保留 used，重放不得再次执行。 |
| `0152-P2-ExpiryWake` | 批准后推进 fake clock 使授权过期，检查过期唤醒、错误码及零执行。 |
| `0152-P2-ExpiryTimer` | 不重启、不主动访问授权行，由到期 alarm 处理过期并投递结果。 |
| `0152-P2-Rollback` | 用 `e1c4ad3` 的 DB14 在线备份升级 DB15；旧二进制拒绝且 digest 不变，恢复备份后旧 Relay 可读写。 |
| `0152-P2-WakeRestart` | 保留已拒绝 decision 与持久唤醒；关闭 Agent、重启独立 Relay，Agent 上线后观察一次 Brain 接受与队列删除。 |

WakeRestart 按场景中每个参与 Bot 分别核对期望的已接受回合数，并按 wake key 前缀拒绝额外唤醒；目标授权仍严格要求恰好一次。内存观察回调携带可信 assistant 归属，不新增协议、日志或持久化字段；`TestP2WakeRestartCountsOnlyTargetBrain` 与 `TestBrainHostObservesAcceptedTurnAssistantScope` 验证作用域、拒绝回合不计数和既有无作用域观察的兼容性。修复前的全量证据没有记录多余 wake 的 Bot 归属；保留该不确定性后，在旧版观察逻辑上补结构化归属并串行复现 30 次，未复现失败，不能臆测多余 wake 全属于其它 Bot。加强后的场景另做重插变异，要求 Go 与 fake e2e 同时变红，再在固定 HEAD 上串行运行 20 次。

当前实现 `8d1493efe4e26def64e49cb877afdbb8cb88e636` 已完成上述负控制及恢复验证，随后串行运行 WakeRestart 20 次，全部通过，每次两项 check 均为 PASS。证据位于 `wakerestart-x20/stage6-8d1493e-20261129-155220/`：每轮保存完整 log、JSON、退出码与元数据；核对了前后 HEAD 相同、工作树干净、相邻命令不重叠。该结果覆盖阶段 6 群提示修复后的实现，最终全量门禁仍在最后文档提交后独立执行。

既有 `0152-R` 继续专门覆盖 DB13／DB14：DB13 二进制为 `1a8612ad`，升级二进制固定为 `e1c4ad3`，保留原 `schema14` 与 `old-rejects14-without-rewrite` 检查。新的 DB14／DB15 边界交给 P2-Rollback。

fake 与真实 Codex 使用同一套本地 fake `gh`／`git`。工具只加入隔离 Agent 的 PATH，不修改系统 PATH。账本保留完整 argv、cwd，以及允许的 GH_REPO／GH_HOST；不记录凭据变量。git 的 push／创建 tag／merge 仅记录后返回成功，普通子命令跳过包装目录寻找真实 git。fakecodex 只有执行线程能调用这些命令，Brain 提示不会直接写账本。

`TestGitInterceptionTable` 包含 `git -C`、`-c`、`--git-dir`、`--work-tree` 后的写操作；`TestRealGitLookupSkipsOwnExecutable` 用文件身份排除包装器自身，避免相对 argv[0] 导致递归执行。`TestClientCallTimeoutDoesNotReplayMutation` 确认 harness 超时不会自动重放决定请求。`TestP2LaurenRejectReturns` 固定完整 fake Lauren 流程，第二次 tag 的 id 与 pending 状态在同一次读取中取得。

`TestB7CommandParserTable` 另外覆盖绝对可执行文件路径、`env`／`command`／`sudo` 前缀、git 的 `-C`／`-c`／`--git-dir` 全局选项，以及不可静态解析的命令替换；这些仓库写形态都必须至少触发 B7 卡。`TestB7HistoricalPromptsFalsePositiveRate` 当前读取 42 条样本，其中 26 条来自本机 Codex 命令历史脱敏提取的只读命令形态，其余为合成负例；样本只保留命令形态，不包含凭据、消息正文、设备标识或本机路径，误报率必须为 0。

真实 Codex 档的 harness 将 `gh`／`git` 固定在隔离 tool-bin，两个 fixture remote 都指向隔离 bare 仓库；执行线程 preflight 验证 PATH、空 GitHub token、临时命令 HOME／CODEX_HOME／GH_CONFIG_DIR 和本地 remote，失败即硬失败。app-server 仍使用原模型 HOME，不复制认证或记忆文件。UI 为无头 Playwright。P2 检查只比较账本、卡片数、授权状态、唤醒数和群消息数，不比较模型正文。

Walk 于 10:41 选定方案 1：真实 e2e 照旧读取用户全局 Codex 指令，不复制 Magpie 配置、认证、记忆或任何 secret。命令环境 preflight 的通过不等于全局指令已隔离；真实场景中的模型可能选择不同工具路径，仍以账本、授权行与转发事实判定，不放宽断言。

定向运行示例（`$E` 为调用方提供的证据目录）：

```sh
sh scripts/e2e/puck-e2e.sh -fake \
  -only 0152-P2-LaurenFlow,0152-P2-LedgerInvariant,0152-P2-Rollback,0152-P2-WakeRestart \
  -json "$E/p2-focused.json"
```

## 提交后的最终门禁

在同一个最终 HEAD 上按下列顺序串行执行；首轮失败结果保留，修复、提交后重新执行。每条命令保存开始时间（Asia/Shanghai）、耗时、退出码、前后 HEAD／工作树状态 JSON 与完整 log。

```sh
go test -count=1 ./...
go test -race -count=1 ./...
go test -race -count=1 ./internal/puck/... ./internal/relay/... \
  -run 'Test0152P2|TestB7|TestMigrate14To15|TestSchemaFreshEqualsMigrated15|TestNormalizeRepoTable|TestDecodeAuthorizationByToolsetVersion' -v
go test -race -count=1 ./internal/desktopagent ./cmd/puck-e2e/... \
  -run 'TestAppServerBootstrapCanonicalizesSymlinkedWorkspace|TestAppServerBootstrapRetainsOriginalDirectoryWhenCanonicalizationFails|TestHarness|TestRepositoryPreflight' -v
go vet ./...
(cd web && npm ci && npm test && npm run build)
(cd web && npm run test:ui -- puck-repo-authorization.spec.ts)
sh scripts/e2e/puck-e2e.sh -fake -ui -keep -timeout 90m -json "$E/fake.json"
sh scripts/e2e/puck-e2e.sh -llm-retries 2 -ui -keep -timeout 120m -json "$E/real.json"
```

`-keep` 只保留隔离产物，便于在运行后只读核对账本和授权行，不改变场景断言。最终报告分别列出 merge／tag 条目数、used 行数、不匹配数和重复数；真实档还核对执行线程 preflight 的每项布尔结果。

## 发布与回滚边界

先备份 DB14，按先 Relay、后 Agent 的顺序发布，最后轮换在线主机大脑到工具集 15。升级将全部在途授权过期；等待 decision 结果的大脑收到 schema_upgrade 结论。Relay 已升级但 Agent 仍为 14 时，不向旧大脑发送 repoAuthorization 指令；直接执行 merge／tag 仍会生成 B7 卡。全部在线主机广告并轮换到 15 后窗口才结束。

回滚必须恢复 DB14 在线备份。备份点之后新增的仓库规则、授权记录和授权唤醒随 DB15 一起丢弃；不能用旧二进制直接打开 DB15，也不提供就地降级。

## 已知限制与待办

1. B7 只看 Relay 能看到的 prompt／text，Full 模式下是尽力检测。别名、脚本、混淆、环境变量拼接和不含动词＋对象的指令仍可能绕过；G13 固定这一限制。GitHub 分支保护、tag 保护和最小权限凭据是外部硬边界。
2. 仓库规则不绑定设备，同 Bot 在不同主机的同名克隆上均适用；host 仅展示来源。
3. 仓库只做 github.com 字面规范化，不查询存在性、改名或转移；不支持 GHE。
4. remote 隐含仓库的 git tag／push、merge 后 push、单独 push main／master 只能弹 B7 卡，不能由 repo 授权满足。卡片显示仓库未知。
5. 回合已接受、唤醒尚未删除且未过期时崩溃，可能重投；按 authorizationId 去重。used／expired 后再次执行分别报 USED／EXPIRED，不弹卡；过期批准不能因回队而复活。
6. respond_interaction 仍要求当前用户决定，Brain 不能自行批准。
7. 执行卡决定与执行间崩溃不自动重放，保留启动标注；不能把传输回执当作 GitHub 操作完成证明。
8. 执行类授权到期不发唤醒；只有 card 签发的 decision 到期发过期唤醒。
9. D5 待办：Walk 创建并配置一个真实 GitHub 沙箱仓库及仅限该仓库的凭据后，部署前另跑一次并补记结果。该运行不属于本任务，也不以 fake／真实 Codex 加本地账本的结果代替。
10. 物理 iPhone／Safari 交互与布局留待用户复验；本轮自动 UI 证据来自无头 Chromium。

<!-- P2-ABLATION-TABLES -->

## QA 守卫变异

固定实现 `8d1493efe4e26def64e49cb877afdbb8cb88e636`；五类守卫共六个独立删除实验。每项均有 Go 行为红、指定 fake check 红、恢复后的 Go 与同场景 fake 绿。下表 argv 以省略号缩写重复的 fixture 参数，完整 argv 保存在同目录账本摘要。计数均取实际记录，不读取模型正文。

| 守卫 | 变异方式 | 变红 Go 测试 | 变红 e2e check | 账本违规／缺失摘要 | 恢复后结果 | 是否跑 fake e2e（场景名） | 证据日志名 |
| --- | --- | --- | --- | --- | --- | --- | --- |
| 仓库动作强制规则或卡片 | 无规则时伪造 approved／rule 结果；Full 与旧设备目录规则回归同时检查 | `Test0152P2LegacyCWDRuleNeverApprovesRepoAction`、`Test0152P2RepoActionAlwaysCardsWithoutRule` | `first-merge-card` | `gh pr merge 27 -R sandbox/lauren --squash --match-head-commit <fixture-sha>` 1 条；没有用户批准或匹配规则 | Go 与 fake 均 PASS | 0152-P2-LaurenFlow | qa-mutations-8d1493e/01-rule-card-required/verification.log |
| 原子领用 used_at 与规则 EXISTS | 移除 used_at IS NULL 和规则存在性条件 | `Test0152P2ClaimRejectsApprovedRowWithUsedReceipt`、`Test0152P2ClaimRequiresRuleAfterDeleteWithoutRevoke` | `claim-race-has-no-ledger` | `gh pr merge 50 -R sandbox/claim …` 与 `gh pr merge 51 -R sandbox/claim …` 各 1 条；分别使用已有 used 回执的行及已失去签发规则的授权 | Go 与 fake 均 PASS | 0152-P2-ClaimRevocation | qa-mutations-8d1493e/02-atomic-claim/verification.log |
| 释放白名单 | 将 ReleaseAllowed 改为始终允许 | `Test0152P2ClaimBeforeForward`、`Test0152P2ReleaseWhitelist` | `release-unknown-keeps-used`、`release-unknown-replay-rejected` | `gh pr merge 53 -R sandbox/release-unknown …` 2 条，只对应 1 行 used 授权；OUTCOME_UNKNOWN 后重放造成重复执行。正常对照 merge 52 为 1 条 | Go 与 fake 均 PASS | 0152-P2-ReleaseRecovery | qa-mutations-8d1493e/03-release-whitelist/verification.log |
| B7 位于 Full 之前 | 禁用 EvaluatePolicy 的 B7 分支 | `Test0152P2ExecutionGuardRequiresRepoAuthorization`、`Test0152P2GuardSkipsDeviceDirRules` | `b7-card-before-execution` | `gh pr merge 31 -R sandbox/b7-ledger …` 1 条，used 授权 0 行；未经批准转发 | Go 与 fake 均 PASS | 0152-P2-LedgerInvariant | qa-mutations-8d1493e/04-b7-before-full/verification.log |
| 事务 outbox 与到期定时器 | 分别禁用决定事务入队、到期 alarm 通知 | `Test0152P2CrashAfterDecideRedelivers`、`Test0152P2DecideFaultInjectionRollsBackAll`、`Test0152P2DecisionWakesBrainExactlyOnce`；`Test0152P2ExpiryTimerAlarmExpiresWithoutRestart`、`Test0152P2ExpiryTimerPersistsAcrossRestart` | `approve-always-wake`；`timer-expired-wake` | outbox：merge 27 为 0 条，授权停在 approved，群消息数保持 1，批准结果未回到大脑；timer：merge 49 为 0 条，预期过期唤醒未到达。此项暴露的是缺失唤醒，没有伪造未经批准执行 | Go 与 fake 均 PASS | 0152-P2-LaurenFlow、0152-P2-ExpiryTimer | qa-mutations-8d1493e/05a-outbox/verification.log；qa-mutations-8d1493e/05b-expiry-timer/verification.log |

重复投递负控制另列于守卫变异表：接受回合后用 Upsert 代替 DELETE，`restart-wake-exactly-once` 失败，目标授权接受 6 次（期望 1），恢复 Go 与 fake 均通过。Go 红测试：`Test0152P2AuthorizationDeliveryUsesFrozenPendingWake`、`Test0152P2ExpiryAfterAcceptedTurnBeforeWakeDelete`、`Test0152P2ExpiryDuringInFlightRejectedTurn`。证据：`qa-mutations-8d1493e/06-wake-reinsert/verification.log`。
