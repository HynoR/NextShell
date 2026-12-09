# 探查：NextShell 2 的 Web 服务端（认证网关 / 轻量堡垒机）与云同步重设计

2026-12-09。只读探查，未改代码。目的：为下一步方案决策提供事实。

## 产品方向（产品负责人原话要点）

- v2 要做得与众不同，不再贴近 FinalShell（否则又变回 v1）。
- 方向 1：v2 能否做一个 Web Server 版本，带认证网关，基于 Go，可当轻量堡垒机联动。
- 方向 2：云同步能否重新设计，与 Web Server/堡垒机融合：服务端可以是堡垒机、同步服务器，或两者兼有；NextShell v2 桌面端是 client。

## 已查实的事实

### UI 层可以跑在浏览器里

- mygo v0.9.0 自带 js/wasm 后端（`backend_js.go` → `internal/web`）：同一套原生 UI 编译成 WebAssembly，用 WebGL 2 画在页面 canvas 上，`mygo build -platform web` 产出可静态托管的站点。文字、键盘、输入法、剪贴板、右键菜单、深色模式、拖入文件（路径为 `/mygo-drop/...`）可用；**没有**托盘、系统通知、全局快捷键、文件对话框、多窗口（后开的窗口盖住前一个）、网页窗口。
- 浏览器没有原始 TCP，SSH 必须在服务端发起。
- `GOOS=js GOARCH=wasm go build`：`internal/sshclient`、`internal/cloudv2`、`internal/model` 直接通过；`internal/appui` 只因 `platform.go:269-270` 的 `storage.Workspace` 与 `cloudsync.Status` 两个类型把 `storage → modernc.org/sqlite` 拖进来而失败（appui 里对这两个包一共只有 6 处引用）。把这两个类型移到 model 或 appui 自己的 DTO 即可让 appui 编到 wasm。
- appui 只通过 `Platform` 接口（约 90 个方法）接触系统；`internal/desktop`（约 6500 行，非测试）是唯一实现。Web 版 = 在浏览器里跑 appui + 一个把 Platform 调用转成到服务端 RPC（WebSocket）的实现；服务端复用 desktop 里 SSH/SFTP/监控/传输等逻辑。
- 终端插件 `plugins/terminal`（ghostty 内核）是否能编到 wasm 尚未单独验证（appui 依赖它，阻塞点在 sqlite 之前就停了）。

### 现有云同步（阶段 2.5 / 3 草案）

- 文档：`docs/v2/CLOUD-V2-OFFLINE.md`、`docs/v2/CLOUD-V2-PROTOCOL.md`；代码 `internal/cloudv2`（890 行，密码学与快照）、`internal/cloudhttp`（603 行，客户端 + 参考服务端）、`internal/cloudsync`（450 行，调度）。
- 设计：端到端加密（零知识）。scrypt 口令 → KEK 包裹随机 DEK；整个工作区（目录/连接/密钥/代理/命令，含秘密）作为一个完整加密快照，按父链 CAS 提交（parent=head，分叉即 409）。认证 token 与加密口令完全独立。
- 现状限制：参考服务端只接受回环地址、单账户、内存存储、无注册/成员/权限/撤销/DEK 轮换/TLS/持久化；全量快照非增量；冲突只能"保留本地暂停"或"采用远端"，无字段级合并；首次设备无法证明服务器给的是最新历史。明确写着"不得用于生产"。

### 可复用的差异化资产

- `internal/agent`（5242 行）：MCP 网关、命令三级策略（禁止/风险/可自动批准）、输出脱敏、应用内逐次审批、紧急停止。这套"人在回路的命令审批 + 脱敏"天然就是堡垒机的命令审计/管控能力。
- `internal/mcpendpoint`：本机 `127.0.0.1:41777/mcp`，bearer token。
- 模型里已有 proxy 记录类型；sshclient 已有 agent 转发、主机指纹校验。

## 核心张力

