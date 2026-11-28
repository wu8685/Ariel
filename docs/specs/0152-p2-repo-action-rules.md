# 0152 P2：仓库动作授权规则（合并与打 tag）详细设计

- 状态：Draft，等待 Walk 批准（§10 的决策点需要 Walk 选定后才开工）
- 日期：2026-11-28
- 基线：`main@e1c4ad3ac0b5c9c7ffda285f9ff261bf8bc12dae`（`storeSchemaVersion` 14，`toolcontract.Version` 14，生产已上线）
- 上位文档：[0152 Puck 群聊多 Bot 接力](0152-puck-group-relay.md) §9、§12 第 2 项、§14.9、§15.1；[0138 持久授权规则](0138-puck-persistent-authorization-rules.md)
- 不改变：0138 设备＋目录规则的匹配与 UI、Passkey 与 fresh owner、P1 的群接力与链预算、1:1 语义、大脑仍由 Codex app-server 承载。

0152 §9 定下了规则形状（Bot＋动作＋仓库）和底线（§14.9：没有命中规则时合并与打 tag 必须弹卡，Full Access 也不例外）。本稿补齐实现前还没定的部分：批准之后大脑怎么知道、执行层怎么不被绕过、schema 与工具集版本、界面、迁移回滚，以及可自动断言的验收和测试映射。

## 1. 现状（main@e1c4ad3，已用一次性探针测试确认）

用模块级测试在 e1c4ad3 上对 `request_authorization`（`action=squash_merge`）做了三组探针（未提交）：

| 场景 | 观察结果 | 与 0152 的差距 |
|---|---|---|
| ask 模式，`approve_once` | `puck.authorization.decide` 返回 `AUTHORIZATION_REQUIRED`；批准后又生成第 2 张授权卡，第 1 张已被 consume；`brain_wakes` 0→0 | 批准一次即失败且重复弹卡；大脑收不到结果 |
| ask 模式，`approve_always` | 规则插入后，重新执行时命中刚插入的规则，补一条「已按以后都允许自动执行」记录，返回 `autoApproved`；`brain_wakes` 0→0 | 大脑收不到结果；规则作用域是设备＋目录，不是仓库 |
| full 模式 | 不弹卡，直接 `autoApproved` | 违反 §14.9 |

原因：`decideAuthorization` → `Consume` → `ExecuteAuthorized` 对 `request_authorization` 会重新走 `requestAuthorization` → `Authorize` → `EvaluatePolicy`，相当于把「授权请求」本身又请求了一次。`request_authorization` 本身没有可执行的副作用，批准的意义只在于告诉大脑「可以继续」，而现在这一步缺失。另外，执行线程里的 `gh pr merge` / `git tag` 完全不经过 Relay，大脑可以不先申请授权就直接 `start_task` 去合并（Full Access 下更是零阻拦）。

## 2. 范围

做：

1. 仓库动作规则：`repo:squash_merge`、`repo:create_tag`，按 Bot＋动作＋仓库匹配（0152 §9）。
2. 仓库动作一律走规则或卡片，Full Access 不跳过（§14.9）。
3. 修正 `request_authorization` 的批准语义：批准、拒绝、自动放行都以结构化结果回到大脑，且恰好一次。
4. 执行层守卫（见 §10 决策 D1，推荐方案 B）。
5. Schema 15、工具集 15、Web 卡片与规则列表。
6. 自动化测试、puck-e2e（`-fake` 与真实 Codex），以及 lauren 风格的真实验收夹具。

不做：其它仓库动作（push、rebase merge、发布 release、删分支）；GitHub 侧的分支保护或 token 管理；把规则下发给 Desktop Agent；P3 的 harness。

## 3. 动作与仓库的规范化

### 3.1 动作

`request_authorization.action` 经 trim、小写、空格和 `-` 统一成 `_` 后：

| 输入（规范化后） | 动作类型 |
|---|---|
| `squash_merge` | `repo:squash_merge` |
| `create_tag` | `repo:create_tag` |
| 含 `merge`、`tag` 或 `release` 但不是上面两个（如 `merge`、`rebase_merge`、`push_tag`） | 工具错误 `REPO_ACTION_UNSUPPORTED`（见 D3），不弹卡也不放行，提示改用规范动作 |
| 其它 | 保持 0138 现有的 `request_authorization:<action>` 语义 |

### 3.2 仓库

