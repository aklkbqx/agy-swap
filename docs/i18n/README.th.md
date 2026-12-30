<picture>
  <source media="(prefers-color-scheme: dark)" srcset="../assets/banner-dark.svg" />
  <source media="(prefers-color-scheme: light)" srcset="../assets/banner-light.svg" />
  <img alt="agy/swap v3.3.0: ตัวสลับบัญชีและคอนโซลดูโควตา Google Antigravity ในเทอร์มินัล" src="../assets/banner-dark.svg" width="100%" />
</picture>

# agy-swap (ภาษาไทย)

สลับบัญชี Google Antigravity จากเทอร์มินัลโดยไม่ต้องออกจากระบบในเบราว์เซอร์

เช็กโควตารอบ 5 ชั่วโมงและรายสัปดาห์ของ Gemini และ Claude/GPT แล้วกด `Enter` เพื่อสลับทั้ง `agy` CLI และ Antigravity IDE (บน macOS และ Linux ส่วน Windows สลับเฉพาะ CLI) หรือใช้โหมด `auto-swap` เพื่อให้สลับและส่งต่องานต่อให้อัตโนมัติก่อนโควตาหมด

[![Release](https://img.shields.io/github/v/release/aklkbqx/agy-swap?color=2457C5&label=Release&labelColor=0D1017&style=flat-square)](https://github.com/aklkbqx/agy-swap/releases)
[![License: MIT](https://img.shields.io/badge/License-MIT-1C2230?labelColor=0D1017&style=flat-square)](../../LICENSE)
[![Platforms](https://img.shields.io/badge/Platforms-macOS%20%C2%B7%20Linux%20%C2%B7%20Windows-1C2230?labelColor=0D1017&style=flat-square)](#การติดตั้ง)
[![Website](https://img.shields.io/badge/Website-agy--swap.aklkbqx.com-2457C5?labelColor=0D1017&style=flat-square)](https://agy-swap.aklkbqx.com/th/)

[English](../../README.md) · **ไทย** · [日本語](README.ja.md) · [简体中文](README.zh-CN.md) · [한국어](README.ko.md) · [เว็บไซต์ภาษาไทย](https://agy-swap.aklkbqx.com/th/) · [คู่มือ (EN)](https://agy-swap.aklkbqx.com/guides/) · [Reference](../reference.md)

> [!WARNING]
> **ความเสี่ยงโดนแบน:** การสลับหรือหมุนหลายบัญชี Google (โดยเฉพาะ `auto-swap`) อาจผิดกฎหลายบัญชีของ Google และถูก `VERIFY` หรือโดนแบนได้ ใช้โดยรับความเสี่ยงเอง

![สลับบัญชีใน agy-swap](../assets/switch.gif)

## ภาพรวมการใช้งาน

| สิ่งที่คุณต้องการทำ | สิ่งที่ agy-swap จัดการให้ |
| :--- | :--- |
| สลับทั้ง CLI และ IDE พร้อมกัน | อัปเดต `agy` CLI, Antigravity IDE และ Jetski ในเครื่องทันทีบน macOS และ Linux (Windows เฉพาะ CLI) พร้อมล็อกไฟล์ ระบบย้อนกลับ และรีโหลด IDE hub แบบไม่บล็อกการทำงาน |
| เช็กโควตาก่อนเริ่มงานยาว | แสดงโควตารอบ 5 ชั่วโมงและรายสัปดาห์ของ `Gemini` และ `Claude/GPT` พร้อมเวลารีเซ็ตตามเครื่องและสถานะ `READY`, `LOW`, `GEMINI ONLY`, `CLAUDE/GPT ONLY`, `LIMITED`, `VERIFY` |
| รันงาน CLI ต่อเนื่องแม้โควตาใกล้หมด | `agy-swap run --auto-swap` บีบอัดบริบทตอนว่างก่อนโควตาเหลือ 0% สร้างสรุปส่งต่อแบบปิดบังข้อมูลส่วนตัว และทำงานต่อบนบัญชีถัดไปที่พร้อมใช้ |
| แยกโปรเจกต์หรือเปิดหลายเทอร์มินัล | ผูกโฟลเดอร์โปรเจกต์ด้วย `profile` / `bind` กันโทเคนจากหน้าต่างอื่นมาทับ (`--sync-session`) และซิงก์บัญชีที่สลับแล้วข้ามเทอร์มินัล |
| ปกป้องบัญชีหลักและข้อมูลส่วนตัว | ล็อกบัญชีหลักไม่ให้ถูกหมุนอัตโนมัติด้วย `account protect` แยก HTTP transport และ ID ต่อบัญชี และหยุดอัตโนมัติเมื่อเจอ `VERIFY` หรือข้อจำกัดการใช้งาน |
| สคริปต์และแสดงผลบนพรอมต์ | หมุนบัญชี (`next --family claude`), อธิบายบัญชีที่แนะนำ (`recommend`), ใช้ `statusline` HUD และ TUI Studio พร้อมคลิกสลับบัญชีด้วย `Cmd+Click`, ตรวจระบบ (`doctor`), ดูบันทึกระบบ (`logs`), สำรองข้อมูลเข้ารหัส AES-GCM และส่งออก `--json` |
| ติดตามสล็อต GPU บน Google Colab | ตรวจสล็อต Colab CLI หลายบัญชี ยอด Compute Units และโหลด `nvidia-smi` จากไฟล์ในเครื่องแบบอ่านอย่างเดียว (`agy-swap colab`, `--live`, `watch`, `doctor` และ `statusline render --colab`) โดยไม่แตะต้องเซสชัน VM |

## การติดตั้ง

```bash
# Homebrew (macOS และ Linux)
brew install aklkbqx/agy-swap/agy-swap

# Shell (macOS และ Linux ตรวจเช็กซัม SHA-256)
curl -fsSL --proto '=https' --tlsv1.2 https://agy-swap.aklkbqx.com/install.sh | bash
```

```powershell
# Windows PowerShell (ตรวจเช็กซัม SHA-256)
irm https://agy-swap.aklkbqx.com/install.ps1 | iex
```

```bash
# ติดตั้งจากซอร์สโค้ด (Go 1.27.5+)
go install github.com/aklkbqx/agy-swap/v3/cmd/agy-swap@latest
```

ดูวิธีติดตั้งหลังพร็อกซีองค์กรได้ที่ [คู่มือติดตั้งภาษาไทย](https://agy-swap.aklkbqx.com/th/install.html) และ [docs/reference.md](../reference.md#install-and-restricted-networks)

## เริ่มต้นใช้งาน

```bash
agy-swap install-agy          # ตัวเลือกเสริม: ติดตั้ง Google Antigravity CLI ทางการ (ตรวจ SHA-512)
agy-swap add                  # เข้าสู่ระบบ Google และบันทึกบัญชี
agy-swap                      # เปิดคอนโซล TUI ดูโควตา กด Enter เพื่อสลับบัญชี
agy-swap run --auto-swap      # ตัวเลือกเสริม: รัน agy พร้อมระบบสลับบัญชีและส่งต่องานอัตโนมัติ
```

## อะไรใหม่ใน v3.1

- รวมระบบ `agy-statusline` HUD และหน้าต่างปรับแต่ง TUI Studio (`agy-swap statusline ui`) เข้ามาใน `agy-swap` โดยตรง รองรับการกด `Cmd+Click` บนชิปบัญชี (`agy-swap://`) คำสั่ง `click-handler` และตัวตรวจสถานะ `click-debug` (อ่านเพิ่มเติมใน [docs/statusline.md](../statusline.md))
- แยกแสดงสิทธิ์แผน `Pro·trial` และความพร้อมใช้งานรายโมเดล (`gem·ltd` และ `Not included in plan`) ให้ตรงกันทั้ง TUI, HUD และ `auto-swap` พร้อมการ์ด TUI แบบอินไลน์ระหว่างรันสำหรับสลับโมเดลภายในบัญชีเดิม (`auto_swap.same_account_model_policy`) ตรวจความเข้ากันได้ของโมเดล นับถอยหลังรอรอบรีเซ็ตสด โปรไฟล์โฟลเดอร์ และใบเสร็จสลับบัญชีแบบกะทัดรัดรองรับครบทั้ง 5 ภาษา
- เพิ่มบันทึกเหตุการณ์ `agy-swap logs` แบบหมุนเวียนและปิดบังข้อมูลลับอัตโนมัติ พร้อมยกระดับการตรวจแบนเนอร์เริ่มต้นและคูลดาวน์รายพูลต่อยอดจากคอนโซล Obsidian และระบบส่งต่อบริบทใน v3.0

## คอนโซล TUI แบบโต้ตอบ

พิมพ์ `agy-swap` เพื่อดูทุกบัญชี กรองรายการ สลับเซสชัน ตรวจสุขภาพระบบ หรือตั้งค่าได้ทั้งคีย์บอร์ดและเมาส์ (คลิก เลื่อน ลากเส้นแบ่ง)

![คีย์ลัดและ Command Palette](../assets/dashboard.gif)

| ปุ่ม | การทำงาน |
| :--- | :--- |
| `↑` / `↓` หรือ `1`-`9` | เลื่อนเลือกบัญชีหรือกระโดดตามเลขลำดับ |
| `Enter` | สลับบัญชีของ CLI และ IDE (พร้อมหน้าต่างยืนยัน) |
| `/` | กรองบัญชีด้วยชื่อ อีเมล ชื่อเล่น หรือแท็ก |
| `r` | รีเฟรชโควตาล่าสุด |
| `n` | สลับไปบัญชีถัดไปที่พร้อมใช้งาน |
| `w` | เปิดลิงก์ยืนยันตัวตน Google สำหรับบัญชีสถานะ `VERIFY` |
| `L` | สลับภาษา TUI ทันทีระหว่าง EN, TH, JA, KO และ ZH |
| `M` | เปิดหรือปิดแอนิเมชัน (ค่าเริ่มต้นคือ `0fps` ตอนว่าง) |
| `Ctrl+K` หรือ `:` | เปิด Command Palette ค้นหาคำสั่งทั้งหมด |
| `?` | เปิดหน้าคู่มือคีย์ลัดทั้งหมด |

## โหมดสลับบัญชีอัตโนมัติ (Supervised auto-swap)

เมื่อรันงาน `agy` ต่อเนื่องจนโควตาใกล้หมด `agy-swap run --auto-swap` จะช่วยสรุปบริบท ปิดบังข้อมูลส่วนตัว และย้ายไปบัญชีถัดไปที่พร้อมให้ทำงานต่อได้

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="../assets/autoswap-flow-dark.svg" />
  <source media="(prefers-color-scheme: light)" srcset="../assets/autoswap-flow-light.svg" />
  <img alt="ขั้นตอนการทำงานของ supervised auto-swap และระบบเบรกความปลอดภัย" src="../assets/autoswap-flow-dark.svg" width="100%" />
</picture>

```bash
agy-swap account protect me@gmail.com   # ปกป้องบัญชีหลักไม่ให้ถูกหมุนอัตโนมัติ
agy-swap auto-swap enable               # เปิดให้คำสั่ง agy ใช้งาน auto-swap อัตโนมัติ (ปิดชั่วคราวด้วย AGY_SWAP_NO_AUTO=1)
agy-swap run --auto-swap                # รันเซสชันแบบมีตัวช่วยสลับบัญชีโดยตรง
agy-swap auto-swap status               # ตรวจโควตารอบการสลับ นโยบายแพ็กเกจ คูลดาวน์ และสถานะ circuit breaker
agy-swap auto-swap sessions             # ดูหน้าต่างเทอร์มินัลที่รัน auto-swap อยู่ทั้งหมด
```

ระหว่างรัน `agy-swap run --auto-swap` ทุกตัวเลือกโมเดล การนับถอยหลังรอรอบรีเซ็ต และสรุปผลสลับบัญชีจะแสดงเป็นการ์ด TUI แบบอินไลน์ในธีมเดิม (`↑`/`↓`, `Enter`, `1`-`9`, `s`, `w`, `f`, `r`, `q`, `y`/`n`, `Ctrl+C`)

![ตัวอย่างการ์ด TUI ระหว่างรันและการนับถอยหลังใน supervised auto-swap](../assets/runtime.gif)

## คำสั่ง CLI, โปรไฟล์, โควตา และการตรวจระบบ

```bash
agy-swap list                          # แสดงบัญชี สถานะ และแถบโควตา
agy-swap recommend                     # อธิบายบัญชีถัดไปที่เหมาะที่สุด
agy-swap sw 2 --dry-run                # ดูก่อนว่าเซสชันใดจะสลับบัญชี
agy-swap switch 2                      # สลับบัญชีด้วยอีเมล ชื่อเล่น หรือเลขลำดับ
agy-swap next --family claude          # รีเฟรชและสลับไปบัญชีถัดไปที่ยังมีโควตา Claude/GPT
agy-swap statusline install            # แสดงโควตาบนพรอมต์ Starship, tmux หรือ zsh
agy-swap statusline ui                 # เปิด TUI Studio และตั้งค่าชิป Cmd+Click
agy-swap logs                          # ดูบันทึกเหตุการณ์ supervisor journal ล่าสุด
agy-swap colab                         # ตรวจสล็อต Colab โหลด GPU และยอด Compute Units แบบอ่านอย่างเดียว
agy-swap colab --live                  # ตรวจสถานะจริงแบบอ่านอย่างเดียว (whoami / sessions / usage)
agy-swap sessions                      # ตรวจเซสชัน agy ในเครื่องและ session budget บน macOS
```

![คำสั่ง CLI ในเทอร์มินัล](../assets/cli.gif)

```bash
agy-swap profile list                  # ดูโปรไฟล์บัญชีที่ตั้งไว้สำหรับแต่ละงาน
agy-swap bind work                     # ผูกโฟลเดอร์ปัจจุบันเข้ากับโปรไฟล์
agy-swap limits --refresh              # ดูหน้าต่างโควตา 5 ชั่วโมงและรายสัปดาห์
agy-swap quota explain                 # ดูว่าโควตาที่บันทึกไว้และช่วงพักมีผลต่อการใช้งานอย่างไร
agy-swap forecast                      # ดูเวลารีเซ็ตโควตาของแต่ละกลุ่มโมเดล
agy-swap config check                  # ตรวจค่าที่บันทึกไว้และค่าเริ่มต้นโดยไม่แก้ไขการตั้งค่า
agy-swap auto-swap simulate            # ดูว่าจะสลับไปบัญชีไหนจากโควตาที่บันทึกไว้ โดยไม่สลับจริง
agy-swap limit set 1 6h --group claude # ตั้งหรือล้างเวลาพักบัญชีด้วยตนเอง
```

![โปรไฟล์และหน้าต่างโควตา](../assets/profiles.gif)

```bash
agy-swap doctor                        # ตรวจ vault, wrapper, การซิงก์ IDE และสถานะความปลอดภัย
agy-swap verify dev@company.com        # เปิดหน้ายืนยัน Google เมื่อบัญชีขึ้น VERIFY
agy-swap backup export                 # สำรอง vault แบบเข้ารหัส AES-GCM
```

![การตรวจสุขภาพระบบและยืนยันบัญชี](../assets/doctor.gif)

ดูวิธีรันหลายหน้าต่าง CLI แยก `HOME` (`AGY_SWAP_SKIP_SYNC=1`), โหมดรีโหลด IDE และตัวแปรสภาพแวดล้อมทั้งหมดได้ที่ [docs/reference.md](../reference.md)

## ความปลอดภัยและการเก็บโทเคน

- `agy-swap` เป็นตัวสลับไฟล์เซสชันในเครื่องสำหรับ `agy` CLI และ Antigravity IDE ตัวทางการ ไม่ใช่ API router หรือ OAuth proxy ดังนั้น prompt และการประมวลผลโมเดลจะไม่วิ่งผ่าน `agy-swap`
- กฎเรื่องการมีหลายบัญชีและการชำระเงินของ Google เองยังมีผลอยู่ จึงไม่สามารถรับปากว่าจะไม่มีความเสี่ยงต่อบัญชีหากใช้หลายบัญชีเพื่อเลี่ยงข้อจำกัดแพ็กเกจ
- โทเคนที่บันทึกไว้เก็บใน `vault.json` (สิทธิ์ `0600` ไม่ได้เข้ารหัสบน Unix และเข้ารหัสด้วย DPAPI บน Windows) หรือกำหนด `AGY_SWAP_VAULT=keychain` เพื่อเก็บใน macOS Keychain, Windows Credential Manager หรือ Linux Secret Service แทน ส่วนสรุปส่งต่อของ auto-swap เก็บที่สิทธิ์ `0600` และตัดอีเมลกับรหัสเครื่องออกก่อนส่งต่อ
- `agy-swap` ทำงานในเครื่องและไม่ส่ง telemetry หรือรายงานข้อผิดพลาด มีเพียงการเช็กเวอร์ชันล่าสุดวันละ 1 ครั้งแบบแคชผ่าน `/version.json` (ส่งเฉพาะเลขเวอร์ชัน ระบบปฏิบัติการ สถาปัตยกรรม และช่องทางติดตั้ง) ซึ่งปิดได้ด้วย `AGY_SWAP_NO_UPDATE_CHECK=1` หรือ `DO_NOT_TRACK=1`

ดูรายละเอียดทั้งหมดใน [SECURITY.md](../../SECURITY.md) และ [docs/reference.md](../reference.md)
