# 0152 P2：仓库动作授权规则（合并与打 tag）详细设计

- 状态：Approved（rev 4）。Walk 于 2026-11-28 19:32（UTC+8）在群内批准 §10 的 D1–D7，均按推荐方案；D5 按 Indy 的方案：门禁用 fake gh，部署前另用一个真实 GitHub 沙箱仓库（不是 lauren）跑一次。Ariel QA 对 rev 4 已无阻塞。
- 日期：2026-11-28
- 基线：`main@e1c4ad3ac0b5c9c7ffda285f9ff261bf8bc12dae`（`storeSchemaVersion` 14，`toolcontract.Version` 14，生产已上线）。文中 `文件:行号` 一律指该提交，§13 有逐条核对表。
- 上位文档：[0152 Puck 群聊多 Bot 接力](0152-puck-group-relay.md) §9、§12 第 2 项、§14.9、§15.1、§15.6；[0138 持久授权规则](0138-puck-persistent-authorization-rules.md)
- 不改变：0138 设备＋目录规则的匹配与 UI、Passkey 与 fresh owner、P1 的群接力与链预算、1:1 语义、大脑仍由 Codex app-server 承载。
- 修订记录：rev 1（cdde83b）→ rev 2（a933fbc）响应首次评审；rev 2 → rev 3 响应 Ariel QA 对 PR #101 rev 2 的复审。对应关系：阻塞 N1、N2 → §5.4、§9.5；阻塞 N3 → §5.0；阻塞 N5 与 D7 → §5.6、§10；非阻塞 N4 → §5.2；N6 → §5.2、§9.4、§11；N7 → §5.2、§8、§10 D6；N8、N9 → §5.4、§12.1；N10 → §5.2、§5.5、§12。rev 3（30f5457）→ rev 4 响应 Ariel QA 对 PR #101 rev 3 的复审：阻塞（投递失败后的回队不得复活已被过期事务删掉的批准唤醒）→ §5.2、§9.4 W10–W12；非阻塞 N9 补遗（单独的 `git push origin main`）→ §5.4、G8。批准后的修订：#103 把工具集 15 批准唤醒的指令改为明确的「本回合立即执行」→ §5.2 专用的唤醒模板、§9.4 W5（只改措辞，守卫与状态机不变）。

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
8. **库只有一条连接**：`OpenStore` 里 `db.SetMaxOpenConns(1)`（`store.go:91`）。事务未提交时再走 `s.db` 的辅助函数会自死锁。
9. **唤醒限频在 `nextWakeTimeLocked`**（`watcher.go:478-509`）：默认任务间隔 5 分钟、全局每分钟 6 次；`group:` 前缀改为间隔 2 秒、每分钟 20 次。`authorization:` 若不在此处旁路，会被默认的 5 分钟间隔和全局 6 次挡住。
10. **stopped 链上的 `post_group` 并不会被拒绝**：消息仍写入（`group_relay_store.go` 在 `:169` 插入），只是 `targets` 被清空（`:162-168`），且不计跳（计跳条件是 `CountHop && status=='active'`，`:130`）。`groupWakeContext`（`:298-308`）不能解析 `authorization:<id>`；若误走 `deliverGroupWakeLocked`，stopped 链会把非 `group:` 唤醒挂起（`watcher.go:634-641`）。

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

**Fork**：`repo` 永远是 PR 的**基仓库**（合并目标）。PR 从 fork 发来时，规则和授权都绑定基仓库；命令里出现的 fork 仓库不会匹配。命令只给分支名而不给 PR 号或 PR 链接时无法确定基仓库，按「无法解析」处理（§5.4）；对应 B7 卡上的仓库栏写「仓库未知」（§12.4）。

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
| `b7` | `INTEGER NOT NULL DEFAULT 0` | 1 表示由执行层守卫 B7 触发的卡（§5.4）。B7 批准本身记为一张新的授权，状态 `used`，`b7=1` |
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
4. **升级时仍未终结的授权全部过期**：`status IN ('pending','approved')` 的行改成 `expired`、`decision='expired'`。这些行没有仓库、PR、SHA 绑定，也没有新列的值，不能继续被领用。对 `kind='decision'` 且 Bot 未删除的行，在同一事务里写入 `authorization:<id>:expired` 过期唤醒（原因 `schema_upgrade`）并把卡片终结成 expired，让正在等结果的大脑知道。
5. 重建 `authorizations_pending_source_action` 与另两个索引（§4.1）。
6. 重建 `authorization_rules`（§4.2）。
7. `PRAGMA user_version = 15`。

回滚同 0152 §13：先做 DB14 在线备份；旧二进制拒绝打开 15（`store.go:132-133`）；恢复 DB14 备份后才能启动旧 Relay；备份之后新增的规则、授权、授权唤醒随 15 一起丢弃（D6 要写进发布说明）。

## 5. 授权判定与执行

### 5.0 授权状态机与原子领用

```
                 ┌─ approve_once / approve_always ─▶ approved ──claim──▶ used
 pending ────────┼─ reject ────────────────────────▶ rejected          ▲   │
 (30 min)        └─ now ≥ expires_at_ms ───────────▶ expired           │   │ 仅白名单内「确定未送达」时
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
-- 过期（定时器与惰性路径、以及批准与过期相遇时的就地处理共用）
UPDATE authorizations SET status='expired', decision='expired', decided_at=?
 WHERE id=? AND status IN ('pending','approved') AND expires_at_ms <= ?;
```

`RowsAffected != 1` 的一方得到 `ErrAuthorizationExpired` 或 `ErrAuthorizationConsumed`，不改任何别的状态。批准请求发现行已过期（或批准 UPDATE 因到期条件失败）时，**就地跑过期处理**（写 `authorization:<id>:expired` 唤醒、终结卡片），不要等下一轮定时器（§5.5）。

**规则命中签发也要落库。** 命中仓库规则时，Relay 在返回工具结果之前插入一行 `status='approved'`、`issued_by='rule'`、`rule_id=<规则>`、冻结好的 `repo / PR / headSha`（或 `tag / target`）、`expires_at_ms = now+use TTL` 的授权，再把该授权 id 放进工具结果。没有落库的授权 id 不能被领用。插入 pending 或 approved 行之后必须重新布防到期定时器（§5.5）。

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

绑定值来自 B7 对 prompt 的**解析结果**（§5.4），不是大脑口头声明的参数。`RowsAffected==1` 才算领到；否则按 §5.4 的「授权不可用」分类处理，不得误弹 B7 卡。SQLite 单写者串行化这条语句，所以 N 个并发调用同一授权只有一个成功。

**时序：先领用，后转发。** 所有前置检查（设备在线、能力、`handoffText`）做完之后、调用 `Forward` 之前领用；领到才转发。B7 卡的重放不得领用冻结参数里的原 `repoAuthorization`（§5.4 路径 7）。

**释放（release）只在「确定未送达」时执行**，错误码必须落在下面的**白名单**里，名单以外（含空码）一律保持 `used`：

白名单（确定请求没有离开 Relay，或 Agent 在收包之前就被拒绝）：

- `DEVICE_OFFLINE`（`puck_bridge.go:392-394`，设备不在线）
- `PROTOCOL_UNSUPPORTED`（同文件 `:408-419`，工具集或 `thread.bootstrap` / `turn.start` 能力不够）
- `EXECUTION_POLICY_UNENFORCEABLE`（`:421-423`）
- 以及 `PuckBridge.Forward` 里、调用 `forwardPuck` 之前的拒绝（`:185-207`，QA 写的 185-205 是同一段 `select` 的 `default:` 行；完整返回在 206）：`UNAUTHORIZED`（方法或来源不允许，`:186-187`）、`RECURSION_DENIED`（`:193-194`）、`OVERLOADED`（写配额 `:199-200`，以及信号量 `:202-206`）。`:196-197` 的 `UNAUTHORIZED`（`interaction.respond` 没有当前用户决定）也在这段里，执行转发用不到，但同属白名单码。

不释放的例子（表驱动覆盖，验收 A11）：

- 空错误码。`fromResult`（`tools/handler.go:1021-1030`）会把空码映射成 `PUCK_UNAVAILABLE`，无论看原始空码还是映射后的码，都不释放。
- `PUCK_UNAVAILABLE`
- `OUTCOME_UNKNOWN`（超时、发送失败、取消）
- Agent 自定义错误码（任何不在白名单里的码）
- `FEATURE_DISABLED`、`INVALID_ARGUMENT`（`forwardPuck` 里也有，`:396-406`，但主要针对大脑方法；不在白名单里，保持 `used`）

释放 SQL：

```sql
UPDATE authorizations
   SET status=CASE WHEN expires_at_ms > ? AND (rule_id='' OR EXISTS(SELECT 1 FROM authorization_rules r WHERE r.id=authorizations.rule_id)) THEN 'approved' ELSE 'expired' END,
       used_at=NULL, used_at_ms=NULL, claim_token='', claimed_tool=''
 WHERE id=? AND status='used' AND claim_token=?;
```

释放不延长期限，且只释放自己的令牌。不释放时工具结果仍带 `authorizationId`，并提示大脑先去 GitHub 上核实状态，再决定是否重新申请。

