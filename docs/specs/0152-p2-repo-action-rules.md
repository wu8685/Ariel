# 0152 P2：仓库动作授权规则（合并与打 tag）详细设计

- 状态：Draft rev 2，等待 Walk 批准（§10 的决策点需要 Walk 选定后才开工）
- 日期：2026-11-28
- 基线：`main@e1c4ad3ac0b5c9c7ffda285f9ff261bf8bc12dae`（`storeSchemaVersion` 14，`toolcontract.Version` 14，生产已上线）。文中 `文件:行号` 一律指该提交，§13 有逐条核对表。
- 上位文档：[0152 Puck 群聊多 Bot 接力](0152-puck-group-relay.md) §9、§12 第 2 项、§14.9、§15.1、§15.6；[0138 持久授权规则](0138-puck-persistent-authorization-rules.md)
- 不改变：0138 设备＋目录规则的匹配与 UI、Passkey 与 fresh owner、P1 的群接力与链预算、1:1 语义、大脑仍由 Codex app-server 承载。
- 修订记录：rev 1（cdde83b）→ rev 2 响应 Ariel QA 对 PR #101 的评审（5 项阻塞、5 项重要）。对应关系：阻塞 1 → §4、§5.0；阻塞 2 → §5.2、§5.5；阻塞 3 → §5.4、§12；阻塞 4 → §4.1；阻塞 5 → §3、§4.2；重要 6 → §5.6；重要 7 → §3.3；重要 8 → §3；重要 9 → §4.4、§8；重要 10 → §5.0。

0152 §9 定下了规则形状（Bot＋动作＋仓库）和底线（§14.9：没有命中规则时合并与打 tag 必须弹卡，Full Access 也不例外）。本稿补齐实现前还没定的部分：授权状态机与原子领用、批准结果如何恰好一次回到大脑、执行层怎么不被绕过、schema 与工具集版本、界面、迁移回滚，以及可自动断言的验收和测试映射。

## 1. 现状（main@e1c4ad3，已用一次性探针测试确认）

用模块级测试在 e1c4ad3 上对 `request_authorization`（`action=squash_merge`）做了三组探针（未提交）：

| 场景 | 观察结果 | 与 0152 的差距 |
|---|---|---|
| ask 模式，`approve_once` | `puck.authorization.decide` 返回 `AUTHORIZATION_REQUIRED`；批准后又生成第 2 张授权卡，第 1 张已被 consume；`brain_wakes` 0→0 | 批准一次即失败且重复弹卡；大脑收不到结果 |
| ask 模式，`approve_always` | 规则插入后，重新执行时命中刚插入的规则，补一条「已按以后都允许自动执行」记录，返回 `autoApproved`；`brain_wakes` 0→0 | 大脑收不到结果；规则作用域是设备＋目录，不是仓库 |
| full 模式 | 不弹卡，直接 `autoApproved` | 违反 §14.9 |

原因：`decideAuthorization`（`module.go:1898`）→ `Consume`（`module.go:1929`、`authz.go:141`）→ `ExecuteAuthorized`（`module.go:1933`）对 `request_authorization` 会重新走 `requestAuthorization` → `Authorize`（`module.go:686`）→ `EvaluatePolicy`，相当于把「授权请求」本身又请求了一次。`request_authorization` 本身没有可执行的副作用，批准的意义只在于告诉大脑「可以继续」，而现在这一步缺失。另外，执行线程里的 `gh pr merge` / `git tag` 完全不经过 Relay，大脑可以不先申请授权就直接 `start_task` 去合并（Full Access 下更是零阻拦）。

rev 2 补查到的几处现状，是下面设计的直接依据：

1. **到期是惰性的**：`authorizations.expires_at` 是 `RFC3339Nano` 文本（`store.go:341-346` 的 `nowText`，会去掉小数末尾的 0），只有 `Request`（`authz.go:59-72`）或 `Decide`（`authz.go:105-110`）碰到时才改成 expired，没有定时器；文本字段也不能在 SQL 里可靠地做大小比较。
2. **去重键太粗**：`Request` 按 `(assistant_id, source_message_id, status='pending')` 找已有的卡（`authz.go:59-72`），唯一索引同键（`store.go:167`，迁移里 `store.go:189` 又建一次）。同一回合里先申请合并、再申请打 tag，第二次会拿到第一张卡。
3. **非群唤醒先删后投**：`deliverWakeLocked` 在非群路径里先 `DeleteBrainWake` + `RecordWake`（`watcher.go:578-580`），再起回合；回合被拒绝时只写一条文本消息就返回（`watcher.go:604-608`），唤醒已丢。群唤醒路径是回合被接受后才删除，被拒绝则带 `NotBefore` 回队（`watcher.go:661-678`）。非群路径还把唤醒 key 当 `taskId` 展示（`watcher.go:588`）。
4. **`approve_always` 会写出错误的目录**：`filepath.Clean("")` 得到 `.`（`authz.go:119`）；`validAuthorizationScope`（`authz.go:136`）要求绝对 cwd 和非空设备，`decideAuthorization` 还要求 `knownDevice`（`module.go:1914`）。仓库规则没有设备和目录，直接套用会被拒绝或写入垃圾值。
5. **规则命中会越过任何新守卫**：`Authorize` 在 `module.go:731` 对任何需要授权的动作先查设备＋目录规则，命中就自动执行。一条普通的 `start_task` 规则会让带 `gh pr merge` 的 prompt 直接放行。
6. **Full 的执行线程是 `approvalPolicy=never` + `danger-full-access`**（`internal/codex/appserver/execution.go:24-30`）：Relay 与 Desktop Agent 都看不到执行模型实际运行了什么命令，只能看到大脑发来的 prompt。
7. **携带大脑 prompt 的 Forward 出口只有两处**：`bootstrapStart` 的 `thread.bootstrap`（`handler.go:404`）和 `sendTurn` 的 `turn.start`（`handler.go:750`），逐路径清单见 §5.4。

## 2. 范围

做：

1. 仓库动作规则：`repo:squash_merge`、`repo:create_tag`，按 Bot＋动作＋仓库匹配（0152 §9）。
2. 仓库动作一律走规则或卡片，Full Access 不跳过（§14.9）。
3. 授权状态机与原子领用（§5.0）：一次授权只能被一次执行用掉。
4. 修正 `request_authorization` 的批准语义：批准、拒绝、过期、自动放行都以结构化结果回到大脑，且不丢、不重（§5.2、§5.5）。
5. 执行层守卫 B7（§5.4，推荐方案，见 D1）。
6. Schema 15、工具集 15、Web 卡片与规则列表。
7. 自动化测试、puck-e2e（`-fake` 与真实 Codex），以及 lauren 风格的真实验收夹具。

不做：其它仓库动作（push 到分支、删分支、发布 draft 以外的 release 管理）；GitHub 侧的分支保护或 token 管理；把规则下发给 Desktop Agent；P3 的 harness。

## 3. 动作与仓库的规范化

### 3.1 动作：精确白名单，不做子串匹配

`request_authorization.action` 先 trim、转小写、把空格和 `-` 统一成 `_`，然后只做**整串精确**比较：

| 规范化后的整串 | 结果 |
|---|---|
| `squash_merge` | 动作类型 `repo:squash_merge` |
| `create_tag` | 动作类型 `repo:create_tag` |
| 下面「别名黑名单」中的任一整串 | 工具错误 `REPO_ACTION_UNSUPPORTED`（D3），不弹卡也不放行，提示改用规范动作 |
| 其它任意字符串（例如 `emergency_stop`、`deploy_to_staging`、`stagger`、`format`） | 保持 0138 现有的 `request_authorization:<action>` 语义，不受仓库规则影响 |

别名黑名单（精确整串）：`merge`、`merge_pr`、`merge_pull_request`、`pr_merge`、`gh_pr_merge`、`squash`、`rebase_merge`、`rebase`、`tag`、`git_tag`、`push_tag`、`release`、`create_release`、`gh_release_create`。名单是代码里的常量，新增别名需要改 spec。

动作名只决定「这次 request_authorization 属于哪一类」。一个不叫这些名字的 Bot 动作后面仍然要去执行合并时，由 §5.4 的 B7 在 prompt 层兜底。

### 3.2 仓库

新字段 `repo`，规范成小写 `owner/name`。接受的写法：

