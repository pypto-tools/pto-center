# 运行和接入

## 本地双节点演示

在 Linux 上准备 Go 1.21 或更新版本、C 编译器、Make 和 Python 3。中心通过 CGO 使用 SQLite，Agent 可用 `CGO_ENABLED=0` 构建。以普通账号运行以下命令。

```sh
make demo
```

打开终端显示的环回地址，用 `admin` 和输出中指向文件的密码登录。演示启动一个中心和 `demo-a`、`demo-b` 两个独立 Agent，默认监听本机 8080 和 8081 端口。可以用 `PTO_DEMO_ADMIN_PORT` 和 `PTO_DEMO_NODE_PORT` 指定空闲端口。按 Ctrl-C 退出会清理演示进程及其独立临时目录。

Control Center 使用整页点阵画布。绿色虚线由中心向在线 Agent 流动。已接入但离线的 Agent 显示静止黄色虚线。未接入的主机显示静止红色虚线，靠近主机的一端标有 ×。系统开启「减少动态效果」时，绿色虚线也保持静止。通过顶部按连接状态、主机名或分组筛选，拖动画布平移，使用滚轮、双指或右下角按钮缩放，也可以点击「适应画布」回到全图。左上角可收起侧栏。

点击中心或任一 Agent 卡片上的「详情」展开该机，点击「简约」收起。每台机器的选择会在当前浏览器中保留。「已接入服务」按「内部工具」和「外部工具」列出该机盘点到的服务。中心卡片显示 `pto-center` 工作进程，Agent 卡片显示该机已安装的工具及 `pto-agent`。卡片最多预览三项，每个有工具的分类至少显示一项，更多服务可点「查看全部」。工具安装版本与运行版本不一致时会同时显示两者，离线机器保留上次盘点。

查看单台 Agent 主机时，在卡片底部点「该机工具」，也可以从左侧「主机清单」点该机的「主机详情」。页面列出更新代理和工具盘点，每个工具占一行，可查看来源、安装状态、已安装版本、运行版本和最近盘点时间。可收藏此页，或点「返回主机清单」对照多台机器。卡片上的「系统服务」可单独打开并搜索该机上报的 systemd 服务。卡片也会显示登录用户数和采样时间。