**撤销规则要同时失效它签发、尚未使用的授权**：`RevokeAuthorizationRule`（`store.go:837`）改成同一事务里 `DELETE` 规则并 `UPDATE authorizations SET status='expired', decision='expired' WHERE rule_id=? AND status='approved'`。该事务内的所有读写必须走事务版函数（§5.2 的 N6）。领用 SQL 里的 `EXISTS` 是第二道保险：撤销与领用并发时，要么领用先提交（这次执行合法，撤销在其后生效），要么撤销先提交（领用失败）；不会出现撤销已提交却仍能领到的情况（验收 A9）。

**执行类授权（`kind='execution'`，既有的 `start_task`／`send_turn` 卡）** 沿用 0138 的单次执行语义，只做两处收敛：词汇改成 `used`；`Decide` 与领用合并进同一个事务（现状是 `Decide` 和 `Consume` 两个事务，`authz.go:88-169`，中间失败会留下永远 approved 的行）。转发失败仍按现状把卡标成 failed，不释放（保持 0138 行为，避免改变既有语义）。执行类授权到期不发唤醒，这是 0138 的现有行为，P2 保持并写入 §12.8。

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
  1. 校验 `action_hash`，执行 §5.0 的批准 UPDATE（或拒绝）；若批准 UPDATE 因到期失败，就地跑过期处理，不写批准唤醒；
  2. `approve_always` 时插入规则（§5.3）；
  3. 向 `brain_wakes` 写入唤醒：`task_key = dedupe_key = "authorization:<id>:<decision>"`（例如 `authorization:<id>:approve_once`、`authorization:<id>:approve_always`、`authorization:<id>:reject`、`authorization:<id>:expired`），`ON CONFLICT(assistant_id, task_key) DO NOTHING`。**必须带状态后缀**：若只按 `authorization:<id>` 去重，批准唤醒还在队列里时，随后的过期唤醒会被 `DO NOTHING` 悄悄丢掉（N4）。过期事务在写入 `authorization:<id>:expired` 的同时，删除同一授权尚未投递的 `authorization:<id>:approve_once` / `approve_always` 唤醒，避免大脑先收到过期、再收到批准；大脑以授权行的当前状态为准。
  4. 把授权卡终结成 `approved` / `rejected` / `expired`（`approved` 的文案是「已批准，等待执行」，不是 `consumed`；卡片更新用同一事务内的变体）。
  任何一步失败整个事务回滚，授权仍是 pending，Walk 可以重试；提交之后才 `armWakeTimer`、重新布防到期定时器与 `pumpAssistant`。提交后进程崩溃由启动时的重新布防（0152 §10.4）补上投递。

- **单连接与事务版函数（N6）。** `OpenStore` 把连接数限制为 1（`store.go:91`）。开启事务之后，写入唤醒、插入规则、更新卡片、撤销规则、过期处理，都**必须走接收 `*sql.Tx` 的事务版函数**（例如 `upsertBrainWakeTx`、`insertAuthorizationRuleTx`、`upsertMessageTx`），不得再调用走 `s.db` 的公开方法，否则会在唯一连接上自死锁。W1 的故障注入测试必须带超时（建议 5 秒），死锁不得把测试套件挂住。

- **专用的唤醒模板。** `authorization:` 唤醒不走 `taskEventEnvelope`（它会把 `wake.TaskKey` 当 `taskId` 展示，`watcher.go:588`、`watcher.go:715`），改用 `authorizationEnvelope`：只含 `authorizationId`、结论、动作、仓库、PR 或 tag、SHA，以及按工具集版本选择的指令。卡片 JSON 的 `source` 为 `authorization`，没有 `taskId` 字段。
  - 工具集 15，批准（`approve_once` / `approve_always`）：指令要明确「本回合立即执行」，不能只是「把 id 填进执行调用」（#103：旧措辞后半句「拒绝或过期时不得执行」被大脑当成了不执行，批准后只回复确认）。模板为「Walk 已批准 {actionType} {repo} #{PR}（headSha {sha}）（打 tag 时为 tag {tag}（target {target}））。本回合立即执行一次：如果可信上下文里有同设备、同目录的可复用线程就调用 `send_turn`，否则调用 `start_task`，并把 `repoAuthorization` 设为 {authId}；命令必须带 `-R`、`--squash`、`--match-head-commit`（打 tag 时带 `-R` 和 `--target`）。不要再调用 `request_authorization`，也不要只回复确认。执行完后在原群聊或原会话里汇报结果。」批准分支不含「不得执行」。
  - 工具集 15，拒绝或过期：「授权 {authId}（动作摘要）已拒绝或已过期，不得执行，并向 Walk 说明」，不出现 `send_turn`、`start_task`、`repoAuthorization` 或「立即执行」。
  - 措辞只改指令文本；卡片 JSON 字段、领用（claim）、规则存在性检查与 B7 守卫都不变，所以措辞即使被误读，也不会绕过执行层。
  - 工具集 14 及以下：**不得出现 `repoAuthorization` 这个字段名**（旧大脑不认识，写了反而会再弹一张卡，N7）。措辞改为：已批准／已拒绝／已过期；当前大脑还是工具集 14，请等待 Desktop Agent 升级到工具集 15 后再执行；在此窗口内如果直接执行合并或打 tag，执行层守卫仍会再弹卡。

- **投递：回合被接受之后才删除唤醒。** 新增 `deliverAuthorizationWakeLocked`。它与群唤醒路径一样，会等待大脑回合的启动结果（`startBrainTurnTriggered`，群路径在 `watcher.go:661-668`），而不是走非群路径的先删后投（`watcher.go:578-608`），并且**不走** `deliverGroupWakeLocked` / `groupWakeContext`（后者无法解析 `authorization:` 键，见 §5.6）。QA 写的 `watcher.go:521-523` 是 `pumpAssistant` 加锁并调用 `pumpLocked` 的位置，其本身不等待回合结果；相邻的 `:528-530` 会在已有回合进行时停止泵送。

  **回队方式不得照搬群唤醒。** 群路径在回合被拒绝时调用 `UpsertBrainWake`（`watcher.go:665-668`），而 `UpsertBrainWake` 是 `INSERT INTO brain_wakes … ON CONFLICT(assistant_id, task_key) DO UPDATE`（`watch_store.go:311-314`）。投递在等待回合结果的窗口里，过期定时器可能已经提交并删掉了批准唤醒、写入了过期唤醒；此时再 `INSERT` 会把批准唤醒复活，大脑就可能先收到过期、再收到一张过期的批准。因此：
  - 回合被拒绝或报错：只用 `UPDATE brain_wakes SET not_before=? … WHERE id=?` 把 `NotBefore` 调到 `now + 2 s`（指数退避，上限 30 s）。`RowsAffected==0`（行已被过期事务删掉）时**不得再插入，也不得调用 `UpsertBrainWake`**。不写文本回退消息、不 `RecordWake`。
  - 其它会把授权唤醒写回队列的路径同样只允许 `UPDATE … WHERE id=?`，行不在了就结束。这包括打断进行中的回合后、类似 `module.go:1514-1516` 对群唤醒那种 `UpsertBrainWake` 的回队。
  - 大脑未就绪或设备离线：若行还在，就留在队列，设备上线后经 `reconcileDevice` 投递（0152 §10.5）；不得为了「留在队列」再插入一行已经删掉的唤醒。
  - 回合被接受：`DELETE` 该唤醒。若过期事务已经删掉了这一行，删除是空操作，同样不得再插入。
  - **限频旁路（N10）**：在 `nextWakeTimeLocked`（`watcher.go:478-509`）里，若 `taskKey` 带 `authorization:` 前缀，直接返回 `now`，不套用默认的 5 分钟任务间隔、全局每分钟 6 次，也不套用 `group:` 的每分钟 20 次。`enqueueLocked`（`:451`、`:464`）和 `pumpLocked`（`:545`）都经过这个函数，所以旁路点就在这里。授权唤醒不写 `wake_log`、不调用 `RecordWake`，因此也不占用其它唤醒的全局额度。
- 授权来自群来源回合时的链归属见 §5.6。
- 这一修正对所有 `request_authorization` 生效，不只是仓库动作（D4）。

**「恰好一次」的准确含义**：状态变更与唤醒入队在同一事务里要么都发生要么都不发生，所以不会出现「批准了但大脑永远不知道」，也不会因重试多写出第二个相同后缀的唤醒（`ON CONFLICT DO NOTHING`）。唤醒投递是「回合被接受之后才删除」，回合失败时若行还在则用 `UPDATE … WHERE id=?` 回队，所以不会因为投递失败而丢唤醒。若过期事务已经删掉了该行，回队不得把它插回来；接着投递的是过期唤醒。

**授权行的当前状态是唯一真相来源。** 过期之后的领用一律返回 `AUTHORIZATION_EXPIRED`，不弹卡、不转发。即使大脑刚才收到过批准唤醒（回合已接受，或过期发生在领用之前），只要领用时该行已是 `expired`，结果仍是 `AUTHORIZATION_EXPIRED`，不得按批准信封执行，也不得改走 B7 卡（W10–W12）。

