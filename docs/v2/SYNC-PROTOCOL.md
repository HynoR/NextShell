# NextShell 同步协议（Sync API v1）— 草案

2026-12-09。状态：**草案，待评审**。本文件是 NextShell 客户端与云端 SSH 面板（独立仓库）之间唯一的契约。取代 `CLOUD-V2-PROTOCOL.md`（回环、单账户）与 `CLOUD-V2-OFFLINE.md` 的零知识快照模型；两者保留在 git 历史中。

## 0. 定位与信任模型

- **两个独立产品**：NextShell 是本机 SSH 工具，连接一律直连目标主机；云端 SSH 面板是多用户、可用网页登录的自托管服务。两者都能单独使用，**同步是唯一的桥**。
- **服务端可读**：面板要在服务端替用户发起 SSH，所以服务端能读到主机、凭据、密钥。保护手段是：传输一律 TLS；服务端落盘时用自己的主密钥加密秘密字段；部署者即信任根。**不再是零知识**。
- **不做堡垒机**：没有细粒度授权、会话录像、命令审批。空间成员平权。
- 全部开源、全部自托管；没有官方托管服务、公开注册、配额计费。

## 1. 概念

| 概念 | 说明 |
|---|---|
| 账号 | 由面板管理员创建或邀请；用户名 + 密码（面板侧可另加 TOTP）。 |
| 设备 | 一台已登录的 NextShell。持有设备令牌，可在面板或客户端列出、撤销。网页会话不是设备。 |
| 空间（space） | 一组记录的容器。每个账号有一个**私人空间**；可建任意个**共享空间**并邀请成员。成员平权：都能读、连、改、删、邀请、移除他人。最后一名成员离开则空间删除。 |
| 记录（record） | `(kind, id)` 唯一；kind ∈ `folder` `connection` `key` `proxy` `credential` `command`。属于且只属于一个空间。 |
| 修订号（revision） | 每条记录的单调递增整数，服务端在每次写入时分配。 |
| 游标（cursor） | 空间级变更序号，用于增量拉取。 |

客户端本地模型已有对应字段：`model.Meta{Scope, CreatedAt, UpdatedAt, Revision, DeletedAt}`。`Scope` 即空间 ID；本地未同步数据的 Scope 为 `model.LocalScope`。

## 2. 传输

- 基址：`https://<host>[:port][/<prefix>]/api/sync/v1`。客户端只对回环字面 IP 接受 `http://`；其余必须 HTTPS，按系统根证书校验，可选证书 SHA-256 指纹固定（自签名部署用）。
- 请求与响应体为 UTF-8 JSON，`Content-Type: application/json`；单个请求体 ≤ 8 MiB。
- 认证：`Authorization: Bearer <设备令牌>`。令牌为 32 字节随机数 base64url（无填充）；服务端只存 `SHA-256` 校验值。
- 版本协商：`GET /api/sync/v1/info`（无需认证）返回 `{"api":1,"server":"<名称/版本>","login":["password"]}`。客户端遇到未知的大版本即停止并提示升级。

## 3. 设备登录与撤销

```
POST /auth/device            {"user","password","deviceName"}
→ 200 {"token","deviceId","account":{"id","name"}}
→ 401 {"error":"bad_credentials"}   → 429 {"error":"rate_limited","retryAfter":秒}

GET    /devices              → {"devices":[{"id","name","createdAt","lastSeenAt","current":bool}]}
DELETE /devices/{id}         撤销（可撤销自己）
```

- 面板管理员或本人撤销后，该令牌的任何请求返回 `401 {"error":"token_revoked"}`；客户端停止后台同步、清除本地保存的令牌，并提示"此设备已在服务器上被移除，请重新登录"。
- 若面板启用 TOTP，`/auth/device` 返回 `401 {"error":"otp_required"}`，客户端追加 `"otp"` 字段重试。

## 4. 空间与成员

```
GET    /spaces                          → {"spaces":[{"id","name","personal":bool,"members":[{"id","name"}],"cursor"}]}
POST   /spaces            {"name"}      → 201 {space}
PATCH  /spaces/{id}       {"name"}      改名（私人空间不可改名）
POST   /spaces/{id}/members {"account"} 按用户名邀请（直接加入，M0 不做邀请确认流）
DELETE /spaces/{id}/members/{accountId} 移除成员；移除自己即离开
```

私人空间不能加成员、不能删除。

## 5. 记录同步

### 5.1 线格式

```json
{
  "kind": "connection",
  "id": "uuid",
  "revision": 12,
  "updatedAt": "2026-12-09T08:00:00.000Z",
  "updatedBy": {"id": "acct-uuid", "name": "alice"},
  "deleted": false,
  "data": { "...与 model 类型的 JSON 一致，含 scope 之外的全部非秘密字段..." },
  "secret": "密码 / 私钥 JSON 等秘密，仅 connection/proxy/credential/key 允许；可省略表示无秘密"
}
```