登记有误或机器退役时，管理员可以删除节点并释放名称。[从主机清单删除节点](#从主机清单删除节点)

在「工具与配置 → 工具列表」中，每个工具占一行。点击工具名选中它，也可以直接在行内选择发布版本。版本按登记时间从新到旧排列。切换同一工具的版本会保留已选主机，改选其他工具会清空主机选择。执行前可在「可用操作」下核对工具名和完整版本号。

![工具列表示例，codex-cli 的 4 个版本在同一行选择，当前选中 v0.177.4](images/tool-versions.png)

Control Center 的「工具版本」、新建分批发布和工作流编辑都先选工具，再选该工具的版本。「工具版本」和「工具列表」还可以按来源筛选。同一工具的不同版本若分属不同类别，工具行显示「多种来源」，下拉框会标明各版本的类别。筛选后只显示符合条件的版本。

分类来自签名工具清单的来源仓库。`pypto-tools/pto-external-tools` 维护的 Codex CLI、Claude Code 等第三方工具，以及组织外仓库的工具归为外部。其余 `pypto-tools` 仓库及平台组件归为内部。缺少来源记录的盘点项显示「来源未登记」。

在「工具版本」视图，节点显示最近盘点的已安装版本和运行版本，两者都匹配才计入已运行目标版本的主机数。展开卡片可看盘点时间和工具已上报的配置写入、生效修订。离线机器标记为快照。

「分批发布」用于为同一个工具版本分两次执行更新。管理员点击「新建轮次」，选择发布包、第一批和第二批分组。预览固定本轮的机器名单，同时属于两组的机器只进入第一批。未接入、尚未盘点、未安装或不支持更新的机器会列出原因。确认第一批后，中心开始派发，离线 Agent 的任务进入队列。

点击「第二批剩余」查看共用机器和第二批独有机器。第一批的回执需要带有目标安装版本和运行版本的证据，中心在发布第二批前还会核对最近盘点。若第一批有待激活或失败的主机，可处理该机后在「工具与配置」选择同一发布包并「刷新盘点」。卡片保留原回执，并列出后续核对任务。第一批全部核实后，管理员可预览并确认第二批。轮次、目标名单和任务关联保存在中心 SQLite 中，只读用户可查看全程。

中心机直接采集自身状态。Agent 在管理连接建立后立即采样，之后每 30 秒通过独立的认证请求上报。在线人数按 Linux 的 `who /run/utmp` 登录记录去重，同一账号多个终端只计一人，仅上报总数。系统服务来自 `systemctl list-units --type=service --all`，覆盖 systemd 当前载入的服务，每项保留 unit、active 和 sub 状态。「系统服务」列表优先显示失败和过渡状态，最多上报 256 项，超过时在页面标明截断。旧 Agent 或无法读取的指标显示「未知」，成功采集的零值显示为 0。中心按收到报告的时间标记快照，离线后仍可查看上次数据，在线超过 90 秒未更新会标明采样过期。

1. 在「工具与配置」找到 `demo-service`，选择版本 `v1` 和「首次安装」，勾选两台机器，预览并发布。在「发布记录」核对两条结果。
2. 选择「下发配置」和两台机器，只勾选「最大并发数」，填 8，预览两行 `4 → 8` 再发布。配置生效后，「主机清单」可查看写入与生效修订号。
3. 点击「查看采样窗口」，填 3 天并发布。展开逐机结果可查看返回的数据。
4. 在一台机器上先发布 v2，再对另一台发布。选择 v1 的「回退版本」可演练回滚。示例只操作 Agent 状态目录中的演示服务。

增减目标机器时，页面保留已编辑的字段并刷新各机器的当前值。发布时中心再次核对这些字段，已观察到的变化会要求重新预览。同一节点有连续写入时，中心依据前一笔的结果和回读值决定后一笔的预期值。前一笔结果不明时，重新盘点并预览。「发布记录」每页显示 200 条，使用「较早记录」可以查看大批次中其余机器的结果。

## 新主机与安装工作流

1. 让新服务器加入 NetBird，并安装、注册一次 `pto-agent`。「主机清单」显示已接入后即可作为安装目标，即使各工具还没有盘点记录。[首次接入一台 Agent](#首次接入一台-agent)
2. 管理员在侧栏打开「安装工作流」。新建时点「创建工作流」，命名为「向服务器配置」。修改已有工作流时，在「工作流模板」下拉框选中它，点「编辑模板」。
3. 在本地双节点演示中，先选 `demo-info` 和版本 `v1`，点「添加步骤」，再选 `demo-service` 和版本 `v1`。在这一步的「安装后下发配置」勾选「最大并发数」，填 `8`。只勾选要统一设置的字段，其余字段沿用各机原值。可以用「上移」「下移」连同配置一起调整顺序。点击「保存模板」会生成新的修订。
4. 需要实际执行时，选中一台或多台主机，点击「运行工作流」。也可以从「主机清单」对应机器的「运行工作流」进入，再选模板。编辑和保存时不会向主机下发任务。
5. 在「运行记录」选批次和主机。带配置的软件分别显示安装回执和配置回执。中心固定本次的模板修订、包摘要、字段值与主机名单。后续编辑只影响新运行。

安装回执分为环境检查、执行安装和安装验收。页面列出每个阶段的最近状态，并展示已上报的说明和原因码。在「发布记录 → 逐机任务」展开同一安装任务也能回看。环境检查失败会将后两项标为「未执行」。旧任务或旧适配器缺少的阶段信息标为「未上报」。[阶段回执格式](tool-integration.md#上报安装阶段)

每台机器各自按顺序执行。Agent 在本机探测，缺少软件时调用该工具的 `install` 适配器。中心收到回执并核实安装版本和运行版本均为目标版本后，才给这台主机排入下一步。原已满足的步骤显示「原已安装」。遇到已有其他版本、待激活、失败或无法核实时，该机停止，后续步骤显示「未执行」。其他主机继续。已接入的离线主机在重连后领取待办。排除故障后，可只对受影响主机重新运行。

带配置的步骤先核实安装，再使用该机刚回读的配置作为基线，合并所选字段并按该发布包的配置 Schema 校验。Agent 在写入前再次核对版本和字段。中心收到所选字段的读回值及生效修订或适配器的明确生效证据后，才排入下一个软件。如果工具已经安装，工作流仍会核对配置。重复运行时，值已匹配且有生效证据的配置显示「配置已满足」。

中心保存签名发布包，通过已认证的 NetBird 管理连接下发任务。Agent 优先使用本机已验证的包缓存，需要时从中心的节点接口按摘要取包并验签。发布者可用 `--payload` 将程序随包分发，安装适配器从 `PTO_RELEASE_FILE` 读取。这样目标机安装包内程序时无需访问 GitHub。命令行工具的适配器可以实际运行已安装入口的 `--version` 核实生效版本。双节点演示的 `demo-info` 就采用这种方式。[安装适配器示例](../examples/demo-info/adapter.py)

模板编辑器仅列出声明了 `install` 的签名发布版本。生产工具要先提供适合其主机权限和安装布局的适配器。[首批工具及其支持的操作](#首批工具)

若一台机器已有其他版本，在「工具与配置」选择目标发布包并勾选主机。对于可比较的版本，目标较高时可选「更新版本」，较低时可选「回退版本」，版本相同则两项均禁用。这也适用于 `pto-agent` 自身。同时选择多台主机时，需要更新和需要回退的主机应分开操作。遇到「待激活」时，按工具约定使服务加载配置或通过「激活版本」执行，再「刷新盘点」。确认版本与配置后，只选这台机器重新运行模板即可。

### 接管已有的系统级工具

接管需要 v0.6.0 或更新的 Center、Agent 和执行器，还需要登记包含接管动作的签名包。只有「刷新盘点、安装、更新、回退」的旧包需要先换到带接管动作的修订。登记发布包、刷新盘点、批准维护程序都不会自动迁移已有安装。

1. 在「工具与配置」选择外部工具和发布包。用「接管检查」选一台或多台主机，预览并发布只读检查。主机详情的工具表会显示入口、来源、接管方式和受阻原因。已有安装应先核对来源，新机缺失的工具可以使用「首次安装」或安装工作流。
2. 管理员打开「管理授权」，核对发布方和程序指纹，在同一分组勾选「维护程序」和接管动作 `custom.adopt`，保存授权。更新、回退分别勾选。只读的接管检查不需要 root 授权。
3. 核对每台机器的原软件包、路径和预期结果。「原地接管」保留当前版本。「接管并迁移」会切换到预览版本和新入口。若旧脚本写死 `/usr/bin/tmux`，要先改好路径。先选一台非关键主机确认，再扩大范围。
4. 点发布后，在「发布记录」查看各机状态。允许等待的动作遇到活跃进程时显示「等待空闲」。Center 在约一分钟后安排复查，节点离线或有其他任务时会延后。系统不会关闭用户会话。空闲后将自动继续已批准的变更，不需要再次发布。
5. 如需停止，在该条记录点「取消等待」。只有等待中的任务能取消。已重新派发的任务需等待本机回执。要换目标、代理或维护窗口，先取消等待，再重新预览。断线重连与自动复查沿用首次派发时的版本、代理和任务 ID。

等待期间可以刷新盘点、运行其他工具。相同工具的后续变更会排队。原安装、分组授权或组件能力变化可能使任务停止。出现「待核对」时应先核查机器上的入口、软件包、服务和回退记录，确认实际状态后再决定下一步。

tmux 的 RPM 迁移会等待分离会话的服务端进程退出。NetBird 官方 RPM 原地接管保留现有服务和版本，后续更新及回退可能短暂断开管理网络，应准备独立登录通道。Claude Code 和 Antigravity 的本地 CLI 策略可将符合条件的独立二进制迁移为受管链接，保留命令路径和原文件备份。各工具以所选签名包声明的动作和本机检查为准。支持条件、回退包路径和 DNF 设置见[外部工具仓库](https://github.com/pypto-tools/pto-external-tools)。

### 查看工具为什么无法更新

管理员可从「主机详情 → 工具盘点 → 查看操作」定位到最近登记的版本和指定主机。也可以在「工具与配置」选择其他发布版本。保留「刷新盘点」即可看到每台主机的维护状态。混合选择时，「只选可更新的主机」会缩小当前目标范围并选中更新动作，仍须预览并确认发布。

| 页面提示 | 下一步 |
| --- | --- |
| 缺少维护程序批准或动作授权 | 直接打开「管理授权」。即使没有主机可以更新，管理员也能从这里授权。 |
| 请在同一分组批准维护程序和动作 | 例如主机同时属于 CI 和 User，CI 只批准了程序、User 只批准了更新。若希望 CI 执行更新，还要在 CI 行勾选更新。 |
| 仅盘点、需要接管 | 检查所选发布包是否提供接管动作，核实 Agent 和执行器能力，再按上面的接管流程操作。 |
| 接管受阻 | 查看报告的具体入口、目录归属或安装来源。先核实该机的用途和依赖，避免批量修改系统目录权限。 |
| 已是目标版本、目标版本较低 | 更新需选择更高的软件版本。降级要选择回退。仅打包修订号不同不会改变软件版本。 |

### 为每台主机设置更新代理

打开「主机清单 → 主机详情 → 更新代理」，点「编辑」。填写从这台 Agent 能访问的 HTTP 或 HTTPS 代理地址并保存。若节点的 HTTP 代理监听本机 7890 端口，填 `http://127.0.0.1:7890`。若多台机器共用代理，填它们可达的代理主机名或 NetBird IP。地址仅包含协议、主机和可选端口。只读用户可查看设置，管理员可编辑。清空地址并保存会恢复本机默认设置。

在「更新代理」旁点「测试连接」可测试已保存的地址，也可以在编辑窗口测试刚填入的地址，再决定是否保存。所选在线 Agent 同时访问 GitHub 首页、Google 的连通性检查地址和 npm 注册表，逐项显示 HTTP 状态、耗时和失败原因。Google 的预期状态为 204，GitHub 和 npm 为 200。留空时测试 Agent 自身直连。测试只在当前连接上运行，不会保存地址或启动安装和更新。

Center 在首次派发每个工具任务时读取目标节点的设置。可以提前给已登记的离线节点配置。将同一工作流分派给多台机器时，各机的普通适配器和原生维护单元使用各自的代理。编辑后，已派发任务及其断线重试沿用原地址，下一项新派发的任务使用新地址。Agent 与执行器联系 Center、下载 Center 保存的签名包以及 Agent 自升级均通过原有 NetBird 连接。

已有部署先升级 Center 和 Agent 工作进程。支持执行器网页升级的节点可以从「节点组件」升级。其他节点要让外部工具的 systemd 维护单元使用代理，需要用含此功能的新安装包运行 `--add-executor`，这会安装对应执行器和维护单元通用的 systemd 配置。手工部署可用下面的命令安装发行包中的配套文件。配置完成后从页面切换地址即可生效。[执行器安装](#启用节点-root-执行器)

```sh
sudo install -D -m 0644 deploy/pto-maint-.service.d/80-pto-update-proxy.conf /etc/systemd/system/pto-maint-.service.d/80-pto-update-proxy.conf
sudo systemctl daemon-reload
```

## 生成和注册工具包

Center 的工具列表来自**已注册的签名发布包**。每个包固定清单、版本、适配器、可选配置 Schema 和负载。发布者用独立的 Ed25519 私钥签名，Center 和 Agent 使用对应公钥验签。工具维护者可用仓库内的示例实际跑一遍 `validate`、`pack` 和 `register`。[打包并注册示例版本](tool-integration.md#打包并注册示例版本)

管理员在「工具与配置」选择发布来源。

| 来源 | 填写内容 | 后续版本怎样进入中心 |
|---|---|---|
| 工具的 GitHub Release | 在「工具发布密钥」接入工具，将私钥保存在该仓库的 GitHub 发布环境。 | Center 每 15 分钟检查最新正式 Release 的签名附件，也可立即点击「验证 GitHub 发布」。[仓库发版流程](tool-integration.md#从-github-actions-独立发版) |
| 本地文件 | 选择 `pack` 生成的签名 JSON，点击「注册文件」。在中心机也可用 `pto-center register --state <中心状态目录> --file <签名包>`。 | 每次注册一个版本。 |
| GitHub 仓库文件 | 在「注册发布包」填 `owner/repository`、40 位小写十六进制提交 ID，以及该提交中**签名 JSON** 的仓库相对路径，点击「从 GitHub 导入」。清单的 `source.repository` 须与此仓库匹配。 | Center 每 15 分钟检查默认分支中这个文件的最新提交，也可点击「同步仓库版本」。发布者把签好的新版本提交到同一路径即可。 |

GitHub 同步跟踪管理员登记的工具仓库或文件。注册后，支持 `install` 的版本出现在工作流的选项里，实际安装或更新由管理员发起。私有仓库可在启动中心时用 `--github-token-file` 指定具有必要内容读取权限的凭据文件。

每个工具的版本号唯一绑定到已签名内容。适配器或负载有变化时应使用新的版本号。普通工具的单个已签名 JSON 包上限为 8 MiB，适合脚本和小型发布包。Agent 发布包支持多架构，整个包上限为 32 MiB。

### 平台首装和网页升级

v0.3.2 的 Linux amd64 和 arm64 首装归档包含 `pto-center`、`pto-agent`、`pto-executor` 和配套 systemd 单元。发行版还提供可直接在网页登记的 `pto-center-<版本>.json` 和 `pto-agent-<版本>.json`。每个 JSON 都含两个架构。新部署从对应架构的归档取出所需的可执行文件与 systemd 单元，按下文配置 NetBird、TLS 和账号。两个组件可以同时准备。先启动 Center，再让 Agent 接入。[平台发行版](https://github.com/pypto-tools/pto-center/releases) · [NetBird 部署](#netbird-部署)

首次安装时下载同一版的两个压缩包、两个 JSON、`release.pub`、`release.pem`、`SHA256SUMS` 和 `SHA256SUMS.sig` 到独立目录。先用可信渠道取得的指纹核对 OpenSSL 公钥，再验签和校验文件。首个正式发布者的 PEM 文件 SHA-256 如下。[部署用 Ed25519 公钥](../deploy/release.pub)

```sh
echo 'b478b3f94184c63e488b806c57dc589a40b8c125e83c34b9d82df4bacd04dfc6  release.pem' | sha256sum -c -
openssl pkeyutl -verify -pubin -inkey release.pem -rawin -in SHA256SUMS -sigfile SHA256SUMS.sig
sha256sum -c SHA256SUMS
tar -xzf pto-center-v0.3.2-linux-amd64.tar.gz   # arm64 机器选 linux-arm64
```

1. 新部署使用核验过的 `release.pub` 初始化 Center，并将同一文件放入 Agent 的信任配置。该公钥用于平台升级，并兼容尚未单独登记公钥的业务工具。业务仓库可登记各自的发布公钥。沿用其他公钥的已有部署可用自己的发布密钥重新封装平台产物。
2. 新版本发布后，在「工具与配置 → 中心版本」点「同步官方版本」。Center 从最新正式 GitHub Release 取该版本的平台签名包，校验组件、标签和签名后一起登记。v0.3.2 及更早的正式版提供 Center 和 Agent 两个包，支持执行器网页升级的正式版另含 `pto-executor-<版本>.json`。无法直连 GitHub 的中心可在同页点「注册发布包」分别上传文件。登记完成后由管理员选择升级时间。
3. 选择本机架构支持的发布版本。目标版本高于当前运行版本时可点「更新中心」，低于当前版本时可点「回退到所选版本」，版本相同时两个按钮都禁用。中心按语义版本比较，也会在请求入队前核对方向。如果使用 `dev` 等无法比较先后的自定义构建，按钮显示「切换到所选版本」。独立执行器验签后从已有状态目录启动候选进程，待数据库可用、管理和节点监听均已就绪，并核实候选进程上报的版本后确认。切换期间连接会短暂中断，Agent 自动重连。刷新页面可看到结果，也可用有权限的只读账号访问 `GET /api/version` 读取实际运行版本、平台和协议。
4. 候选版本无法启动、上报版本不符、试运行超时（默认 90 秒）或试运行期间断电，执行器使用上次确认的版本恢复。已切换的进程意外退出时，执行器启动前一个已确认版本，成功后将故障版本记为失败。重启时，执行器最多尝试三次启动已确认版本，然后尝试其前一个版本或最初安装的程序。若两者都无法启动，执行器报告错误，由 systemd 按单元策略重启。要主动回退，在同一面板选择已注册的旧签名包，点「回退到所选版本」。数据库、凭据和配置一直使用原目录。发版应确保数据库变更兼容需要回退到的版本。基础执行器的 `--version` 显示其自身的版本。
5. Center 验收后，在「工具与配置」选择 `pto-agent` 更新单台，或在「分批发布」按组选试点和后续主机，核对新版重连后再推广。[Agent 分批升级](#管理-agent-自身的版本)

从早于 v0.1.0 的 Center 接入时，需在中心机上完成一次受信首装包的二进制替换并重启原单元。原有 `pto-center serve` 入口会启动独立执行器。已有中心保留原状态目录和信任配置。

### 在网页升级节点执行器

接入网页升级后，打开「主机清单 → 主机详情 → 节点组件」。这里分别显示 Agent 和执行器的实际运行版本。管理员先在「工具与配置 → 中心版本」点「同步官方版本」，再在节点组件里选择本机架构的执行器发布包。选择更高版本时点「升级执行器」，选择较低版本时点「回退执行器」，预览并确认目标主机。页面及「发布记录」展示该机的结果。多台节点可以在「工具与配置」选择 `pto-executor`，或在 Control Center 按现有的试点分组流程分批发布。

**首次引导。** 新机使用含 `pto-executor-update.socket` 的发行版生成站点安装包，正常接入即可。已有节点先升级 Center 和 Agent，再用含此单元的站点安装包在该机执行一次 `sudo python3 pto-agent-install.pyz --node <已登记的节点名称> --add-executor`。v0.3.2 及更早版本的安装包只具备本地升级能力。旧节点会显示「已接入，版本未上报」或引导提示。首批迁移可通过现有 SSH 运维通道统一执行。[生成站点安装包](#为一个-center-生成安装包)

**验收与恢复。** Agent 将任务交给独立的 root 升级单元。升级单元通过 NetBird 向 Center 核对该节点的管理员任务，用节点信任的平台公钥验证程序和配套 systemd 文件，核对本机安装记录后等待现有系统操作结束。候选执行器通过本机套接字报告目标版本后，Center 才记录成功。启动失败或版本不匹配时会恢复原程序和单元。切换期间断电，升级单元会在开机后读取恢复记录。节点重连时，同一任务可以取回原回执。日志可用 `journalctl -u pto-executor-update.service` 查看，逐任务回执保存在 `/var/lib/pto-executor/update/<任务ID>.json`。

网页升级的目标是处理工具动作的 `pto-executor` 进程和随包的 systemd 文件。负责切换和恢复的 `pto-executor-updater` 由站点安装包单独维护。管理员自行修改过的发行文件会使升级在切换前停止，页面会指出文件名。主机专用的服务映射由主机管理员维护。

### 发布新的平台版本

将已通过 CI 的提交打上新标签（如 `v0.1.0`）并推送。仓库的 `Build platform release` 工作流分别在原生 amd64、arm64 Linux 上构建可执行文件，核对三个程序的 `--version` 并用实际 Center 初始化 SQLite。构建机只需源码读取权限。本地原生构建的入口为 `bash scripts/build-release.sh <版本> <输出目录>`。

在持有发布密钥的机器上检出标签对应的同一提交，用 GitHub CLI 下载该标签的成功构建。将命令中的工作流运行 ID 和发布者目录换为实际值。发布者目录内需有相配的 `signing.key` 与 `release.pub`。

```sh
version=v0.1.0
gh run download <运行ID> -D "dist/builds-$version"
make build
python3 scripts/package-release.py --version "$version" --artifacts "dist/builds-$version" \
  --publisher <发布者目录> --out "dist/$version"
```

打包脚本核对源码提交、版本、架构和文件摘要，签出 Center、Agent 和执行器的三个原生升级包，在临时 Center 注册验签，并为首装归档生成可由 OpenSSL 校验的脱机签名。将输出目录中的所有文件附到相同标签的 GitHub Release，使用草稿核对附件后发布。后续同步只读取正式 Release。

### 管理 Agent 自身的版本

先更新中心，再在每台机器部署一次支持托管升级的 `pto-agent` 基础版。沿用原节点名、凭据和状态目录。systemd 的 `ExecStart` 指向 `app/pto-agent`，它以服务账号启动工作进程。后续下载、试运行和回退使用可写且可执行的 `state/`。支持托管升级的基础版完成认证并上报实际运行版本及 Linux 架构后，管理员即可从中心发起后续升级。旧节点尚未报告版本时，主机清单显示「未上报」。

发布时给二进制嵌入与发行包一致的版本号。下面在仓库根目录构建两种架构，并用已有的发布者私钥打成一个包。将 `--signing-key` 换成发布者私钥的实际路径。

```sh
version=v1.2.0
mkdir -p dist
for arch in amd64 arm64; do
  CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath \
    -ldflags "-s -w -X github.com/pypto-tools/pto-center/internal/agent.BuildVersion=$version" \
    -o "dist/pto-agent-$arch" ./cmd/pto-agent
done
bin/pto-center pack-agent --version "$version" \
  --binary dist/pto-agent-amd64 --binary dist/pto-agent-arm64 \
  --signing-key ./publisher/signing.key --out "dist/pto-agent-$version.json"
```

在网页「注册发布包」上传签名 JSON。通过「工具与配置 → pto-agent → 更新版本」选择一台或多台机器，或在「分批发布」按组预览、确认。中心在发布和派发时都核对平台和本机升级能力。新版进程用原凭据重连并领取同一任务、报告目标版本后，中心才记为成功。启动失败、版本不符、试运行期间断电，或在 `--upgrade-timeout`（默认 90 秒）内未能确认时，启动器会恢复上次确认的版本。恢复连接后，原任务会记录失败原因。需要主动回退时，选择已注册的旧版本并执行「回退版本」。

在「主机清单」点击 `pto-agent` 列的版本号，可看最近 100 条版本或架构变化及观察时间。相同版本和平台的重连只刷新盘点时间。离线主机保留最后上报值。运行 `pto-agent --version` 会打印所调用文件的构建版本，`app/pto-agent` 是基础启动器，中心显示当前工作进程上报的版本。

### 适配器接口

工具维护者按清单声明的动作实现一个可执行入口，通过 stdin 接收任务，通过 stdout 回报结果。[请求字段、盘点返回值和配置生效约定](tool-integration.md#适配器接口)

单个任务按最终 JSON 编码限 1 MiB，回执限 512 KiB，两者均包含消息末尾换行。过大的任务会在发布时提示错误。过大的回执保留任务 ID 和执行状态，并在摘要中说明省略的详情。盘点数据也被省略时，可以重新盘点。配置基线按工具和 Schema 版本分别保存，节点报告工具已移除时会清除相应基线。

## NetBird 部署

中心宿主机也要加入 NetBird。在该机的 NetBird 接口上选两个端口，管理端口开放给管理员设备，节点端口开放给受管服务器。生产模式会核对 IP 归属，并将监听 socket 绑定到指定接口。`--local` 只用于环回演示。验收时从获准设备、其他 peer 和网外分别检查两个端口。[访问策略与网络验收](design.md#部署和访问)

### 启动中心

从仓库根目录运行 `make build` 可生成本机架构的 `bin/pto-center`、`bin/pto-agent` 和 `bin/pto-executor`。首次部署时，发布者在自己的私有目录用 `bin/pto-center keygen --dir <密钥目录>` 生成密钥对，将 `release.pub` 分给中心和各 Agent，自己保管 `signing.key`。

准备 `pto-center` 服务账号和 `/home/pypto-tools/pto-center/{app,config,state}`，让该账号拥有模式为 `0700` 的 `state/`。将中心二进制放在 `app/pto-center`，发布公钥放在 `config/release.pub`，TLS 证书与私钥放在 `config/` 并允许服务账号读取。下面的 `config/center.env` 使用示例 IP 和端口，请替换为中心机实际 NetBird 接口和地址。证书须覆盖浏览器和 Agent 连接时使用的名称或 IP。

```ini
ADMIN_LISTEN=100.64.0.10:8080
NODE_LISTEN=100.64.0.10:8081
NETBIRD_INTERFACE=wt0
TLS_CERT=/home/pypto-tools/pto-center/config/center.crt
TLS_KEY=/home/pypto-tools/pto-center/config/center.key
```

在新中心上以服务账号初始化一次，再安装仓库提供的 systemd 单元。已有中心升级时沿用原状态目录。单元用 `CAP_NET_RAW` 将监听限定到接口。[中心 systemd 单元](../deploy/pto-center.service)

```sh
sudo -u pto-center /home/pypto-tools/pto-center/app/pto-center init \
  --state /home/pypto-tools/pto-center/state \
  --trust /home/pypto-tools/pto-center/config/release.pub
sudo install -m 0644 deploy/pto-center.service /etc/systemd/system/pto-center.service
sudo systemctl daemon-reload
sudo systemctl enable --now pto-center.service
```

从获准的 NetBird 设备打开管理地址（示例为 `https://100.64.0.10:8080/login`）。在「登录控制台」输入 `admin` 或 `viewer`。两个账号的密码分别保存在中心状态目录的 `admin.token` 和 `viewer.token`。只读账号可查看状态和运行工具声明的只读查询。

登录页和控制台的操作提示会自动收起。成功和一般提示显示 5 秒，错误提示显示 12 秒，也可以点「×」提前关闭。切换页面或关闭弹窗时，当前页面或弹窗的提示随之清除。

登录会话在当前标签页有效，最长 8 小时。刷新页面或升级 Center 后可继续操作。点击右上角「退出登录」会立即撤销该会话。网页只在登录时提交账号密码。运维脚本仍可通过 HTTPS Basic 认证访问管理 API。

### 首次接入一台 Agent

目标机需要加入 NetBird，能访问 Center 的 HTTPS **节点端口**，并使用 Linux amd64 或 arm64、systemd 和 Python 3。管理员为同一套 Center 准备一份 `pto-agent-install.pyz`，可以复制给多台服务器。

1. 在中心网页打开「主机清单 → 注册节点」，为这台机器填写唯一的小写节点名（例如 `ci-test-01`），按需选择 `CI`、`User` 等组，保存本机的一次性注册码。也可在中心机用 `pto-center invite --state <中心状态目录> --node ci-test-01 --group CI --group User` 生成。
2. 从管理机复制安装包，例如 `scp pto-agent-install.pyz ci-test-01:~/`。在目标机运行下面的命令，按提示粘贴该节点的注册码。脚本自动选择架构、验证中心 TLS、建立专用服务账号、注册并启动 systemd 服务。目标机只需访问 Center。

```sh
sudo python3 ~/pto-agent-install.pyz --node ci-test-01
```

3. 在「主机清单」确认该节点**在线**，检查上报的 Agent 运行版本。此后可以为它运行安装工作流。若安装后未上线，可在目标机运行 `journalctl -u pto-agent.service -n 50`。

自动化部署可用 `--invite-file /run/secrets/pto-agent-invite` 读取仅限部署账号访问的注册码文件。安装包在首次注册前持久化节点凭据，遇到断线可用同一节点名和原注册码重试。用这份安装包成功接入后，原样重跑会使用既有凭据。需要单独检查架构、安装包和节点端口时，可用普通账号运行 `python3 pto-agent-install.pyz --check`。

#### 为一个 Center 生成安装包

在可信管理机的项目目录运行以下命令。示例使用已下载的官方 Release 目录 `dist/v0.3.2`，备好两个 Linux 首装归档、`release.pub`、`release.pem`、`SHA256SUMS` 和 `SHA256SUMS.sig`。传入 Agent 实际使用的节点地址和签发中心 TLS 证书的公开 CA。生成器使用 OpenSSL 3 验证发布者签名和归档摘要，收录两个架构的 Agent、配套单元、发布公钥及该中心的连接信息。所选发行版有 `bin/pto-executor` 时还会收录节点执行器。通过受信任的连接分发生成的安装包。[平台发行版](https://github.com/pypto-tools/pto-center/releases)

```sh
python3 scripts/package-agent-installer.py --release-dir dist/v0.3.2 \
  --center https://100.64.0.10:8081 --ca /path/to/center-ca.pem \
  --out dist/pto-agent-install.pyz
```

如站点使用自己的平台发布密钥，给生成器传入 `--publisher-sha256 <指纹>`。使用建站时留存的可信 `release.pem` 运行 `sha256sum release.pem` 可取得该指纹。生成器会用对应的公钥验证发行签名，并核对每份归档的摘要。

#### 启用节点 root 执行器

`pto-executor.service` 以 root（UID 0）运行，系统操作共用这一个执行器。它通过 `/run/pto-executor.sock` 接受本机 Agent 的请求，并向 Center 复核任务。网页上的分组授权适用于后续的每次部署。Agent、只读探测和工具适配器使用普通服务账号。[执行器服务单元](../deploy/pto-executor.service) · [套接字单元](../deploy/pto-executor.socket)

1. **准备平台。** 先将 Center 和目标 Agent 工作进程更新至 v0.3.0 或后续支持执行器的版本。v0.2.3 的首装归档只包含 Center 和 Agent，已接入的 v0.2.3 节点需要用更新后的安装包加装执行器。对于已经通过系统包安装的原生服务，可给生成器加上 `--native-units /path/to/units.json`，文件内容例如 `{"caddy":"caddy.service"}`。使用受管服务模板的工具可以直接采用默认映射。
2. **准备节点。** 执行器将受管服务安装到 `/opt/pto-managed`，要求 `/opt` 归 root 所有，组和其他用户均无写权限。可用 `stat -c '%A %U:%G %n' /opt` 核对。新机照常运行前文的 `--node` 命令，新安装包会在启动 Agent 前启用执行器套接字。已接入的标准节点使用下面的加装命令，沿用原节点凭据、Agent 基础程序及工作进程。后续可用同一命令从新版安装包替换旧执行器，保留本机维护的服务映射。执行器升级等待正在处理的操作结束。

```sh
sudo python3 ~/pto-agent-install.pyz --node ci-test-01 --add-executor
systemctl is-active pto-executor.socket
```

3. **在网页授权。** 打开「工具与配置」，选择已注册的工具版本，点「管理授权」，在 `CI`、`User` 或「未分组」行勾选需要的动作并保存。工作流中使用的安装和配置动作分别授权。取消勾选可以撤销授权，尚在排队的任务会被拦下。授权在相同工具、发布者、仓库、操作及输入契约的各版本间沿用。
4. **核对结果。** 「主机清单」的 Agent 版本下方显示该节点是否已上报 root 执行器。执行器加装或停用后，在线 Agent 会在下一次主机采样时更新状态，正常间隔为 30 秒。若仍提示「尚未上报 root 执行器」，核实工作进程版本及套接字状态。「发布记录」可查看逐机结果和安装阶段。执行器由套接字按需启动，可用 `journalctl -u pto-executor.service -n 50` 排查。机器断电又缺少终态回执时，核对本机服务与 `/var/lib/pto-executor/<任务ID>.json` 后再决定是否发起新任务。

已部署的原生服务映射位于 `/home/pypto-tools/pto-agent/config/executor-units.json`。主机管理员修改后，执行 `sudo systemctl try-restart pto-executor.service` 使运行中的执行器重新加载。需要安装特定系统软件包或操作原有目录的工具，可预置该动作对应的维护单元。[系统操作和维护单元约定](tool-integration.md#接入需要-root-的动作)

使用随包分发的维护程序时，已有 v0.4.0 环境先升级 Center、Agent 和执行器到 v0.5.0 或兼容后续版本，再登记工具包。在「管理授权」下载并核对程序，在同一行勾选维护程序和需要的签名维护动作。程序内容改变后需批准新指纹。授权覆盖组内新接入的主机。每台主机自动使用自己的更新代理，安装任务会显示环境检查、安装和验收结果。

后续软件版本继续使用相同的维护程序时，原批准自动生效。维护代码变化时，页面会给出新程序的 SHA-256，管理员只需为这份代码批准一次。在旧版本的页面可以撤销其批准，已经排队且尚未开始的任务也会重新核对。[签名维护程序约定](tool-integration.md#随发布包分发维护程序)

#### 手动安装

在目标机准备 `pto-agent` 普通服务账号和 `/home/pypto-tools/pto-agent/{app,config,state}`。把匹配该机 Linux 架构的基础程序放入 `app/pto-agent`。将注册码写入 `config/invite`，发布公钥放入 `config/release.pub`，签发中心 TLS 证书的 CA 放入 `config/center-ca.pem`。服务账号需要能读取这三个文件，并拥有可写、允许执行、模式为 `0700` 的 `state/`。

在 `config/agent.env` 填入与注册码一致的节点名和中心的 **HTTPS 节点地址**。下面的配置对应上文示例。

```ini
NODE_NAME=ci-test-01
CENTER_URL=https://100.64.0.10:8081
```

在目标机安装并启动 Agent 单元。首次启动会将节点凭据持久化，之后用原状态目录重连。[Agent systemd 单元](../deploy/pto-agent.service)

```sh
sudo install -m 0644 deploy/pto-agent.service /etc/systemd/system/pto-agent.service
sudo systemctl daemon-reload
sudo systemctl enable --now pto-agent.service
```

在「主机清单」确认该机在线并检查上报的 Agent 版本，点击版本号可看变更历史。如果仍显示「未接入」，在目标机用 `journalctl -u pto-agent.service -n 50` 核对节点端口、证书、节点名和注册码。注册后重启可省略 `--invite-file`。回收节点身份可用 `pto-center revoke --state <中心状态目录> --node <节点名>`。

同一台主机可以同时属于 `CI` 和 `User`。管理员在「主机清单 → 编辑分组」中调整成员关系。「工具与配置」的「全选筛选结果」按节点名去重。在 Control Center 创建先 `CI` 后 `User` 的分批发布轮次时，共用机器只进入第一批。

示例单元允许 Agent 写自己的状态目录。需要修改系统安装或原生配置的业务工具可以使用节点 root 执行器。[系统操作协议](tool-integration.md#接入需要-root-的动作)

### 从主机清单删除节点

管理员可在「主机清单」的对应行或「主机详情」点击「删除节点」。核对确认框中的节点名后点「确认删除」。未接入、在线和离线节点都可以删除，在线 Agent 的管理连接会断开。删除只处理 PTO Center 的登记，机器上的软件继续运行，NetBird 成员关系由 NetBird 管理。

节点随即从主机清单和 Control Center 拓扑移除。原注册码和 Agent 凭据失效，同名机器可以重新注册并领取新的注册码。重新登记时可以重新选择分组，代理设置和工具盘点从本次登记开始。旧发布记录仍可查询，历史任务中的主机标注为「已删除」。

新机器使用新的注册码完成[首次接入](#首次接入一台-agent)。原机重新接入同一 Center、同名节点时，可以直接通过已安装的标准 `pto-agent.service` 换发身份。该流程也适用于执行器已在网页独立升级的机器，Agent 和执行器都保留各自当前的版本。

在 Center 重新登记同名节点，把新注册码保存为该机上的 `/root/pto-node.invite`（权限 `0600`）。以下命令在同一个 root Bash 会话中执行，先归档旧身份，再启动 Agent 登记。

```bash
set -eu
umask 077
base=/home/pypto-tools/pto-agent
backup=$(mktemp -d /root/pto-node-identity.XXXXXX)
systemctl stop pto-agent.service
mv -- "$base/state/credential" "$backup/"
if [ -e "$base/config/enrolled.sha256" ]; then
    mv -- "$base/config/enrolled.sha256" "$backup/"
fi
install -o root -g pto-agent -m 0640 /root/pto-node.invite "$base/config/invite"
systemctl start pto-agent.service
```

等 Center 的「主机清单」显示本次新登记的节点**在线**后，再执行下面的命令。它把新凭据的 SHA-256 写入标准安装包使用的登记收据，并移除已消费的注册码。重启后再次在 Center 确认节点在线。若首次连接失败，保留新生成的凭据，核对注册码和 Center 连接后再启动服务。

```bash
fingerprint=$(runuser -u pto-agent -- sha256sum -- "$base/state/credential")
fingerprint=${fingerprint%% *}
[[ $fingerprint =~ ^[0-9a-f]{64}$ ]]
printf %s "$fingerprint" > "$base/config/enrolled.sha256"
rm -- "$base/config/invite" /root/pto-node.invite
systemctl restart pto-agent.service
```

排队任务显示「已取消」。已派发且尚无最终回执的任务显示「待核对」，需要在原机确认执行结果。包含原节点的未确认预览会失效。要在同名新节点运行原工作流或分批发布，请重新选择该机，发起新一轮操作。

## 首批工具

下表列出本仓库可打包的适配器。已部署中心的实际列表取决于管理员注册了哪些版本。

| 工具 | 可加入安装工作流 | 此版本可执行的操作 |
|---|---|---|
| `demo-info`（示例） | 可以 | 安装包内 CLI，并从实际入口读取版本。[清单](../examples/demo-info/pto-tool.json) |
| `demo-service`（示例） | 可以，可预填配置 | 在 Agent 状态目录中演练安装、更新、激活、回退、按字段配置和自定义动作。[清单](../examples/demo/pto-tool.json) |
| `demo-managed`（示例） | 可以，可预填配置 | 通过节点 root 执行器部署真实 systemd 服务、更新或回退、修改工作进程数、执行自定义重启，并从运行实例读回版本和配置。[清单](../examples/managed-service/pto-tool.json) |
| `pto-system-doctor` | 尚缺 `install` | 识别标准安装，读取和修改 `resource-guard.conf` 中的健康轮询间隔及告警冷却时间。写入保留其他字段、注释及权限，结果为待激活。[清单](../integrations/pto-system-doctor/pto-tool.json) |
| `npu-taskqueue` | 尚缺 `install` | 识别标准安装和发布标记，通过原生 `task-submit` 查询队列摘要、NPU 使用统计。接管更新还需对接原工具的更新预约、空闲队列和受限路径。[清单](../integrations/npu-taskqueue/pto-tool.json) |

## 试点验证

| 范围 | 已观察到的结果 |
|---|---|
| NetBird 双机安装工作流 | 目标 Agent 离线时任务进入队列。重连后依次安装 `demo-info v1` 和 `demo-service v1`，本机 CLI 和服务均报告 `v1`。原样重跑时两步均跳过。 |
| Agent 自升级 | `linux/amd64` 和 `linux/arm64` 的试点 Agent 均从 `pilot-v1` 切到 `pilot-v2`，重新连接后中心记录了新旧版本。[自升级与失败恢复测试](../tests/agent_update_test.go) |
| 工作流步骤配置 | 自动化测试覆盖安装后读回配置、生效后进入下一步、重跑跳过已满足字段，以及单机失败时其他机器继续执行。[工作流测试](../tests/workflow_test.go) |

上述安装使用示例工具。业务适配器已有临时目录测试，真实服务的安装、升级、激活与回退仍待逐个工具验证。首个业务试点可从 `pto-system-doctor` 开始，在试点机对照网页回执与本机进程版本、实际加载的配置，再验证升级和回退。`npu-taskqueue` 还需验证有作业时等待空闲及既有更新定时器的交接。[业务适配器测试](../tests/test_pilot_adapters.py) · [试点跟踪 issue](https://github.com/pypto-tools/pto-center/issues/1)

在 Linux 上运行 `make test` 可复核 Go、Python 适配器测试和前端脚本语法（需 Node.js）。要实际运行 Chromium 网页测试，用本机已安装的 Chromium 可执行文件设置 `PTO_CHROME`，例如 `PTO_CHROME=/usr/bin/chromium go test -count=1 -run '^TestBrowserBatchConfiguration$' ./tests`。