- `owner/name`
- `github.com/owner/name`、`https://github.com/owner/name`，可带 `.git`、末尾 `/`、`?query`、`#fragment`（全部去掉）
- `git@github.com:owner/name.git`、`ssh://git@github.com/owner/name.git`
- PR 链接 `https://github.com/owner/name/pull/27[/files…]`：同时解出 `pullRequest`；若调用里另给了 `pullRequest` 且不相等，`INVALID_ARGUMENT`

拒绝（不存储）：

- 主机不是 `github.com` / `www.github.com`（含 GitHub Enterprise）：`REPO_HOST_UNSUPPORTED`。P2 的 `repo` 不带主机，两个主机上的同名仓库会撞规则，所以不收（已知限制 12.3）。
- 带用户信息或口令的 URL（`https://user:pass@…`），不落盘也不回显。
- `owner` 不符合 `^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`；`name` 不符合 `^[A-Za-z0-9._-]{1,100}$`，或为 `.`、`..`，或含 `..`。
- `fork-owner:branch` 这类分支选择器。

**Fork**：`repo` 永远是 PR 的**基仓库**（合并目标）。PR 从 fork 发来时，规则和授权都绑定基仓库；命令里出现的 fork 仓库不会匹配。命令只给分支名而不给 PR 号或 PR 链接时无法确定基仓库，按「无法解析」处理（§5.4）。

缺 `repo` 或不合法时：工具集 15 返回 `INVALID_ARGUMENT`；工具集 14 的行为见 §8。

### 3.3 对象

- `squash_merge` 必须带：`pullRequest`（正整数）、`headSha`（**40 位十六进制**，小写化）。
- `create_tag` 必须带：`tag`（1–128，`^[A-Za-z0-9._/-]+$`，不以 `-` 或 `/` 开头，不含 `..`）、`target`（**40 位十六进制**提交 SHA，不接受分支名）。

这些对象写进冻结动作和授权行，规则本身只冻结 Bot＋动作＋仓库（0152 §9），PR 号、SHA、tag 名只约束单张授权（§5.0 的领用条件）。

## 4. 数据模型（schema 15）

### 4.1 `authorizations`：新增列与索引

用 `ALTER TABLE … ADD COLUMN`（不加 CHECK，约束由代码和测试保证）：

| 列 | 类型与默认 | 含义 |
|---|---|---|
| `kind` | `TEXT NOT NULL DEFAULT 'execution'` | `execution`：冻结一次 `start_task`／`send_turn`，批准后由 Relay 转发；`decision`：`request_authorization`，批准后只通知大脑 |
| `issued_by` | `TEXT NOT NULL DEFAULT 'card'` | `card`（Walk 在卡上决定）或 `rule`（命中规则签发） |
| `rule_id` | `TEXT NOT NULL DEFAULT ''` | `issued_by='rule'` 时的规则 id；卡上选 `approve_always` 的授权本身 `issued_by='card'`，该规则 id 不记在这里 |
| `decision` | `TEXT NOT NULL DEFAULT ''` | `approve_once`、`approve_always`、`reject`、`rule`、`expired` |
| `action_type` | `TEXT NOT NULL DEFAULT ''` | 冻结动作类型，如 `repo:squash_merge`（领用 SQL 的条件列） |
| `repo` / `tag` / `head_sha` / `target` | `TEXT NOT NULL DEFAULT ''` | 冻结对象 |
| `pull_request` | `INTEGER NOT NULL DEFAULT 0` | 冻结 PR 号 |
| `b7` | `INTEGER NOT NULL DEFAULT 0` | 1 表示由执行层守卫 B7 触发的卡（§5.4） |
| `group_id` / `chain_key` / `group_message_id` | `TEXT NOT NULL DEFAULT ''` | 请求时的群来源（§5.6） |
| `expires_at_ms` | `INTEGER NOT NULL DEFAULT 0` | **当前状态的截止时刻**，Unix 毫秒。所有「是否过期」的 SQL 比较只用这一列；旧的文本列 `expires_at` 保留，仅作显示和回滚兼容 |
| `approved_at` / `used_at` | `TEXT`（可空） | RFC3339Nano，显示用 |
| `used_at_ms` | `INTEGER`（可空） | 领用时刻；`used_at IS NULL` 等价于未被领用 |
| `claim_token` / `claimed_tool` | `TEXT NOT NULL DEFAULT ''` | 当前领用者的随机令牌与工具名，用于「只释放自己的领用」 |

索引：

- 删除 `authorizations_pending_source_message`（`store.go:167`、`store.go:189`），新建 `authorizations_pending_source_action ON authorizations(assistant_id, source_message_id, action_hash) WHERE source_message_id<>'' AND status='pending'`。`Request`（`authz.go:59-72`）的查找条件同步加上 `AND action_hash=?`。同一回合里不同动作各自成卡，相同动作仍然幂等返回同一张卡。
- 新建 `authorizations_expiry ON authorizations(status, expires_at_ms)`（定时器与扫描用）和 `authorizations_rule ON authorizations(rule_id) WHERE rule_id<>''`（撤销规则时失效其签发的授权）。
- 保留 `authorizations_assistant`。

状态词汇统一为 `pending / approved / used / rejected / expired`。迁移把旧的 `consumed` 改成 `used`（卡片 JSON 里的 `cardState` 词汇不变）。

### 4.2 `authorization_rules` v15

SQLite 不能就地改唯一约束，迁移在同一事务里重建表，**保留外键和现有索引**：

```sql
CREATE TABLE authorization_rules_v15 (
  id TEXT PRIMARY KEY,
  assistant_id TEXT NOT NULL REFERENCES assistants(id),
  action_type TEXT NOT NULL,
  device_id TEXT NOT NULL,
  cwd_root TEXT NOT NULL,
  repo TEXT NOT NULL DEFAULT '',
  host TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  CHECK ((action_type LIKE 'repo:%' AND repo <> '' AND device_id = '' AND cwd_root = '')
      OR (action_type NOT LIKE 'repo:%' AND repo = '')),
  UNIQUE(assistant_id, action_type, device_id, cwd_root, repo));
INSERT INTO authorization_rules_v15(id,assistant_id,action_type,device_id,cwd_root,repo,host,created_at)
  SELECT id,assistant_id,action_type,device_id,cwd_root,'','',created_at FROM authorization_rules;
DROP TABLE authorization_rules;
ALTER TABLE authorization_rules_v15 RENAME TO authorization_rules;
CREATE INDEX authorization_rules_assistant ON authorization_rules(assistant_id, created_at);
```

- `host` 是创建规则时该 Bot 大脑所在的设备 id（`assistants.brain_device_id`），**只用于展示，不参与匹配、不进唯一键**（D2）。旧规则 `host=''`。
- 已有规则全部原样保留（`repo=''`）。生产 17:33 的备份里 `authorization_rules` 为 0 行、`authorizations` 为 107 行，迁移要能回填这 107 行。
- 已有 `request_authorization:squash_merge` 之类设备＋目录规则不会被当成仓库规则，也永远不会放行仓库动作（§5.1）。界面标「旧规则」，可撤销。
- 删除 Bot 时连带删除规则（`store.go:515`，0138 §2.3 不变）。

### 4.3 全新安装与迁移的 DDL 必须一致

全新安装（`version==0`，`store.go:164-171`）和迁移（`store.go:189-197`）各有一份 `authorizations` 与 `authorization_rules` 的 DDL。P2 之后两条路径必须产出**相同的 `sqlite_master` 文本、相同的 `PRAGMA index_list` 与 `PRAGMA foreign_key_list`**。验收 S4 用同一个断言函数比较「全新 v15」「13→15」「14→15」三份库。

### 4.4 迁移事务（14→15，单事务）

按顺序，任何一步失败整个事务回滚，库仍是 14：

1. `ALTER TABLE authorizations ADD COLUMN …`（§4.1 全部列）。
2. 回填：`action_type`、`kind`（工具为 `request_authorization` 的行为 `decision`，其余 `execution`）、`expires_at_ms`（Go 里解析旧文本；解析失败按 0，即已过期）。
3. `UPDATE authorizations SET status='used', used_at=decided_at WHERE status='consumed'`。
4. **升级时仍未终结的授权全部过期**：`status IN ('pending','approved')` 的行改成 `expired`、`decision='expired'`。这些行没有仓库、PR、SHA 绑定，也没有新列的值，不能继续被领用。对 `kind='decision'` 且 Bot 未删除的行，在同一事务里写入 `authorization:<id>` 过期唤醒（原因 `schema_upgrade`）并把卡片终结成 expired，让正在等结果的大脑知道。
5. 重建 `authorizations_pending_source_action` 与另两个索引（§4.1）。
6. 重建 `authorization_rules`（§4.2）。
7. `PRAGMA user_version = 15`。

