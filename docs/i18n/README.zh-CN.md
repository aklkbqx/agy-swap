<picture>
  <source media="(prefers-color-scheme: dark)" srcset="../assets/banner-dark.svg" />
  <source media="(prefers-color-scheme: light)" srcset="../assets/banner-light.svg" />
  <img alt="agy/swap v3.3.1: Google Antigravity 本地终端账号切换与配额控制台" src="../assets/banner-dark.svg" width="100%" />
</picture>

# agy-swap (简体中文)

在终端直接切换 Google Antigravity 账号，无需打开浏览器退出再登录。

实时查看 Gemini 与 Claude/GPT 的 5 小时和每周配额，按 `Enter` 同步切换 `agy` CLI 与 Antigravity IDE（支持 macOS 和 Linux；Windows 仅切换 CLI），或启用受监管的 `auto-swap` 在配额耗尽前自动整理上下文并衔接下一个账号。

[![Release](https://img.shields.io/github/v/release/aklkbqx/agy-swap?color=2457C5&label=Release&labelColor=0D1017&style=flat-square)](https://github.com/aklkbqx/agy-swap/releases)
[![License: MIT](https://img.shields.io/badge/License-MIT-1C2230?labelColor=0D1017&style=flat-square)](../../LICENSE)
[![Platforms](https://img.shields.io/badge/Platforms-macOS%20%C2%B7%20Linux%20%C2%B7%20Windows-1C2230?labelColor=0D1017&style=flat-square)](#安装方式)
[![Website](https://img.shields.io/badge/Website-agy--swap.aklkbqx.com-2457C5?labelColor=0D1017&style=flat-square)](https://agy-swap.aklkbqx.com/zh/)

[English](../../README.md) · [ไทย](README.th.md) · [日本語](README.ja.md) · **简体中文** · [한국어](README.ko.md) · [中文主页](https://agy-swap.aklkbqx.com/zh/) · [专题指南 (英文)](https://agy-swap.aklkbqx.com/guides/) · [Reference](../reference.md)

> [!WARNING]
> **封号风险:** 轮换或自动切换多个 Google 账号可能违反 Google 多账号规则，触发 `VERIFY` 验证或导致封号。请自行承担使用风险。

![在 agy-swap 中切换账号](../assets/switch.gif)

## 功能速览

| 常见场景 | agy-swap 的处理方式 |
| :--- | :--- |
| 同步切换 CLI 与 IDE | 在 macOS 和 Linux 上原地更新 `agy` CLI、Antigravity IDE 及 Jetski（Windows 仅切换 CLI），具备文件锁、回滚保护与异步 IDE 重载 |
| 开始长任务前检查配额 | 显示 `Gemini` 与 `Claude/GPT` 的 5 小时和每周额度，附带本地重置倒计时与 `READY` / `LOW` / `GEMINI ONLY` / `CLAUDE/GPT ONLY` / `LIMITED` / `VERIFY` 状态 |
| 长会话触顶时自动续跑 | `agy-swap run --auto-swap` 在配额归零前对空闲会话做回合边界压缩，生成脱敏交接摘要并切到下一个可用账号继续任务 |
| 多仓库与多终端并行 | 用 `profile` / `bind` 按目录绑定策略，用 `--sync-session` 防止后台刷新覆盖当前账号，并跨终端同步已切换的活跃账号 |
| 保护主账号与本地凭证 | 通过 `account protect` 将主账号移出自动轮换，按账号隔离 HTTP 传输与本地 ID，遇到 `VERIFY` 或条款限制立即触发熔断停止 |
| 脚本自动化与诊断 | 支持 `next --family claude`、`recommend`、支持点击切换的 `statusline` HUD / TUI Studio、`click-debug`、`logs`、`doctor`、AES-GCM 加密 `backup` 以及 `--json` 输出 |
| 监控 Google Colab GPU 槽位 | 只读查看多账号 Colab CLI 槽位、算力余额与 `nvidia-smi` 负载（`agy-swap colab`、`--live`、`watch`、`doctor` 及 `statusline render --colab`），绝不改动远端 VM 会话 |

## 安装方式

```bash
# Homebrew (macOS / Linux)
brew install aklkbqx/agy-swap/agy-swap

# Shell (macOS / Linux，校验 SHA-256)
curl -fsSL --proto '=https' --tlsv1.2 https://agy-swap.aklkbqx.com/install.sh | bash
```

```powershell
# Windows PowerShell (校验 SHA-256)
irm https://agy-swap.aklkbqx.com/install.ps1 | iex
```

```bash
# 从源码安装 (Go 1.27.5+)
go install github.com/aklkbqx/agy-swap/v3/cmd/agy-swap@latest
```

企业 TLS 检查代理与内部镜像配置见 [中文安装指南](https://agy-swap.aklkbqx.com/zh/install.html) 和 [docs/reference.md](../reference.md#install-and-restricted-networks)。

## 快速上手

```bash
agy-swap install-agy          # 可选：安装官方 agy CLI (SHA-512 校验)
agy-swap add                  # 通过浏览器登录并保存 Google 账号
agy-swap                      # 打开终端界面，查看配额后按 Enter 切换
agy-swap run --auto-swap      # 可选：启用受监管的自动配额切换运行 agy
```

## v3.1 重点更新

- 将统一 `agy-statusline` HUD 与交互式 TUI Studio（`agy-swap statusline ui`）内置进主程序，支持带签名的 OSC 8 `Cmd+Click` 账号芯片切换（`agy-swap://`）、系统处理器管理（`click-handler`）及 6 阶段脱敏诊断 `click-debug`（详见 [docs/statusline.md](../statusline.md)）。
- 区分 `Pro·trial` 订阅与付费套餐，统一 CLI、TUI、HUD 与 `auto-swap` 的模型可用性显示（`gem·ltd` 与 `Not included in plan`），并在 `agy-swap run` 运行期间提供同款控制台配色与 5 语种内联 TUI 卡片（同账号模型切换 `auto_swap.same_account_model_policy`、模型兼容确认、实时重置倒计时、目录配置卡片与紧凑切换回执）。
- 新增自动脱敏的轮转诊断日志 `agy-swap logs`，并在 v3.0 的 112 列 Obsidian 控制台、5 语种切换（`L`）与回合边界交接基础上进一步加固启动横幅防重放与单池冷却控制。

## 交互控制台与自动切换

![快捷键指南与命令面板](../assets/dashboard.gif)

使用 `↑`/`↓` 或 `1`-`9` 选择，`Enter` 切换，`/` 搜索过滤，`r` 刷新配额，`L` 切换界面语言，`M` 开关动效，`Ctrl+K`（或 `:`）打开命令面板，`?` 查看全部快捷键，同时支持鼠标点击、滚轮和分隔线拖拽。

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="../assets/autoswap-flow-dark.svg" />
  <source media="(prefers-color-scheme: light)" srcset="../assets/autoswap-flow-light.svg" />
  <img alt="受监管 auto-swap 交接流程与安全熔断机制" src="../assets/autoswap-flow-dark.svg" width="100%" />
</picture>

```bash
agy-swap account protect me@gmail.com   # 将主账号排除在自动轮换之外
agy-swap auto-swap enable               # 自动接管交互式 agy 运行 (临时关闭: AGY_SWAP_NO_AUTO=1)
agy-swap run --auto-swap                # 显式以受监管模式运行 agy
agy-swap auto-swap status               # 查看切换预算、套餐策略、冷却与熔断状态
agy-swap auto-swap sessions             # 查看所有活跃的受监管终端会话
```

在运行 `agy-swap run --auto-swap` 期间，所有模型选择、冷却倒计时与交接回执都以同一套内联 TUI 卡片呈现（快捷键：`↑`/`↓`、`Enter`、`1`-`9`、`s`、`w`、`f`、`r`、`q`、`y`/`n`、`Ctrl+C`）。

![受监管 auto-swap 运行时的内联 TUI 卡片与实时等待倒计时](../assets/runtime.gif)

## 常用 CLI、配置与诊断

```bash
agy-swap list                          # 查看已保存账号的状态和配额
agy-swap recommend                     # 解释最安全的下一个推荐账号
agy-swap sw 2 --dry-run                # 预览将切换的会话
agy-swap switch 2                      # 按邮箱、别名或序号切换账号
agy-swap next --family claude          # 刷新配额并轮换到下一个可用账号
agy-swap profile list                  # 查看工作区账号配置
agy-swap limits --refresh              # 查看 5 小时与每周配额窗口
agy-swap quota explain                 # 查看已保存的配额上限和冷却时间对可用额度的影响。
agy-swap forecast                      # 查看各模型组的配额重置时间。
agy-swap config check                  # 检查已保存的设置和默认值，不修改配置。
agy-swap auto-swap simulate            # 根据已保存的配额预览将切换到哪个账号，不实际切换。
agy-swap limit set 1 6h --group claude # 设置或清除手动冷却时间
agy-swap statusline install            # 为 Starship、tmux 或 zsh 配置状态栏
agy-swap statusline ui                 # 打开交互式 TUI Studio 与 Cmd+Click 芯片设置
agy-swap logs                          # 查看最近的自动脱敏调度诊断日志
agy-swap colab                         # 只读查看 Colab 槽位、GPU 负载与算力余额
agy-swap colab --live                  # 执行只读实况探活（whoami / sessions / usage）
agy-swap doctor                        # 检查本地存储、封装脚本、IDE 同步与安全状态
agy-swap verify dev@company.com        # 打开 Google 账号验证页面
```

![终端中的 CLI 命令](../assets/cli.gif)

![工作区配置与配额窗口](../assets/profiles.gif)

![健康诊断与账号验证](../assets/doctor.gif)

多终端独立 `HOME` 并行（`AGY_SWAP_SKIP_SYNC=1`）、IDE 重载模式及全部环境变量说明见 [docs/reference.md](../reference.md)。

## 安全与凭证存储

- `agy-swap` 是面向官方 `agy` CLI 与 Antigravity IDE 的本地会话切换工具，不是 API 路由或 OAuth 代理。提示词和模型推理从不经过 `agy-swap`，所有请求仍由官方客户端直接发出。
- Google 自身的多账号与计费规则仍然适用，因此无法承诺在多账号绕过限额时零风险。
- 已保存的账号令牌默认存储在仅当前用户可读的 `vault.json`（Unix 权限 `0600` 未加密，Windows 使用 DPAPI 加密）；设置 `AGY_SWAP_VAULT=keychain` 可改为保存到 macOS Keychain、Windows 凭据管理器或 Linux Secret Service。自动切换生成的交接摘要同样为 `0600` 权限，并已去除邮箱与本地标识。
- `agy-swap` 完全在本地运行，不发送使用遥测或崩溃报告。仅在交互界面及联网命令期间每 24 小时执行一次带缓存的版本检查（`/version.json`，仅发送版本号、系统、架构和安装渠道），可通过 `AGY_SWAP_NO_UPDATE_CHECK=1` 或 `DO_NOT_TRACK=1` 关闭。

详细说明见 [SECURITY.md](../../SECURITY.md) 与 [docs/reference.md](../reference.md)。