- 删除为墓碑：`deleted:true`，无 `data`、无 `secret`，保留 90 天后服务端可回收。
- 主机的"本机信任"字段（已知主机指纹）随记录同步；终端外观等纯本机偏好不同步。
- 引用（目录、密钥、代理、凭据）必须指向**同一空间**内的记录；服务端拒绝跨空间引用（`422 {"error":"bad_reference","field"}`）。

### 5.2 拉取

```
GET /spaces/{id}/changes?after=<cursor>&limit=500
→ {"records":[...], "cursor":"<新游标>", "more":bool}
```

首次 `after` 省略，返回全量。`more:true` 时继续拉取。游标过旧（服务端已回收墓碑）返回 `410 {"error":"cursor_expired"}`，客户端改为全量拉取并以服务端为准对账。

### 5.3 推送（逐条 CAS）

```
POST /spaces/{id}/records
{"changes":[{"kind","id","baseRevision":12,"deleted":false,"data":{...},"secret":"..."}]}
→ 200 {"results":[{"kind","id","status":"ok","revision":13}
                 |{"kind","id","status":"conflict","current":{record}}
                 |{"kind","id","status":"rejected","error":"..."}], "cursor"}
```

- `baseRevision` 为客户端上次见到的修订号；新建记录为 `0`。服务端当前修订号不等于 `baseRevision` 即 `conflict`，返回当前版本，不写入。
- 每条独立判定，一批里部分成功是正常的；同一批里引用新建记录的顺序由客户端保证（先目录/密钥/代理/凭据，后连接）。
- 一批 ≤ 500 条。

### 5.4 冲突

成员平权，冲突只发生在两人（或两台设备）改了同一条记录时。客户端规则：

1. 拉取后，本地无未推送修改的记录直接采用服务端版本。
2. 本地有未推送修改且服务端版本也变了：**逐字段**比较；不重叠的字段自动合并后以服务端修订号为 base 重推。
3. 同一字段两边都改了：以服务端为准写入本地，把本地版本另存为该空间里的一条"冲突副本"（名称加后缀「（冲突副本）」），并在活动栏提示。不弹阻塞对话框。
4. 一边删除一边修改：修改胜出（复活记录），提示用户。

## 6. 客户端行为（NextShell）

- 设置 → 同步：服务器地址 →（显示 `info` 的服务器名与证书信息）→ 用户名/密码登录 → 显示空间列表 → 选择要同步的空间（默认私人空间）。
- 本机数据不会自动进入云端：用户在连接管理器里把主机（连同其依赖的目录/密钥/代理/凭据）**移入**某个空间；移出即在该空间删除。连接管理器目录树按空间分组显示。
- 后台同步：开启后每 30 秒拉取一次；本地修改后 2 秒内推送；失败指数退避至 5 分钟；离线照常使用本地数据。
- 设备令牌、服务器证书指纹用本地设备密钥加密保存（沿用现有 secrets 机制）。

## 7. 错误码

| HTTP | error | 客户端处理 |
|---|---|---|
| 400 | `bad_request` | 视为客户端缺陷，记录并停止该批 |
| 401 | `bad_credentials` / `otp_required` / `token_revoked` / `token_invalid` | 见第 3 节 |
| 403 | `not_member` | 从本地移除该空间的同步绑定，提示 |
| 404 | `space_not_found` | 同上 |
| 409 | `conflict`（仅单条接口） | 见 5.4 |
| 410 | `cursor_expired` | 全量拉取对账 |
| 413 | `too_large` | 拆小批次重试；单条超限则提示 |
| 422 | `bad_reference` / `invalid_record` | 标记该条为同步失败，提示 |
| 429 | `rate_limited` | 按 `retryAfter` 等待 |
| 5xx | — | 退避重试 |

## 8. 一致性测试

本仓库提供黑盒一致性测试套件（`v2/internal/synctest`，计划中）：给定一个实现本协议的 base URL 和管理员预置的两个账号，验证登录、撤销、空间与成员、增量拉取、逐条 CAS、冲突返回、墓碑、跨空间引用拒绝、限额与错误码。面板仓库在 CI 里运行它；本仓库用内存参考实现运行它。

## 9. 未决

- 面板侧网页登录是否允许 OIDC：属于面板仓库，不影响本协议。
- 空间邀请是否需要对方确认：M0 直接加入，之后再议。
- 密钥/凭据在共享空间里对成员可见（平权模型的直接结果）；是否需要"仅可用、不可导出"的标记，留待使用反馈。