唯一残留的窗口是「回合已被接受、唤醒尚未删除时进程崩溃，且该授权此时尚未过期」：重启后可能再投一次批准唤醒；信封里的 `authorizationId` 要求大脑对同一 id 只处理一次。这个窗口与 P1 群唤醒相同，跨进程无法消除（已知限制 12.5）。若崩溃时授权已经过期，批准唤醒不得被复活，随后投递过期唤醒。大脑之后 `start_task`：授权仍有效且已被用过则 `AUTHORIZATION_USED`（G14）；已经过期则 `AUTHORIZATION_EXPIRED`；两种情况都不弹卡、不转发。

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
| 合并 | `gh pr merge …`；`gh api` 访问 `repos/{o}/{r}/pulls/{n}/merge`（任何方法）；`gh api graphql` 且正文含 `mergePullRequest`、`enablePullRequestAutoMerge`、`mergeBranch`；`git push <remote> <src>:<默认分支>`（`HEAD:main`、`HEAD:refs/heads/main`、`master`，含 `+` 与 `--force`）；`git push --all`、`--mirror`；**`git merge <x> && git push origin main`（及等价的 `||`、`;`、换行串联，目标分支为 `main` / `master` / 默认分支）**；**单独的 `git push origin main` / `git push origin master`（无冒号、前面没有 `git merge`）** | `squash_merge` 类 |
| 打 tag | `git tag <名称>`（创建形态，`-l`、`--list` 除外）；`git push <remote> <tag>`（`refs/tags/…`、形如 `v0.3.0` 的裸 tag、`--tags`、`--follow-tags`）；`gh release create <tag>`；`gh api` 对 `…/git/refs`、`…/git/tags`、`…/releases` 的 POST | `create_tag` 类 |

**第二步：判断一次授权能不能满足这条命令。** 只有下列形态**可以被一张 repo 授权满足**，其余一律只能走 B7 卡：

- 调用里**恰好一个** B7 命令（多个就走 B7 卡，一张授权只对应一次动作）。
- 合并：`gh pr merge <PR号或 PR 链接> -R|--repo owner/name --squash --match-head-commit <40位SHA>`；或 REST `…/pulls/{n}/merge` 且带 `merge_method=squash` 与 `sha=<40位SHA>`。命令里必须显式给出仓库（`-R`/`--repo`、PR 链接或 API 路径），Relay 无法从工作目录推断仓库。
- 打 tag：`gh release create <tag> -R owner/name --target <40位SHA>`，且**没有**附件或资产文件（没有额外位置参数、没有 `--attach` 及同类旗标）；或 `gh api -X POST repos/owner/name/git/refs -f ref=refs/tags/<tag> -f sha=<40位SHA>`。
- 解析出的 `(动作类型, 仓库, PR 号 | tag, headSha | target)` 必须与授权行完全一致（§5.0 的领用 SQL）。仓库按 §3.2 规范化，PR 链接里的仓库与 PR 号也参与比对；`-R` 与 PR 链接指向不同仓库时视为无法解析。
- **永远不能被授权满足**（只能 B7 卡，且卡上无 `approve_always`）：`--admin`、`--auto`、`--merge`、`--rebase` 或不带策略旗标（交互式）、不带 `--match-head-commit`、`gh api graphql` 合并、`git push <remote> HEAD:main`、`git merge <x> && git push origin main`、**单独的 `git push origin main` / `git push origin master`（无冒号、前面没有 `git merge`，同样不能被任何授权满足）**、`git tag` 加 `git push origin v0.3.0`（Relay 不知道 `origin` 指向哪个仓库，卡上仓库栏写「仓库未知」）、`-R` 缺失、分支选择器、`--hostname` 或非 github.com 主机。
- **`gh release create` 带附件或资产文件**：不能被仓库授权满足；B7 卡只提供「拒绝」，不提供批准，文案写明不允许随 release 上传附件。不带附件的形态可以走「仅这一次允许」，卡上必须写明「批准后将在 GitHub 上发布正式 release」。
- 无法解析（引号不闭合、变量展开、`eval`、脚本文件名）：B7 卡，仓库栏写「仓库未知」。

**第三步：自然语言兜底（N8）。** 指令里没有可解析的命令，但同时出现「动词＋对象」的意图表述时才触发 B7 卡。**单独出现** `merge`、`tag`、`release`（或其中文对应词）不够。表驱动，正反例都有测试，例如：触发——`merge the PR`、`squash and merge #27`、`合并 PR 27`、`打 tag v0.3.0`、`发布版本 v0.3`、`release v0.3`；不触发——`merge sort`、`tag the elements`、`stagger`、以及只含 `merge` / `tag` / `release` 一词、没有对象的句子。词表放在代码常量里，修改要补正反例。

另外用一份**历史 prompt 负例夹具**（实现时放在仓库内的 testdata，来自既有单元／e2e 夹具与公开示例，不使用 Walk 的真实消息）测量误报率：该夹具里的每一条都必须不触发 B7。误报的代价是多一张卡，不会放行；夹具回归的目标是误报率为 0。

**授权不可用时的分流（N1，取代 rev 2「一律改走 B7 卡」）：**

| 情况 | 行为 |
|---|---|
| 提供了 `repoAuthorization`，该行已是 `used` | 工具错误 `AUTHORIZATION_USED`，带上原来的授权 id；**不**弹 B7 卡，不转发 |
| 该行已是 `expired` | 工具错误 `AUTHORIZATION_EXPIRED`，带原 id；不弹卡，不转发 |
| 签发它的规则已被撤销（或领用时 `EXISTS` 失败且状态因此是 expired） | 工具错误 `AUTHORIZATION_REVOKED`，带原 id；不弹卡，不转发 |
| 授权存在且仍是 `approved`，但与解析出的动作、仓库、PR、SHA、tag 不一致 | **这是唯一因「已有授权但对不上操作」而弹 B7 卡的情况**。卡上写明原因 `mismatch` |
| 未提供 `repoAuthorization`、id 不存在，或命令无法被任何授权满足 | B7 卡（没有可用的仓库授权，不是「用过的授权再弹一张卡」） |

判定顺序：先看提供的 id 是否属于 used / expired / revoked（这类直接返回工具错误），再看是否与操作匹配。**以授权行在领用那一刻的状态为准，不以唤醒信封为准。** 过期之后的领用一律 `AUTHORIZATION_EXPIRED`，不弹卡、不转发，即使大脑先收到过批准唤醒（W12）。唤醒重投后大脑再次 `start_task` 同一已用 id，必须走 `AUTHORIZATION_USED`：不再生成新卡，也不转发（验收 G14）。

**B7 卡的内容与批准（N2）：** 标题「执行层检测到合并或打 tag」，显示命令族、解析出的仓库与 PR 或 tag（解析不出或仓库只在 remote 里就写「仓库未知」）、命令片段（≤200 字符，令牌类字符串打码）。`gh release create` 的卡必须写明「批准后将在 GitHub 上发布正式 release」；带附件的只给「拒绝」。其它 B7 卡只有「拒绝」和「仅这一次允许」。

批准 B7 卡时：

- **批准本身记为一张新的授权**（就是这张 B7 卡对应的那一行）：`kind='execution'`、`b7=1`、`issued_by='card'`，执行成功后状态为 `used`。不要去领用冻结参数里原来的 `repoAuthorization`。
- 重放走 `ExecuteAuthorized`（路径 7）时，`authorized=true` 会跳过 `Authorize`。转发漏斗必须识别这是 B7 执行卡的重放：只把**这张 B7 授权**记成 `used`，即使冻结参数里还带着原来的 `repoAuthorization`（可能已 used，也可能是一次 mismatch 里仍有效的另一张授权），也**不得再领用**它。
- 因此「一张因 used 而误弹的 B7 卡」在 N1 之后不再出现；等价验收是：因 mismatch 或缺授权而弹出的 B7 卡，批准后恰好转发 1 次，原授权行的状态不变，库里多一行 `b7=1` 且 `used` 的授权（验收 G15）。作为路径 7 的稳健性用例，即使冻结参数里带着一个已经 `used` 的 id，批准后仍然只转发 1 次，且不尝试领用那个 id。

**能通过守卫的路径清单**（每一条都要说明在哪里校验、在哪里领用）：