新字段 `repo`，接受 `owner/name`、`https://github.com/owner/name(.git)`、`git@github.com:owner/name.git`，统一成小写 `owner/name`。校验 `^[a-z0-9](?:[a-z0-9-]{0,38})/[a-z0-9._-]{1,100}$`，不含 `..`。仓库动作缺 `repo` 或不合法时：工具层返回 `INVALID_ARGUMENT`（工具集 15）。工具集 14 及以下的大脑无法传 `repo`，见 §8。

### 3.3 可选对象

- `squash_merge` 必须带 `pullRequest`（正整数），可选 `headSha`（7–40 位十六进制）。
- `create_tag` 必须带 `tag`（1–128，`^[A-Za-z0-9._/-]+$`，不以 `-` 开头），可选 `target`（提交 SHA 或分支名）。

这些对象写进冻结动作和卡片，用来约束这一次批准只对这一个 PR 或这一个 tag 有效（§5.3）。规则只冻结 Bot＋动作＋仓库，不冻结 PR 号或 tag 名（0152 §9）。

## 4. 数据模型（schema 15）

`authorization_rules` 增加 `repo TEXT NOT NULL DEFAULT ''`。SQLite 不能修改唯一约束，迁移在同一事务里重建表：

```sql
CREATE TABLE authorization_rules_v15 (
  id TEXT PRIMARY KEY, assistant_id TEXT NOT NULL, action_type TEXT NOT NULL,
  device_id TEXT NOT NULL, cwd_root TEXT NOT NULL, repo TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  CHECK ((action_type LIKE 'repo:%' AND repo <> '' AND device_id = '' AND cwd_root = '')
      OR (action_type NOT LIKE 'repo:%' AND repo = '')),
  UNIQUE(assistant_id, action_type, device_id, cwd_root, repo));
INSERT INTO authorization_rules_v15 SELECT id,assistant_id,action_type,device_id,cwd_root,'',created_at FROM authorization_rules;
DROP TABLE authorization_rules; ALTER TABLE authorization_rules_v15 RENAME TO authorization_rules;
PRAGMA user_version = 15;
```

- 已有规则全部原样保留（`repo=''`）。生产当前 `authorization_rules` 行数为 0（17:33 上线记录）。
- 已有 `request_authorization:squash_merge` 等设备＋目录规则不会被当成仓库规则，也永远不会放行仓库动作（§5.1）。界面标为「旧规则」，可撤销。
- 删除 Bot 时连带删除其规则（0138 §2.3 不变）。
- 回滚同 0152 §13：先做 DB14 在线备份；旧二进制拒绝打开 15；恢复 DB14 备份后才能启动旧 Relay；备份后新增的规则随 15 一起丢弃。

## 5. 授权判定与执行

### 5.1 判定顺序（`toolBackend.Authorize`）

对仓库动作（§3.1 得到 `repo:*`）：

1. 不调用 `EvaluatePolicy` 的 Full Access 捷径；权限模式不影响结果。
2. 规则匹配：`assistant_id`、`action_type`、`repo` 三者完全相等（`repo` 已规范化）。不比较 `device_id`、`cwd_root`（见 D2）。
3. 命中：写一条可见记录「已按“以后都允许”自动执行：squash merge wu8685/lauren #27」，卡片 JSON 含 `ruleId`、`repo`、`pullRequest` 或 `tag`，不含 reason 和 summary 正文以外的任何秘密；工具结果为成功（§5.2）。
4. 未命中：冻结动作（`ActionType`、`Repo`、`PullRequest` / `Tag`、`HeadSHA` / `Target`、`SourceMessageID`、原始参数），生成授权卡。

非仓库动作完全沿用 0138。

### 5.2 结果回到大脑

把 `request_authorization` 改成「纯决策」工具：批准不再重新执行该工具。

- 命中规则：当前回合的工具结果直接返回 `{approved:true, decision:"rule", ruleId, actionType, repo, pullRequest|tag}`。
- 弹卡：当前回合的工具结果返回 `{code:"AUTHORIZATION_REQUIRED", authorizationId}`（现状不变），大脑应结束本回合等待。
- Walk 决定后：`decideAuthorization` 对 `request_authorization` 只做 `Decide` + `Consume`，不再调用 `ExecuteAuthorized`。随后入队一个 `brain_wakes`：`task_key = "authorization:<authorizationId>"`，`dedupe_key` 同 key，摘要是结构化的 `{authorizationId, decision: approve_once|approve_always|reject, actionType, repo, pullRequest|tag}`。这个唤醒走现有队列（忙碌、离线、限频和 P1 的 1:1 优先规则都适用），恰好投递一次；Relay 重启后保留。
- 授权来自群唤醒的回合时，唤醒仍投回同一 Bot 的大脑。大脑按卡片结果决定是否 `post_group`。这个唤醒本身不计链跳，也不受 stopped 链挂起（链预算只管群发言，0152 §8 不变）。
- 过期：沿用 30 分钟。过期时也入队一个 `decision:"expired"` 唤醒，让大脑知道不能继续。
- 这一修正对所有 `request_authorization` 生效，不只是仓库动作（见 D4）。