回滚同 0152 §13：先做 DB14 在线备份；旧二进制拒绝打开 15（`store.go:132-133`）；恢复 DB14 备份后才能启动旧 Relay；备份之后新增的规则、授权、授权唤醒随 15 一起丢弃（D6 要写进发布说明）。

## 5. 授权判定与执行

### 5.0 授权状态机与原子领用

```
                 ┌─ approve_once / approve_always ─▶ approved ──claim──▶ used
 pending ────────┼─ reject ────────────────────────▶ rejected          ▲   │
 (30 min)        └─ now ≥ expires_at_ms ───────────▶ expired           │   │ 仅「明确转发失败」时
                                                                         │   ▼
 规则命中直接签发 ─────────────────────────────────▶ approved        release（回到 approved）
 approved 超过使用期限、或签发它的规则被撤销 ────▶ expired
```

**时间与 TTL**

- `pending`：30 分钟（沿用现值，常量 `authorizationPendingTTL`）。
- `approved`：从批准或签发时刻起 30 分钟（常量 `authorizationUseTTL`），批准时把 `expires_at_ms` 改写成新的使用期限。
- 边界：**`now_ms < expires_at_ms` 才有效**；`now == expires_at` 视为已过期。所有比较在 SQL 的 `WHERE` 里完成，使用注入的时钟（`s.now()`），测试用 fake clock 断言恰好等于的那一刻。
- `rejected`、`expired`、`used` 是终态。

**批准与过期各自是一条带条件的 UPDATE**，谁先提交谁赢：

```sql
-- 批准（approve_once / approve_always）
UPDATE authorizations SET status='approved', decision=?, approved_at=?, decided_at=?, expires_at_ms=? /* now+use TTL */
 WHERE assistant_id=? AND id=? AND status='pending' AND action_hash=? AND expires_at_ms > ?;
-- 过期（定时器与惰性路径共用）
UPDATE authorizations SET status='expired', decision='expired', decided_at=?
 WHERE id=? AND status IN ('pending','approved') AND expires_at_ms <= ?;
```

`RowsAffected != 1` 的一方得到 `ErrAuthorizationExpired` 或 `ErrAuthorizationConsumed`，不改任何别的状态。

**规则命中签发也要落库。** 命中仓库规则时，Relay 在返回工具结果之前插入一行 `status='approved'`、`issued_by='rule'`、`rule_id=<规则>`、冻结好的 `repo / PR / headSha`（或 `tag / target`）、`expires_at_ms = now+use TTL` 的授权，再把该授权 id 放进工具结果。没有落库的授权 id 不能被领用。

**领用（claim）是一条 UPDATE，条件全部在 `WHERE` 里：**

```sql
UPDATE authorizations
   SET status='used', used_at=?, used_at_ms=?, claim_token=?, claimed_tool=?
 WHERE id=? AND assistant_id=?                 -- 同一 Bot
   AND status='approved' AND used_at IS NULL   -- 未被用过
   AND expires_at_ms > ?                       -- 未过期（严格大于）
   AND action_type=? AND repo=?                -- 动作与仓库
   AND pull_request=? AND tag=? AND head_sha=? AND target=?   -- 对象
   AND (rule_id='' OR EXISTS (SELECT 1 FROM authorization_rules r WHERE r.id=authorizations.rule_id));
```

绑定值来自 B7 对 prompt 的**解析结果**（§5.4），不是大脑口头声明的参数。`RowsAffected==1` 才算领到；否则按「授权不可用」处理（§5.4）。SQLite 单写者串行化这条语句，所以 N 个并发调用同一授权只有一个成功。

**时序：先领用，后转发。** 所有前置检查（设备在线、能力、`handoffText`）做完之后、调用 `Forward` 之前领用；领到才转发。

**释放（release）只在「明确转发失败」时执行**：

```sql
UPDATE authorizations
   SET status=CASE WHEN expires_at_ms > ? AND (rule_id='' OR EXISTS(SELECT 1 FROM authorization_rules r WHERE r.id=authorizations.rule_id)) THEN 'approved' ELSE 'expired' END,
       used_at=NULL, used_at_ms=NULL, claim_token='', claimed_tool=''
 WHERE id=? AND status='used' AND claim_token=?;
```

- 明确失败：`Forward` 返回了拒绝结果，且该结果表示请求没有到达执行线程（如 `DEVICE_OFFLINE`、`PROTOCOL_UNSUPPORTED`、`INVALID_ARGUMENT`、`UNAUTHORIZED`、`NOT_FOUND` 等 `Outcome != accepted` 且带明确错误码）。释放不延长期限，且只释放自己的令牌。
- 不明确：超时、传输中断、`OUTCOME_UNKNOWN`。授权保持 `used`（宁可浪费一次授权，也不重复合并）。工具结果带 `authorizationId`，并提示大脑先去 GitHub 上核实状态，再决定是否重新申请。

**撤销规则要同时失效它签发、尚未使用的授权**：`RevokeAuthorizationRule`（`store.go:837`）改成同一事务里 `DELETE` 规则并 `UPDATE authorizations SET status='expired', decision='expired' WHERE rule_id=? AND status='approved'`。领用 SQL 里的 `EXISTS` 是第二道保险：撤销与领用并发时，要么领用先提交（这次执行合法，撤销在其后生效），要么撤销先提交（领用失败）；不会出现撤销已提交却仍能领到的情况（验收 A9）。

**执行类授权（`kind='execution'`，既有的 `start_task`／`send_turn` 卡）** 沿用 0138 的单次执行语义，只做两处收敛：词汇改成 `used`；`Decide` 与领用合并进同一个事务（现状是 `Decide` 和 `Consume` 两个事务，`authz.go:88-169`，中间失败会留下永远 approved 的行）。转发失败仍按现状把卡标成 failed，不释放（保持 0138 行为，避免改变既有语义）。

### 5.1 判定顺序（`toolBackend.Authorize`）

对仓库动作（§3.1 得到 `repo:*`）：

1. 不走 `EvaluatePolicy` 里 `PermissionMode == "full"` 的捷径（`policy.go:41`）；权限模式不影响结果。
2. 规则匹配：`assistant_id`、`action_type`、`repo` 三者完全相等（`repo` 已规范化）。不比较 `device_id`、`cwd_root`（D2）。**只查仓库规则**，旧的设备＋目录规则（含 `request_authorization:squash_merge`）不参与。
3. 命中：按 §5.0 落库签发一张 approved 授权，写一条可见记录「已按“以后都允许”自动执行：squash merge wu8685/lauren #27」，卡片 JSON 含 `ruleId`、`repo`、`pullRequest` 或 `tag`、`authorizationId`；工具结果见 §5.2。
4. 未命中：冻结动作（`ActionType`、`Repo`、`PullRequest` / `Tag`、`HeadSHA` / `Target`、`SourceMessageID`、原始参数、群来源），生成授权卡（`kind='decision'`）。

非仓库动作完全沿用 0138（含 `module.go:731` 的设备＋目录规则匹配，D4 要求回归测试保证这一点）。

### 5.2 结果回到大脑（恰好一次、不丢）

把 `request_authorization` 改成「纯决策」工具：批准**不再**重新执行该工具，也不在批准时领用。

- 命中规则：当前回合的工具结果直接返回 `{approved:true, decision:"rule", authorizationId, ruleId, actionType, repo, pullRequest|tag, headSha|target, expiresAt}`。
- 弹卡：工具结果返回 `{code:"AUTHORIZATION_REQUIRED", authorizationId}`（现状不变），大脑应结束本回合等待。
- **Walk 决定：一个事务内完成全部状态变更**。`decideAuthorization`（`module.go:1898`）对 `kind='decision'` 的授权只做下面这一个事务，不再调用 `Consume` 和 `ExecuteAuthorized`（原来的 `authz.go:88-169` 与 `module.go:1918-1933` 是 `Decide`、`Consume`、`ExecuteAuthorized` 三段分开提交）：
  1. 校验 `action_hash`，执行 §5.0 的批准 UPDATE（或拒绝）；
  2. `approve_always` 时插入规则（§5.3）；
  3. 向 `brain_wakes` 写入唤醒：`task_key = dedupe_key = "authorization:<id>"`，`ON CONFLICT(assistant_id, task_key) DO NOTHING`；内容为结构化的 `{authorizationId, decision, actionType, repo, pullRequest|tag, headSha|target, group*}`；
  4. 把授权卡终结成 `approved` / `rejected`（`approved` 的文案是「已批准，等待执行」，不是 `consumed`；卡片更新用同一事务内的变体）。
  任何一步失败整个事务回滚，授权仍是 pending，Walk 可以重试；提交之后才 `armWakeTimer` 与 `pumpAssistant`。提交后进程崩溃由启动时的重新布防（0152 §10.4）补上投递。
