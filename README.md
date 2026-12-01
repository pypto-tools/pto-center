# pto-center

`pto-center` 通过 NetBird 集中管理 Linux 服务器上的工具。管理员在网页上选择机器、工具版本和配置。Center 下发任务，各机的 `pto-agent` 按需取回签名包、调用工具自己的适配器，并回报实际运行版本和配置生效情况。

首页 Control Center 以整页拓扑展示中心与各 Agent 的管理连接。展开机器的「详情」，可查看这台机器已接入的服务、版本和登录人数。点击「系统服务」可搜索该机的 systemd 服务。每台机器可以单独切回简约模式。切换到「工具版本」可对照安装和运行版本，「分批发布」可查看各批次的更新回执。下图使用演示数据。

![Control Center 中，在线 Agent 通过绿色虚线连接中心，离线为黄色虚线，未接入为带叉红色虚线](docs/images/control-center.png)

## 本地体验

在 Linux 上准备 Go 1.21 或更新版本、C 编译器、Python 3 和 Make，以普通用户运行本地双节点演示。

```sh
make demo
```

打开终端打印的管理地址，在登录页输入 `admin` 和提示文件中的密码。演示提供两台 Agent 和两个可安装工具。在「安装工作流」可以创建「向服务器配置」模板，先装 `demo-info`，再装 `demo-service` 并下发最大并发数。[演练步骤](docs/running.md#新主机与安装工作流)

## 使用与接入

| 我想做什么 | 从哪里开始 |
|---|---|
| 部署中心，让一台新机加入 | [Center 的 NetBird 部署](docs/running.md#netbird-部署) · [用单文件安装包接入 Agent](docs/running.md#首次接入一台-agent) |
| 下载 Center 和 Agent，后续在网页升级 | [平台发行版](https://github.com/pypto-tools/pto-center/releases) · [首装验签和网页升级](docs/running.md#平台首装和网页升级) |
| 给一台或多台机器按顺序安装软件、应用配置 | [创建、编辑和重跑工作流](docs/running.md#新主机与安装工作流) |
| 从网页安装、配置或重启需要 root 的服务 | [在节点启用 root 执行器](docs/running.md#启用节点-root-执行器) · [为工具声明系统操作](docs/tool-integration.md#接入需要-root-的动作) |
| 让自己的工具进入可安装列表，增加配置字段或操作按钮 | [工具仓库接入指南](docs/tool-integration.md) |
| 让网页显示安装卡在哪一步、失败原因是什么 | [上报环境检查、安装和验收状态](docs/tool-integration.md#上报安装阶段) |
| 为自己的服务发布新版本，决定哪些变更需要重新发包 | [受管服务发包准则](docs/tool-integration.md#受管服务发包准则) |
| 为工具生成发布密钥，由 GitHub Actions 独立发包 | [接入工具仓库](docs/tool-integration.md#从-github-actions-独立发版) · [发布工作流模板](internal/center/tool-release.yml) |
| 登记签名包并同步 GitHub 上的新版本 | [生成和注册工具包](docs/running.md#生成和注册工具包) |
| 从网页升级节点 root 执行器，核实版本或回退 | [执行器网页升级与旧节点迁移](docs/running.md#在网页升级节点执行器) |
| 查看 Agent 版本记录、分批自升级或回退 | [管理 Agent 自身的版本](docs/running.md#管理-agent-自身的版本) |

NetBird 试点已验证示例工具的顺序安装、离线排队、重复运行，以及两种 Linux 架构的 Agent 自升级。`pto-system-doctor` 可以管理两项配置，`npu-taskqueue` 可以查询队列和用量。两者都还需要实现 `install` 才能加入新机安装工作流。[首批工具](docs/running.md#首批工具) · [试点验证](docs/running.md#试点验证)

配置下发、任务恢复和分批发布均有逐机验收条件。[设计方案](docs/design.md) · [试点跟踪 issue](https://github.com/pypto-tools/pto-center/issues/1)
