<div align="center">

<img src="project/web/public/logo.svg" alt="hapiy" width="96" />

# hapiy

**连接模型、应用与 Agent 的 AI 网关**

<p align="center">
  <a href="#-项目说明">项目说明</a> •
  <a href="#install">安装</a> •
  <a href="#quick-start">快速开始</a> •
  <a href="#operations">运行与维护</a>
</p>

<p align="center">
  <a href="https://github.com/woohahahaaa/hapiy/releases/latest">
    <img src="https://img.shields.io/github/v/release/woohahahaaa/hapiy?color=brightgreen&include_prereleases" alt="release">
  </a>
</p>

</div>

---

## 📝 项目说明

假设你电脑上同时装着 opencode、Codex、WorkBuddy 等好几个 Agent 软件，模型是在第三方中转站买的。用着用着，中转站不稳定了；或者像 opencode go 这样有额度限制的平台，一个账号的额度用完，只能再开一个账号、换一把新 Key。每发生一次，你都要挨个进到每个 Agent 软件里，把模型配置重新改一遍，非常折腾。

hapiy 最初就是为解决这件事做的：把不同供应商的 Base URL 和 Key 集中到 hapiy 一处，再由 hapiy 对外提供一组统一的 Base URL 和令牌给各个 Agent 软件。上游的 Key 只填进 hapiy，Agent 软件用的始终是 hapiy 签发的令牌。配置一次之后，换渠道、换账号、换 Key，都只在 hapiy 里处理。

所以 hapiy 就是一个 AI 模型的管理和转发平台，运行在你自己的电脑或服务器上。转发逻辑由一个个节点组成：在「转发规则」页面的节点面板里，把节点组合成一条条转发链路，决定每个请求由哪家供应商处理。页面下面还有一个类似电脑任务管理器的活跃请求面板，监视 Agent 软件发起的每一个请求：会话卡住时，能看出是软件本身的卡顿，还是网络中间某个环节的卡顿，也能看到上游服务的响应速度。

主要的功能和流程配置都在这块面板里完成，用到的节点有下面这些：

| 节点 | 功能 | 典型场景 |
| --- | --- | --- |
| 请求入口 | 一条转发链路的起点，请求从这里进入 | 每个来源、每个用途各建一条链路 |
| 应急请求入口 | 普通入口都找不到可用供应商时的兜底入口，普通链路恢复后自动切回 | 中转站集体瘫痪，临时切到官方供应商顶上 |
| 供应商 | 把某个上游供应商挂进链路，请求由它转发出去（供应商在「模型接入」里创建） | 多家中转站同时接入、随时切换 |
| 条件开关 | 按条件把请求分成两路（是 / 否） | 按模型名或请求来源走不同供应商 |
| 请求改写 | 请求发给上游之前修改它：改字段值、删字段、增删前后缀、转大小写、字符串 / 正则替换、移动或复制字段 | 客户端把参数传错、等不到发版，先自己修正 |
| 响应改写 | 上游返回后、发给客户端之前修改响应，可重命名字段、加前后缀、删字段 | 统一不同上游的返回格式、清理多余字段 |
| 并发控制 | 限制经过该节点的请求量（每 X 分钟内最多 N 条），超出排队等待 | 防止把上游打满或触发限流 |
| 故障转移 | 上游卡住、太慢、报错变多时切到下一个可用通道，达到阈值自动禁用故障通道，恢复后自动启用 | 中转站波动，自动换下一家 |
| 请求抓取 | 抓取请求 / 响应原文，默认关闭，可设开启时长 | 排查上游报错，到底是客户端还是上游传错了参数 |

除了节点，还有一些功能在对应页面里设置或查看即可：

| 功能 | 说明 | 典型场景 |
| --- | --- | --- |
| 模型接入（供应商与令牌） | 在「供应商」录入各家的 Base URL、Key、模型与价格；在「令牌」签发 `hk-` 令牌，可限制额度、启用或禁用 | 给不同软件、不同人发不同的令牌 |
| 渠道亲和性 | 让同一个会话优先复用上一次用过的供应商 + Base URL + Key | 依赖上游缓存或会话状态的服务，避免上下文被拆散 |
| 使用记录与花费统计 | 统一统计 Token、缓存用量和花费，按币种汇率换算 | 各家中转站计价方式不同，钱花在哪一眼看清 |
| 接管 Agent | 把 Agent 软件的配置文件托管给 hapiy，同步供应商与接入信息 | 多台电脑、多个 Agent 软件，改一处多处生效 |
| 系统设置 | 对外 Base URL、反代域名、高级查询、数据备份、主题等 | 反向代理、备份与迁移 |

hapiy 给 Agent 软件一个统一入口，并把供应商轮换、故障切换、排查、修正、托管和用量统计，都收在一个地方。