- **零知识同步** 与 **堡垒机** 冲突：堡垒机要代用户连目标主机，就必须在服务端持有（或能取得）目标凭据；零知识同步要求服务端永远看不到秘密。
- 可能的化解：堡垒机走 SSH CA 签短期证书（服务端持 CA 私钥而非每台主机的密码），或目标凭据只在"团队托管保险库"里由服务端持有，个人私有工作区仍保持端到端加密；或浏览器端解密后经一次性通道交给服务端（服务端在会话期间短暂持有）。
- 浏览器版 UI 与桌面版共享 appui，意味着"浏览器 = 无状态瘦客户端，服务端 = 有状态 Platform"；桌面版同时可以把服务端当跳板/同步源。

## 待决问题（交给决策）

1. 服务端形态：单二进制 `nextshell-server`，角色可开关（gateway / bastion / sync）？
2. 先做哪一块，第一个可交付里程碑是什么？
3. 同步是否保留零知识，团队/堡垒机场景怎么处理秘密？
4. 认证：本地账号 + TOTP / WebAuthn / OIDC 的优先级？
5. 桌面客户端与服务端的关系：跳板（ProxyJump）、同步、还是远程 Platform？

## 决策草案（Fable，medium，2026-12-09；待产品负责人拍板）

**新事实（已复核）**：`plugins/terminal` 在 js/wasm 下能编译但不能运行——它经 FFI 加载 `libghostty-vt`，wasm 走 `internal/vt/ffi_other.go`，`Supported = false`，调用即 panic。所以"appui 编到 wasm 就得到浏览器版"不成立，浏览器里的终端需要上游 mygo 支持或另起一套。

**结论**：单二进制 `nextshell-server`（Go，单 HTTPS 端口，SQLite，角色 `sync` / `bastion` 可开关）。桌面端是一等客户端；浏览器端后置、降级，不上关键路径。

**关键决策**
1. 一切走 HTTPS + WebSocket，不另开 SSH 端口（放弃标准 `ssh -J` 兼容）。
2. 工作区二分：个人工作区保持零知识（沿用 cloudv2 快照 + CAS），服务端只做已认证、可审计、可撤销的 TCP 中继，SSH 握手在桌面端；团队工作区服务端可读，凭据入保险库、优先 SSH CA 短期证书，SSH 在服务端终结，复用 `internal/agent` 的策略/脱敏/审批做会话录像与命令管控。
3. 浏览器版不以 mygo wasm 复用 appui 为前提：M0 限时 3 天验证，不过则降级为 xterm.js 网页控制台 + 管理页，只服务团队/堡垒机会话。
4. 认证：本地账号 + TOTP（M1）→ OIDC（M2）→ WebAuthn（M3）；桌面端拉起系统浏览器登录，回环回调换可撤销设备令牌。
5. 桌面端接入只两种：同步源（替换回环限定的 cloudhttp）、中继/堡垒（新代理类型挂在 `sshclient.dialTransport`）；不做远程 Platform。

**里程碑**
- M0（1~2 周）：A）`cmd/nextshell-server` 骨架 + 本地账号 + 设备令牌 + `/v1/tunnel` WebSocket 中继 + 审计；桌面端新增 `nextshell-server` 代理类型。B）限时 3 天：appui 解耦 storage/cloudsync 两个类型，配假 Platform 编到 wasm，书面结论。验收：经服务端连真实 OpenSSH（复用 interop）、局域网按键回显额外延迟 p50 < 5 ms、撤销令牌 1 秒内断开、wasm 通过/不通过结论。
- M1 同步服务器（个人零知识）：多账户、持久化、TLS、撤销、TOTP，桌面端"登录服务器"。风险：新设备无法证明拿到的是最新历史。
- M2 堡垒机（团队）：团队工作区、保险库、SSH CA、服务端终结会话、录像、命令策略、角色、OIDC。
- M3 浏览器与审批：网页控制台、WebAuthn、跨端审批、服务端 MCP 网关。

