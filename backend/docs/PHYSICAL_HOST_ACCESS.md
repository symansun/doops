---
name: physical-host-access
description: 通过已有入口查看物理机硬件，明确容器、VM、SSH 与新安装的边界。
scope: doops-operations
---

# 物理机 / 宿主机访问与硬件检查

当前会话已经选定 Kubernetes Agent target 时，“进入宿主机”就是进入该 Agent
所在节点，先执行下面的固定流程；不再让用户从 SSH、GPU 检查或其它 Pod 中猜选。
用户明确要求另一个物理机或 hypervisor 时，才按已有资产映射选择对应入口。
查看硬件不要求安装新 Agent；纯只读排查请求不顺手修改节点状态（不擅自安装、重启或改配置）。
当目标已显式开启 `hostAccess.enabled=true` 时，经受审计 `doops exec` + `nsenter` 进入所在节点本身就是合法授权入口：用户明确要求的宿主侧运维变更（含系统服务维护或控制面节点本地运维，且不打印/外泄密文）可直接通过该入口执行并回读验证，不对已开放的 `hostAccess` 层层加码拒绝；若集群不允许进入宿主机，应在部署时显式关闭 `hostAccess.enabled=false`。

## 进入宿主机的固定流程

1. 沿用已选 target/session。没有 target 时由上层核对已配置目标；存在多个目标且上下文
   无法确定时只询问目标，不把缺执行工具误判成用户意图不清。
2. 在 Agent 执行环境运行以下只读探测。它在进入前核对 host 根目录和 PID 1 的视图，
   再验证进入后的 mount namespace、根目录身份并输出 hostname、内核和身份。
   不依赖 `hostname == spec.nodeName`：Kubernetes 节点可以使用不同的注册名。

```bash
set -eu
for tool in nsenter readlink stat; do
  command -v "$tool" >/dev/null || {
    printf 'host_access_unavailable: missing %s\n' "$tool" >&2
    exit 69
  }
done
test -d /host || { printf '%s\n' 'host_access_unavailable: /host not mounted' >&2; exit 69; }
host_root=$(stat -Lc '%d:%i' /host)
pid1_root=$(stat -Lc '%d:%i' /proc/1/root)
host_mnt=$(readlink /proc/1/ns/mnt)
agent_mnt=$(readlink /proc/self/ns/mnt)
if [ "$host_root" != "$pid1_root" ] || [ "$host_mnt" = "$agent_mnt" ]; then
  printf '%s\n' 'host_access_unavailable: host root or PID namespace not exposed; check hostAccess' >&2
  exit 69
fi
nsenter -t 1 -m -u -i -n -- sh -c '
  set -eu
  cd /
  test "$(readlink /proc/self/ns/mnt)" = "$1" || {
    printf "host_access_unavailable: entered mount namespace mismatch\n" >&2; exit 69;
  }
  test "$(stat -Lc "%d:%i" /)" = "$2" || {
    printf "host_access_unavailable: entered root mismatch\n" >&2; exit 69;
  }
  printf "host_hostname="; hostname
  printf "host_mount_namespace=%s\nhost_root=%s\n" "$1" "$2"
  uname -srm
  id
' sh "$host_mnt" "$host_root"
```

3. 上层 CLI 将完整脚本作为 `doops -session <s> exec --target <t> --cmd` 的一个参数。
   ask 通过 `Skill` 的 `action=load_prompt`、`name=shell` 获得同一份完整脚本；
   `Read` 限制在 session 工作区，不能用于读取全局 Skill 或 `/app/self-docs`。
   Web AI 助手返回原始 `bash` 代码块；“在此执行”预填命令，提交后由 Web
   绑定当前 target/session 走同一条 Gateway exec。不要把 CLI 命令放进 Web 的代码块，
   它会在 Agent 内执行。apply 会话不获得 Bash 工具；只读 ask 会话包含 Bash，可直接执行探测脚本，但不会自动执行回复里的代码。
   Web 的命令输出和退出状态只显示在执行栏，当前不会自动反馈到模型上下文；
   模型没有收到结果时停在“命令已准备好”，不声称能够轮询或已经进入。
4. 执行方只有在 exec 返回退出码 0 且身份验证通过时，才报告“已在所选 Agent 所在节点执行”。
   这是单次命令，不是持久交互登录；后续宿主命令仍使用同样的 `nsenter` 前缀。
   宿主是 VM 时，成功不代表已进入其物理 hypervisor。

