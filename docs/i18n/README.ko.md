<picture>
  <source media="(prefers-color-scheme: dark)" srcset="../assets/banner-dark.svg" />
  <source media="(prefers-color-scheme: light)" srcset="../assets/banner-light.svg" />
  <img alt="agy/swap v3.3.1: Google Antigravity 로컬 계정 전환 및 할당량 콘솔" src="../assets/banner-dark.svg" width="100%" />
</picture>

# agy-swap (한국어)

브라우저에서 로그아웃하지 않고 터미널에서 Google Antigravity 계정을 전환합니다.

Gemini와 Claude/GPT의 5시간 및 주간 할당량을 확인한 뒤 `Enter`로 `agy` CLI와 Antigravity IDE를 함께 전환하고(macOS 및 Linux 지원, Windows는 CLI만 전환), 긴 작업 중에는 감독형 `auto-swap`으로 할당량 소진 전에 다음 계정으로 안전하게 이어갈 수 있습니다.

[![Release](https://img.shields.io/github/v/release/aklkbqx/agy-swap?color=2457C5&label=Release&labelColor=0D1017&style=flat-square)](https://github.com/aklkbqx/agy-swap/releases)
[![License: MIT](https://img.shields.io/badge/License-MIT-1C2230?labelColor=0D1017&style=flat-square)](../../LICENSE)
[![Platforms](https://img.shields.io/badge/Platforms-macOS%20%C2%B7%20Linux%20%C2%B7%20Windows-1C2230?labelColor=0D1017&style=flat-square)](#설치-방법)
[![Website](https://img.shields.io/badge/Website-agy--swap.aklkbqx.com-2457C5?labelColor=0D1017&style=flat-square)](https://agy-swap.aklkbqx.com/ko/)

[English](../../README.md) · [ไทย](README.th.md) · [日本語](README.ja.md) · [简体中文](README.zh-CN.md) · **한국어** · [한국어 웹사이트](https://agy-swap.aklkbqx.com/ko/) · [가이드 (영어)](https://agy-swap.aklkbqx.com/guides/) · [Reference](../reference.md)

> [!WARNING]
> **계정 정지 위험:** 여러 Google 계정을 순환하거나 자동 전환하면 Google 다중 계정 정책에 따라 `VERIFY` 요구나 계정 정지가 발생할 수 있습니다. 본인 책임하에 사용하세요.

![agy-swap 계정 전환 데모](../assets/switch.gif)

## 한눈에 보기

| 필요한 작업 | agy-swap 동작 |
| :--- | :--- |
| CLI와 IDE를 한 번에 전환 | macOS와 Linux에서 `agy` CLI, Antigravity IDE, Jetski를 제자리에서 함께 갱신합니다(Windows는 CLI만 지원). 파일 잠금, 롤백 보호, 비동기 IDE 허브 리로드를 제공합니다 |
| 긴 작업 전 할당량 확인 | `Gemini`, `Claude/GPT`의 5시간·주간 풀 잔량, 로컬 리셋 카운트다운, `READY` / `LOW` / `GEMINI ONLY` / `CLAUDE/GPT ONLY` / `LIMITED` / `VERIFY` 상태를 보여줍니다 |
| 긴 CLI 세션을 0%에서 끊지 않고 유지 | `agy-swap run --auto-swap`이 유휴 턴 경계에서 사전 압축 후 개인정보가 가려진 인수인계 요약을 만들고 다음 여유 계정으로 이어갑니다 |
| 프로젝트별·다중 터미널 운영 | `profile` / `bind`로 저장소별 정책을 묶고, `--sync-session`으로 백그라운드 갱신 덮어쓰기를 막으며, 다른 터미널의 전환도 자동으로 동기화합니다 |
| 기본 계정 및 토큰 보호 | `account protect`로 주 계정을 자동 순환에서 제외하고 계정별 HTTP 전송과 로컬 ID를 분리하며, `VERIFY`나 약관 중단 시 서킷 브레이커로 즉시 멈춥니다 |
| 스크립트 자동화 및 진단 | `next --family claude`, `recommend`, 클릭 전환 지원 `statusline` HUD / TUI Studio, `click-debug`, `logs`, `doctor`, AES-GCM 암호화 `backup`, `--json` 출력을 지원합니다 |
| Google Colab GPU 슬롯 모니터링 | 분리된 Colab CLI 슬롯, 컴퓨트 유닛 잔량, 수동 `nvidia-smi` GPU 부하를 원격 VM 세션을 건드리지 않고 읽기 전용으로 확인합니다 (`agy-swap colab`, `--live`, `watch`, `doctor`, `statusline render --colab`) |

## 설치 방법

```bash
# Homebrew (macOS / Linux)
brew install aklkbqx/agy-swap/agy-swap

# Shell (macOS / Linux, SHA-256 검증)
curl -fsSL --proto '=https' --tlsv1.2 https://agy-swap.aklkbqx.com/install.sh | bash
```

```powershell
# Windows PowerShell (SHA-256 검증)
irm https://agy-swap.aklkbqx.com/install.ps1 | iex
```

```bash
# 소스에서 설치 (Go 1.27.5+)
go install github.com/aklkbqx/agy-swap/v3/cmd/agy-swap@latest
```

사내 TLS 프록시 및 미러 설정은 [한국어 설치 안내](https://agy-swap.aklkbqx.com/ko/install.html)와 [docs/reference.md](../reference.md#install-and-restricted-networks)를 참고하세요.

## 처음 실행하기

```bash
agy-swap install-agy          # 선택: 공식 agy CLI 설치 (SHA-512 검증)
agy-swap add                  # Google 로그인 후 계정 저장
agy-swap                      # TUI를 열고 할당량 확인 후 Enter로 전환
agy-swap run --auto-swap      # 선택: 감독형 자동 계정 전환으로 agy 실행
```

## v3.1 주요 변경 사항

- 통합 `agy-statusline` HUD와 대화형 TUI Studio(`agy-swap statusline ui`)를 내장해 서명된 OSC 8 `Cmd+Click` 계정 전환(`agy-swap://`), OS 핸들러 관리(`click-handler`), 6단계 마스킹 진단(`click-debug`)을 지원합니다(자세히: [docs/statusline.md](../statusline.md)).
- `Pro·trial` 플랜 구분 및 모델별 사용 가능 표시(`gem·ltd`, `Not included in plan`)를 CLI·TUI·HUD·`auto-swap` 전반에 일관 적용하고, 실행 중 동일 콘솔 테마·5개 언어 기반 인라인 TUI 카드(동일 계정 모델 전환 `auto_swap.same_account_model_policy`, 모델 호환성 확인, 실시간 대기 카운트다운, 프로필 확인, 전환 영수증)를 추가했습니다.
- 자동 마스킹 진단 저널 `agy-swap logs`를 추가하고, v3.0의 112열 Obsidian 콘솔·5개 언어 실시간 전환(`L`)·턴 경계 인수인계 위에 배너 재출력 오탐 방지와 풀별 쿨다운 제어를 강화했습니다.

## 대화형 콘솔과 자동 전환

![키보드 가이드 및 명령 팔레트](../assets/dashboard.gif)

`↑`/`↓` 또는 `1`-`9`로 이동, `Enter`로 전환, `/`로 검색, `r`로 새로고침, `L`로 언어 전환, `M`으로 모션 토글, `Ctrl+K`(또는 `:`)로 명령 팔레트, `?`로 단축키 가이드를 열 수 있으며 마우스 클릭·스크롤·구분선 드래그도 지원합니다.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="../assets/autoswap-flow-dark.svg" />
  <source media="(prefers-color-scheme: light)" srcset="../assets/autoswap-flow-light.svg" />
  <img alt="감독형 auto-swap 인수인계 흐름과 안전 브레이크" src="../assets/autoswap-flow-dark.svg" width="100%" />
</picture>

```bash
agy-swap account protect me@gmail.com   # 주 계정을 자동 순환 대상에서 제외
agy-swap auto-swap enable               # 대화형 agy 실행 시 자동 위임 (임시 해제: AGY_SWAP_NO_AUTO=1)
agy-swap run --auto-swap                # 감독형 세션 직접 실행
agy-swap auto-swap status               # 전환 한도, 등급 정책, 쿨다운, 서킷 브레이커 확인
agy-swap auto-swap sessions             # 실행 중인 감독형 터미널 세션 목록 확인
```

`agy-swap run --auto-swap` 실행 중에는 모델 선택, 대기 카운트다운, 전환 영수증이 모두 동일한 콘솔 스타일의 인라인 TUI 카드로 표시됩니다(`↑`/`↓`, `Enter`, `1`-`9`, `s`, `w`, `f`, `r`, `q`, `y`/`n`, `Ctrl+C`).

![감독형 auto-swap 실행 중 인라인 TUI 카드와 실시간 대기 카운트다운](../assets/runtime.gif)

## 자주 쓰는 CLI, 프로필, 진단

```bash
agy-swap list                          # 저장된 계정 상태 및 할당량 목록 확인
agy-swap recommend                     # 가장 안전한 다음 계정 추천 이유 확인
agy-swap sw 2 --dry-run                # 전환할 세션 미리 보기
agy-swap switch 2                      # 이메일, 별칭 또는 번호로 계정 전환
agy-swap next --family claude          # 할당량 갱신 후 여유 있는 다음 계정으로 전환
agy-swap profile list                  # 워크스페이스 프로필 목록 확인
agy-swap limits --refresh              # 5시간 및 주간 할당량 세부 창 확인
agy-swap quota explain                 # 저장된 할당량 한도와 대기 시간이 사용에 미치는 영향을 확인합니다.
agy-swap forecast                      # 모델 그룹별 할당량 초기화 시간을 표시합니다.
agy-swap config check                  # 저장된 설정과 기본값을 변경 없이 확인합니다.
agy-swap auto-swap simulate            # 저장된 할당량을 기준으로 실제 전환 없이 다음 계정을 미리 확인합니다.
agy-swap limit set 1 6h --group claude # 수동 대기 시간 설정 또는 해제
agy-swap statusline install            # Starship, tmux, zsh 프롬프트에 상태줄 추가
agy-swap statusline ui                 # 대화형 TUI Studio 및 Cmd+Click 칩 설정 열기
agy-swap logs                          # 마스킹된 최근 감독 로그 이벤트 조회
agy-swap colab                         # Colab 슬롯, GPU 부하, 컴퓨트 유닛 읽기 전용 확인
agy-swap colab --live                  # 읽기 전용 실시간 상태 확인 (whoami / sessions / usage)
agy-swap doctor                        # 로컬 저장소, 래퍼, IDE 동기화 및 안전 상태 점검
agy-swap verify dev@company.com        # VERIFY 상태 계정의 Google 인증 페이지 열기
```

![터미널에서 실행하는 CLI 명령어](../assets/cli.gif)

![프로필 및 할당량 창](../assets/profiles.gif)

![진단 및 계정 확인](../assets/doctor.gif)

독립 `HOME` 동시 실행(`AGY_SWAP_SKIP_SYNC=1`), IDE 리로드 모드, 전체 환경 변수는 [docs/reference.md](../reference.md)를 참고하세요.

## 보안 및 토큰 저장

- `agy-swap`은 공식 `agy` CLI와 Antigravity IDE를 위한 로컬 세션 전환 도구이며 API 라우터나 OAuth 프록시가 아닙니다. 프롬프트와 모델 추론은 `agy-swap`을 거치지 않고 공식 클라이언트에서 직접 처리됩니다.
- Google 자체의 다중 계정 및 결제 정책은 그대로 적용되므로 한도 우회 목적의 다중 계정 사용 시 위험이 전혀 없다고 보장할 수 없습니다.
- 저장된 계정 토큰은 본인만 읽을 수 있는 `vault.json`(Unix 권한 `0600` 미암호화, Windows는 DPAPI 암호화)에 저장되며, macOS Keychain, Windows 자격 증명 관리자 또는 Linux Secret Service를 사용하려면 `AGY_SWAP_VAULT=keychain`을 설정하세요. 자동 전환 인수인계 파일도 `0600` 권한으로 저장되며 이메일과 로컬 식별자를 가립니다.
- `agy-swap`은 로컬에서만 동작하며 사용 텔레메트리나 충돌 보고를 전송하지 않습니다. 대화형 TUI 및 네트워크 명령 실행 시에만 캐시된 일일 버전 확인(`/version.json`, 버전·OS·아키텍처·설치 경로만 전송)을 수행하며, `AGY_SWAP_NO_UPDATE_CHECK=1` 또는 `DO_NOT_TRACK=1`로 끌 수 있습니다.

자세한 내용은 [SECURITY.md](../../SECURITY.md)와 [docs/reference.md](../reference.md)에 정리되어 있습니다.