**改动入口**：`appui/platform.go:269-270`；`sshclient/client.go` 的 `dialTransport` + `model.Proxy`；`cloudhttp/http.go`、`reference.go` 解除回环限制并迁入新包 `internal/server`（auth / tunnel / syncstore / vault / audit）；新增 `cmd/nextshell-server`；M2 把 `agent/policy.go`、`redact.go` 抽成独立策略库。文档：新增 `SERVER-DESIGN.md`、`SERVER-AUTH.md`，更新 `CLOUD-V2-PROTOCOL.md`，重写 `ROADMAP.md` 的定位（现写着照搬 1.x 布局，与新方向冲突）。

**待拍板**
1. ROADMAP 的 2.0.0 计划暂停让路给服务端，还是并行？
2. 团队/堡垒机是开源自托管免费，还是商业功能？
3. 是否提供官方托管同步服务，还是只支持自托管？
4. wasm 验证不通过时，是否接受浏览器版只是"网页控制台"？

## 产品负责人拍板（2026-12-09）

1. **ROADMAP 2.0.0（照搬 1.x 布局）暂停**：已基本完成，资源让给服务端。M0 可立即开工。
2. **团队 / 堡垒机：全部开源、全部自托管**。不做商业版、许可证分层或功能闸门；保险库、SSH CA、录像、OIDC 都在开源版里。
3. **不提供官方托管同步服务，只支持自托管**。M1 不做公开注册、配额、计费、滥用防护；账号由服务端管理员创建或邀请。
4. **不接受降级的"网页控制台"**。M0 的 wasm 验证若证明浏览器里无法基于 mygo appui 做出完整的堡垒机前端，浏览器版就**另开仓库从头写，不复用 appui**；本仓库的 `nextshell-server` 只需提供它要用的 HTTP/WebSocket API。

对方案的影响：M0 的交付 B 变成"浏览器版走哪条路"的分叉点，而不是降级开关；M3 的浏览器部分视结论落在本仓库或新仓库。

## 定位修订（产品负责人，2026-12-09，取代上面"决策草案"中相冲突的部分）

**client 与 server 是两个独立产品，各自都能单独存在；自动同步是它们之间唯一的桥。**

- **NextShell**：自己机器上的 SSH 工具。连接一律**直连**目标主机，不经堡垒机转发；不新增"经服务端中继"的代理类型，不做远程 Platform。
- **堡垒机**：独立产品，**单独新仓库**，自有 go.mod、发布、文档与 Web 界面；不复用 NextShell 的 appui（因此 M0 的 wasm 验证取消）。全部开源、全部自托管。
- **同步（桥）**：只做**个人数据多设备同步**——同一用户的多台 NextShell 之间同步主机、密钥、代理、凭据、命令片段，端到端加密（沿用 cloudv2 的零知识快照 + CAS）。堡垒机不向 NextShell 下发授权主机，NextShell 也不向堡垒机上报。
- 同步服务端实现在堡垒机仓库里（堡垒机兼任同步服务器）；本仓库只负责同步**协议规范**与**客户端**，`internal/cloudhttp/reference.go` 继续作为测试用的参考服务端。

### 被取消或改变的内容

- 取消：`/v1/tunnel` WebSocket 中继、桌面端 `nextshell-server` 代理类型、团队工作区经服务端终结 SSH 的设计、浏览器复用 appui 的 wasm 验证。
- 堡垒机内部设计（账号、ACL、会话录像、命令管控、SSH CA、Web 终端）移到新仓库自行规划；本仓库不承担。

### 修订后的 M0（本仓库）

1. **同步协议规范** `docs/v2/SYNC-PROTOCOL.md`：取代 `CLOUD-V2-PROTOCOL.md` 中"仅回环、单账户"的阶段 3 草案。HTTPS 端点、服务端管理的账号、设备令牌（可列出、可撤销）、工作区 CAS、错误码、限额、版本协商；加密层沿用 `CLOUD-V2-OFFLINE.md`。这是堡垒机仓库实现同步时要遵循的唯一契约。
2. **客户端去掉回环限制**：`cloudhttp` 接受 `https://` 域名（`http://` 只允许回环），系统证书校验，可选证书指纹固定；设备登录（账号密码换设备令牌，令牌用设备密钥加密保存）；撤销后客户端给出明确提示。
3. **协议一致性测试套件**：把参考服务端升级为按规范实现、可被堡垒机仓库直接拿去跑的一致性测试（黑盒 HTTP），保证两个仓库对同一契约。
4. **设置里的同步界面**：从"端点 + token"改为"服务器地址 → 登录 → 选择/创建工作区 → 加密口令"。