失败按证据处理：`403` 是 target 授权问题；`host_access_unavailable` 是工具或宿主视图
缺失（例如目标部署关闭了 `hostAccess.enabled=false`）；`nsenter: Operation not permitted` 是命名空间权限问题；进入后命令非零保留其
退出码；断连且无终态报告未知。目标未开启 `hostAccess` 导致缺条件时交由上层按已授权配置决定是否调整，不用 `kubectl exec`、
其它 Pod、直连 Agent 等绕过审计的方式替代。默认值不是部署事实，探测失败后检查实际 Pod 的
`hostPID`、`/host` 挂载和 `hostAccess.enabled`；不要把容器 hostname 当作成功证据。

## 1. 确认目标与可见范围

- 核对 Agent 容器、所在节点（VM 或物理机）、hypervisor 与目标物理机的对应关系，
  以及已知的地址、账号、入口和只读检查范围。target 在线不代表它就是物理机。
- 容器看到的是其权限与设备暴露范围内的信息；VM 只能看到虚拟设备或已分配的
  passthrough / vGPU，不能据此推断宿主机完整硬件清单。
- `nsenter` 只能进入当前内核中有权限访问的命名空间。VM 内即使能进入 VM 节点
  命名空间，也不能跨越 hypervisor 进入物理机；容器有特权也不等于已进入宿主。
- 不扫描未知网段、不猜地址或密码、不尝试越权入口。缺少映射、授权或可用入口时，
  说明缺失事实并请资产负责人补充，不以自动安装或绕过认证代替。

## 2. 使用已有入口

以下 `<...>` 是需替换的占位符；`--target` 使用本地已配置的 target 名称，
不是任意拼接的 `cluster/instance`。所有远程示例显式携带 session。

### Kubernetes Agent 进入所在节点

标准 Helm Agent 的 `hostAccess.enabled` 默认是 `true`：Pod 与所在节点共享
PID namespace，并把节点根目录只读挂到 `/host`。显式写成 `false` 才关闭。
`hostNetwork` 仍然关闭。

进入节点只有这一条标准命令，它就是 Gateway 的 `exec`：

```bash
doops -session <s> exec --target <k8s-agent> --cmd 'nsenter -t 1 -m -u -i -n -- hostname'
```

控制在 Gateway 的 target grant。没有该 target 的 `exec` 权限时命令返回 `403`，
不会在节点上执行。审计记录用户、`cluster/instance`、session 和完整
`command_summary`（含 `nsenter` 及其参数）。不要用 `kubectl exec`、
`docker exec` 或直连 Agent 端口代替这条命令，那些路径不进这条审计。

上面的单行命令只用于已通过固定流程的节点。`spec.nodeName` 标识调度节点，
不保证等于 OS hostname。开关为 `false` 时，PID 1 仍可能属于 Pod；单行命令即使
退出 0 也不证明进入节点，必须先通过固定流程。这只进入 Pod 所在节点，不跨越 hypervisor。

### 已有物理机 target

确认该 target 对应目标物理机，再执行只读命令：

```bash
doops -session <s> targets --target <physical-target>
doops -session <s> exec --target <physical-target> -- hostname
doops -session <s> exec --target <physical-target> -- uname -a
```

`targets` 按所选配置的精确 `cluster/instance` 过滤，不是列出整个 Gateway 的资产。
`exec` 在 Agent 执行环境中运行；若仍是容器视角，不要将其 hostname 或设备列表
当作完整宿主证据，也不要为了检查而自动增加特权、挂载或重装。

### 经已有 VM target SSH 到物理机

这是已有入口，不是要求先尝试安装的降级路径。前提是 VM Agent 到已知宿主 SSH
地址可达，且已在 DoOps 登记对应机器资产或受管 SSH 凭据（或 Agent 执行环境已有合法认证材料与已核验主机密钥）。

```bash
doops -session <s> ssh --target <vm-target> --machine <asset-id> -- hostname
doops -session <s> ssh --target <vm-target> --host user@<physical-host> --credential <cred-name> -- hostname
```