| 路径 | 代码位置（e1c4ad3） | 校验 | 领用 |
|---|---|---|---|
| 1. `start_task` 新线程 | `startTask`（`handler.go:258`）→ `authorizationResult`（`:313`、`:375`）→ `bootstrapStart`（`:317`、`:399-404`） | `toolBackend.Authorize`（`module.go:686`）里 B7 | `bootstrapStart` 中、`Forward(thread.bootstrap)`（`:404`）之前 |
| 2. 目标变化后重建线程 | `reuseStartTask`（`:333`）→ `authorizationResult`（`:347`）→ `bootstrapStart`（`:351`） | 同 1 | 同 1 |
| 3. 同一消息或同一 `clientTaskId` 命中已有任务 | `:283-288`、`:297-298` 直接返回已有任务 | 不转发，不是执行路径 | 不领用 |
| 4. 自动并入已有线程 | `steerReusableStart`（`:301`、`:458`）→ `continueReusableTask`（`:469`、`:516`）→ `sendTurn(…, false)`（`:537`） | 并入后的 `send_turn` 走路径 6 | 路径 6。注意 `continueReusableTask` 手工拼 payload（`:521-526` 只有 `taskId`、`text`、`riskTags`、`clientMessageId` 等），`repoAuthorization` 不显式带上就会丢，导致守卫误弹卡 |
| 5. 冻结参数 | `authorizationResult` 的 `json.Marshal(input)`（`:376`） | 冻结的是解码后的 `StartTaskRequest`，未知字段会被丢掉 | 因此 `repoAuthorization` 必须是 `StartTaskRequest` 与 `SendTurnRequest` 的正式字段，测试断言冻结参数里保留它 |
| 6. `send_turn` | `sendTurn`（`:685`）→ `Authorize`（`:729`）→ `Forward(turn.start)`（`:750`） | `Authorize` 里 B7 | `:750` 之前 |
| 7. 授权通过后的重放 | `ExecuteAuthorized`（`:131`）→ `authorized=true` 跳过 `Authorize`（`:312`、`:728`） | B7 的判定在建卡时已定，冻结参数受 `action_hash` 保护 | **B7 卡（`b7=1`）的重放只把这张 B7 授权记为 used，不得领用冻结参数里的 `repoAuthorization`。** 非 B7 的执行类卡（0138 的 `start_task`／`send_turn`）保持原领用语义。仓库决策授权的领用只发生在路径 1、2、4、6 的转发漏斗里，不发生在批准时 |

实现上把路径 1、2、6 的两处 `Forward` 收口到同一个函数：先做 B7 解析与分流（工具错误 / B7 卡 / 领用），需要仓库授权就领用，领到才转发，白名单内的明确失败就释放（§5.0）。路径 7 走同一漏斗的「已授权重放」分支，不再二次领用原 id。

**Full 模式下 B7 只是尽力而为。** Full 的执行线程是 `approvalPolicy=never` + `danger-full-access`（`internal/codex/appserver/execution.go:24-30`），Relay 看不到执行模型实际跑了什么命令，只能看到大脑发来的 prompt。B7 因此是「转发路径上的闸」，不是强制边界：刻意改写命令（别名、脚本文件、环境变量拼接、让执行模型自己决定怎么合并）可以绕过。**硬兜底必须在 GitHub 侧**：受保护分支（要求 PR 与审批、禁止管理员绕过、限制谁能直接推默认分支）、tag 保护规则，以及执行主机上只给最小权限的凭据。§12 与授权卡上都要写明这一点。

**`respond_interaction` 不能被大脑用来自行批准执行线程里的命令（§12.6，已核对）。** 该工具走 `h.forward(..., "interaction.respond")`（`handler.go:156-157`）。`PuckBridge.Forward` 要求 `consumePuckDecision` 成功，否则拒绝为 `UNAUTHORIZED`，「interaction response requires a current user decision」（`puck_bridge.go:196-197`，QA 写的 195-197 含上一分支的收括号）。没有当前用户决定时，大脑不能自己批准执行线程的 `gh` 命令。验收 G16 覆盖此路径。

### 5.5 到期定时器（持久化）

- Relay 维护一个到期定时器，设到 `authorizations` 里 `status IN ('pending','approved')` 的最小 `expires_at_ms`（走 `authorizations_expiry` 索引），到点处理所有已到期的行；Relay 启动时先扫一遍再布防，不依赖谁碰到这张授权。
- **每次新写入 pending 或 approved 授权时（`Request`、规则签发、`Decide` 批准）都必须重新布防到期定时器**（N10），否则新卡的到期时刻比当前闹钟更早时会漏过点。
- 到期事务：执行 §5.0 的过期 UPDATE；对 `kind='decision'` 且 `issued_by='card'` 的行，在同一事务里写入 `authorization:<id>:expired` 唤醒（`decision` 为 `expired`，原因 `pending_expired` 或 `approved_unused_expired`），删除尚未投递的同 id 批准唤醒，并把卡片终结成 expired；规则签发的、未使用就过期的授权不发唤醒（大脑已经同步拿到了结果）。执行类授权到期不发唤醒（§12.8）。该事务同样必须走事务版函数（N6）。
- 批准与过期并发时：由 §5.0 两条带条件的 UPDATE 决定唯一的赢家；输的一方得到 `ErrAuthorizationExpired` 或 `ErrAuthorizationConsumed`，不会同时产生「已批准」和「已过期」两个唤醒。若批准请求与到期相遇（批准 UPDATE 因 `expires_at_ms` 条件失败，或读到的行已经到期），**就地跑过期处理**，不要把过期唤醒留给下一轮定时器。
- 过期唤醒与批准、拒绝唤醒走同一投递路径（§5.2）。

### 5.6 群来源与链预算（对应 0152 §15.6；D7 按 N5 修订）

- 授权请求时，如果当前回合来自群（`pendingTurn` 里有 `groupID`、`chainKey`，同 `SaveTask` 的做法，`module.go` 中 `toolBackend.SaveTask`），把 `group_id`、`chain_key`、`group_message_id` 冻结到授权行。
- **专用投递函数 `deliverAuthorizationWakeLocked`**：从**授权行**读出冻结的群、链和消息 id，不要调用 `groupWakeContext`（`group_relay_store.go:298-308`）——它只认识 `group:` 前缀或 `task_group_context` 里的任务 id，解析不了 `authorization:<id>:<decision>`。也不得把授权唤醒交给 `deliverGroupWakeLocked`：链已 stopped 时，该函数会把非 `group:` 唤醒挂起（`watcher.go:634-641`）。
- `groupTaskWakeSuspended`（`group_relay_store.go:319-331`）对 `authorization:` 前缀必须直接返回「不挂起」（与 `group:` 前缀同样的早退），否则 `pumpLocked`（`watcher.go:539`）和 `armWakeTimerLocked`（`wake_clock.go:57`）会把授权唤醒跳过。现状按 `task_id` 查找，通常查不到，但不能依赖这个巧合。
- 信封带上冻结的三项，并让随后的回合带着冻结的 `groupID`、`chainKey`，所以大脑之后的 `post_group` 落在**原来的链**上，不会因为「没有群来源」而并入唯一的 active 链或新开一条链。
- 唤醒本身不计跳，不动 `idle_hops`；也不占用 §5.2 所述的唤醒限频。
- **stopped 链上的 `post_group` 不会被拒绝**（这是对 rev 2 前提的更正）。`PostGroup` 在 `chain.Status == "stopped"` 时把 `targets` 置空（`group_relay_store.go:162-168`），但仍然插入消息（`:169` 之后）；计跳只在 `CountHop && status=='active'` 时发生（`:130`）。因此：消息发出、不触发 @ 唤醒、不新开链、`hop_count` 与 `idle_hops` 不变。D7 采纳这一事实：授权唤醒在链已 stopped 时仍然投递；随后大脑若 `post_group`，按上面的现有语义落账。验收 G-X2 断言这四件事。

## 6. 工具契约（工具集 15）

- `request_authorization` 新增可选属性 `repo`、`pullRequest`、`headSha`、`tag`、`target`。动作是 `squash_merge` 时 `repo`、`pullRequest`、`headSha` 必填，是 `create_tag` 时 `repo`、`tag`、`target` 必填（§3.3）。描述写明：合并只用 `squash_merge`、打 tag 只用 `create_tag`；命令必须写成 §5.4 的可满足形态（`-R`、`--squash`、`--match-head-commit`、`--target`）；结果可能是立即放行、`AUTHORIZATION_REQUIRED` 加稍后唤醒，或拒绝；合并和打 tag 一律走规则或卡片，Full Access 也不例外；本工具只负责取得授权，不执行合并。
- `start_task`、`send_turn` 新增可选 `repoAuthorization`（授权 id）。执行时若该 id 已 used / expired / revoked，分别返回 `AUTHORIZATION_USED` / `AUTHORIZATION_EXPIRED` / `AUTHORIZATION_REVOKED`，并带回原 id。
- **按版本解码**：`DecodeAuthorization` 增加版本参数。工具集 15 的 schema 与解码器接受新字段；工具集 14 及以下仍沿用旧的严格解码（`rejectUnknown`，新字段报 `INVALID_ARGUMENT`），工具定义快照按版本固定。处理器取 Bot 的 `toolset_version` 来选择解码器。
- 系统上下文增加一段：合并和打 tag 前先 `request_authorization`，拿到批准后把 id 填进执行调用的 `repoAuthorization`；被拒绝或过期时不得执行，并在群里或 1:1 说明；Full 模式下合并和打 tag 同样如此。**这段只发给工具集 15 的大脑**；工具集 14 的系统上下文不得提到 `repoAuthorization`（§8）。
- `toolcontract.Version` 升为 15，Desktop Agent 广告 15。

## 7. Web