### 5.3 单次批准的绑定

`approve_once` 只对冻结的那一个对象有效：同一仓库的另一个 PR 号或另一个 tag 需要再次申请。`approve_always` 生成仓库规则后，同 Bot、同动作、同仓库的后续申请都自动放行，PR 号和 tag 不限。卡片不能改仓库：`decide` 请求只接受 `assistantId`、`authorizationId`、`decision`，额外字段被忽略；`action_hash` 继续校验。

### 5.4 执行层守卫（推荐方案 B，见 D1）

大脑可以不申请授权，直接让执行线程跑 `gh pr merge`。方案 B 在 `start_task` 和 `send_turn` 上加一条规则 B7：

- 触发：prompt（小写、压缩空白后）含 `gh pr merge`、`gh api` 加 `/merge`、`git tag`、`git push` 加 `--tags` 或 `refs/tags/`、`gh release create` 之一。
- 放行条件：调用参数带 `repoAuthorization`（工具集 15 新增可选字段），指向该 Bot 一个状态为 approved 或 rule 的仓库授权，并且：
  - 动作与片段一致：merge 片段对应 `squash_merge`，tag 片段对应 `create_tag`；
  - 未过期，且没有被另一次执行用过（一次性 consume）。
- 不满足：与其它规则一样生成授权卡，Full Access 也弹。卡片标注「执行层检测到合并或打 tag，需要仓库授权」。
- 规则命中路径（`approve_always`）同样签发一个可消费的 `repoAuthorization`，避免大脑每次都弹卡。
- B7 是字面检测，挡不住刻意改写的命令，这一点在已知限制里写明。它的目的是让「先申请、再执行」成为唯一不弹卡的路径，Full Access 也不例外。

## 6. 工具契约（工具集 15）

- `request_authorization` 新增可选属性 `repo`、`pullRequest`、`headSha`、`tag`、`target`。描述写明：合并只用 `squash_merge`、打 tag 只用 `create_tag`，必须带 `repo`；结果可能是立即放行、`AUTHORIZATION_REQUIRED` 加稍后唤醒，或拒绝。合并和打 tag 一律走规则或卡片，Full Access 也不例外。
- `start_task`、`send_turn` 新增可选 `repoAuthorization`（授权 ID 或规则签发的授权 ID）。
- 系统上下文增加一段：合并和打 tag 前先 `request_authorization`，拿到批准后把 ID 填进执行调用的 `repoAuthorization`；被拒绝或过期时不得执行，并在群里或 1:1 说明。
- `toolcontract.Version` 升为 15，Desktop Agent 广告 15。工具集 14 及以下的大脑见 §8。

## 7. Web

- 授权卡：仓库动作显示「仓库 `wu8685/lauren` · squash merge · PR #27」或「打 tag `v0.3.0`」，加一行固定说明「合并和打 tag 一律需要规则或你的确认（Full Access 也一样）」。按钮仍是 0138 的三个；「以后都允许」的提示写明作用域「此 Bot 在 wu8685/lauren 上的 squash merge」。
- 规则列表：仓库规则显示「动作 · 仓库 · 创建时间」，不显示主机和目录；设备＋目录规则不变；旧的 `request_authorization:squash_merge` 规则标「旧规则，不再放行合并」。
- 生成协议类型同步 `repo` 等字段；`npm test` 与 `npm run build` 进入门禁。

## 8. 兼容

- 工具集 14 及以下的大脑：`request_authorization` 没有 `repo`。动作是 `squash_merge` 或 `create_tag` 时，Relay 仍按仓库动作处理：一律弹卡，卡片显示「未提供仓库」。`approve_always` 返回 `AUTHORIZATION_SCOPE_INVALID`（不能生成仓库规则），`approve_once` 和拒绝可用。B7 守卫对旧大脑同样生效，它们没有 `repoAuthorization`，所以合并和打 tag 总是弹卡。
- 旧 Web 客户端：仓库规则的 `deviceId`、`cwd` 为空串，旧列表能显示但信息不全；卡片按通用授权卡显示。
- 发布顺序与 P1 相同：先 Relay（schema 15），再 Agent（工具集 15），然后在线主机轮换大脑。

## 9. 验收标准（每条都能自动断言）

### 9.1 门禁（与 P1 相同）