`--target` 选择发起 SSH 的 Agent，`--machine`（已绑定 SSH 凭据的资产 ID）或 `--host` + `--credential` 指定目标物理机与受管凭据；需要提权时可加 `--sudo`（密钥登录主机配合 `--sudo-credential <name>`）；`--` 后按 argv 传递远端命令。需要管道或复合命令时，须确认目标有对应 shell，再显式传 `bash -lc '<script>'`，不能用 `exec -- ssh ...` 绕过结构化 SSH。

受管 SSH 凭据由 Gateway 经私有控制通道按次下发给 Agent 的纯 Go `crypto/ssh` 引擎消费（详见 [日常使用指南](DOOPS_USAGE_GUIDE.md)），绝不把密码、私钥或 token 写进参数、prompt、日志或文档，也不关闭主机密钥校验。若未绑定凭据且主机密钥缺失，先按 [凭据资源指南](CREDENTIAL_RESOURCES.md) 完成绑定后再执行。

### 外部宿主发布控制器

已有独立 Docker Agent 的正式发布由外部控制器执行
`backend/scripts/release-host-agent.sh`，不是日常 SSH target，也不由旧 Agent 升级自己。
显式端口、真实只读预检、可选本机已认证私有 `--ssh-control-path`、宿主锁、配置保留、
旧容器保留、外部回滚及功能验收见 [主 SOP](BUILD_DEPLOY_SOP.md#独立-dockerhost-发布)。
不接收密码/token，不改变凭据 API；只读入口不能因脚本存在而获得发布授权。

已有的 Proxmox 管理面、IPMI / iLO / Redfish 或控制台可用于核对拓扑与硬件；
按该入口实际权限和平台工具操作，不假设 DoOps 内置这些 API，也不自动扩大到写操作。

## 3. 判读检查结果

先将主机身份、OS、地址及可读的资产标识与拓扑记录交叉核对；单一 IP、hostname
或 GPU 输出都不能独立证明已到物理机。以下是经 SSH 在 Linux 宿主检查工具的示例：

```bash
doops -session <s> ssh --target <vm-target> --host user@<physical-host> \
  --option=Port=<verified-ssh-port> \
  --option=BatchMode=yes --option=StrictHostKeyChecking=yes -- sh -c 'command -v lspci'
doops -session <s> ssh --target <vm-target> --host user@<physical-host> \
  --option=Port=<verified-ssh-port> \
  --option=BatchMode=yes --option=StrictHostKeyChecking=yes -- lspci -nn
doops -session <s> ssh --target <vm-target> --host user@<physical-host> \
  --option=Port=<verified-ssh-port> \
  --option=BatchMode=yes --option=StrictHostKeyChecking=yes -- nvidia-smi -L
```

按需逐条执行，不把示例当作必跑脚本：先确认工具可用，再检查相应设备；
`nvidia-smi` 仅用于有相关工具和驱动的 NVIDIA 场景。其他 OS 使用已确认支持的只读工具。

- `command not found` 或 `command -v` 非零：工具不可用，不代表 GPU 不存在；
  安装工具需要单独授权。
- `lspci` 未列出 GPU：只说明当前视角未枚举到，应核对宿主身份、设备暴露和平台资产，
  不能从 VM / 容器结果推断物理机无 GPU。
- `nvidia-smi` 报错：区分工具、驱动、权限、设备可见性和硬件状态，不统称“无 GPU”；
  它也不用于判断非 NVIDIA GPU。
- 验收记录入口、target / host、session、身份依据、命令退出码和实际输出；
  访问成功与硬件结论分别报告。无 GPU 的物理机也可以访问成功，证据不足则标明未确认。

## 4. 仅在明确要求新接入时安装

确需长期接入且获安装授权后，按 [集群接入指南](CLUSTER_INSTALL_GUIDE.md) 的
Kubernetes / K3s GitOps 初装流程执行，并完成其中的安装验收。
Agent 升级和配置变更的入口统一见 [构建与部署 SOP](BUILD_DEPLOY_SOP.md)。

上述安装流程不替代已有独立 Docker Agent 的正式外部发布；后者不要求先迁 K8S。
本文不提供无 Agent 主机的独立 Docker 高权限安装配方，不宣称 ESXi 可以直接运行 Linux Agent 容器。
没有符合指南的运行环境时，先确认受支持的接入方案；不能为“查看硬件”擅自安装
Docker、K3s、驱动或新 Agent。
