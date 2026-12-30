<picture>
  <source media="(prefers-color-scheme: dark)" srcset="../assets/banner-dark.svg" />
  <source media="(prefers-color-scheme: light)" srcset="../assets/banner-light.svg" />
  <img alt="agy/swap v3.3.0: Google Antigravity 向けローカルアカウント切り替え・クォータコンソール" src="../assets/banner-dark.svg" width="100%" />
</picture>

# agy-swap (日本語)

ブラウザーでサインアウトせずに、ターミナルから Google Antigravity のアカウントを切り替えます。

Gemini・Claude/GPT の 5 時間枠と週間クォータを確認し、`Enter` で `agy` CLI と Antigravity IDE（macOS と Linux、Windows は CLI のみ）を切り替えられます。長時間の作業では監視付き `auto-swap` によりクォータ切れ前に安全に引き継ぐこともできます。

[![Release](https://img.shields.io/github/v/release/aklkbqx/agy-swap?color=2457C5&label=Release&labelColor=0D1017&style=flat-square)](https://github.com/aklkbqx/agy-swap/releases)
[![License: MIT](https://img.shields.io/badge/License-MIT-1C2230?labelColor=0D1017&style=flat-square)](../../LICENSE)
[![Platforms](https://img.shields.io/badge/Platforms-macOS%20%C2%B7%20Linux%20%C2%B7%20Windows-1C2230?labelColor=0D1017&style=flat-square)](#インストール)
[![Website](https://img.shields.io/badge/Website-agy--swap.aklkbqx.com-2457C5?labelColor=0D1017&style=flat-square)](https://agy-swap.aklkbqx.com/ja/)

[English](../../README.md) · [ไทย](README.th.md) · **日本語** · [简体中文](README.zh-CN.md) · [한국어](README.ko.md) · [日本語サイト](https://agy-swap.aklkbqx.com/ja/) · [ガイド (英語)](https://agy-swap.aklkbqx.com/guides/) · [Reference](../reference.md)

> [!WARNING]
> **アカウント停止リスク:** 複数の Google アカウントの切り替えや自動ローテーションは Google の複数アカウント規約に抵触し、`VERIFY` 要求やアカウント停止につながる場合があります。自己責任でご利用ください。

![agy-swap でのアカウント切り替え](../assets/switch.gif)

## 主なワークフロー

| やりたいこと | agy-swap の動作 |
| :--- | :--- |
| CLI と IDE を同時に切り替える | macOS と Linux で `agy` CLI・Antigravity IDE・Jetski を一括更新（Windows は CLI のみ）。ファイルロック・ロールバック・非同期 IDE ハブリロードに対応します |
| 作業前にクォータ残量を確認する | 5 時間枠および週間の `Gemini`・`Claude/GPT` 残量とローカルリセット時刻、`READY` / `LOW` / `GEMINI ONLY` / `CLAUDE/GPT ONLY` / `LIMITED` / `VERIFY` 状態を表示します |
| 長時間の CLI 作業を 0% で止めない | `agy-swap run --auto-swap` がクォータ枯渇前にアイドル時の事前コンパクトとマスク済み引き継ぎメモを作成し、次の利用可能アカウントで継続します |
| リポジトリ別・複数ターミナルで運用する | `profile` / `bind` でディレクトリ別にポリシーを紐付け、`--sync-session` でバックグラウンド更新の上書きを防ぎ、他ターミナルの切り替えも自動で取り込みます |
| メインアカウントとトークンを保護する | `account protect` で自動ローテーションから保護し、アカウント単位の HTTP トランスポートとローカル ID を分離。`VERIFY` や規約停止時はサーキットブレーカーで即時停止します |
| スクリプト連携と診断を行う | `next --family claude`、`recommend`、クリック切替対応 `statusline` HUD / TUI Studio、`click-debug`、`logs`、`doctor`、AES-GCM 暗号化 `backup`、`--json` 出力に対応します |
| Google Colab GPU スロットを監視する | 分離された Colab CLI スロット・コンピュートユニット残高・受動的な `nvidia-smi` GPU 負荷を VM セッションを変更せず読み取り専用で確認します（`agy-swap colab`・`--live`・`watch`・`doctor`・`statusline render --colab`） |

## インストール

```bash
# Homebrew (macOS / Linux)
brew install aklkbqx/agy-swap/agy-swap

# Shell (macOS / Linux、SHA-256 検証付き)
curl -fsSL --proto '=https' --tlsv1.2 https://agy-swap.aklkbqx.com/install.sh | bash
```

```powershell
# Windows PowerShell (SHA-256 検証付き)
irm https://agy-swap.aklkbqx.com/install.ps1 | iex
```

```bash
# ソースからインストール (Go 1.27.5+)
go install github.com/aklkbqx/agy-swap/v3/cmd/agy-swap@latest
```

企業プロキシやミラー設定の詳細は [インストール手順](https://agy-swap.aklkbqx.com/ja/install.html) と [docs/reference.md](../reference.md#install-and-restricted-networks) を参照してください。

## 初回セットアップ

```bash
agy-swap install-agy          # 任意: 公式 agy CLI をインストール (SHA-512 検証付き)
agy-swap add                  # Google でサインインしてアカウントを保存
agy-swap                      # TUI を開き、クォータを確認して Enter で切り替え
agy-swap run --auto-swap      # 任意: 監視付き自動切り替えで agy を起動
```

## v3.1 の主な更新

- 統合 `agy-statusline` HUD と対話型 TUI Studio（`agy-swap statusline ui`）を本体に組み込み、署名付き OSC 8 `Cmd+Click` アカウント切替（`agy-swap://`）、OS ハンドラー管理（`click-handler`）、6 段階の秘匿診断 `click-debug` を追加しました（詳細は [docs/statusline.md](../statusline.md)）。
- `Pro·trial` プラン識別とモデル別の利用可能判定（`gem·ltd` / `Not included in plan`）を CLI・TUI・HUD・`auto-swap` 全体で統一し、実行時にも同一コンソール配色・5 言語対応のインライン TUI カード（同一アカウント内モデル切替 `auto_swap.same_account_model_policy`・モデル互換性確認・ライブ待機カウントダウン・プロファイル確認・完了レシート）を追加しました。
- 自動マスキング付きの診断ジャーナル `agy-swap logs` を追加し、v3.0 の 112 列 Obsidian コンソール・5 言語ライブ切替（`L`）・`turn-boundary` 引き継ぎのバナー誤検知とクールダウン制御を強化しました。

## 対話型ターミナルコンソールと自動切り替え

![キーボードガイドとコマンドパレット](../assets/dashboard.gif)

`↑`/`↓`・`1`-`9` で選択、`Enter` で切替、`/` で絞り込み、`r` で更新、`L` で言語切替、`M` でモーション切替、`Ctrl+K`（または `:`）でコマンドパレット、`?` でショートカット一覧を開けます（マウス操作にも対応）。

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="../assets/autoswap-flow-dark.svg" />
  <source media="(prefers-color-scheme: light)" srcset="../assets/autoswap-flow-light.svg" />
  <img alt="監視付き auto-swap の引き継ぎフローと安全ブレーキ" src="../assets/autoswap-flow-dark.svg" width="100%" />
</picture>

```bash
agy-swap account protect me@gmail.com   # メインアカウントを自動ローテーションから除外
agy-swap auto-swap enable               # 対話実行の agy を自動で監視 (一時無効化: AGY_SWAP_NO_AUTO=1)
agy-swap run --auto-swap                # 明示的に監視付きセッションを起動
agy-swap auto-swap status               # 上限・ティア方針・クールダウン・ブレーカー状態を確認
agy-swap auto-swap sessions             # 実行中の監視セッション一覧を表示
```

`agy-swap run --auto-swap` の実行中はモデル選択・待機カウントダウン・切り替え完了レシートが同じコンソールのインライン TUI カードとして表示されます（`↑`/`↓`・`Enter`・`1`-`9`・`s`・`w`・`f`・`r`・`q`・`y`/`n`・`Ctrl+C`）。

![監視付き auto-swap 実行時のインライン TUI カードと待機カウントダウン](../assets/runtime.gif)

## CLI・プロファイル・診断

```bash
agy-swap list                          # 保存済みアカウントとクォータ一覧
agy-swap recommend                     # 最適な切り替え候補の理由を表示
agy-swap sw 2 --dry-run                # 切り替え対象のセッションを確認
agy-swap switch 2                      # メール・別名・番号で切り替え
agy-swap next --family claude          # クォータを更新して次の利用可能アカウントへ切り替え
agy-swap profile list                  # ワークスペース別プロファイル一覧
agy-swap limits --refresh              # 5 時間枠・週間枠の詳細を表示
agy-swap quota explain                 # 保存済みの利用枠と待機時間の影響を確認します。
agy-swap forecast                      # モデルグループごとの利用枠のリセット時刻を表示します。
agy-swap config check                  # 保存済みの設定と既定値を変更せずに確認します。
agy-swap auto-swap simulate            # 保存済みの利用枠から切り替え先を確認します。アカウントは切り替わりません。
agy-swap limit set 1 6h --group claude # 手動クールダウンの設定・解除
agy-swap statusline install            # Starship / tmux / zsh 用ステータスラインを設定
agy-swap statusline ui                 # 対話型 TUI Studio と Cmd+Click 設定を開く
agy-swap logs                          # 秘匿済みの最新サーベイザー診断ログを表示
agy-swap colab                         # Colab スロット・GPU 負荷・残高を読み取り専用で表示
agy-swap colab --live                  # 読み取り専用のライブ確認を実行（whoami / sessions / usage）
agy-swap doctor                        # ローカル設定・認証状態・安全設定を診断
agy-swap verify dev@company.com        # VERIFY 状態のアカウントの Google 認証ページを開く
```

![ターミナルでの CLI コマンド](../assets/cli.gif)

![プロファイルとクォータ制限](../assets/profiles.gif)

![診断とアカウント確認](../assets/doctor.gif)

独立した `HOME` での同時実行（`AGY_SWAP_SKIP_SYNC=1`）や IDE リロード設定、環境変数の詳細は [docs/reference.md](../reference.md) を参照してください。

## セキュリティとトークン保存

- `agy-swap` は公式の `agy` CLI と Antigravity IDE 向けのローカルセッション切り替えツールであり、API ルーターや OAuth プロキシではありません。プロンプトや推論リクエストは `agy-swap` を経由せず、公式クライアントから直接送信されます。
- Google 自身の複数アカウント規約や課金ルールは引き続き適用されるため、上限回避のために複数アカウントを使う場合のリスクがないとは保証できません。
- 保存したアカウントトークンは本人のみ読み取り可能な `vault.json`（Unix は `0600`・暗号化なし、Windows は DPAPI 暗号化）に保管されます。macOS Keychain・Windows 資格情報マネージャー・Linux Secret Service を使う場合は `AGY_SWAP_VAULT=keychain` を設定してください。引き継ぎメモも `0600` で保存され、メールアドレスやローカル識別子をマスクします。
- `agy-swap` は完全にローカルで動作し、利用テレメトリやクラッシュレポートを送信しません。対話画面やネットワーク系コマンド実行時のみ、キャッシュ付きの 24 時間ごとのバージョン確認（`/version.json`、バージョン・OS・CPU アーキテクチャ・導入経路のみ送信）を行います。`AGY_SWAP_NO_UPDATE_CHECK=1` または `DO_NOT_TRACK=1` で無効化できます。

詳細は [SECURITY.md](../../SECURITY.md) と [docs/reference.md](../reference.md) を参照してください。
