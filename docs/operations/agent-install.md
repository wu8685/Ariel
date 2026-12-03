# Ariel 当前 Codex Adapter 的安装与本地配置

[文档导航](../README.md) · [功能使用](../guide/features.md) · [文件能力配置](file-context.md)

本指南只覆盖当前已经实现的 **macOS + Codex Desktop Adapter**，不是 Ariel 的长期平台或 Agent App 边界。未来 Adapter 应提供各自的安装前提与兼容性文档，不能直接套用本指南中的私有 IPC、版本或启动步骤。

以下步骤用于在 Mac 安装当前 Ariel 实现。先确定是本机局域网模式，还是连接已有远程 Relay；不要向他人提供 Codex 登录信息，也不要把 Relay token 或六位连接码写入公开文档或日志。安装验收只做只读状态检查，写测试只作用于隔离 fixture。

要在另一台 Mac 上使用该机自己的 Codex，同时继续使用现有公网入口，不要走下面的模式 A 或模式 B。模式 A 会携带目标 Relay 的 Agent token；接到公网 Relay 且 device id 与已在线 Agent 相同时，新连接会替换旧 Agent。模式 B 是局域网 PIN，不是 Passkey。那条并存路径见 [macOS 本机 Passkey](macos-local-passkey.md)。

## 共同前提与行为

1. 在目标 Mac 上取得可信的 Ariel 仓库（例如 `git clone https://github.com/wu8685/Ariel.git`），进入仓库根目录。不要使用 `curl | sh`，也不要自动 `git pull` 覆盖用户工作区。
2. 确认 Go 1.26+ 与兼容的 Codex Desktop 已安装且 Desktop 正在运行。本机 Relay 模式还需要 Node.js／npm；当前 Web 构建依赖要求 Node.js `^20.19.0 || >=22.12.0`，新安装建议 22.12+。入口会执行 `npm ci`，但不安装系统软件、不调用 `sudo`、不修改防火墙或 Codex 配置。
3. 选定稳定且唯一的 `device-id`（字母、数字、点、下划线或连字符；最多 64 字符）和用户看得懂的 `device-name`。后续重启复用同一 ID，避免浏览器中的设备选择失效。
4. 只通过本机私有文件传入 Agent 长口令，绝不放在命令参数、聊天文本、提交或日志中。脚本将凭据复制到 Git 忽略的 `.local/runtime/`（目录 `0700`，文件 `0600`）。现有 Go 服务仍通过进程环境变量读取口令，同一系统用户可能读取自己的进程环境；请保护 Mac 用户会话。

脚本入口为 `./scripts/ariel.sh`；可从任意目录用其绝对路径调用。首次 `up` 完成配置、构建和后台启动；之后只需 `./scripts/ariel.sh up`。本机模式切换局域网后用 `./scripts/ariel.sh restart-local` 自动发现当前默认私有 IPv4，并保留凭据、设备身份与端口。`status` 不显示凭据；`stop` 只停止脚本自己登记且核对过身份的进程。现有手工服务或其他端口被占用时，入口会报错，不会接管或杀掉对方。

## 模式 A：本机 Agent 注册到指定 Relay

先从 Relay 管理者取得准确的 Agent WebSocket 地址和该 Relay 的**长口令文件**，并确认 Desktop Mac 可连接该地址。URL 以 `/ws` 结尾；公网或不可信网络必须使用有效 TLS 的 `wss://`。此模式不需要 Web 六位连接码，也不会在本机启动 Relay 或构建 Web。

```sh
./scripts/ariel.sh up agent \
  --relay-url 'wss://relay.example.com/ws' \
  --device-id 'my-mac' \
  --device-name '我的 Mac' \
  --token-file '/path/to/private/relay-agent-token'
./scripts/ariel.sh status
```

确实处于可信局域网、Relay 只提供 `ws://` 时，可以在完整命令后显式增加 `--allow-insecure-ws`。不要用这个开关把明文 WebSocket 暴露到公网。成功时会看到“Agent 已与指定 Relay 握手”；再让用户在该 Relay 的 Web 页面确认设备在线和会话列表。脚本无法代替持有 Web 连接码的用户检查远端页面，因此不把本地进程存活误报为完整端到端验收。Relay 的安装、TLS、Origin 白名单和 token 发放不由本模式处理。

## 模式 B：本机启动 Relay，再注册本机 Agent