> 与目前市面上最火的两个同类工具对比：**NewAPI** 面向搭建中转站的多人分发场景，侧重渠道聚合与接口格式转换；**cc-switch** 只负责客户端切换，通过修改 Claude Code、Codex 的配置文件更换供应商，请求不经过它。**hapiy** 沿用同样的聚合思路，面向单人多机使用，并覆盖请求全过程（请求改写、并发控制、故障转移、请求抓取、花费统计、Agent 配置文件接管）；请求实际经由 hapiy，各渠道的快慢、报错与花销均有记录。

---

<a id="install"></a>

## 安装

### macOS / Linux

打开终端（macOS 可按 `Command + 空格` 搜索「终端」或 Terminal），执行：

```sh
curl -fsSL https://raw.githubusercontent.com/woohahahaaa/hapiy/main/install.sh | sh
```

### Windows

打开 PowerShell（Windows 11 也可使用「终端」；在开始菜单搜索 `PowerShell` 即可）。无需管理员权限，执行：

```powershell
irm https://raw.githubusercontent.com/woohahahaaa/hapiy/main/install.ps1 | iex
```

安装脚本会下载最新发行版、校验 SHA256、安装到固定目录并加入 PATH，同时注册登录自启（macOS/Linux 使用 launchd / systemd --user，Windows 使用任务计划程序）。**重复执行即为升级**。手动安装可从 [Releases](https://github.com/woohahahaaa/hapiy/releases) 下载对应平台压缩包，解压后保持 `hapiy`（Windows 为 `hapiy.exe`）与 `webdist/` 同目录即可。设置 `HAPIY_NO_SERVICE=1`（Windows 为 `$env:HAPIY_NO_SERVICE=1`）可跳过自启注册。

安装完成后在浏览器打开 <http://127.0.0.1:18009>。默认端口为 18009，实际端口记录在 `~/.hapiy/port`（Windows 为 `%LOCALAPPDATA%\hapiy\port`）。首次启动会自动创建管理员账号，用户名 `admin`，密码随机生成且只在 `~/.hapiy/log/hapiy.log` 打印一次（`Default admin created: username="admin" password="..."`）；登录后请在「个人资料」中修改密码。

---

<a id="quick-start"></a>

## 快速开始

首次打开会进入一个两步配置向导（可跳过）：接入一个供应商并选择模型，完成后即可转发请求。完整流程如下：

1. 添加供应商：在「模型接入 → 供应商」填写名称、Base URLs（如 `https://api.openai.com/v1`）、API Keys 与模型列表；保存后自动接入转发规则，为它新建一条独立的工作流。
2. 创建令牌：在「模型接入 → 令牌」新建令牌，复制 `hk-` 开头的 Key。
3. 检查转发规则：新供应商已自带工作流（请求入口 → 供应商 → 各规则插槽），需要额外规则时在「转发规则」里继续加节点。
4. 发起第一次请求。将 `hk-你的令牌` 替换为令牌 Key，`你的模型名` 替换为已启用模型：

```bash
curl http://<hapiy 地址>/proxy/chat/completions \
  -H "Authorization: Bearer hk-你的令牌" \
  -H "Content-Type: application/json" \
  -d '{"model":"你的模型名","messages":[{"role":"user","content":"你好"}]}'
```

客户端只需配置两处：Base URL 设为 `http(s)://<hapiy 地址>/proxy`，API Key 使用令牌页生成的 `hk-` Key。完整说明见站内帮助（`/help`）。

---

<a id="operations"></a>

## 运行与维护

安装完成后，后端会常驻后台：登录自动启动，异常退出后自动重启。

- **数据与日志**：密钥、日志与花费记录全部保存在本机，数据存放在本地 SQLite 文件中，单进程运行，无需注册任何账号；日志统一写入 `~/.hapiy/log/hapiy.log`。
- **局域网访问**：默认监听 `0.0.0.0`，同一局域网内的设备可通过 `http://<本机IP>:18009` 访问；仅限本机时，将 `HAPIY_HOST` 设为 `127.0.0.1`。如需通过公网或隧道访问，请自行配置 HTTPS 与访问控制，并在「系统设置 → Base URL」中填写正确的对外地址。
- **升级**：检测到新版本时，侧边栏「系统设置」会出现更新提示，点击「升级」即可（自动下载并重启，页面自动刷新）；也可在终端运行 `hapiy upgrade`。
- **开发**：在源码仓库运行 `./alive/alive.sh` 重建并启动（默认 prod 栈，18009；`./alive/alive.sh dev` 为 Vite 热更新），细节见 `AGENT_README.md`。

常用命令：

| 命令 | 用途 |
| --- | --- |
| `hapiy serve` | 前台运行 |
| `hapiy up` | 确保后端在运行（幂等） |
| `hapiy down` | 先停守护进程，再停后端 |
| `hapiy service status \| start \| stop \| uninstall` | 查看、启动、暂停、卸载自启服务；`stop` 仅为暂停，下次登录仍会自动恢复 |
| `hapiy upgrade` | 升级到最新版本 |

---

## 📜 许可证

仓库原有许可。