- 授权卡：仓库动作显示「仓库 `wu8685/lauren` · squash merge · PR #27 · head `abc1234`」或「仓库 … · 打 tag `v0.3.0` · 目标 `abc1234`」，加一行固定说明「合并和打 tag 一律需要规则或你的确认（Full Access 也一样）」。「以后都允许」的提示写明作用域「此 Bot 在 wu8685/lauren 上的 squash merge」。
- B7 卡：不显示「以后都允许」，只有「拒绝」和「仅这一次允许」；显示解析结果；仓库解析不出时写「仓库未知」；加一行「Full 模式下执行层检测只是尽力而为，请配合 GitHub 分支保护」。`gh release create` 的卡必须写明「批准后将在 GitHub 上发布正式 release」；带附件的只显示「拒绝」。
- 规则列表：仓库规则显示「动作 · 仓库 · 创建于主机 X · 创建时间」，不显示目录；设备＋目录规则不变；旧的 `request_authorization:squash_merge` 规则标「旧规则，不再放行合并」。
- 生成协议类型同步新字段；`npm test` 与 `npm run build` 进入门禁。

## 8. 兼容

- 工具集 14 及以下的大脑：`request_authorization` 没有 `repo`。动作是 `squash_merge` 或 `create_tag` 时，Relay 仍按仓库动作处理：一律弹卡，卡片显示「未提供仓库」。`approve_always` 返回 `AUTHORIZATION_SCOPE_INVALID`（不能生成仓库规则），`approve_once` 和拒绝可用。14 的大脑带 `repo` 会被解码器按旧 schema 拒绝（§6）。B7 守卫对旧大脑同样生效，它们没有 `repoAuthorization`，所以合并和打 tag 总是 B7 卡。
- **发给工具集 14 的措辞必须不同（N7）**：批准、拒绝、过期唤醒和系统上下文都不得出现 `repoAuthorization`。旧大脑不认识这个字段，若按 15 的指令去调用，会因未知字段再弹一张卡。改为说明当前工具集尚未升级，请等待 Desktop Agent 升到 15 后再执行；在此窗口内直接执行仍会走 B7 卡。
- **Relay 已升 schema 15、Agent 尚未升到工具集 15 的窗口**必须写入发布说明（D6）：先 Relay、后 Agent 的顺序与 P1 相同；窗口期内旧大脑收不到新字段，批准唤醒用 14 的措辞，执行层仍然拦合并和打 tag（弹 B7 卡）。窗口在全部在线主机轮换大脑并广告工具集 15 之后结束。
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
| R3 | `approve_once` | decide 成功；不生成第 2 张卡；授权 `approved`；`brain_wakes` 恰好 1 个 `authorization:<id>:approve_once`（内容 `approve_once`），投递后为 0 |
| R4 | `approve_always` 后同仓库另一个 PR | 生成 1 条规则（`repo:squash_merge`，仓库规范化，设备、目录为空串，`host` 为大脑设备）；第二次 0 张卡、1 条自动记录、新增 1 行 `issued_by='rule'` 的 approved 授权，工具结果 `decision:"rule"` |
| R5 | 仓库写法：大小写、`https://…/.git/`、`git@github.com:…`、`ssh://…`、PR 链接、带 `?query` | 命中同一规则；GHE 主机、带口令 URL、分支选择器被拒绝 |
| R6 | 换仓库、换 Bot | 弹卡 |
| R7 | 只有 merge 规则时申请 `create_tag` | 弹卡 |
| R8 | 撤销后 | 恢复弹卡 |
| R9 | 已有设备＋目录规则 `request_authorization:squash_merge` | 不放行仓库动作，弹卡 |
| R10 | decide 请求里伪造 `repo` 或 `action` | 被忽略；规则仓库等于冻结仓库 |
| R11 | 拒绝 | 恰好 1 个 `authorization:<id>:reject` 唤醒；不生成规则 |
| R12 | 过期 | 恰好 1 个 `authorization:<id>:expired` 唤醒 |
| R13 | 别名黑名单整串（`merge`、`rebase_merge`、`push_tag`、`release` 等） | `REPO_ACTION_UNSUPPORTED` |
| R13b | `emergency_stop`、`deploy_to_staging`、`format`、`stagger` | 按普通 0138 动作处理，不受仓库规则影响 |
| R14 | 工具集 14 的大脑申请 `squash_merge`、不带 `repo` | 弹卡；`approve_always` 返回 `AUTHORIZATION_SCOPE_INVALID` 且卡仍 pending；`approve_once` 可用；带 `repo` 被旧解码器拒绝；批准唤醒与系统上下文都不含字符串 `repoAuthorization` |
| R15 | 非仓库动作的 `request_authorization`（如 `deploy`）批准 | 不再二次弹卡，唤醒恰好 1 次（D4） |
| R16 | 回归（D4）：已有设备＋目录规则的 `start_task`、`send_turn`、`request_authorization:deploy` | 仍然自动放行，行为与 e1c4ad3 一致；与 R9 并存 |
| R17 | 同一回合先申请 `squash_merge` 再申请 `create_tag`（相同来源消息） | 2 张不同的卡；重复申请同一动作仍返回同一张卡 |
| R18 | 缺 `pullRequest`／`headSha`／`target`，或 SHA 不是 40 位十六进制 | `INVALID_ARGUMENT` |

### 9.3 授权状态机与原子领用（对应 §5.0）

| 编号 | 场景 | 断言 |
|---|---|---|
| A1 | 状态迁移表 | pending→approved/rejected/expired、approved→used/expired、used→approved（release）合法；其它迁移被拒 |
| A2 | 规则命中签发 | 返回授权 id 之前该行已落库（`issued_by='rule'`、冻结对象、`expires_at_ms`）；返回的 id 在库里查得到；签发后到期定时器被重新布防 |
| A3 | 并发领用 | `-race` 下 N（≥32）个 goroutine 用同一授权 `start_task`：`Forward` 恰好 1 次；其余得到 `AUTHORIZATION_USED`（**不是** B7 卡）；`used` 行恰好 1 个 |
| A4 | 条件逐项不满足 | 过期、他人的 Bot、动作不同、仓库不同、PR 号不同、SHA 不同、tag 不同、已使用：每项不转发。used / expired / revoked 为对应工具错误且无新卡；对象不匹配为 B7 卡（原因 `mismatch`） |
| A5 | 先领用后转发 | 在 `Forward` 之前断言 `used_at` 已写入；转发被拦截时断言没有悬空的 approved |
| A6 | 白名单内的确定未送达 | `DEVICE_OFFLINE`、`PROTOCOL_UNSUPPORTED`、`EXECUTION_POLICY_UNENFORCEABLE`、`UNAUTHORIZED`、`RECURSION_DENIED`、`OVERLOADED`：release 回 approved，期限不变；之后同一授权可再次领用 |
| A7 / A11 | 白名单以外不释放（表驱动） | 空错误码、`PUCK_UNAVAILABLE`、`OUTCOME_UNKNOWN`、Agent 自定义码（如 `AGENT_FOO`）：保持 used，不释放；工具结果带 `authorizationId`。空码经 `fromResult` 映射后仍不释放 |
| A8 | 过期边界（fake clock） | `now == expires_at` 时领用与批准都失败；批准路径就地写出过期唤醒；`now == expires_at - 1ms` 成功 |
| A9 | 规则在签发与使用之间被撤销 | 撤销后该规则签发的未用授权变 expired，领用失败并返回 `AUTHORIZATION_REVOKED`；并发撤销与领用（`-race`）只会出现「领用先、执行合法」或「撤销先、领用失败」 |
| A10 | release 只释放自己的令牌 | 他人的 `claim_token` 不能释放 |

### 9.4 唤醒、定时器与群来源（对应 §5.2、§5.5、§5.6）