`go test ./...`、`go test -race ./...`、`go vet ./...`；Web `npm test` 与 `npm run build`；`cmd/puck-e2e` 的 `-fake` 全量与真实 Codex 全量。新场景放在 UI 场景之前，串行执行。测试映射写在 `docs/testing/0152-p2-repo-action-rules.md`。

### 9.2 规则与判定

| 编号 | 场景 | 断言 |
|---|---|---|
| R1 | ask，没有规则，`squash_merge` | 1 张卡，0 条自动记录，工具结果 `AUTHORIZATION_REQUIRED` |
| R2 | full，没有规则，`squash_merge` 与 `create_tag` | 各 1 张卡（§14.9） |
| R3 | `approve_once` | decide 返回 consumed；不生成第 2 张卡；`brain_wakes` 恰好 1 个 `authorization:<id>`，内容 `approve_once`；投递后为 0 |
| R4 | `approve_always` 后同仓库另一个 PR | 生成 1 条规则（`repo:squash_merge`、`wu8685/lauren`，设备和目录为空）；第二次 0 张卡、1 条自动记录，工具结果 `decision:"rule"` |
| R5 | 仓库大小写、`https://…/.git`、`git@…` 写法 | 命中同一规则 |
| R6 | 换仓库、换 Bot | 弹卡 |
| R7 | 只有 merge 规则时申请 `create_tag` | 弹卡 |
| R8 | 撤销后 | 恢复弹卡 |
| R9 | 已有设备＋目录规则 `request_authorization:squash_merge` | 不放行仓库动作，弹卡 |
| R10 | decide 请求里伪造 `repo` 或 `action` | 被忽略；规则仓库等于冻结仓库 |
| R11 | 拒绝 | 恰好 1 个 `reject` 唤醒；不生成规则 |
| R12 | 过期 | 恰好 1 个 `expired` 唤醒 |
| R13 | 非规范动作 `merge`、`rebase_merge`、`push_tag` | `REPO_ACTION_UNSUPPORTED`，不弹卡也不放行 |
| R14 | 工具集 14 的大脑申请 `squash_merge`、不带 `repo` | 弹卡；`approve_always` 返回 `AUTHORIZATION_SCOPE_INVALID` 且卡仍 pending；`approve_once` 可用 |
| R15 | 非仓库动作的 `request_authorization`（如 `deploy`）批准 | 不再二次弹卡，唤醒恰好 1 次（D4） |

### 9.3 执行层守卫（D1 选 B 时）

| 编号 | 场景 | 断言 |
|---|---|---|
| G1 | full，`start_task` prompt 含 `gh pr merge 27 --squash`，不带 `repoAuthorization` | 1 张卡（B7），未转发 `thread.bootstrap` |
| G2 | 带已批准、未使用、动作一致的 `repoAuthorization` | 0 张卡，转发 1 次；该授权变成 used |
| G3 | 同一 `repoAuthorization` 再用一次 | 弹卡 |
| G4 | 用 merge 授权去跑 `git tag` | 弹卡 |
| G5 | `send_turn` 同上 | 与 G1–G4 相同 |
| G6 | prompt 不含片段 | 行为与 0138 完全一致（回归） |

### 9.4 Schema 与回滚

| 编号 | 场景 | 断言 |
|---|---|---|
| S1 | 14→15 迁移 | 旧规则行数和字段不变，`repo=''`；CHECK 拒绝不合法组合；`integrity_check` ok |
| S2 | 旧二进制打开 15 | 拒绝，文件仍是 15 且未改写；恢复 DB14 备份后旧二进制可启动（puck-e2e 进程级场景，同 P1 的 0152-Rollback） |
| S3 | 唤醒跨 Relay 重启 | `authorization:<id>` 唤醒在重启后仍恰好投递 1 次 |

### 9.5 lauren 风格真实验收（真实 Codex，隔离）

在 puck-e2e 的隔离栈里建两个隔离 Bot（`Dev-P2`、`QA-P2`）和一个隔离群，不使用 Walk 的真实 Bot 和消息，不碰生产。仓库用沙箱（见 D5）。串行步骤：

1. `@Dev-P2` 在沙箱仓库开一个 PR。
2. `@QA-P2` 验收。QA-P2 申请 `squash_merge`（Full Access）→ 弹卡（断言 R2）→ harness 以 owner 身份 `approve_always` → QA-P2 被唤醒，带 `repoAuthorization` 执行合并 → 沙箱账本恰好 1 次 squash merge。
3. QA-P2 申请 `create_tag` → 弹卡（R7）→ `approve_once` → 恰好 1 次打 tag。
4. 第二个 PR：QA-P2 的合并自动放行（R4），群里有自动执行记录；打 tag 仍弹卡。
5. 撤销合并规则后第三次合并弹卡（R8）。
6. 全程链预算不被授权唤醒消耗（§5.2）。

