# 工具仓库接入指南

一个工具要出现在「安装工作流」的下拉框里，需要发布一个声明 `install` 的签名包，并由管理员把这个版本注册到 Center。普通账号能完成的安装写在工具适配器里，需要 root 的步骤在清单中声明对应系统操作。工作流保存工具版本、执行顺序和要下发的配置字段。[接入需要 root 的动作](#接入需要-root-的动作)

## 受管服务发包准则

自研服务在自己的仓库独立发版，建议在 `pto-center/` 目录维护清单、适配器和可选的配置 Schema。第三方 CLI 的适配器可以在共享仓库中按工具独立发版。工具维护者负责发布可安装的版本，Center 管理员决定哪些机器在何时使用它。

| 发生什么变化 | 应该怎么发布 |
|---|---|
| 程序、适配器、动作清单或配置 Schema 有变更 | 为该服务创建新版本。建议用 Git 标签标记发布提交，例如 `v1.2.0`。CI 构建并测试该提交，测试通过后用同一版本号打签名包。同一服务的一个版本号只对应一个内容摘要。 |
| 已有配置字段的值有变更 | 在 Center 编辑配置并下发，或把值保存到安装工作流。例如把健康轮询间隔从 10 秒改为 30 秒，只需创建配置修订。 |
| 同一版本从 CI 组推广到 User 组，或用于新机工作流 | 选择已经注册的同一份包。Center 为任务和工作流步骤固定包摘要，各组部署相同的程序，各机仍可使用不同的配置。 |

工具维护者把清单、适配器、可选配置 Schema 和待安装程序一起签名。Shell 或 Python 工具可以把多个运行文件归档为 `tar.gz`，通过 `pto-center pack --payload` 放进签名 JSON。仅用于盘点或配置已有安装的适配器可以单独发包。安装、升级、激活和回退的具体操作由各工具实现，只在清单中声明已支持的动作。[打包命令示例](#打包并注册示例版本)

各工具可以把签名 JSON 放在自己仓库的 GitHub Release，由 Center 定期验签并登记。同一份包也可以手动上传，或从已登记的仓库文件路径同步。[配置发布密钥和工作流](#从-github-actions-独立发版)

注册成功后，新版本出现在工具目录。管理员在网页上选定版本和目标机器并下发任务，或运行固定了该版本的工作流。Agent 优先使用本机已验证的包，缺包时通过 NetBird 按摘要从 Center 取包并验签，再调用适配器。验收时核对已安装版本和实际运行版本。首批试点计划用 `pto-system-doctor` 验证安装、升级和回退，`npu-taskqueue` 接入升级时要保留原生的更新预约和队列空闲检查。[试点范围与进度](running.md#试点验证)

### 所有节点的系统级工具由 Center 统一维护

这条规则适用于每台已接入服务器上明确交给 Center 管理的系统级工具。管理员通过 Center 决定安装、更新和回退的版本，Agent 和执行器依据该节点获准的签名任务实施变更。登记发布包会触发只读盘点；发现机器已有某个版本，仅证明程序存在。个人目录中的安装按用户自己的方式维护。

接管已有安装时，先核对系统命令的实际入口、当前版本、文件所属的软件包，以及哪些进程、软件包和部署任务依赖它。为该工具准备可恢复的原版本与配置，验证目标签名包、执行器授权和维护窗口。若原来源还会从系统软件仓库、工具自身的更新器或主机初始化脚本安装或升级同一工具，应取消其中针对该工具的维护安排，保留其他软件的正常更新。适配器也可以由 Center 调用系统包管理器完成安装；这时独立的自动更新仍须对该工具作单项排除。

接管完成的验收依据是机器级入口指向约定的安装、Agent 读回目标版本并上报相应的维护动作、旧来源已退出该工具的版本管理。后续节点新装、重建或发现另一套系统级安装时，同样核对这些条件。当前外部 CLI 的非受管安装可返回 `present` 和 `["probe"]`；只有盘点能力的主机应按其具体安装来源安排迁移。若移除原软件包会破坏其他包的依赖，应先解决依赖或适配原包管理方式。

### 可选的接管动作与等待空闲

沿用签名清单的自定义动作接口。工具按自身来源选择接管策略，Center 从清单生成按钮。原有工具可以保持原来的四个动作。[控制台操作](running.md#接管已有的系统级工具)

```json
{
  "actions": [
    {"id": "custom.adopt-check", "title": "接管检查", "effect": "read", "supportsBatch": true},
    {"id": "custom.adopt", "title": "接管并迁移", "effect": "change", "supportsBatch": true}
  ],
  "maintenanceProgram": "maintenance.pyz",
  "systemActions": {"custom.adopt": "signed-maintenance"}
}
```

把这段合并到工具的 `pto-tool.json`，保留原有系统动作。`custom.adopt-check` 只读。`custom.adopt` 依赖签名维护程序和独立的动作授权。只有这对动作和上述效果、执行方式同时存在时，Center 才会为接管任务绑定原安装。下面是迁移前 `probe` 返回的 `data` 示例。

```json
{
  "presence": "present",
  "installedVersion": "v3.3.1",
  "runningVersion": "v3.3.1",
  "capabilities": ["probe", "custom.adopt-check", "custom.adopt"],
  "management": {
    "state": "migrate",
    "provider": "RPM",
    "entry": "/usr/bin/tmux",
    "identity": "tmux-3.3a-2.oe2303.aarch64",
    "impact": "移除原 RPM 并切换入口，请先检查依赖原路径的脚本。",
    "digest": "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
    "destination": "/usr/local/bin/tmux"
  },
  "idleBlockers": {"custom.adopt": "tmux 仍有 2 个服务端、1 个客户端"}
}
```

| `management.state` | 工具的承诺 |
| --- | --- |
| `adopt` | 原地接管，保留入口、包身份、摘要、已安装版本和实际运行版本。可将按钮标题设为「原地接管」。 |
| `migrate` | 必须提供非空的目标入口 `destination`。先验证恢复路径和候选程序，再切换到相同或更高版本。完成后读回的 `entry` 必须与预览的目标入口一致。 |
| `managed` | 已受管，继续按实际能力报告更新、回退等动作，去掉接管变更动作。`impact` 可说明更换版本可能造成的中断。 |
| `blocked` | 在 `reason` 说明冲突或缺少的条件，去掉无法安全执行的变更能力。 |

接管要求 `presence=present`、非空的安装版本、`provider`、`entry`、`identity` 和 `custom.adopt` 能力。已有摘要时也报告 `digest`。Center 将稳定字段和 `version=installedVersion` 保存到任务的 `adoption`，省略 `reason` 和临时进程数。适配器和维护程序都应重新核对这个对象，尤其要在下载结束、准备写入时再检查一次。完成后重新盘点，读回 `managed`、预期入口和安装、运行版本。无法核实的成功回执会标记为「待核对」。

仅将暂时占用写入 `idleBlockers`，键为受影响的动作 ID，值为不含用户隐私的说明。保留这些动作的可选能力。Agent 在启动写操作前发现占用便报告 `waiting-idle`。支持 `update`、`rollback`、`activate` 和变更类自定义动作，首次安装、配置写入和平台升级不参与等待。使用签名维护程序时，若预检后又出现占用，有两种安全退出方式。

- 低权限适配器在调用执行器前输出 `{"status":"waiting-idle","summary":"仍有活动会话"}` 并正常退出。
- 签名维护程序在任务私有目录创建 `result.json`，内容同上，退出码为 `75`。必须确保尚未开始修改工具。若已进入写入阶段，恢复并报告 `failed`，恢复结果不确定时报告 `unknown`。非零退出也可用该文件报告 `conflict`。不能依靠退出码单独请求重试。

Center 记录等待原因和下次复查时间 `retryAt`（Unix 秒）。复查沿用同一任务并重新核实授权。只有明确的写入前等待回执允许重试。重复的成功、失败和结果未知回执沿用原结果。中断后没有完成回执的变更不会自动重做。

### 外部 CLI 的初始动作

外部工具仓库为 Codex CLI（`codex-cli`）和 Claude Code（`claude-code`）分别提供四个标准动作，在各自的 `pto-tool.json` 中声明 `"capabilities": ["probe", "update", "install", "rollback"]`。[外部工具与节点接入说明](https://github.com/pypto-tools/pto-external-tools)

| 动作 | 适配器的行为 |
|---|---|
| `probe` 盘点 | 只读检查约定的程序入口。确认缺失时报告 `absent`，找到后用 `--version` 读取版本，无法判定时报告 `unknown`。 |
| `update` 更新 | 已安装且目标版本更高时，按原安装方式升级到指定版本。 |
| `install` 首次安装 | 确认未安装后，按环境检查、安装、验证三个阶段安装指定版本。这个动作也供新机安装工作流使用。 |
| `rollback` 回退 | 已安装且目标版本更低时，切换到管理员选定、已在 Center 登记的旧版本。 |

三项写操作都使用任务中的 `targetVersion`，即所选签名包声明的软件版本。默认取发布版本，带打包修订的包可以用 `softwareVersion` 明确上游版本。适配器在更新和回退前按语义版本核对方向，方向相反时返回 `conflict`，目标版本已生效时返回 `skipped`。写入后 Agent 再次盘点，从同一入口实际运行 `--version`，核对 `installedVersion` 和 `runningVersion` 与目标一致。对这两个 CLI，后者表示新启动的命令所使用的版本。需要写系统目录时，为相应动作配置 `systemActions` 并单独授权。[安装阶段回执](#上报安装阶段) · [接入需要 root 的动作](#接入需要-root-的动作)

### 从 GitHub Actions 独立发版

同一仓库维护多个独立版本的工具时，逐个登记工具 ID 和相同的仓库，勾选「与此仓库明确登记的工具共用密钥」。第一个工具可登记仓库的 `release.pub`，其余工具可直接点「沿用此公钥」。流水线把每个工具最新的签名 JSON 提交到默认分支的 `catalog/<工具ID>.json`。点「验证 GitHub 发布」或等待定时检查，Center 按该文件的实际提交读取并核对签名、工具 ID 与仓库。首次导入的版本使用当前公钥验签，因此要在旧密钥退役前，把需要回退的版本从历史发布目录导入每个 Center。已登记的版本在轮换后仍可用。每个工具、动作、节点分组仍需独立授权。

每个共用签名仓库有自己的发布 Secret。轮换时先准备新密钥，逐个为该仓库的工具登记新公钥。在下一次发布前同时更新流水线读取的公钥文件（外部工具仓库使用 `publisher/release.pub`）和 GitHub 的 `release` 环境 Secret `PTO_SIGNING_KEY`，再使用新的工具版本号发包。旧版本继续按历史登记的公钥验签。如果要从独立密钥改为共用密钥，请登记新的公钥。

单工具独立密钥的登记和 GitHub Release 流程如下。

1. 管理员在 Center 的「工具与配置 → 工具发布密钥 → 接入工具」填写清单中的工具 ID 和 GitHub 仓库（如 `pypto-tools/pto-system-doctor`）。点「生成工具密钥」。浏览器使用 Web Crypto 在本机生成 Ed25519 密钥对。已有一套签名流水线时，可直接选择「登记已有公钥」，用于让多个 Center 信任同一工具。
2. 打开该工具仓库的 `Settings → Environments`，创建或选择名为 `release` 的环境，将刚生成的私钥保存为环境 Secret `PTO_SIGNING_KEY`。回到 Center，勾选「我已保存私钥」，点「登记公钥」。此时状态为「待验证发布包」。Center 只接收公钥，关闭窗口后私钥无法从 Center 取回。在不支持 Ed25519 Web Crypto 的浏览器上，可用 CLI 的 `pto-center keygen --dir <新目录>` 生成同一格式的密钥，再登记 `release.pub`。[GitHub 环境 Secret 设置](https://docs.github.com/en/actions/how-tos/write-workflows/choose-what-workflows-do/use-secrets#creating-secrets-for-an-environment)
3. 下载同一面板的「发布工作流」，放入工具仓库的 `.github/workflows/publish-tool.yml`。模板默认从 `pto-center/pto-tool.json` 读取清单。按需修改 `TOOL_DIR`，把 `PTO_PAYLOAD` 设为该目录内的程序或归档相对路径。如果安装包需要编译，在模板标注处加入该仓库的构建步骤。仅分发适配器时可留空。[下载工作流源文件](../internal/center/tool-release.yml)
4. 从任意开发机推送版本标签，例如 `v1.2.0`。Actions 读取该仓库的 Secret，用兼容的 `pto-center pack` 签出 `<工具ID>-v1.2.0.json`，作为该标签的 GitHub Release 附件。已有正式 Release 时会补充附件；已有草稿时会将附件加入草稿，待仓库发布者将其公开。重试遇到同名附件会比较内容。已用过的版本号应继续对应同一份包。
5. 在 Center 点击该工具的「验证 GitHub 发布」，或等待下一次自动检查（每 15 分钟）。Center 读取最新正式 Release，核对标签、附件、签名、清单工具 ID 和仓库后登记版本。页面显示「签名已验证」、版本和检查时间；失败会显示原因，并保留最近验签通过的版本。Center 使用 Release 附件证明流水线能产出受信包，GitHub Secret 的值仅保存在仓库发布环境。登记后可在「工具与配置」或「安装工作流」选择目标主机，运行结果见「发布记录」。

先部署支持工具公钥的 Center 和 Agent。原 `v0.1.0` Agent 需要先升级，旧平台签名的已登记版本仍可使用。工具密钥丢失时，管理员在「密钥详情 → 更换发布密钥」生成新密钥，更新 GitHub Secret 后登记。请使用新标签发布；历史已登记版本按原签名继续可用。平台 Center 和 Agent 自身升级始终使用部署时的受信平台公钥。

### 自动化安装的三个阶段

每个可安装的服务都应在工具仓库里定义三个阶段，并用同一份签名包在目标机执行。三个阶段可以共用一个适配器。

| 阶段 | 工具负责什么 | 在 pto-center v1 中怎样接入 |
|---|---|---|
| 环境检查 | 以 Agent 的实际身份，只读检查该版本需要的架构、运行时、目录权限等条件。条件不足时，在写入前结束，并在回执里写明缺少什么。 | Agent 先用 `probe` 盘点现有安装。需要安装时，适配器在 `install` 开头执行环境检查。 |
| 执行安装 | 从已验签的 `PTO_RELEASE_FILE` 取出目标版本，调用工具自己的安装入口。重试时保留本机配置和业务数据。 | 清单声明 `install`，由 Agent 在目标机调用适配器。安装所需的脚本随包分发。 |
| 验收安装结果 | CLI 可实际执行 `--version`。常驻服务应检查就绪状态，并从正在服务的进程读出运行版本。确知仍待重启时回报 `pending-activation`，无法核实时回报 `unknown`。 | Agent 在安装后再次调用 `probe`。工作流按 `installedVersion` 和 `runningVersion` 核对目标版本，验收通过才继续该主机的下一步。 |

在隔离环境中分别验证依赖缺失、新机安装成功、安装命令返回 0 但服务尚未就绪三种情况。最后一种应让该主机的工作流停在当前步骤。

Agent 在 `probe` 判定工具尚未安装时会跳过自定义动作。如果要在网页上给这类主机单独下发「仅检查环境」，需要给协议和派发逻辑增加对应动作。

### 上报安装阶段

`install` 适配器通过 stdout 输出逐行 JSON，每行立即刷新。用顶层 `status: "progress"` 报告进度，用 `phases` 中的一个条目报告当前阶段。新接入的工具应依次上报 `preflight`（环境检查）和 `install`（执行安装），阶段开始用 `running`，结束用 `succeeded` 或 `failed`。整个动作最后只输出一条顶层终态，并以退出码 0 表示回执已完整交付。适配器可在最后一条回执里同时给出最后一个阶段的结果。

例如，新机缺少服务依赖的 Python 3 时，安装入口输出下面两行后结束。网页会显示环境检查失败、缺少的依赖和原因码，后两阶段显示「未执行」。

```jsonl
{"status":"progress","summary":"检查运行时和目录权限","phases":{"preflight":{"state":"running"}}}
{"status":"failed","summary":"缺少 Python 3","phases":{"preflight":{"state":"failed","code":"missing_dependency"}}}
```

环境检查通过时，先上报 `preflight.succeeded`，再上报 `install.running`，最后报告安装入口的结果。每个阶段可附独立的 `summary`（最多 1024 字节），省略时沿用本行的顶层摘要。`code` 是可供自动化识别的原因码，使用小写字母开头，后接小写字母、数字、下划线或连字符，最长 64 个字符。原生命令退出码可以放进顶层 `data` 作为诊断信息。[可运行的适配器示例](../examples/demo-info/adapter.py)

`verify`（安装验收）由 Agent 在独立的 `probe` 中核对目标版本。安装入口成功、旧进程仍在服务时，安装阶段可成功，验收显示「待激活」。Center 按主机和任务保存各阶段最近一次回执。在「安装工作流 → 运行记录」和「发布记录 → 逐机任务」都可以回看。已有安装可跳过前两阶段，用盘点结果验收。旧包可继续只返回最终结果，缺少证据的阶段显示「未上报」。升级 Center 和 Agent 后即可收集新回执。

## 接入需要 root 的动作

在 `pto-tool.json` 的 `capabilities` 或 `actions` 声明动作，再用 `systemActions` 将需要 root 的变更动作指向对应操作。以下是一个可以由 Center 安装、配置和重启的服务的清单片段。[完整清单](../examples/managed-service/pto-tool.json)

```json
"systemActions": {
  "install": "deploy",
  "update": "deploy",
  "rollback": "deploy",
  "apply-config": "configure",
  "custom.restart": "restart"
}
```

| 系统操作 | 工具维护者提供的内容 | 执行器做什么 |
|---|---|---|
| `deploy` | 把前台服务程序作为签名 `payload`。如有配置 Schema，提供能校验通过的对象默认值。用于 `install`、`update`、`rollback`。 | 将程序安装到 `/opt/pto-managed/<工具ID>/releases/<摘要>/program`，切换 `current`，启动或重启 `pto-managed@<工具ID>.service`。启动失败时尝试恢复。服务用独立的 systemd 动态账号运行。 |
| `configure` | 为 `apply-config` 提供配置 Schema，并让进程读取环境变量 `PTO_SERVICE_CONFIG` 指向的 JSON 文件。 | 对照预览基线，只改选中的字段，校验完整对象，原子写入后重启。重启失败时尝试恢复原配置。 |
| `start`、`stop`、`restart`、`reload` | 对 `activate` 或某个 `effect: "change"` 的自定义按钮声明操作。声明 `reload` 的程序应能处理 SIGHUP。 | 对本工具的受管单元执行相应操作。 |
| `restart-native`、`reload-native` | 给已有服务声明激活或自定义动作，由主机管理员登记固定映射，例如 `{"caddy":"caddy.service"}`。 | 调用本机映射指定的现有 systemd 单元。[映射部署](running.md#启用节点-root-执行器) |
| `native-maintenance` | 复杂的系统操作由主机管理员预置 root 管理的 `Type=oneshot` 模板 `pto-maint-<工具ID>-<动作ID>@.service`。 | 启动该模板以任务 ID 为名的实例。例如 `queue` 工具的 `custom.drain` 对应 `pto-maint-queue-custom.drain@.service`。 |
| `signed-maintenance` | 在清单顶层填写 `maintenanceProgram`，值为仓库内可执行文件的相对路径。可用带解释器声明的自包含脚本、zipapp 或目标节点能运行的二进制。 | 执行器从 Center 复核任务和分组授权，独立验签，使用 root 在本次任务的私有目录内直接运行包中的程序。新节点只需接入支持此协议的 Agent 和执行器。 |

#### 随发布包分发维护程序

例如在清单中填写 `"maintenanceProgram": "dist/maintenance.pyz"` 和 `"systemActions": {"install": "signed-maintenance", "custom.refresh": "signed-maintenance"}`。在 `capabilities` 中声明 `install`，并在 `actions` 中为 `custom.refresh` 定义 `effect: "change"` 和参数 Schema。使用支持此协议的 `pto-center pack`，它会读取该文件，将完整字节与清单、普通适配器、可选 payload 一起签名。

维护程序以零个参数启动。当前工作目录的 `task.json` 包含节点、工具、动作、目标软件版本、包摘要和经 Schema 核验的参数，`payload` 包含本次签名包的数据。按 `task.json` 中的动作选择处理函数。处理配置变更时应在写锁内核对预览基线。每个任务获得本机指定的更新代理。程序退出 0 表示该步骤完成，非零退出码记录为失败，中断或超时记录为结果待核对。输出进入执行器日志，Agent 随后独立读回结果。执行器按任务 ID 保存回执，重发同一任务会复用已记录的结果。

在「工具与配置」选中发布版本，管理员可直接打开「管理授权」。每行对应一个主机分组，每列对应维护程序或一个系统动作。

- 下载 Center 从已验签发布包中取出的维护程序，对照页面的完整 SHA-256 审阅其内容，再勾选「维护程序」。Center 按发布公钥、仓库、工具和维护程序的实际字节记录批准。同一工具的安装、更新、回退和自定义动作共用这份批准。维护程序内容变化时，为新摘要批准一次即可。
- 勾选所需的安装、更新、回退或自定义动作。授权绑定动作、操作类型和输入约定。签名维护动作要求目标主机至少有一个分组同时持有该动作授权和该程序批准。共用仓库密钥的工具各自拥有独立的批准范围。
- 保存时一次提交该工具的完整授权表。若其他管理员已修改其中任何一项，页面提示刷新并重新核对。添加分组不会自动勾选权限。

编写维护程序时，将会以 root 执行的维护逻辑放进受审阅的可执行文件。把 payload 作为数据读取，限定可用的来源、参数和写入位置，并校验下载制品。若从 payload 或网络读取脚本再交给解释器运行，脚本内容就超出了页面所示摘要的覆盖范围。对于 zipapp 等归档，固定文件顺序、时间戳及权限，可让相同程序重复构建出相同字节。

要撤销批准，在同一个版本的「管理授权」中取消对应勾选并保存。Center 在预览、发布、派发及执行器取任务时核对权限。执行器独立验签，并在开始系统操作前再次核对程序摘要。已开始执行的动作按原任务上报结果。工作流和分批发布也使用这些检查。

管理员调用 `GET /api/state` 可按包摘要读取 `toolGrants[digest]`。其中 `program` 是维护程序获准分组的数组，`actions` 是每个系统动作 ID 到分组数组的映射。空字符串只表示「未分组」。`POST /api/tool-grants` 提交 `bundle`、签名维护版本的 `maintenanceDigest`、原快照 `expected` 和新快照 `groups`。两个快照都必须包含完整的 `program` 和 `actions`，没有维护程序时使用空数组。成功返回 204，快照冲突返回 409，整次保存回滚。单项接口 `/api/executor-grants` 和 `/api/maintenance-grants` 保持兼容。

同一上游版本迁移打包方式时，可用 `v1.2.3+pto.1` 作为新的不可变发布版本，在清单顶层填写 `"softwareVersion": "v1.2.3"`。Center 按包摘要固定工作流，Agent 按 `v1.2.3` 验收安装和运行版本。这个可选字段只适用于带签名维护程序的包，必须与发布版本去掉 SemVer 构建元数据后的版本一致。

执行器在切换程序前核对现有配置。受管单元启动后需在两秒观察期内保持活动，之后 Agent 再用工具自己的 `probe` 验收。节点保留当前版本、上一个可回退版本以及待核对任务涉及的版本。更早的版本可从 Center 的签名包重新部署。

原生维护单元可以从 `/var/lib/pto-executor/requests/%i/` 读取只读的 `task.json` 和已验签的 `payload`。其中 `%i` 是 systemd 实例的任务 ID。由本机预置实现处理输入、校验原生配置并实施操作。处理 `apply-config` 时在写锁内核对 `expected` 和任务指定的目标版本。成功后执行器清理这些输入，结果无法确认时保留现场。

如果管理员设置了节点更新代理，普通适配器、签名维护程序和原生维护单元都能读取 `http_proxy`、`https_proxy`、`HTTP_PROXY`、`HTTPS_PROXY`。调用下载程序时保留这些环境变量，或使用能读取它们的 HTTP 客户端。执行器直接为签名维护程序设置环境变量，原生维护单元由 systemd 载入任务专用的只读 `update-proxy.env`。工作流模板和工具配置无需重复填写地址。[设置节点代理](running.md#为每台主机设置更新代理)

对这些动作，适配器先以普通账号检查运行条件，通过后返回 `succeeded` 交给执行器。受管 `install` 的适配器只上报 `preflight`，Agent 在调用执行器时记录 `install`，随后在 `verify` 调用 `probe` 核对已安装版本和实际运行版本。示例从当前服务进程写出的启动记录核对 systemd 的 InvocationID，`read-config` 读回托管字段。[示例适配器](../examples/managed-service/adapter.py) · [示例服务程序](../examples/managed-service/service)

使用包含该协议的 CLI 在工具目录打包。在仓库根目录运行以下命令可生成示例包。正式发布时，使用新版 Center 下载的发布工作流，其 `PTO_PACK_VERSION` 对应 Center 的正式标签；开发构建可在本地用同一源码生成 CLI。

```sh
make build
bin/pto-center pack --dir examples/managed-service --version v1 --payload service \
  --signing-key /path/to/signing.key --out /tmp/demo-managed-v1.json
```

## 从一个可安装的工具开始

仓库里的 `demo-info` 是一个能运行 `--version` 的命令行工具。它把下面的 `pto-tool.json` 和 `adapter.py` 放在同一目录。打包命令的 `--dir` 指向这个目录，清单内的文件路径都相对于它。[完整示例目录](../examples/demo-info)

```json
{
  "apiVersion": "pto-center/v1",
  "id": "demo-info",
  "source": {"type": "git", "repository": "pypto-tools/pto-center"},
  "adapter": "adapter.py",
  "capabilities": ["probe", "install"]
}
```

接入自己的工具时，将 `id` 换成稳定的工具名，`source.repository` 填承载发布包的 `owner/repository`。`adapter` 指向能在目标 Linux 主机上直接执行的入口。若依赖 Python 或工具自己的更新程序，目标机需要具备相应的解释器或入口。适配器以 Agent 服务账号的权限运行。

在示例中，`probe` 查找已安装的程序，运行它的 `--version` 取得实际版本。`install` 从 `PTO_RELEASE_FILE` 读取随包分发的程序，在临时目录校验版本，再替换本机入口。已有原生安装程序的工具，可以在自己的 `install` 分支调用它，更新和回滚也各有对应分支。常驻服务的 `probe` 应分别读取已安装版本和正在服务的进程版本。[示例安装实现](../examples/demo-info/adapter.py)

| 想在网页上做什么 | 工具仓库需要实现什么 |
|---|---|
| 查看主机上有没有这个工具 | 所有工具都实现 `probe`，报告 `present`、`absent` 或 `unknown`。 |
| 在新机上安装，加入工作流 | 声明并实现 `install`。安装后再盘点，已安装版本和运行版本都匹配，工作流才继续。 |
| 更新、激活、回退 | 按实际支持情况声明 `update`、`activate`、`rollback`。在相应动作里执行本工具的空闲检查、锁定、重启或版本切换。 |
| 编辑配置，在工作流中预填字段 | 同时提供 `configSchema`、`configSchemaVersion` 和 `read-config`、`validate-config`、`apply-config` 三个动作。要用于安装工作流，还需支持 `install`。 |
| 增加自己的按钮 | 在 `actions` 中声明 `custom.*` 的 `id` 和按钮标题 `title`，并在适配器中处理同一个 ID。`effect: read` 允许只读用户查询，`effect: change` 仅允许管理员发布。`supportsBatch` 决定是否允许多选主机，可选的 `inputSchema` 决定表单参数。 |

`demo-service` 展示配置与自定义动作的完整接法。配置 Schema 中 `maxConcurrent` 的标题是「最大并发数」，范围是 1 到 64。动作 `custom.sample` 的标题是「查看采样窗口」，勾选两台机器、填入 3 天，两台 Agent 会分别收到 `params.days = 3`。[配置 Schema](../examples/demo/config.schema.json) · [动作清单](../examples/demo/pto-tool.json) · [对应实现](../examples/demo/adapter.py)

## 适配器接口

每次调用时，适配器从 stdin 读取 Agent 传入的一个 JSON 对象。`taskId`、`tool`、`action`、`targetVersion` 和 `bundle` 标识任务和发布版本。`PTO_TOOL_DIR` 是工具在 Agent 下的私有持久目录，也是适配器的工作目录。`--payload` 接收一个文件，Agent 验签后将其路径放在 `PTO_RELEASE_FILE`。多文件程序可以先打成一个归档，再由适配器解包。

配置的 `read-config` 在 `data` 返回托管字段。`validate-config` 收到的是合并后的完整 `values`，`apply-config` 收到的是本次选中的 `values` 及预览基线 `expected`。一个键未出现在 `expected` 中表示预览时该字段没有值。适配器在本机写锁内复核基线，只改选中的字段，保留原生配置中的其他设置及文件权限。

适配器在 stdout 逐行输出 JSON，可先输出 `progress`，最后输出一条结果并以退出码 0 结束。网页会展示 `summary` 和 `data`。例如，下面是安装后 Agent 再次调用 `probe` 时可读到的结果。

```json
{"status":"succeeded","summary":"盘点完成","data":{"presence":"present","installedVersion":"v1","runningVersion":"v1"}}
```

`probe` 还可以报告本机的 `capabilities`、`writtenRevision` 和 `effectiveRevision`。写操作可返回 `succeeded`、`pending-activation`、`failed`、`conflict` 或 `unknown`。配置已落盘但还要等服务重新加载时，返回 `pending-activation`。要让中心确认配置生效，Agent 还会读回所写字段，并从盘点中核实生效修订或 `"activation": "effective"` 的运行证据。

配置和动作输入的根 Schema 使用 `additionalProperties: false` 的对象。自定义动作的整个参数对象可用顶层 `$ref` 指向本地定义，将 `properties`、`required` 和 `additionalProperties` 放在同一个被引用的对象里。中心和 Agent 均按声明校验参数。[注册清单 Schema](../protocol/v1/tool.schema.json) · [带本地引用的动作示例](../examples/demo/pto-tool.json) · [JSON Schema 的封闭对象规则](https://json-schema.org/understanding-json-schema/reference/object#extending-closed-schemas)

## 打包并注册示例版本

在仓库根目录执行下面的命令，可以用独立的临时目录验证从清单到中心目录的全过程。`--payload demo-info` 指向 `examples/demo-info` 内的待安装程序。`validate`、`pack` 和 `register` 都应输出 `demo-info v1` 和相同的摘要。

```sh
make build
umask 077
trial_dir=$(mktemp -d)
bin/pto-center keygen --dir "$trial_dir/publisher"
bin/pto-center validate --dir examples/demo-info --version v1 --payload demo-info
bin/pto-center pack --dir examples/demo-info --version v1 --payload demo-info \
  --signing-key "$trial_dir/publisher/signing.key" --out "$trial_dir/demo-info-v1.json"
bin/pto-center init --state "$trial_dir/center" --trust "$trial_dir/publisher/release.pub"
bin/pto-center register --state "$trial_dir/center" --file "$trial_dir/demo-info-v1.json"
```

示例使用临时签名密钥。正式发布时由发布者保管私钥，Center 和 Agent 使用对应公钥验签。

注册后，在「工具与配置」选择该版本可看到「首次安装」。在「安装工作流」创建模板并选择此版本，选一台已接入的新机运行，逐机回执应显示「已安装」。再对同一台机器运行，版本已满足时会显示「原已安装」。带步骤配置的演练可用 `make demo` 启动，演示中心已注册 `demo-info` 和 `demo-service`。[安装并下发配置](running.md#新主机与安装工作流)