| 编号 | 场景 | 断言 |
|---|---|---|
| W1 | 故障注入：决定事务内每一步之后注入错误；**测试本身带超时（5 秒）**，超时视为失败（防止单连接自死锁把套件挂住） | 整体回滚：授权仍 pending、没有规则、没有唤醒、卡未变；重试后恰好得到一个唤醒 |
| W2 | 决定事务提交后、`pumpAssistant` 之前崩溃（重启） | 重启后唤醒仍在并被投递 1 次 |
| W3 | 大脑回合被拒绝 | 用 `UPDATE … WHERE id=?` 把 `NotBefore` 后移并留在队列，不调用 `UpsertBrainWake`，不写文本回退消息；回合被接受后才删除 |
| W4 | 大脑离线 | 唤醒入库不失败；设备上线后恰好投递 1 次 |
| W5 | 信封模板 | `authorizationEnvelope` 含 id、结论、动作、仓库、PR 或 tag；不含 `taskId` 字段；卡片 `source=authorization`；工具集 15 才出现 `repoAuthorization`，工具集 14 的信封不含该字符串；五个分支（approve_once、approve_always、reject、expired、工具集 14）分别断言：批准分支含授权 id、「本回合立即执行一次」、`send_turn`/`start_task`、PR 与 SHA（或 tag 与 target）且不含「不得执行」，拒绝与过期分支含授权 id 与「不得执行」且不含执行措辞（#103） |
| W6 | 到期定时器 | 无人操作时，到点自动 expired 并写入 1 个 `authorization:<id>:expired` 唤醒；Relay 在到期期间停机，重启后立即补发；新写入 pending／approved 后闹钟被重新布防，更早的到期时刻不会被漏掉 |
| W7 | 批准与到期并发（`-race` + fake clock） | 对 pending→批准／过期的竞争：唯一赢家，要么 approved 加 `…:approve_*` 唤醒，要么 expired 加 `…:expired` 唤醒，不会两者都有；批准请求与到期相遇时就地跑过期处理 |
| W8 | 授权唤醒旁路限频 | `nextWakeTimeLocked` 对 `authorization:` 直接返回 `now`；不写 `wake_log` / `RecordWake`；连发 25 个授权唤醒不被默认 5 分钟间隔、全局每分钟 6 次或群的每分钟 20 次延迟 |
| W9 | 唤醒键带状态后缀 | 批准唤醒仍在队列时让该授权过期：过期唤醒被写入（不会被 `DO NOTHING` 丢掉）；尚未投递的批准唤醒被删除 |
| W10 | 回合已接受、尚未删除唤醒时过期（fake clock） | 批准唤醒不会被重新入队；接下来投递的是过期唤醒；之后的 `start_task` 得到 `AUTHORIZATION_EXPIRED`，不弹卡、不转发 |
| W11 | 回合还在进行中时过期，随后回合被拒绝（fake clock） | 批准唤醒不会再出现在 `brain_wakes` 里（`UPDATE … WHERE id=?` 的 `RowsAffected` 为 0，不插入） |
| W12 | 批准唤醒已投递、尚未领用时过期（fake clock） | 领用返回 `AUTHORIZATION_EXPIRED`，不弹卡、不转发 |
| G-X1 | 群来源回合申请授权 | 授权行冻结了 `group_id`、`chain_key`、`group_message_id` |
| G-X2 | 该授权的唤醒投递后大脑 `post_group`；链已 stopped | 唤醒仍投递（`groupTaskWakeSuspended` 不挂起 `authorization:`）；随后 `post_group`：**消息发出**、**不触发 @ 唤醒**、**不新开链**、**`hop_count` 与 `idle_hops` 不变**。唤醒本身也不增加 hop |
| G-X3 | 同群另有一条 active 链 | 授权唤醒之后的 `post_group` 不会并入那条无关的链（P1 §15.6 不触发） |

### 9.5 执行层守卫 B7（对应 §5.4）

| 编号 | 场景 | 断言 |
|---|---|---|
| G1 | full，`start_task` prompt 含 `gh pr merge 27 -R o/n --squash --match-head-commit <sha>`，不带 `repoAuthorization` | 1 张 B7 卡，未转发 `thread.bootstrap` |
| G2 | 带 approved、未使用、各项一致的 `repoAuthorization` | 0 张卡，转发 1 次，授权变 used（§5.2 批准时不领用，领用只发生在这里） |
| G3 | 同一 `repoAuthorization` 再用一次 | 工具错误 `AUTHORIZATION_USED`，带回原 id；**0 张新卡**，不转发 |
| G4 | 用 merge 授权去跑 `gh release create` / `git tag` | B7 卡（原因 `mismatch`） |
| G5 | `send_turn` 以及经 `continueReusableTask` 并入的 `start_task` | 与 G1–G4 相同；`repoAuthorization` 没有在并入时丢失 |
| G6 | prompt 不含 B7 命令和「动词＋对象」意图 | 行为与 0138 完全一致（回归） |
| G7 | 跨授权复用 | 授权 PR 27、命令 PR 28；授权仓库 A、命令仓库 B；Bot X 的授权给 Bot Y 用：全部 B7 卡（mismatch 或越权按 ID 不匹配处理） |
| G8 | 命令解析表驱动：`-R`、`--repo`、PR 链接、`gh api …/merge`、`gh api graphql mergePullRequest`、`gh release create`、`git push origin v0.3.0`、`git push --follow-tags`、`git push origin HEAD:main`、`git merge x && git push origin main`、单独的 `git push origin main`（无冒号、前面没有 `git merge`）、`--admin`、`--auto`、缺 `--match-head-commit`、`--merge`、`--rebase`、分号或 `&&` 串联、`bash -c`、here-doc、无法解析的变量、带 `--attach` 或位置参数文件的 `gh release create` | 能满足的形态才可被授权满足；其余都是 B7 卡且无 `approve_always`；带附件的 `gh release create` 只有拒绝、没有批准 |
| G9 | 自然语言（Full 模式）：「合并 PR 27」「打 tag v0.3.0」「squash and merge」 | B7 卡；必须同时有动词和对象。正例反例表（`merge sort`、以及只含 merge／tag／release、没有对象的句子不触发）。历史 prompt 负例夹具的误报率为 0 |
| G10 | B7 命中时已有同 Bot、同设备目录的 `start_task` 规则 | 仍弹卡（不查规则）；`approve_always` 被拒绝 |
| G11 | 冻结参数 | `authorizationResult` 冻结的 JSON 保留 `repoAuthorization` |
| G12 | 账本总断言（`fakecodex` 加 fake `gh`/`git`，Full 模式，只用经 Relay 转发的路径） | fake gh 账本里每一条合并或打 tag 记录，都对应一行 `used` 授权（repo 授权，或 `b7=1` 的执行卡），且仓库、PR 或 tag 一致；没有对应授权的账本条目数为 0 |
| G13 | 已知绕过的固定测试（限制标记） | 经混淆、不含任何意图词的 prompt 可以绕过 B7；该测试把这一限制写成断言，改变检测范围时必须同时改测试和 §12 |
| G14 | 唤醒重投后大脑再次 `start_task` 同一已用 id | `AUTHORIZATION_USED`，0 张新卡，不转发 |
| G15 | B7 卡（因 mismatch 或缺授权弹出）被批准 | 恰好转发 1 次；新的一行授权 `b7=1` 且 `used`；冻结参数里若带原 `repoAuthorization`，该行状态不变、不被领用。稳健性：冻结参数带着一个已经 used 的 id 时，仍然只转发 1 次，且不尝试领用那个 id |
| G16 | 大脑调用 `respond_interaction`、没有当前用户决定 | `PuckBridge` 返回 `UNAUTHORIZED`（`puck_bridge.go:196-197`）；不批准执行线程里的命令，不转发成功的 `interaction.respond` |
| G17 | 不带附件的 `gh release create` B7 卡 | 文案含「发布正式 release」；带附件的卡无批准按钮 |

### 9.6 Schema 与回滚

| 编号 | 场景 | 断言 |
|---|---|---|
| S1 | 14→15 迁移 | 旧规则行数和字段不变，`repo=''`；CHECK 拒绝不合法组合；`integrity_check` ok；`consumed`→`used`；107 行规模的回填 |
| S2 | 旧二进制打开 15 | 拒绝，文件仍是 15 且未改写；恢复 DB14 备份后旧二进制可启动（puck-e2e 进程级场景，同 P1 的 0152-Rollback） |
| S3 | 唤醒跨 Relay 重启 | `authorization:<id>:<decision>` 唤醒在重启后仍恰好投递 1 次 |
| S4 | DDL 一致 | 全新 v15、13→15、14→15 三份库的 `sqlite_master`（`authorizations`、`authorization_rules` 及其索引）、`index_list`、`foreign_key_list` 完全相同；存在 `authorization_rules_assistant` 与指向 `assistants` 的外键 |
| S5 | 迁移故障注入 | 在 `DROP TABLE` 与 `RENAME` 之间、以及 §4.4 每一步之后注入错误：事务整体回滚，库仍是 14、规则与授权不变，重启后再迁移成功 |
| S6 | 升级时在途授权 | 迁移后 pending 与 approved 授权都是 expired；`kind='decision'` 的各有 1 个 `schema_upgrade` 过期唤醒（键为 `authorization:<id>:expired`）；已删除 Bot 的不写唤醒；`execution` 类的卡终结成 expired 且没有唤醒 |

### 9.7 lauren 风格真实验收（真实 Codex，隔离）

在 puck-e2e 的隔离栈里建两个隔离 Bot（`Dev-P2`、`QA-P2`）和一个隔离群，不使用 Walk 的真实 Bot 和消息，不碰生产。仓库用沙箱（D5）。串行步骤：

1. `@Dev-P2` 在沙箱仓库开一个 PR。
2. `@QA-P2` 验收。QA-P2 申请 `squash_merge`（Full Access）→ 弹卡（R2）→ harness 以 owner 身份 `approve_always` → QA-P2 被唤醒，带 `repoAuthorization` 执行合并 → 沙箱账本恰好 1 次 squash merge。
3. QA-P2 申请 `create_tag` → 弹卡（R7）→ `approve_once` → 恰好 1 次打 tag。
4. 第二个 PR：QA-P2 的合并自动放行（R4），群里有自动执行记录；打 tag 仍弹卡。
5. 撤销合并规则后第三次合并弹卡（R8）。
6. 全程链预算不被授权唤醒消耗；链 stopped 时授权唤醒仍投递，随后 `post_group` 发出消息、不触发 @、不新开链、跳数不变（G-X2）。

**真实 Codex 这一档只断言可确定的产物**：沙箱账本条目数与内容、各步的授权卡数量、授权行状态与唤醒数、群消息条数；**不断言大模型生成的文本**。结果写入 puck-e2e 报告 JSON。

## 10. 需要 Walk 决定