- **专用的唤醒模板。** `authorization:` 唤醒不走 `taskEventEnvelope`（它会把 `wake.TaskKey` 当 `taskId` 展示，`watcher.go:588`、`watcher.go:715`），改用 `authorizationEnvelope`：只含 `authorizationId`、结论、动作、仓库、PR 或 tag、SHA，以及一句固定指令（批准：把该 id 填进执行调用的 `repoAuthorization`；拒绝或过期：不得执行，并向 Walk 说明）。卡片 JSON 的 `source` 为 `authorization`，没有 `taskId` 字段。
- **投递：回合被接受之后才删除唤醒。** 新增 `deliverAuthorizationWakeLocked`，行为对齐群唤醒路径（`watcher.go:661-678`）而不是非群路径（`watcher.go:578-608`）：
  - 回合被拒绝或报错：唤醒原样留在队列，`NotBefore = now + 2 s`（指数退避，上限 30 s），不写文本回退消息、不 `RecordWake`；
  - 大脑未就绪或设备离线：留在队列，设备上线后经 `reconcileDevice` 投递（0152 §10.5）；
  - 回合被接受：删除唤醒；
  - 不受每分钟 20 次的群唤醒限频约束，不占用 `wake_log` 窗口。排序类同其它非群唤醒，1:1 inbox 仍然优先。
- 授权来自群来源回合时的链归属见 §5.6。
- 这一修正对所有 `request_authorization` 生效，不只是仓库动作（D4）。

**「恰好一次」的准确含义**：状态变更与唤醒入队在同一事务里要么都发生要么都不发生，所以不会出现「批准了但大脑永远不知道」，也不会因重试多写出第二个唤醒（`ON CONFLICT DO NOTHING`）。唤醒投递是「回合被接受之后才删除」，所以回合失败不丢。唯一残留的窗口是「回合已被接受、唤醒尚未删除时进程崩溃」，重启后会再投一次；该唤醒的 `authorizationId` 写在信封里，信封指令要求大脑对同一 id 只处理一次。这个窗口与 P1 群唤醒相同，跨进程无法消除（已知限制 12.5）。

### 5.3 批准的绑定与 `approve_always`

- `approve_once` 只对冻结的那一个对象有效：同一仓库的另一个 PR 号、另一个 SHA 或另一个 tag 要再次申请（领用 SQL 的对象条件）。
- `approve_always` 生成仓库规则后，同 Bot、同动作、同仓库的后续申请都自动签发授权，PR 号、SHA 和 tag 不限。规则只冻结 Bot＋动作＋仓库，**不能从卡片里改仓库**：`decide` 请求只接受 `assistantId`、`authorizationId`、`decision`，其余字段被忽略；`action_hash` 继续校验。
- **持久化修正（对应 `authz.go:119`、`authz.go:136`、`module.go:1914`）**：
  - 仓库规则写 `device_id=''`、`cwd_root=''`，**不对空 cwd 调用 `filepath.Clean`**（否则变成 `.`）；`host` 取 Bot 的大脑设备；
  - `validAuthorizationScope` 按动作类型分支：`repo:*` 只校验 `repo` 合法且 `device_id`、`cwd` 为空；其它动作保持 0138 的绝对路径与设备校验；
  - `decideAuthorization` 里的 `knownDevice` 检查只对非仓库规则执行；
  - B7 卡（`b7=1`）一律拒绝 `approve_always`（`AUTHORIZATION_SCOPE_INVALID`），卡仍 pending，Web 不显示该按钮（§7）。

### 5.4 执行层守卫 B7（推荐方案 B，见 D1）

大脑可以不申请授权，直接让执行线程跑 `gh pr merge`。B7 在 Relay 转发给执行线程之前检查大脑写的 prompt，让「先申请、再执行」成为不弹卡的唯一路径。

**接入点**：`EvaluatePolicy` 里在 `PermissionMode == "full"` 的捷径之前判断 B7，和 B2 一样 Full 也不豁免（`policy.go:37-41`）。B7 命中时 `Authorize` **不查任何设备＋目录规则**（跳过 `module.go:731`），也不允许 `approve_always`；所以一条普通 `start_task` 规则永远不会放行带合并或打 tag 命令的 prompt。

**检测对象**：只扫大脑自己写的指令文本（`start_task` 的 `prompt`、`send_turn` 的 `text`），不扫 `includeMessages` / `referenceThreads` 拼进去的历史（`handoffText`，`handler.go:408`），否则引用的旧对话会误触发。

**第一步：解析命令。** 对指令做 shell 风格切分：处理引号、行续、`&&`、`||`、`;`、管道、换行、`$(…)`、反引号、`bash -c '…'` / `sh -c`、here-doc 正文、`GH_REPO=` / `GH_HOST=` 这类前缀环境变量。识别下面这些命令族：

| 族 | 命令形态 | 对应动作 |
|---|---|---|
| 合并 | `gh pr merge …`；`gh api` 访问 `repos/{o}/{r}/pulls/{n}/merge`（任何方法）；`gh api graphql` 且正文含 `mergePullRequest`、`enablePullRequestAutoMerge`、`mergeBranch`；`git push <remote> <src>:<默认分支>`（`HEAD:main`、`HEAD:refs/heads/main`、`master`，含 `+` 与 `--force`）；`git push --all`、`--mirror` | `squash_merge` 类 |
| 打 tag | `git tag <名称>`（创建形态，`-l`、`--list` 除外）；`git push <remote> <tag>`（`refs/tags/…`、形如 `v0.3.0` 的裸 tag、`--tags`、`--follow-tags`）；`gh release create <tag>`；`gh api` 对 `…/git/refs`、`…/git/tags`、`…/releases` 的 POST | `create_tag` 类 |

**第二步：判断一次授权能不能满足这条命令。** 只有下列形态**可以被一张 repo 授权满足**，其余一律只能走 B7 卡：

- 调用里**恰好一个** B7 命令（多个就走 B7 卡，一张授权只对应一次动作）。
- 合并：`gh pr merge <PR号或 PR 链接> -R|--repo owner/name --squash --match-head-commit <40位SHA>`；或 REST `…/pulls/{n}/merge` 且带 `merge_method=squash` 与 `sha=<40位SHA>`。命令里必须显式给出仓库（`-R`/`--repo`、PR 链接或 API 路径），Relay 无法从工作目录推断仓库。
- 打 tag：`gh release create <tag> -R owner/name --target <40位SHA>`；或 `gh api -X POST repos/owner/name/git/refs -f ref=refs/tags/<tag> -f sha=<40位SHA>`。
- 解析出的 `(动作类型, 仓库, PR 号 | tag, headSha | target)` 必须与授权行完全一致（§5.0 的领用 SQL）。仓库按 §3.2 规范化，PR 链接里的仓库与 PR 号也参与比对；`-R` 与 PR 链接指向不同仓库时视为无法解析。
- **永远不能被授权满足**（只能 B7 卡，且卡上无 `approve_always`）：`--admin`、`--auto`、`--merge`、`--rebase` 或不带策略旗标（交互式）、不带 `--match-head-commit`、`gh api graphql` 合并、`git push <remote> HEAD:main`、`git tag` 加 `git push origin v0.3.0`（Relay 不知道 `origin` 指向哪个仓库）、`-R` 缺失、分支选择器、`--hostname` 或非 github.com 主机。
- 无法解析（引号不闭合、变量展开、`eval`、脚本文件名）：B7 卡。

**第三步：自然语言兜底。** 指令里没有可解析的命令，但出现「动词＋对象」的意图表述时同样触发 B7 卡。表驱动，正反例都有测试，例如：触发——`merge the PR`、`squash and merge #27`、`合并 PR 27`、`打 tag v0.3.0`、`发布版本`、`release v0.3`；不触发——`merge sort`、`tag the elements`、`stagger`。词表放在代码常量里，修改要补正反例。误报的代价只是多一张卡，不会放行。