产物：每一步的卡片数、唤醒数、账本条目、群消息数，写入 puck-e2e 报告 JSON。

## 10. 需要 Walk 决定

- **D1 执行层守卫**（推荐 B）
  - A：只靠约定，大脑先申请再执行，执行层不拦。改动小，但 Full Access 下不申请就能合并，§14.9 实际挡不住。
  - B：§5.4 的 B7 守卫。工具集 15 增加 `repoAuthorization`；依然挡不住刻意改写的命令，写入已知限制。
- **D2 规则是否绑定设备**（0152 §15.1，推荐不绑定，保持 §9 原文）：不绑定时，同一 Bot 在另一台机器上对同名克隆也能自动合并；绑定会让同一仓库在不同主机各需一条规则。
- **D3 非规范的合并或 tag 动作**（推荐拒绝）：返回 `REPO_ACTION_UNSUPPORTED`，还是当成普通 0138 动作。后者在 Full Access 下会默认放行，与 §14.9 冲突。
- **D4 批准语义修正的范围**（推荐全部）：只修仓库动作，还是所有 `request_authorization`。§1 的问题对 `deploy` 等动作同样存在。
- **D5 沙箱仓库**（推荐 A 作为门禁，B 由 Walk 决定是否另跑）
  - A：本地裸仓库加 `gh` 替身（记录 merge 和 tag 到账本，不连 GitHub）。可以进全量门禁，不需要凭据。
  - B：Walk 新建一个 GitHub 沙箱仓库（例如 `wu8685/ariel-p2-sandbox`），并给执行主机配置仅限该仓库的凭据。真实但涉及外部动作和凭据，不能由实现方自行创建。
- **D6 发布**：P2 需要 schema 15 和工具集 15，合并后要按 P1 的流程再上线一次（备份 DB14、隔离演练、回滚演练）。是否等 P3 合并发布由 Walk 定。

## 11. 测试映射（实现时落到 `docs/testing/0152-p2-repo-action-rules.md`）

| 验收 | 层级 | 计划的测试 |
|---|---|---|
| R1–R2、R6–R9、R13 | `internal/puck` 单元 | `Test0152P2RepoActionAlwaysCardsWithoutRule`（ask 与 full 子测试）、`Test0152P2RepoRuleMatchesBotActionRepoOnly`、`Test0152P2LegacyCWDRuleNeverApprovesRepoAction`、`Test0152P2NonCanonicalRepoActionRejected` |
| R3、R4、R11、R12、R15 | `internal/puck` 模块 | `Test0152P2DecisionWakesBrainExactlyOnce`（once、always、reject、expired、deploy 子测试） |
| R5 | `internal/puck/toolcontract` | `TestNormalizeRepo` 表驱动 |
| R10 | `internal/puck` 模块 | `Test0152P2DecideIgnoresForgedScope` |
| R14 | `internal/puck` 模块 | `Test0152P2LegacyToolsetRepoActionScopeInvalid` |
| G1–G6 | `internal/puck/tools` + 模块 | `Test0152P2ExecutionGuardRequiresRepoAuthorization`（start_task、send_turn、reuse、mismatch、regression） |
| S1 | `internal/puck` store | `TestMigrate14To15PreservesRulesAndEnforcesCheck` |
| S2、S3 | `cmd/puck-e2e` 进程级 | 场景 `0152-P2-Rollback`、`0152-P2-WakeRestart` |
| 工具契约 | `internal/puck/toolcontract` | 版本 15 的 schema 与描述快照；旧版本不含新字段 |
| Web | `web/src/puck/PuckWorkspace.test.tsx` | 仓库卡片字段与说明文案；规则列表显示仓库、旧规则标记 |
| §9.5 | `cmd/puck-e2e` | 场景 `0152-P2-LaurenFlow`（`-fake` 与真实 Codex）；沙箱账本断言 |

## 12. 已知限制（预先声明）

1. B7 是字面检测，改写命令（别名、脚本文件、环境变量拼接）可以绕过。真正的硬限制要靠 GitHub 侧的分支保护和最小权限凭据，不在 Ariel 范围。
2. 规则不绑定设备时（D2），同一 Bot 在任何主机上对同名仓库都生效。
3. 仓库名只做字面规范化，不调用 GitHub 确认仓库真实存在或改名、转移。