先确认手机与 Mac 在同一可信、可互访的局域网。让用户指定 Mac 当前网卡上的 IP 与端口；不要默认监听 `0.0.0.0` 或公网地址。首次运行会生成并私存独立的 Agent 长口令和固定六位 Web PIN；若已有手工部署，先备好旧 token/PIN 文件并用 `--token-file`、`--pin-file` 导入，避免换码。

```sh
./scripts/ariel.sh up local \
  --listen '192.168.1.20:8080' \
  --device-id 'my-mac' \
  --device-name '我的 Mac'
./scripts/ariel.sh status
```

在可信本机终端执行 `./scripts/ariel.sh show-pin` 查看连接码；不要将输出写入公开文档或日志。手机打开脚本报告的 `http://<Mac-LAN-IP>:<port>/`，输入连接码后选择会话。`show-pin` 仅适用于 `local`，外部 `agent` 模式没有本机 LAN 入口和六位码。HTTP／WS 为明文，六位码不能抵御同网段窃听；不要在访客 Wi‑Fi、不可信网络或公网直接使用。

## 后续操作与核验

### 内置文件上下文与文档阅读

Codex 文件能力现已内置于 Ariel Desktop Agent，不需要安装或运行 Chilling，也不要求 MySQL 或任务看板。

开关依赖、已有配置迁移、旧名兼容、资源限制与核验步骤统一见[内置文件能力配置](file-context.md)。

首次 `up local`／`up agent` 完整命令可追加：

```sh
--enable-file-context --enable-workspace-browser --enable-document-assets
```

这些开关会保存到脚本的私有配置；后续 `up`、`restart-local` 复用原状态，不依赖继承 shell 环境变量。默认均为关闭；workspace browser 和 document assets 要求 file-context 同时开启。更新已有配置需先停止脚本托管的进程，再给完整命令加 `--replace-config`，保留原凭据文件和设备身份。

手工或 launchd 托管的 Desktop Agent 使用同名参数，也可显式设置 `ARIEL_ENABLE_FILE_CONTEXT`、`ARIEL_ENABLE_WORKSPACE_BROWSER`、`ARIEL_ENABLE_DOCUMENT_ASSETS`。Relay/Web 只需启用 `--enable-file-context`／`ARIEL_ENABLE_FILE_CONTEXT=true`；公网脚本支持 `deploy-ecs.sh ... --enable-file-context`。这不是启动或重启现有生产服务的授权。

旧 `--enable-chilling-file-context`／`ARIEL_ENABLE_CHILLING_FILE_CONTEXT` 兼容为内置文件开关；旧 `--chilling-endpoint` 被忽略，不探测任何 socket，也不作为 task endpoint。显式冲突的新旧文件参数会拒绝启动。文件开关不能自动扩大为目录浏览权限；升级既有部署时先核对原目录能力，再显式迁移其开关。

文件页默认原版；`.md`／`.markdown` 可切换阅读模式，保留原文／Diff 和精确引用。图片不随会话缓存全量同步：本地 PNG／JPEG／GIF／WebP lazy 加载并分块传输；外链 HTTPS 图需用户允许，SVG／HTML 不执行。旧 Relay／Agent 不支持图片时只提示资源能力不足，不影响文本阅读或登录。

首次验收只使用隔离 workspace／会话，确认原文、Diff、目录、消息引用和片段准备不连接 Chilling；手机布局使用真实浏览器 viewport／touch 验收，物理 iPhone／Safari 另行复验。不要为验证“不依赖”而停止可能承担独立任务业务的 Chilling 进程。

### 运行与状态

```sh
./scripts/ariel.sh status   # Relay HTTP 可达性、Agent 握手／Codex 就绪
./scripts/ariel.sh up       # 沿用原配置和口令；已运行时不重复启动
./scripts/ariel.sh restart-local # 本机模式：发现当前 LAN IPv4，保留凭据并安全重启
./scripts/ariel.sh stop     # 先 Agent 后 Relay；不杀外部进程
./scripts/ariel.sh help
```

更新仓库代码后，先 `stop`，再 `up` 以重建二进制。若只是本机模式切换局域网，直接运行 `restart-local`；它先完成地址、端口、Desktop 与构建预检，再停止受管进程，且不会显示或改写 token／PIN。若要更换外部 Relay、端口或设备身份，先 `stop`，再用完整的 `up agent`／`up local` 参数加 `--replace-config`；切换到另一外部 Relay 时必须提供它的口令文件。从外部模式切到本机模式且未导入 token 时，会生成新的本机长口令，不复用外部 Relay 的凭据。错误或构建失败会保留已保存配置；可修复后重试。日志位于 `.local/runtime/relay.log` 与 `.local/runtime/desktop-agent.log`，不要把未经检查的日志直接公开。