**B7 卡的内容**：标题「执行层检测到合并或打 tag」，显示命令族、解析出的仓库与 PR 或 tag（解析不出就写「无法解析」）、命令片段（≤200 字符，令牌类字符串打码）。只有「拒绝」和「仅这一次允许」。批准后按原来的冻结动作执行，该授权行 `kind='execution'`、`b7=1`，执行时记为 `used`，这样每一次被 Relay 放行的合并或打 tag 都对应一行 `used` 授权。

**授权不可用时**（已使用、过期、规则被撤销、Bot 或对象不匹配）：不执行，改走 B7 卡，卡上写明原因 `used | expired | revoked | mismatch`。

**能通过守卫的路径清单**（每一条都要说明在哪里校验、在哪里领用）：

| 路径 | 代码位置（e1c4ad3） | 校验 | 领用 |
|---|---|---|---|
| 1. `start_task` 新线程 | `startTask`（`handler.go:258`）→ `authorizationResult`（`:313`、`:375`）→ `bootstrapStart`（`:317`、`:399-404`） | `toolBackend.Authorize`（`module.go:686`）里 B7 | `bootstrapStart` 中、`Forward(thread.bootstrap)`（`:404`）之前 |
| 2. 目标变化后重建线程 | `reuseStartTask`（`:333`）→ `authorizationResult`（`:347`）→ `bootstrapStart`（`:351`） | 同 1 | 同 1 |
| 3. 同一消息或同一 `clientTaskId` 命中已有任务 | `:283-288`、`:297-298` 直接返回已有任务 | 不转发，不是执行路径 | 不领用 |
| 4. 自动并入已有线程 | `steerReusableStart`（`:301`、`:458`）→ `continueReusableTask`（`:469`、`:516`）→ `sendTurn(…, false)`（`:537`） | 并入后的 `send_turn` 走路径 6 | 路径 6。注意 `continueReusableTask` 手工拼 payload（`:521-526` 只有 `taskId`、`text`、`riskTags`、`clientMessageId` 等），`repoAuthorization` 不显式带上就会丢，导致守卫误弹卡 |
| 5. 冻结参数 | `authorizationResult` 的 `json.Marshal(input)`（`:376`） | 冻结的是解码后的 `StartTaskRequest`，未知字段会被丢掉 | 因此 `repoAuthorization` 必须是 `StartTaskRequest` 与 `SendTurnRequest` 的正式字段，测试断言冻结参数里保留它 |
| 6. `send_turn` | `sendTurn`（`:685`）→ `Authorize`（`:729`）→ `Forward(turn.start)`（`:750`） | `Authorize` 里 B7 | `:750` 之前 |
| 7. 授权通过后的重放 | `ExecuteAuthorized`（`:131`）→ `authorized=true` 跳过 `Authorize`（`:312`、`:728`） | B7 的判定在建卡时已定，冻结参数受 `action_hash` 保护 | 重放时若冻结参数里带 `repoAuthorization`，仍然领用（领用在转发漏斗里，不在 `Authorize` 里） |

实现上把路径 1、2、6 的两处 `Forward` 收口到同一个函数：先做 B7 解析，需要授权就领用，领到才转发，明确失败就释放（§5.0）。

**Full 模式下 B7 只是尽力而为。** Full 的执行线程是 `approvalPolicy=never` + `danger-full-access`（`internal/codex/appserver/execution.go:24-30`），Relay 看不到执行模型实际跑了什么命令，只能看到大脑发来的 prompt。B7 因此是「转发路径上的闸」，不是强制边界：刻意改写命令（别名、脚本文件、环境变量拼接、让执行模型自己决定怎么合并）可以绕过。**硬兜底必须在 GitHub 侧**：受保护分支（要求 PR 与审批、禁止管理员绕过、限制谁能直接推默认分支）、tag 保护规则，以及执行主机上只给最小权限的凭据。§12 与授权卡上都要写明这一点。

### 5.5 到期定时器（持久化）

- Relay 维护一个到期定时器，设到 `authorizations` 里 `status IN ('pending','approved')` 的最小 `expires_at_ms`（走 `authorizations_expiry` 索引），到点处理所有已到期的行；Relay 启动时先扫一遍再布防，不依赖谁碰到这张授权。
- 到期事务：执行 §5.0 的过期 UPDATE；对 `kind='decision'` 且 `issued_by='card'` 的行，在同一事务里写入 `authorization:<id>` 唤醒（`decision` 为 `expired`，原因 `pending_expired` 或 `approved_unused_expired`）并把卡片终结成 expired；规则签发的、未使用就过期的授权不发唤醒（大脑已经同步拿到了结果）。
- 批准与过期并发时：由 §5.0 两条带条件的 UPDATE 决定唯一的赢家；输的一方得到 `ErrAuthorizationExpired` 或 `ErrAuthorizationConsumed`，不会同时产生「已批准」和「已过期」两个唤醒。
- 过期唤醒与批准、拒绝唤醒走同一投递路径（§5.2）。

### 5.6 群来源与链预算（对应 0152 §15.6）

- 授权请求时，如果当前回合来自群（`pendingTurn` 里有 `groupID`、`chainKey`，同 `SaveTask` 的做法，`module.go` 中 `toolBackend.SaveTask`），把 `group_id`、`chain_key`、`group_message_id` 冻结到授权行。
- `authorization:` 唤醒的信封带上这三项，并让随后的回合带着冻结的 `groupID`、`chainKey`（与群来源执行任务的结果唤醒同样处理），所以大脑之后的 `post_group` 落在**原来的链**上，不会因为「没有群来源」而并入唯一的 active 链或新开一条链。
- 唤醒本身不计跳，不动 `idle_hops`；后续 `post_group` 照常按 §8 计跳与停链。
- 链已 stopped 时：授权唤醒仍然投递（Walk 刚做了决定，不应被挂起；D7），但 `post_group` 按 §8 被拒绝，大脑应通过 1:1 向 Walk 报告。

## 6. 工具契约（工具集 15）

- `request_authorization` 新增可选属性 `repo`、`pullRequest`、`headSha`、`tag`、`target`。动作是 `squash_merge` 时 `repo`、`pullRequest`、`headSha` 必填，是 `create_tag` 时 `repo`、`tag`、`target` 必填（§3.3）。描述写明：合并只用 `squash_merge`、打 tag 只用 `create_tag`；命令必须写成 §5.4 的可满足形态（`-R`、`--squash`、`--match-head-commit`、`--target`）；结果可能是立即放行、`AUTHORIZATION_REQUIRED` 加稍后唤醒，或拒绝；合并和打 tag 一律走规则或卡片，Full Access 也不例外；本工具只负责取得授权，不执行合并。
- `start_task`、`send_turn` 新增可选 `repoAuthorization`（授权 id）。
- **按版本解码**：`DecodeAuthorization` 增加版本参数。工具集 15 的 schema 与解码器接受新字段；工具集 14 及以下仍沿用旧的严格解码（`rejectUnknown`，新字段报 `INVALID_ARGUMENT`），工具定义快照按版本固定。处理器取 Bot 的 `toolset_version` 来选择解码器。
- 系统上下文增加一段：合并和打 tag 前先 `request_authorization`，拿到批准后把 id 填进执行调用的 `repoAuthorization`；被拒绝或过期时不得执行，并在群里或 1:1 说明；Full 模式下合并和打 tag 同样如此。
- `toolcontract.Version` 升为 15，Desktop Agent 广告 15。

## 7. Web

- 授权卡：仓库动作显示「仓库 `wu8685/lauren` · squash merge · PR #27 · head `abc1234`」或「仓库 … · 打 tag `v0.3.0` · 目标 `abc1234`」，加一行固定说明「合并和打 tag 一律需要规则或你的确认（Full Access 也一样）」。「以后都允许」的提示写明作用域「此 Bot 在 wu8685/lauren 上的 squash merge」。
- B7 卡：不显示「以后都允许」，只有「拒绝」和「仅这一次允许」；显示解析结果与「Full 模式下执行层检测只是尽力而为，请配合 GitHub 分支保护」。
- 规则列表：仓库规则显示「动作 · 仓库 · 创建于主机 X · 创建时间」，不显示目录；设备＋目录规则不变；旧的 `request_authorization:squash_merge` 规则标「旧规则，不再放行合并」。
- 生成协议类型同步新字段；`npm test` 与 `npm run build` 进入门禁。

## 8. 兼容