## 定位再修订（产品负责人，2026-12-09，最新，取代以上相冲突内容）

不是堡垒机，是**云端 SSH 面板**：多用户，可网页使用，也可被 NextShell 自己用，多用户共享 + 同步；不做堡垒机那种严格复杂授权。

- **加密模型：服务端可读 + 落盘加密**。传输 TLS，服务端用主密钥加密存储秘密字段；放弃零知识（cloudv2 的端到端快照模型退役）。
- **共享：共享空间，成员平权**。每人一个私人空间，可建共享空间并邀请成员，成员都能连、能改。
- **仓库：面板单独新仓库**。本仓库只负责 NextShell 客户端与同步协议。
- NextShell 连接仍然直连；同步改为按空间、逐条记录、带修订号的增量同步。

协议草案见 [`SYNC-PROTOCOL.md`](./SYNC-PROTOCOL.md)。

### 本仓库 M0（最新）

1. 同步协议规范定稿（`SYNC-PROTOCOL.md`）。
2. 一致性测试套件 `internal/synctest` + 内存参考服务端，取代 `cloudhttp/reference.go`。
3. 客户端同步引擎：设备登录与撤销、空间列表、增量拉取、逐条 CAS 推送、字段级合并与冲突副本；替换 `cloudv2` / `cloudhttp` / `cloudsync` 的旧路径。
4. 界面：设置里的服务器登录与空间选择；连接管理器按空间分组，主机"移入/移出空间"。

**状态（2026-12-09）：M0 在本仓库已完成。**

- 协议层：`syncapi`（客户端）、`syncref`（内存参考服务端）、`synctest`（一致性套件，面板仓库的 CI 也跑它）。
- 引擎：`syncengine` 和存储层的 `syncv1.go`。
- 界面：设置 → 云同步；连接管理器按空间分支；员工看到的共享空间是只读的。
- 设备密钥迁入 macOS 钥匙串，配置文件里不再有密钥。
- 旧的快照同步（`cloudv2` / `cloudhttp` / `cloudsync`）已删除。迁移 5 把旧 workspace 里的记录移回本机，不丢用户数据。
- 同步界面仍只在开发版（`-tags nextshell_devtools`）出现，等面板可用再放开。

下一步是独立仓库里的云 SSH 面板。

### 从 v1 带过来的教训（做每一块之前先查 v1）

| v1 踩的坑 | v2 的做法 |
|---|---|
| 钥匙串授权弹窗跟应用签名绑定，开发版每次重编译都弹，最后退回 SQLite（6bc271e） | 由 `/usr/bin/security` 读写，授权对象是 Apple 签名的系统程序，重编译和不签名都不弹窗；密钥经 stdin 传入 |
| 钥匙串读取失败时悄悄生成新密钥，已存密码全部失效（42be713） | 只有"条目不存在"才允许新建或迁移；其他错误一律不新建 |
| 删 workspace 时同步还在跑，把数据写了回来（6cbc335） | `stopSync` 等后台循环真正退出才返回；有回归测试 |
| 同步过程中的本地修改要等下一次拉取周期才推送（6cbc335） | 数据版本在同步**开始前**记下，期间的修改约 2 秒后推送；有回归测试 |
| 请求不带 User-Agent，被用户防火墙丢弃（6cbc335） | 固定发送 `NextShell/2 (sync-api/1)` |
| 为了少打扰，层层叠加懒加载、预告弹窗、主密码 | 都不做：只有一层设备密钥，启动不多出任何步骤 |

### 权限模型（产品负责人，2026-12-09，最新）

小范围公司共享。只有两种角色，全局生效：**管理员 = 读写**（看见、连接、新增、修改、删除），**员工 = 读**（看见、连接）。共享空间由管理员建、由管理员决定哪些员工可见；每人另有只属于自己、可读写的私人空间。取代上文"成员平权"。