- **D1 执行层守卫**（推荐 B，QA 条件；保持此前约定）
  - A：只靠约定，大脑先申请再执行，执行层不拦。改动小，但 Full Access 下不申请就能合并，§14.9 实际挡不住。
  - B：§5.4 的 B7。采纳的前提是 §5.4 的全部要求（授权绑定仓库＋PR 号＋SHA＋tag、命令解析、意图词须动词＋对象同时出现、七条路径逐条校验与领用、used／expired／revoked 不弹 B7 卡）都落地，并且 §12 与卡片明确写出：**Full 模式下 B7 是尽力而为，硬兜底是 GitHub 分支保护与最小权限凭据**。
- **D2 规则是否绑定设备**（0152 §15.1，推荐不绑定，保持 §9 原文；QA 条件）：不绑定时，同一 Bot 在另一台机器上对同名克隆也能自动合并。规则要记录并展示创建时的主机（`host`）和创建时间，让 Walk 能看到规则是在哪里建的。
- **D3 非规范的合并或 tag 动作**（推荐拒绝，QA 条件）：精确整串白名单加整串别名黑名单（§3.1），不做子串匹配；黑名单外的动作名（如 `emergency_stop`、`deploy_to_staging`）按普通 0138 动作处理。
- **D4 批准语义修正的范围**（推荐全部，QA 条件）：所有 `request_authorization` 都改成纯决策并唤醒大脑。必须带回归测试 R16：旧的设备＋目录规则仍然自动放行。
- **D5 沙箱仓库**（QA 条件）
  - 全量门禁用 fake `gh`／`git`：记录**完整 argv**（含 `-R`、PR 链接、`--match-head-commit`、`--admin`、`--auto`、`gh api`、`gh api graphql`、`gh release create`（含是否带附件）、`git push <tag>`、`git push origin HEAD:main`、`git merge … && git push origin main`、单独的 `git push origin main`）、工作目录与相关环境变量，账本是 JSON 行；不连 GitHub，不需要凭据。
  - **另外**在部署前由 Walk 指定一个真实的 GitHub 沙箱仓库（不是 lauren）做一次真实跑：这涉及外部账号与仅限该仓库的凭据，只能由 Walk 创建和配置，实现方不会自行创建；该次运行不进自动门禁，结果记入 `docs/testing/`。
- **D6 发布**：P2 需要 schema 15 和工具集 15，合并后要按 P1 的流程再上线一次（备份 DB14、隔离演练、回滚演练）。发布说明必须写明：**回滚到 DB14 会丢失升级之后创建的仓库规则、授权记录和授权唤醒**；升级时在途的授权卡会被过期；**先升级 Relay、后升级 Agent 的窗口期内，工具集 14 的大脑收不到 `repoAuthorization`，批准唤醒使用不同措辞，直接执行合并或打 tag 仍会弹 B7 卡**。是否等 P3 合并发布由 Walk 定。
- **D7 stopped 链上的授权唤醒**（QA 已按 N5 的表述同意）：授权唤醒即使链已 stopped 也投递（专用投递函数从授权行读取冻结的群和链；`groupTaskWakeSuspended` 不挂起 `authorization:` 前缀）。stopped 链上的 `post_group` **不会被拒绝**：消息发出、不触发 @ 唤醒、不计跳、不新开链（`group_relay_store.go:130,162-168`）。这是对 rev 2「`post_group` 会被拒绝、改用 1:1 汇报」这一错误前提的更正。

## 11. 测试映射（实现时落到 `docs/testing/0152-p2-repo-action-rules.md`）

| 验收 | 层级 | 计划的测试 |
|---|---|---|
| R1–R2、R6–R9、R13、R13b、R16–R18 | `internal/puck` 单元 | `Test0152P2RepoActionAlwaysCardsWithoutRule`（ask 与 full 子测试）、`Test0152P2RepoRuleMatchesBotActionRepoOnly`、`Test0152P2LegacyCWDRuleNeverApprovesRepoAction`、`Test0152P2ActionWhitelistExactMatch`（别名黑名单与 `emergency_stop`、`deploy_to_staging`）、`Test0152P2LegacyRulesStillAutoApprove`、`Test0152P2SameTurnTwoActionsTwoCards` |
| R3、R4、R11、R12、R15 | `internal/puck` 模块 | `Test0152P2DecisionWakesBrainExactlyOnce`（once、always、reject、expired、deploy 子测试；键带状态后缀） |
| R5 | `internal/puck/toolcontract` | `TestNormalizeRepoTable`（含 GHE、带口令 URL、PR 链接、fork 选择器、`.git/`、大小写） |
| R10 | `internal/puck` 模块 | `Test0152P2DecideIgnoresForgedScope` |
| R14 | `internal/puck` 模块 + 契约 | `Test0152P2LegacyToolsetRepoActionScopeInvalid`、`TestDecodeAuthorizationByToolsetVersion`、`Test0152P2Toolset14EnvelopeOmitsRepoAuthorization` |
| A1–A11 | `internal/puck` store、`internal/puck/tools` | `Test0152P2AuthorizationStateMachine`、`Test0152P2RuleIssuedAuthorizationPersisted`、`Test0152P2ConcurrentClaimForwardsOnce`（`-race`；冲突结果为 `AUTHORIZATION_USED`）、`Test0152P2ClaimConditions`（表驱动，含 used／expired／revoked 工具错误与 mismatch 弹卡）、`Test0152P2ClaimBeforeForward`、`Test0152P2ReleaseWhitelist`（表驱动：白名单码释放；空码、`PUCK_UNAVAILABLE`、Agent 自定义码不释放）、`Test0152P2ExpiryBoundaryFakeClock`、`Test0152P2RevokeBetweenIssueAndUse`（含并发）、`Test0152P2ReleaseOwnTokenOnly` |
| W1–W12 | `internal/puck` 模块 | `Test0152P2DecideFaultInjectionRollsBackAll`（带 5 秒超时）、`Test0152P2CrashAfterDecideRedelivers`、`Test0152P2BrainTurnRejectedKeepsWake`（拒绝后用 `UPDATE … WHERE id=?` 回队，不走 `UpsertBrainWake`）、`Test0152P2WakeWhileBrainOffline`、`Test0152P2AuthorizationEnvelopeTemplate`、`Test0152P2ExpiryTimerPersistsAcrossRestart`（含新行重新布防）、`Test0152P2ApproveVsExpireRace`（`-race` + fake clock；含就地过期处理）、`Test0152P2AuthorizationWakeBypassesRateLimit`（断言旁路点在 `nextWakeTimeLocked`）、`Test0152P2WakeKeyStateSuffixKeepsExpiry`、`Test0152P2ExpiryAfterAcceptedTurnBeforeWakeDelete`（W10，fake clock）、`Test0152P2ExpiryDuringInFlightRejectedTurn`（W11，fake clock）、`Test0152P2ExpiryAfterDeliveryBeforeClaim`（W12，fake clock） |
| G-X1–G-X3 | `internal/puck` 模块 | `Test0152P2AuthorizationFreezesGroupContext`、`Test0152P2AuthorizationWakeOnStoppedChain`（消息发出、无 @、无新链、跳数不变；`groupTaskWakeSuspended` 不挂起 `authorization:`）、`Test0152P2AuthorizationWakeDoesNotJoinUnrelatedChain` |
| G1–G7、G10–G11、G14–G17 | `internal/puck/tools` + 模块 + `internal/relay` | `Test0152P2ExecutionGuardRequiresRepoAuthorization`（start_task、send_turn、reuse、continueReusableTask、mismatch、regression 子测试）、`Test0152P2UsedAuthReturnsErrorNotB7Card`（含唤醒重投后再 `start_task`）、`Test0152P2B7ApprovalDoesNotReclaimOriginal`（批准后转发恰好 1 次，不领用原 id）、`Test0152P2CrossAuthorizationReuse`、`Test0152P2GuardSkipsDeviceDirRules`、`Test0152P2FrozenArgumentsKeepRepoAuthorization`、`Test0152P2RespondInteractionRequiresUserDecision`、`Test0152P2ReleaseCreateCardCopyAndAttachments` |
| G8–G9 | `internal/puck` 单元 | `TestB7CommandParserTable`（含 `git merge x && git push origin main`、单独的 `git push origin main`、带附件的 `gh release create`）、`TestB7NaturalLanguageIntents`（必须动词＋对象；正反例）、`TestB7HistoricalPromptsFalsePositiveRate`（testdata 负例夹具，误报率 0） |
| G12–G13 | `cmd/puck-e2e` | 场景 `0152-P2-LedgerInvariant`（`-fake` 与真实 Codex）、`TestB7KnownBypassPinned` |
| S1、S4–S6 | `internal/puck` store | `TestMigrate14To15PreservesRulesAndEnforcesCheck`、`TestSchemaFreshEqualsMigrated15`、`TestMigrate14To15FaultInjection`（DROP 与 RENAME 之间及每一步）、`TestMigrate14To15ExpiresInFlightAuthorizations` |
| S2、S3 | `cmd/puck-e2e` 进程级 | 场景 `0152-P2-Rollback`、`0152-P2-WakeRestart` |
| 工具契约 | `internal/puck/toolcontract` | 版本 15 的 schema 与描述快照；14 及以下的快照不变，且 14 的系统上下文不含 `repoAuthorization` |
| Web | `web/src/puck/PuckWorkspace.test.tsx` | 仓库卡片字段与说明；B7 卡无「以后都允许」、仓库未知、release 文案与带附件无批准；规则列表显示仓库、主机、创建时间、旧规则标记 |
| §9.7 | `cmd/puck-e2e` | 场景 `0152-P2-LaurenFlow`（`-fake` 与真实 Codex）；真实 Codex 只断言账本与卡片数量 |