- 工具集 14 及以下的大脑：`request_authorization` 没有 `repo`。动作是 `squash_merge` 或 `create_tag` 时，Relay 仍按仓库动作处理：一律弹卡，卡片显示「未提供仓库」。`approve_always` 返回 `AUTHORIZATION_SCOPE_INVALID`（不能生成仓库规则），`approve_once` 和拒绝可用。14 的大脑带 `repo` 会被解码器按旧 schema 拒绝（§6）。B7 守卫对旧大脑同样生效，它们没有 `repoAuthorization`，所以合并和打 tag 总是 B7 卡。
- 旧 Web 客户端：仓库规则的 `deviceId`、`cwd` 为空串，旧列表能显示但信息不全；卡片按通用授权卡显示。
- 升级时的在途授权：见 §4.4 第 4 步，一律过期并通知等待中的大脑。
- 发布顺序与 P1 相同：先 Relay（schema 15），再 Agent（工具集 15），然后在线主机轮换大脑。

## 9. 验收标准（每条都能自动断言）

### 9.1 门禁（与 P1 相同）

`go test ./...`、`go test -race ./...`、`go vet ./...`；Web `npm test` 与 `npm run build`；`cmd/puck-e2e` 的 `-fake` 全量与真实 Codex 全量。新场景放在 UI 场景之前，串行执行。测试映射写在 `docs/testing/0152-p2-repo-action-rules.md`。

### 9.2 规则与判定

| 编号 | 场景 | 断言 |
|---|---|---|
| R1 | ask，没有规则，`squash_merge` | 1 张卡，0 条自动记录，工具结果 `AUTHORIZATION_REQUIRED` |
| R2 | full，没有规则，`squash_merge` 与 `create_tag` | 各 1 张卡（§14.9） |
| R3 | `approve_once` | decide 成功；不生成第 2 张卡；授权 `approved`；`brain_wakes` 恰好 1 个 `authorization:<id>`（内容 `approve_once`），投递后为 0 |
| R4 | `approve_always` 后同仓库另一个 PR | 生成 1 条规则（`repo:squash_merge`，仓库规范化，设备、目录为空串，`host` 为大脑设备）；第二次 0 张卡、1 条自动记录、新增 1 行 `issued_by='rule'` 的 approved 授权，工具结果 `decision:"rule"` |
| R5 | 仓库写法：大小写、`https://…/.git/`、`git@github.com:…`、`ssh://…`、PR 链接、带 `?query` | 命中同一规则；GHE 主机、带口令 URL、分支选择器被拒绝 |
| R6 | 换仓库、换 Bot | 弹卡 |
| R7 | 只有 merge 规则时申请 `create_tag` | 弹卡 |
| R8 | 撤销后 | 恢复弹卡 |
| R9 | 已有设备＋目录规则 `request_authorization:squash_merge` | 不放行仓库动作，弹卡 |
| R10 | decide 请求里伪造 `repo` 或 `action` | 被忽略；规则仓库等于冻结仓库 |
| R11 | 拒绝 | 恰好 1 个 `reject` 唤醒；不生成规则 |
| R12 | 过期 | 恰好 1 个 `expired` 唤醒 |
| R13 | 别名黑名单整串（`merge`、`rebase_merge`、`push_tag`、`release` 等） | `REPO_ACTION_UNSUPPORTED` |
| R13b | `emergency_stop`、`deploy_to_staging`、`format`、`stagger` | 按普通 0138 动作处理，不受仓库规则影响 |
| R14 | 工具集 14 的大脑申请 `squash_merge`、不带 `repo` | 弹卡；`approve_always` 返回 `AUTHORIZATION_SCOPE_INVALID` 且卡仍 pending；`approve_once` 可用；带 `repo` 被旧解码器拒绝 |
| R15 | 非仓库动作的 `request_authorization`（如 `deploy`）批准 | 不再二次弹卡，唤醒恰好 1 次（D4） |
| R16 | 回归（D4）：已有设备＋目录规则的 `start_task`、`send_turn`、`request_authorization:deploy` | 仍然自动放行，行为与 e1c4ad3 一致；与 R9 并存 |
| R17 | 同一回合先申请 `squash_merge` 再申请 `create_tag`（相同来源消息） | 2 张不同的卡；重复申请同一动作仍返回同一张卡 |
| R18 | 缺 `pullRequest`／`headSha`／`target`，或 SHA 不是 40 位十六进制 | `INVALID_ARGUMENT` |

### 9.3 授权状态机与原子领用（对应 §5.0）

| 编号 | 场景 | 断言 |
|---|---|---|
| A1 | 状态迁移表 | pending→approved/rejected/expired、approved→used/expired、used→approved（release）合法；其它迁移被拒 |
| A2 | 规则命中签发 | 返回授权 id 之前该行已落库（`issued_by='rule'`、冻结对象、`expires_at_ms`）；返回的 id 在库里查得到 |
| A3 | 并发领用 | `-race` 下 N（≥32）个 goroutine 用同一授权 `start_task`：`Forward` 恰好 1 次；其余得到 `AUTHORIZATION_REQUIRED`（B7 卡，原因 `used`）；`used` 行恰好 1 个 |
| A4 | 条件逐项不满足 | 过期、他人的 Bot、动作不同、仓库不同、PR 号不同、SHA 不同、tag 不同、已使用：每项领用失败且无转发 |
| A5 | 先领用后转发 | 在 `Forward` 之前断言 `used_at` 已写入；转发被拦截时断言没有悬空的 approved |
| A6 | 明确转发失败 | `DEVICE_OFFLINE` 等：release 回 approved，期限不变；之后同一授权可再次领用 |
| A7 | 不明确失败 | 超时或 `OUTCOME_UNKNOWN`：保持 used，不释放；工具结果带 `authorizationId` |
| A8 | 过期边界（fake clock） | `now == expires_at` 时领用与批准都失败；`now == expires_at - 1ms` 成功 |
| A9 | 规则在签发与使用之间被撤销 | 撤销后该规则签发的未用授权变 expired，领用失败；并发撤销与领用（`-race`）只会出现「领用先、执行合法」或「撤销先、领用失败」 |
| A10 | release 只释放自己的令牌 | 他人的 `claim_token` 不能释放 |

### 9.4 唤醒、定时器与群来源（对应 §5.2、§5.5、§5.6）

| 编号 | 场景 | 断言 |
|---|---|---|
| W1 | 故障注入：决定事务内每一步之后注入错误 | 整体回滚：授权仍 pending、没有规则、没有唤醒、卡未变；重试后恰好得到一个唤醒 |
| W2 | 决定事务提交后、`pumpAssistant` 之前崩溃（重启） | 重启后唤醒仍在并被投递 1 次 |
| W3 | 大脑回合被拒绝 | 唤醒留在队列、`NotBefore` 后移、不写文本回退消息；回合被接受后才删除 |
| W4 | 大脑离线 | 唤醒入库不失败；设备上线后恰好投递 1 次 |
| W5 | 信封模板 | `authorizationEnvelope` 含 id、结论、动作、仓库、PR 或 tag；不含 `taskId` 字段；卡片 `source=authorization` |
| W6 | 到期定时器 | 无人操作时，到点自动 expired 并写入 1 个过期唤醒；Relay 在到期期间停机，重启后立即补发 |
| W7 | 批准与到期并发（`-race` + fake clock） | 唯一赢家：要么 approved 加批准唤醒，要么 expired 加过期唤醒，不会两者都有 |
| W8 | 授权唤醒不占限频窗口 | 不写 `wake_log`；连发 25 个授权唤醒不被 20/分钟限制延迟 |
| G-X1 | 群来源回合申请授权 | 授权行冻结了 `group_id`、`chain_key`、`group_message_id` |
| G-X2 | 该授权的唤醒投递后大脑 `post_group` | 落在冻结的链上；唤醒本身不增加 `hop_count` 与 `idle_hops`；链 stopped 时唤醒仍投递，`post_group` 被拒绝 |
| G-X3 | 同群另有一条 active 链 | 授权唤醒之后的 `post_group` 不会并入那条无关的链（P1 §15.6 不触发） |

### 9.5 执行层守卫 B7（对应 §5.4）

