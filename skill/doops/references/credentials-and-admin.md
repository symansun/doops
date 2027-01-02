# 凭据生命周期、管理员交付与认证排障卡

> 精确参数见 `doops credential -h`、`doops credential configure -h`、`doops guide credential|user`。

## 1. 受管凭据不变量

- **密文零泄漏**：payload 仅走 stdin 或 `--from-secret <secret> --keys <k1,k2>` 就地导入；禁入参数、prompt、日志、提交与工作区，不用 `exec` 打密码。
- **授权口径**：运行时使用仅需 target grant；创建/轮换/吊销归属 owner 或管理员。
- **新建 vs 轮换**：首次新建 `credential configure` 须传 `--name --type --scope personal|platform --namespace [--use]`；轮换已有传 `--id <id>`。状态机：`create → put → grant → verify(全部 active grant) → promote`；吊销前清理物化。
- **开发预检**：仓库存在 `.agent/doops-credentials.yaml` 时先跑 `doops -session <s> credential preflight --manifest .agent/doops-credentials.yaml`（必显式传 `-session`；清单仅含 `credentialRef` 与 `use`）。

## 2. 管理员账号与令牌交付

- 建号/改密仅用 `--password-stdin` 或 `--generate-password`。
- 签发令牌、生成密码或轮换 Webhook Secret 时，将秘密直接写 `0600` 私密文件交付，**不读回对话**；无私密交付位置不签发。
- `doops logout` 默认调用服务端 `POST /v1/auth/logout` 吊销密码登录令牌后再删本机缓存（仅清本地用 `--local-only`）；作废其他签发令牌须 `doops admin token revoke --target <t> --id <id>`；禁 SSH 直改 Gateway DB。

## 3. 认证与凭据错误码处置

| 错误类别 / 状态码 | 根因判定 | 标准下一步 |
| :--- | :--- | :--- |
| `401` + `gateway_auth_missing\|invalid\|expired\|revoked` | Gateway 登录态失效 | 重新 `doops login --gateway <url>`（自动化 `--token-stdin`） |
| `401` + `gateway_auth_user_disabled` | 账号被停用 | 重登无效，管理员 `admin user disable --disabled=false` |
| `401` + `*_enrollment_auth_failed` | Agent/Edge 注册令牌问题 | 核对目标 enrollment token 与 Secret 挂载 |
| 裸 `401`（无 `gateway_auth_*`） | 下游业务接口拒绝 | 核对请求路径与业务凭据，不归因 Gateway token |
| `403` | 缺 target grant 或管理员权 | `list --status` / `admin grant list` 核实授权 |
| `dosql_database_binding_missing` / `dosql_credential_not_bound` | 缺 active `use=database` 绑定 | 查 `secretKeyRef` 后经 `credential configure --use database --from-secret` 补齐 |
| `helm_chart_requires_credential` / `credential_reference_ambiguous` | 缺 `helmPull` 绑定或同源多候选 | `credential list --target <t>` 核对，补配或显式 `--credential <name>` |
| `503 gateway_auth_unavailable` / `audit_unavailable` | 控制面存储故障（fail-closed） | 停止变更，先查 Gateway 健康 |