安装 Agent 的交付报告应只包含：模式、脚本版本或 commit、手机／Relay URL（不含口令）、`status` 结果、是否做过物理手机验收，以及未验证事项。不要发送真实会话正文、绝对私人路径、token、PIN 或 Codex 凭据。

### 常见故障

| 现象 | 只读检查与处理 |
| --- | --- |
| `port ... occupied` | 原服务不由脚本管理；确认占用者与迁移窗口，切勿按端口杀进程。 |
| Desktop/IPC 不可用或版本未验证 | 打开 Codex Desktop，核对项目支持的 Desktop／内置 Codex 版本；不要用未知版本强行启动。 |
| Relay 在线、Agent 尚未握手 | 检查 `status`、Agent 日志、URL 与 Relay 长口令；本机 LAN 地址应绕过 HTTP 代理。不要反复提交手机短码碰锁定上限。 |
| 手机无法打开页面 | 检查脚本报告的监听 IP、同一可信局域网、防火墙和 AP 隔离；不要为了排障关闭整机防火墙。 |
| 切换局域网后旧地址失效 | 运行 `./scripts/ariel.sh restart-local`；它只接受默认网卡上的 RFC1918 IPv4。新 Origin 需重新输入原 PIN。 |
| 页面打开但没有设备 | 先看 `status` 是否显示 Agent 握手；若已握手，刷新页面并检查是否选择了正确的稳定设备 ID。 |
| 长会话反复“重新连接”，日志有 `OVERLOADED` | 检查 `phase=ipc-event-overload` 的脱敏计数；不能仅凭此错误推断网络故障。新 Agent 的 large follower 队列为 1024 条／128 MiB，共享实际排队预算为 512 MiB；持续消费落后仍可能超限，不通过重复发送消息恢复。 |
| `HISTORY_TOO_LARGE` | 单 reduced frame／reducer 的 64 MiB 上限仍有效；这与事件队列积压不同，单纯扩大队列不能解决。保留只读历史并收集不含正文的容量信息。 |

`ipc-event-overload` 中 `reason=event_count` 表示单连接排队条数已满，`queue_bytes` 表示单连接排队字节已满，`shared_bytes` 表示跨 large follower 的共享字节池不足。日志同时给出 queued／incoming／max 数值，不含消息正文、原始 thread／owner ID 或 socket 路径。不要把这个队列字节池解释为 Agent RSS 限额；实际内存还包含正在处理的帧、owner state 和解码副本。设计与测试边界见 [0128](../specs/0128-large-ipc-event-buffer-pressure.md)。

0129 增加窗口外旧正文回收和单会话 follower 自恢复。仍被关注的会话遇到临时 native 失效时，无需刷新网页，Agent 会退避重建；`phase=cache-follower-retry` 只记录脱敏尝试与分类。连续三次无进展后停止自动重建，用户可显式重新连接；不要重发结果不确定的消息。只有新有效 snapshot／后续 follower update 能恢复操作，不以 WebSocket 连通或成功 RPC receipt 代替状态证明。

若失败为 `HISTORY_TOO_LARGE`／`projected output exceeds 67108864`，说明 projected frame 在进入历史回收前已超限；0129 不解决这一层，也不会自动循环重传。请区分记录文件、wire frame、队列积压和回收后状态的字节数，不应仅更新 Relay 或反复重新登录来处理 Agent 接收侧问题。

`ariel.sh` 本身不安装 launchd 服务；仅用脚本启动时，Mac 重启后需再次执行 `up`。已由 launchd 托管的 Agent 应通过对应服务更新，不能混用脚本接管。脚本也不自动部署公网 TLS 或外部 Relay。

支持的 launchd 单元只运行 Desktop Agent 可执行文件，见 `deploy/macos/chat.kan.ariel.desktop-agent.plist`（把占位符换成实际二进制；不要把口令写进仓库）。单元里不要用 `open -gja`、`open -a` 或 AppleScript 去打开 ChatGPT／Codex Desktop，否则会把 GUI 叫到前台。Agent 不会为了就绪去启动 Desktop。Desktop 没开时进程保持运行；用户自己打开 Desktop 后，Agent 发现 IPC 会自行接上。Desktop 自动更新换了版本对之后，同一个 Agent 进程会重新做兼容判定并换上新的二进制，不需要为了这个目的再重启 Agent。Ariel 不修改 Desktop 的自动更新设置。细节见 [0154](../specs/0154-desktop-headless-launch-and-version-reattach.md)。