| 编号 | 场景 | 断言 |
|---|---|---|
| G1 | full，`start_task` prompt 含 `gh pr merge 27 -R o/n --squash --match-head-commit <sha>`，不带 `repoAuthorization` | 1 张 B7 卡，未转发 `thread.bootstrap` |
| G2 | 带 approved、未使用、各项一致的 `repoAuthorization` | 0 张卡，转发 1 次，授权变 used（§5.2 批准时不领用，领用只发生在这里） |
| G3 | 同一 `repoAuthorization` 再用一次 | B7 卡（原因 `used`） |
| G4 | 用 merge 授权去跑 `gh release create` / `git tag` | B7 卡（动作不匹配） |
| G5 | `send_turn` 以及经 `continueReusableTask` 并入的 `start_task` | 与 G1–G4 相同；`repoAuthorization` 没有在并入时丢失 |
| G6 | prompt 不含 B7 命令和意图词 | 行为与 0138 完全一致（回归） |
| G7 | 跨授权复用 | 授权 PR 27、命令 PR 28；授权仓库 A、命令仓库 B；Bot X 的授权给 Bot Y 用：全部 B7 卡 |
| G8 | 命令解析表驱动：`-R`、`--repo`、PR 链接、`gh api …/merge`、`gh api graphql mergePullRequest`、`gh release create`、`git push origin v0.3.0`、`git push --follow-tags`、`git push origin HEAD:main`、`--admin`、`--auto`、缺 `--match-head-commit`、`--merge`、`--rebase`、分号或 `&&` 串联、`bash -c`、here-doc、无法解析的变量 | 能满足的形态才可被授权满足；其余都是 B7 卡且无 `approve_always` |
| G9 | 自然语言（Full 模式）：「合并 PR 27」「打 tag v0.3.0」「squash and merge」 | B7 卡；正例反例表（`merge sort` 不触发） |
| G10 | B7 命中时已有同 Bot、同设备目录的 `start_task` 规则 | 仍弹卡（不查规则）；`approve_always` 被拒绝 |
| G11 | 冻结参数 | `authorizationResult` 冻结的 JSON 保留 `repoAuthorization` |
| G12 | 账本总断言（`fakecodex` 加 fake `gh`/`git`，Full 模式，只用经 Relay 转发的路径） | fake gh 账本里每一条合并或打 tag 记录，都对应一行 `used` 授权（repo 授权，或 `b7=1` 的执行卡），且仓库、PR 或 tag 一致；没有对应授权的账本条目数为 0 |
| G13 | 已知绕过的固定测试（限制标记） | 经混淆、不含任何意图词的 prompt 可以绕过 B7；该测试把这一限制写成断言，改变检测范围时必须同时改测试和 §12 |

### 9.6 Schema 与回滚

| 编号 | 场景 | 断言 |
|---|---|---|
| S1 | 14→15 迁移 | 旧规则行数和字段不变，`repo=''`；CHECK 拒绝不合法组合；`integrity_check` ok；`consumed`→`used`；107 行规模的回填 |
| S2 | 旧二进制打开 15 | 拒绝，文件仍是 15 且未改写；恢复 DB14 备份后旧二进制可启动（puck-e2e 进程级场景，同 P1 的 0152-Rollback） |
| S3 | 唤醒跨 Relay 重启 | `authorization:<id>` 唤醒在重启后仍恰好投递 1 次 |
| S4 | DDL 一致 | 全新 v15、13→15、14→15 三份库的 `sqlite_master`（`authorizations`、`authorization_rules` 及其索引）、`index_list`、`foreign_key_list` 完全相同；存在 `authorization_rules_assistant` 与指向 `assistants` 的外键 |
| S5 | 迁移故障注入 | 在 `DROP TABLE` 与 `RENAME` 之间、以及 §4.4 每一步之后注入错误：事务整体回滚，库仍是 14、规则与授权不变，重启后再迁移成功 |
| S6 | 升级时在途授权 | 迁移后 pending 与 approved 授权都是 expired；`kind='decision'` 的各有 1 个 `schema_upgrade` 过期唤醒；已删除 Bot 的不写唤醒；`execution` 类的卡终结成 expired 且没有唤醒 |

### 9.7 lauren 风格真实验收（真实 Codex，隔离）

在 puck-e2e 的隔离栈里建两个隔离 Bot（`Dev-P2`、`QA-P2`）和一个隔离群，不使用 Walk 的真实 Bot 和消息，不碰生产。仓库用沙箱（D5）。串行步骤：

1. `@Dev-P2` 在沙箱仓库开一个 PR。
2. `@QA-P2` 验收。QA-P2 申请 `squash_merge`（Full Access）→ 弹卡（R2）→ harness 以 owner 身份 `approve_always` → QA-P2 被唤醒，带 `repoAuthorization` 执行合并 → 沙箱账本恰好 1 次 squash merge。
3. QA-P2 申请 `create_tag` → 弹卡（R7）→ `approve_once` → 恰好 1 次打 tag。
4. 第二个 PR：QA-P2 的合并自动放行（R4），群里有自动执行记录；打 tag 仍弹卡。
5. 撤销合并规则后第三次合并弹卡（R8）。
6. 全程链预算不被授权唤醒消耗（G-X2）。

**真实 Codex 这一档只断言可确定的产物**：沙箱账本条目数与内容、各步的授权卡数量、授权行状态与唤醒数、群消息条数；**不断言大模型生成的文本**。结果写入 puck-e2e 报告 JSON。

## 10. 需要 Walk 决定

- **D1 执行层守卫**（推荐 B，QA 条件）
  - A：只靠约定，大脑先申请再执行，执行层不拦。改动小，但 Full Access 下不申请就能合并，§14.9 实际挡不住。
  - B：§5.4 的 B7。采纳的前提是 §5.4 的全部要求（授权绑定仓库＋PR 号＋SHA＋tag、命令解析、意图词兜底、七条路径逐条校验与领用）都落地，并且 §12 与卡片明确写出：**Full 模式下 B7 是尽力而为，硬兜底是 GitHub 分支保护与最小权限凭据**。
- **D2 规则是否绑定设备**（0152 §15.1，推荐不绑定，保持 §9 原文；QA 条件）：不绑定时，同一 Bot 在另一台机器上对同名克隆也能自动合并。规则要记录并展示创建时的主机（`host`）和创建时间，让 Walk 能看到规则是在哪里建的。
- **D3 非规范的合并或 tag 动作**（推荐拒绝，QA 条件）：精确整串白名单加整串别名黑名单（§3.1），不做子串匹配；黑名单外的动作名（如 `emergency_stop`、`deploy_to_staging`）按普通 0138 动作处理。
- **D4 批准语义修正的范围**（推荐全部，QA 条件）：所有 `request_authorization` 都改成纯决策并唤醒大脑。必须带回归测试 R16：旧的设备＋目录规则仍然自动放行。
- **D5 沙箱仓库**（QA 条件）
  - 全量门禁用 fake `gh`／`git`：记录**完整 argv**（含 `-R`、PR 链接、`--match-head-commit`、`--admin`、`--auto`、`gh api`、`gh api graphql`、`gh release create`、`git push <tag>`、`git push origin HEAD:main`）、工作目录与相关环境变量，账本是 JSON 行；不连 GitHub，不需要凭据。
  - **另外**在部署前由 Walk 指定一个真实的 GitHub 沙箱仓库（不是 lauren）做一次真实跑：这涉及外部账号与仅限该仓库的凭据，只能由 Walk 创建和配置，实现方不会自行创建；该次运行不进自动门禁，结果记入 `docs/testing/`。
- **D6 发布**：P2 需要 schema 15 和工具集 15，合并后要按 P1 的流程再上线一次（备份 DB14、隔离演练、回滚演练）。发布说明必须写明：**回滚到 DB14 会丢失升级之后创建的仓库规则、授权记录和授权唤醒**；升级时在途的授权卡会被过期。是否等 P3 合并发布由 Walk 定。
- **D7 stopped 链上的授权唤醒**（新增，推荐投递）：Walk 刚在授权卡上做了决定，授权唤醒即使链已 stopped 也投递，但随后的 `post_group` 仍按 §8 被拒，大脑改用 1:1 汇报。备选是像结果唤醒那样挂起，直到 Walk 恢复链。

## 11. 测试映射（实现时落到 `docs/testing/0152-p2-repo-action-rules.md`）