## 12. 已知限制（预先声明）

1. **B7 在 Full 模式下是尽力而为**：Full 执行线程是 `approvalPolicy=never` + `danger-full-access`（`internal/codex/appserver/execution.go:24-30`），Relay 看不到执行模型实际运行的命令。刻意改写（别名、脚本、环境变量拼接、让执行模型自选合并方式、不含「动词＋对象」的 prompt）可以绕过，G13 把这条限制固定成测试。自然语言兜底必须同时出现动词和对象（N8），历史 prompt 负例夹具的误报率须为 0；`git merge && git push origin main` 与带附件的 `gh release create` 都不能被仓库授权满足（N9）。**硬兜底是 GitHub 分支保护（要求 PR 与审批、禁止管理员绕过、限制直接推送默认分支）、tag 保护规则和执行主机上的最小权限凭据**，不在 Ariel 范围。
2. 规则不绑定设备时（D2），同一 Bot 在任何主机上对同名仓库都生效。
3. `repo` 只做字面规范化，不带主机，不调用 GitHub 确认仓库真实存在、改名或转移；P2 只接受 github.com，GHE 被拒绝。
4. Relay 无法从工作目录推断仓库，所以 `git tag` 加 `git push origin <tag>`、`git merge <x> && git push origin main`、以及单独的 `git push origin main`（无冒号、前面没有 `git merge`）这类「仓库隐含在 remote 里」的形态只能走 B7 卡，不能被规则自动放行；卡上仓库栏写「仓库未知」。要自动放行需用 `gh release create -R … --target <sha>`（不得带附件）或 `gh api` 的显式形态。
5. 唤醒投递在「回合已被接受、唤醒尚未删除，且该授权尚未过期」的窗口里崩溃会再投一次（信封带 `authorizationId` 供大脑去重）；跨进程的严格恰好一次无法做到，与 P1 群唤醒相同。重投后若授权已被用过，得到 `AUTHORIZATION_USED`，不再弹卡。若该窗口里授权已经过期，批准唤醒不得被复活，随后投递过期唤醒，领用得到 `AUTHORIZATION_EXPIRED`，不弹卡（W10–W12）。
6. **`respond_interaction` 已核对**：`PuckBridge.Forward` 要求当前用户决定（`puck_bridge.go:196-197`），否则 `UNAUTHORIZED`。大脑不能用这条路径自行批准执行线程里的 `gh` 命令。G16 覆盖此结论。
7. 执行类授权的「决定与执行之间进程崩溃」仍会使该次批准丢失（现状如此，P2 只合并了 `Decide` 与领用的事务）；启动扫描把此类卡标成「已批准，未执行」，不自动重放。
8. **执行类授权到期不发唤醒**是 0138 的现有行为，P2 保持不变。只有 `kind='decision'` 且 `issued_by='card'` 的授权在到期时写入 `authorization:<id>:expired` 唤醒。

## 13. 代码引用核对（对 main@e1c4ad3 逐条核对）

| 引用 | 位置 | 结论 |
|---|---|---|
| 决定、领用的事务划分 | `authz.go:88-134`（`Decide`）、`authz.go:141-169`（`Consume`）；`module.go:1918-1933`（`Decide`→`Consume`→`ExecuteAuthorized`） | 正确 |
| 去重键 | `authz.go:59-72`；唯一索引 `store.go:167`（全新安装）与 `store.go:189`（`version<3` 迁移）两处 | 正确；rev 2 已补上第二处 |
| 空 cwd 被 `Clean` | `authz.go:119` | 正确 |
| 作用域校验 | `authz.go:136`（`validAuthorizationScope`）、`module.go:1914`（`knownDevice`） | 正确 |
| 设备＋目录规则命中 | `module.go:731` | 正确 |
| 非群唤醒先删后投 | `watcher.go:578-580`（删除与 `RecordWake`）、`:588`（`taskId: wake.TaskKey`）、`:604-608`（被拒绝只写文本） | 正确 |
| 群唤醒后删 | `watcher.go:661-678` | 正确 |
| Full 执行策略 | `internal/codex/appserver/execution.go:24-30`（函数从 24 行起，`full` 分支 25-30） | 正确；文件在 `internal/codex/appserver/` 下 |
| `continueReusableTask` payload | `handler.go:516`、payload 在 `:521-526`、调用 `sendTurn(…, false)` 在 `:537` | 正确 |
| `json.Marshal(input)` | `handler.go:376`（`authorizationResult`） | 正确 |
| B2 与 Full 捷径 | `policy.go:37-41` | 正确 |
| 携带 prompt 的两处执行 Forward | `handler.go:404`（`thread.bootstrap`）、`handler.go:750`（`turn.start`） | 正确。其余 Forward 不携带 prompt：`:251`、`:253` 是通用 `forward`（`thread.list`、`thread.read`，以及 `respond_interaction` 的 `interaction.respond`，`:156-157`），`:786` 是 `turn.interrupt`，`:850` 是 `thread.read` |
| 旧 Relay 拒绝新 schema | `store.go:132-133` | 正确 |
| 删除 Bot 删规则 | `store.go:515` | 正确 |
| 单连接 | `store.go:91`（`SetMaxOpenConns(1)`） | 正确（N6） |
| `fromResult` 空码 | `internal/puck/tools/handler.go:1021-1030`（空码映射为 `PUCK_UNAVAILABLE`） | 正确（N3） |
| Forward 预检拒绝 | `internal/relay/puck_bridge.go:185-207`。函数从 185 行起；QA 写的 185-205 落到 `select` 的 `default:`，`OVERLOADED` 的 `return` 在 206。码为 `UNAUTHORIZED`（`:186-187`、`:196-197`）、`RECURSION_DENIED`（`:193-194`）、`OVERLOADED`（`:199-200`、`:202-206`） | 正确 |
| `forwardPuck` 在发往 Agent 之前的拒绝 | 同文件 `:392-394` `DEVICE_OFFLINE`；`:408-419` `PROTOCOL_UNSUPPORTED`；`:421-423` `EXECUTION_POLICY_UNENFORCEABLE`。`:396-406` 的 `FEATURE_DISABLED` / `INVALID_ARGUMENT` 主要针对大脑方法，不在释放白名单里 | 正确 |
| `respond_interaction` 需要当前用户决定 | `puck_bridge.go:196-197`（QA 写的 195-197 含上一分支的 `}`）。没有当前决定时 `UNAUTHORIZED` | 正确（§12.6 已决议） |
| 唤醒限频 | `watcher.go:478-509`（`nextWakeTimeLocked`；QA 写的 478-500 覆盖到全局额度判断的主体，函数在 509 行结束）。调用点：`enqueueLocked` `:451`、`:464`，`pumpLocked` `:545` | 正确。授权唤醒的旁路就加在这个函数里 |
| stopped 链上的 `post_group` | `group_relay_store.go:130`（只在 `active` 时计跳）、`:162-168`（stopped 时 `targets` 置空）、随后 `:169` 仍插入消息 | 正确。rev 2 写成「会被拒绝」是错的，rev 3 已改 |
| `groupWakeContext` 不认识授权键 | `group_relay_store.go:298-308` | 正确 |
| `deliverGroupWakeLocked` 在 stopped 链上挂起非 `group:` 唤醒 | `watcher.go:634-641` | 正确 |
| `groupTaskWakeSuspended` | `group_relay_store.go:319-331`；调用点 `watcher.go:539`、`wake_clock.go:57`。现状对非 `group:` 键按 `task_id` 查找。P2 必须让 `authorization:` 前缀早退为不挂起 | 正确 |
| 群唤醒在回合被拒绝时回队 | `watcher.go:665-668`（`UpsertBrainWake`）；`watch_store.go:311-314`（`INSERT … ON CONFLICT(assistant_id, task_key) DO UPDATE`，函数从 `:306` 起） | 正确。授权唤醒的回队不得走这条路径，只能 `UPDATE … WHERE id=?` |
| 投递等待回合启动结果 | 群路径 `watcher.go:661-668`（`startBrainTurnTriggered` 之后根据 `Outcome` 决定回队或删除）。QA 写的 `:521-523` 是 `pumpAssistant` 加锁并调用 `pumpLocked` 的位置，其本身不等待回合结果；相邻 `:528-530` 在已有回合进行时停止泵送。另有 `module.go:1514-1516` 在打断未完成的群唤醒回合时 `UpsertBrainWake`，授权唤醒若走到类似路径也必须改成 `UPDATE … WHERE id=?` | 正确；对 521-523 的指向已按源码更精确地注明 |

rev 2 的文字里，除了 D7／§5.6 把 stopped 链上的 `post_group` 误写成「会被拒绝」之外，没有发现错误的行号引用。rev 3、rev 4 新增的引用按上表逐条核对过。实现阶段改动这些位置后需要同步更新本表。