| 验收 | 层级 | 计划的测试 |
|---|---|---|
| R1–R2、R6–R9、R13、R13b、R16–R18 | `internal/puck` 单元 | `Test0152P2RepoActionAlwaysCardsWithoutRule`（ask 与 full 子测试）、`Test0152P2RepoRuleMatchesBotActionRepoOnly`、`Test0152P2LegacyCWDRuleNeverApprovesRepoAction`、`Test0152P2ActionWhitelistExactMatch`（别名黑名单与 `emergency_stop`、`deploy_to_staging`）、`Test0152P2LegacyRulesStillAutoApprove`、`Test0152P2SameTurnTwoActionsTwoCards` |
| R3、R4、R11、R12、R15 | `internal/puck` 模块 | `Test0152P2DecisionWakesBrainExactlyOnce`（once、always、reject、expired、deploy 子测试） |
| R5 | `internal/puck/toolcontract` | `TestNormalizeRepoTable`（含 GHE、带口令 URL、PR 链接、fork 选择器、`.git/`、大小写） |
| R10 | `internal/puck` 模块 | `Test0152P2DecideIgnoresForgedScope` |
| R14 | `internal/puck` 模块 + 契约 | `Test0152P2LegacyToolsetRepoActionScopeInvalid`、`TestDecodeAuthorizationByToolsetVersion` |
| A1–A10 | `internal/puck` store、`internal/puck/tools` | `Test0152P2AuthorizationStateMachine`、`Test0152P2RuleIssuedAuthorizationPersisted`、`Test0152P2ConcurrentClaimForwardsOnce`（`-race`）、`Test0152P2ClaimConditions`（表驱动）、`Test0152P2ClaimBeforeForward`、`Test0152P2ReleaseOnExplicitFailureOnly`、`Test0152P2ExpiryBoundaryFakeClock`、`Test0152P2RevokeBetweenIssueAndUse`（含并发）、`Test0152P2ReleaseOwnTokenOnly` |
| W1–W8 | `internal/puck` 模块 | `Test0152P2DecideFaultInjectionRollsBackAll`、`Test0152P2CrashAfterDecideRedelivers`、`Test0152P2BrainTurnRejectedKeepsWake`、`Test0152P2WakeWhileBrainOffline`、`Test0152P2AuthorizationEnvelopeTemplate`、`Test0152P2ExpiryTimerPersistsAcrossRestart`、`Test0152P2ApproveVsExpireRace`（`-race` + fake clock）、`Test0152P2AuthorizationWakeNotRateLimited` |
| G-X1–G-X3 | `internal/puck` 模块 | `Test0152P2AuthorizationFreezesGroupContext`、`Test0152P2AuthorizationWakeKeepsChainAndHops`、`Test0152P2AuthorizationWakeDoesNotJoinUnrelatedChain` |
| G1–G7、G10–G11 | `internal/puck/tools` + 模块 | `Test0152P2ExecutionGuardRequiresRepoAuthorization`（start_task、send_turn、reuse、continueReusableTask、mismatch、regression 子测试）、`Test0152P2CrossAuthorizationReuse`、`Test0152P2GuardSkipsDeviceDirRules`、`Test0152P2FrozenArgumentsKeepRepoAuthorization` |
| G8–G9 | `internal/puck` 单元 | `TestB7CommandParserTable`、`TestB7NaturalLanguageIntents`（正反例） |
| G12–G13 | `cmd/puck-e2e` | 场景 `0152-P2-LedgerInvariant`（`-fake` 与真实 Codex）、`TestB7KnownBypassPinned` |
| S1、S4–S6 | `internal/puck` store | `TestMigrate14To15PreservesRulesAndEnforcesCheck`、`TestSchemaFreshEqualsMigrated15`、`TestMigrate14To15FaultInjection`（DROP 与 RENAME 之间及每一步）、`TestMigrate14To15ExpiresInFlightAuthorizations` |
| S2、S3 | `cmd/puck-e2e` 进程级 | 场景 `0152-P2-Rollback`、`0152-P2-WakeRestart` |
| 工具契约 | `internal/puck/toolcontract` | 版本 15 的 schema 与描述快照；14 及以下的快照不变 |
| Web | `web/src/puck/PuckWorkspace.test.tsx` | 仓库卡片字段与说明；B7 卡无「以后都允许」；规则列表显示仓库、主机、创建时间、旧规则标记 |
| §9.7 | `cmd/puck-e2e` | 场景 `0152-P2-LaurenFlow`（`-fake` 与真实 Codex）；真实 Codex 只断言账本与卡片数量 |

## 12. 已知限制（预先声明）

1. **B7 在 Full 模式下是尽力而为**：Full 执行线程是 `approvalPolicy=never` + `danger-full-access`（`internal/codex/appserver/execution.go:24-30`），Relay 看不到执行模型实际运行的命令。刻意改写（别名、脚本、环境变量拼接、让执行模型自选合并方式、不含意图词的 prompt）可以绕过，G13 把这条限制固定成测试。**硬兜底是 GitHub 分支保护（要求 PR 与审批、禁止管理员绕过、限制直接推送默认分支）、tag 保护规则和执行主机上的最小权限凭据**，不在 Ariel 范围。
2. 规则不绑定设备时（D2），同一 Bot 在任何主机上对同名仓库都生效。
3. `repo` 只做字面规范化，不带主机，不调用 GitHub 确认仓库真实存在、改名或转移；P2 只接受 github.com，GHE 被拒绝。
4. Relay 无法从工作目录推断仓库，所以 `git tag` 加 `git push origin <tag>` 这类「仓库隐含在 remote 里」的形态只能走 B7 卡，不能被规则自动放行；要自动放行需用 `gh release create -R …` 或 `gh api` 的显式形态。
5. 唤醒投递在「回合已被接受、唤醒尚未删除」的窗口里崩溃会再投一次（信封带 `authorizationId` 供大脑去重）；跨进程的严格恰好一次无法做到，与 P1 群唤醒相同。
6. `respond_interaction`（`handler.go:156`）转发的是对执行线程交互的回答；P2 不覆盖它是否能批准执行线程里的 `gh` 命令（ask 模式的执行线程使用 `on-request`），实现前需要核对并在测试映射里补一条结论。
7. 执行类授权的「决定与执行之间进程崩溃」仍会使该次批准丢失（现状如此，P2 只合并了 `Decide` 与领用的事务）；启动扫描把此类卡标成「已批准，未执行」，不自动重放。

## 13. 代码引用核对（对 main@e1c4ad3 逐条核对）

| 引用 | 位置 | 结论 |
|---|---|---|
| 决定、领用的事务划分 | `authz.go:88-134`（`Decide`）、`authz.go:141-169`（`Consume`）；`module.go:1918-1933`（`Decide`→`Consume`→`ExecuteAuthorized`） | 正确 |
| 去重键 | `authz.go:59-72`；唯一索引 `store.go:167`（全新安装）与 `store.go:189`（`version<3` 迁移）两处 | 正确；rev 1 只提到一处，rev 2 补上第二处 |
| 空 cwd 被 `Clean` | `authz.go:119` | 正确 |
| 作用域校验 | `authz.go:136`（`validAuthorizationScope`）、`module.go:1914`（`knownDevice`） | 正确 |
| 设备＋目录规则命中 | `module.go:731` | 正确 |
| 非群唤醒先删后投 | `watcher.go:578-580`（删除与 `RecordWake`）、`:588`（`taskId: wake.TaskKey`）、`:604-608`（被拒绝只写文本） | 正确（QA 写的 577-608 区间包含这些行） |
| 群唤醒后删 | `watcher.go:661-678` | 正确 |
| Full 执行策略 | `internal/codex/appserver/execution.go:24-30`（函数从 24 行起，`full` 分支 25-30） | 正确；注意文件在 `internal/codex/appserver/` 下 |
| `continueReusableTask` payload | `handler.go:516`、payload 在 `:521-526`、调用 `sendTurn(…, false)` 在 `:537` | 正确 |
| `json.Marshal(input)` | `handler.go:376`（`authorizationResult`） | 正确 |
| B2 与 Full 捷径 | `policy.go:37-41` | 正确 |
| 唯一的两处执行 Forward | `handler.go:404`（`thread.bootstrap`）、`handler.go:750`（`turn.start`） | 正确。其余 Forward 调用不携带 prompt：`:251`、`:253` 是通用 `forward`（`thread.list`、`thread.read`，以及 `respond_interaction` 的 `interaction.respond`，后者见 12.6），`:786` 是 `turn.interrupt`，`:850` 是 `thread.read` |
| 旧 Relay 拒绝新 schema | `store.go:132-133` | 正确 |
| 删除 Bot 删规则 | `store.go:515` | 正确 |

rev 1 的文字里没有发现错误的行号引用；rev 2 新增的内容按上表逐条核对过。实现阶段改动这些位置后需要同步更新本表。
