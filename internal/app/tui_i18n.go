package app

import (
	"sort"
	"strings"
)

// tuiLangInfo describes one supported interactive console display language.
type tuiLangInfo struct {
	Code     string
	Tag      string
	Native   string
	Subtitle string
}

// tuiLangOrder defines the fixed order shown in the [L] Display Language modal.
var tuiLangOrder = []tuiLangInfo{
	{Code: "en", Tag: "EN", Native: "English", Subtitle: "US / International"},
	{Code: "th", Tag: "TH", Native: "ไทย", Subtitle: "ภาษาไทย"},
	{Code: "ja", Tag: "JA", Native: "日本語", Subtitle: "Japanese"},
	{Code: "ko", Tag: "KO", Native: "한국어", Subtitle: "Korean"},
	{Code: "zh", Tag: "ZH", Native: "简体中文", Subtitle: "Simplified Chinese"},
}

// normalizeTUILanguage returns a supported locale code ("en", "th", "ja", "ko", "zh"),
// falling back to "en" for empty or unknown values.
func normalizeTUILanguage(code string) string {
	trimmed := strings.ToLower(strings.TrimSpace(code))
	for _, item := range tuiLangOrder {
		if item.Code == trimmed {
			return item.Code
		}
	}
	return "en"
}

func tuiLangIndexFor(code string) int {
	norm := normalizeTUILanguage(code)
	for i, item := range tuiLangOrder {
		if item.Code == norm {
			return i
		}
	}
	return 0
}

var tuiCatalog = map[string]map[string]string{
	"en": {
		// Navigation tabs
		"tab_accounts": "Accounts",
		"tab_profiles": "Profiles",
		"tab_history":  "History",
		"tab_settings": "Settings",
		"tab_doctor":   "Doctor",
		"tab_backup":   "Backup",

		// Masthead & session strip
		"subtitle":       "Antigravity Console",
		"syncing":        "syncing",
		"synced":         "synced",
		"idle_0fps":      "0fps idle",
		"vault_sealed":   "Keychain sealed",
		"autoswap_armed": "Auto-swap armed",
		"relay_prefix":   "Auto-swap",
		"relay_standby":  "Relay standby",
		"active_session": "Active session",
		"live":           "Live",
		"local":          "LOCAL",
		"motion_subtle":  "Motion: subtle",
		"motion_off":     "Motion: off",

		// Telemetry Bay
		"pool_cg":          "CLAUDE / GPT-OSS",
		"pool_gemini":      "GEMINI",
		"pool_argon":       "ARGON",
		"pool_reserve_sub": "5h & weekly reserve",
		"win_5h":           "5h",
		"win_wk":           "wk",
		"win_5h_label":     "5-hour",
		"win_wk_label":     "weekly",
		"resets_in":        "resets in",
		"back_in":          "back in",
		"paused_weekly":    "paused until weekly resets",
		"still_usable":     "still usable",
		"used_up":          "used up",
		"verify_required":  "Verification required",

		// Status words
		"status_active":      "active",
		"status_ready":       "ready",
		"status_low":         "low",
		"status_nearly_out":  "low",
		"status_limited":     "limited",
		"status_verify":      "verify",
		"status_no_token":    "no token",
		"status_attention":   "action",
		"status_pending":     "…",
		"status_gemini_only": "gem only",
		"status_cg_only":     "c/g only",

		// Ledger headers
		"col_accounts":       "ACCOUNTS",
		"col_saved":          "SAVED",
		"col_account":        "ACCOUNT",
		"col_tier":           "TIER",
		"col_cg":             "CLAUDE / GPT",
		"col_gemini":         "GEMINI",
		"col_reset":          "RESET",
		"col_state":          "STATE",
		"col_reserve":        "5h reserve",
		"filter_hint":        "/ filter · 1-9 jump",
		"attention_required": "ATTENTION REQUIRED",

		// Footer keycaps & status
		"key_swap":        "Swap",
		"key_switch":      "Switch",
		"key_search":      "Search",
		"key_sync":        "Sync",
		"key_palette":     "Palette",
		"key_actions":     "Actions",
		"key_lang":        "Lang",
		"key_motion":      "Motion",
		"key_verify":      "Verify",
		"key_help":        "Help",
		"key_quit":        "Quit",
		"key_move":        "Move",
		"key_choose":      "Choose",
		"key_select":      "Select",
		"key_cancel":      "Cancel",
		"key_apply":       "Apply",
		"key_close":       "Close",
		"key_run_again":   "Re-run",
		"key_back":        "Dashboard",
		"status_ready_hi": "Ready · select an account to inspect reserve",

		// Modals & Doctor
		"lang_modal_title":      "Display language",
		"lang_modal_footer":     "↑↓ select · ↵ apply live · esc cancel",
		"lang_modal_active":     "active",
		"lang_modal_ready":      "ready",
		"palette_title":         "Command palette",
		"palette_placeholder":   "type to filter actions...",
		"palette_footer":        "↑↓ move · ↵ run · type filter · esc close",
		"doctor_title":          "DOCTOR CHECKS",
		"doctor_contract_title": "RUNTIME & INTERFACE CONTRACT",
		"doctor_glyph_key":      "GLYPH & SYMBOL KEY (ZERO COLOR DEPENDENCY)",
		"doctor_ascii_map":      "Fallback ASCII map: █▄█ -> #   ╭─╮ -> +-+   ● -> *",
		"verify_banner_title":   "Verification needed",
	},
	"th": {
		"tab_accounts": "บัญชี",
		"tab_profiles": "โปรไฟล์",
		"tab_history":  "ประวัติ",
		"tab_settings": "ตั้งค่า",
		"tab_doctor":   "ตรวจระบบ",
		"tab_backup":   "สำรองข้อมูล",

		"subtitle":       "คอนโซล Antigravity",
		"syncing":        "กำลังซิงก์",
		"synced":         "ซิงก์แล้ว",
		"idle_0fps":      "0fps idle",
		"vault_sealed":   "เข้ารหัส Keychain แล้ว",
		"autoswap_armed": "สลับอัตโนมัติพร้อมใช้",
		"relay_prefix":   "สลับอัตโนมัติ",
		"relay_standby":  "สแตนด์บาย",
		"active_session": "เซสชันที่ใช้งาน",
		"live":           "สด",
		"local":          "ออฟไลน์",
		"motion_subtle":  "แอนิเมชัน: นุ่มนวล",
		"motion_off":     "แอนิเมชัน: ปิด",

		"pool_cg":          "CLAUDE / GPT-OSS",
		"pool_gemini":      "GEMINI",
		"pool_argon":       "ARGON",
		"pool_reserve_sub": "โควตา 5ชม. / สัปดาห์",
		"win_5h":           "5ชม.",
		"win_wk":           "สัปดาห์",
		"win_5h_label":     "5 ชั่วโมง",
		"win_wk_label":     "รายสัปดาห์",
		"resets_in":        "รีเซ็ตใน",
		"back_in":          "กลับมาใน",
		"paused_weekly":    "พักรอรีเซ็ตรายสัปดาห์",
		"still_usable":     "ยังใช้งานได้",
		"used_up":          "หมดโควตา",
		"verify_required":  "ต้องยืนยันบัญชี",

		"status_active":      "ใช้งานอยู่",
		"status_ready":       "พร้อมใช้",
		"status_low":         "เหลือน้อย",
		"status_nearly_out":  "ใกล้หมด",
		"status_limited":     "จำกัด",
		"status_verify":      "รอยืนยัน",
		"status_no_token":    "ไม่มีโทเค็น",
		"status_attention":   "ตรวจสอบ",
		"status_pending":     "…",
		"status_gemini_only": "เฉพาะ GEMINI",
		"status_cg_only":     "เฉพาะ CLAUDE/GPT",

		"col_accounts":       "บัญชีที่บันทึก",
		"col_saved":          "บัญชี",
		"col_account":        "บัญชี",
		"col_tier":           "ระดับ",
		"col_cg":             "CLAUDE / GPT",
		"col_gemini":         "GEMINI",
		"col_reset":          "รีเซ็ต",
		"col_state":          "สถานะ",
		"col_reserve":        "โควตา 5ชม.",
		"filter_hint":        "/ ค้นหา · 1-9 เลือกด่วน",
		"attention_required": "ต้องดำเนินการ",

		"key_swap":        "สลับ",
		"key_switch":      "สลับ",
		"key_search":      "ค้นหา",
		"key_sync":        "ซิงก์",
		"key_palette":     "คำสั่ง",
		"key_actions":     "คำสั่ง",
		"key_lang":        "ภาษา",
		"key_motion":      "แอนิเมชัน",
		"key_verify":      "ยืนยัน",
		"key_help":        "คู่มือ",
		"key_quit":        "ออก",
		"key_move":        "เลื่อน",
		"key_choose":      "เลือก",
		"key_select":      "ตกลง",
		"key_cancel":      "ยกเลิก",
		"key_apply":       "ใช้งาน",
		"key_close":       "ปิด",
		"key_run_again":   "ตรวจใหม่",
		"key_back":        "หน้าหลัก",
		"status_ready_hi": "พร้อมใช้งาน · เลือกบัญชีเพื่อดูโควตา",

		"lang_modal_title":      "ภาษาที่แสดง",
		"lang_modal_footer":     "↑↓ เลือก · ↵ ใช้งานทันที · esc ยกเลิก",
		"lang_modal_active":     "ใช้งานอยู่",
		"lang_modal_ready":      "พร้อมใช้",
		"palette_title":         "แผงคำสั่ง",
		"palette_placeholder":   "พิมพ์เพื่อค้นหาคำสั่ง...",
		"palette_footer":        "↑↓ เลื่อน · ↵ เรียกใช้ · พิมพ์กรอง · esc ปิด",
		"doctor_title":          "ผลตรวจระบบ",
		"doctor_contract_title": "รันไทม์และอินเทอร์เฟซ",
		"doctor_glyph_key":      "สัญลักษณ์สถานะ (อ่านได้แม้ไม่มีสี)",
		"doctor_ascii_map":      "โหมด ASCII: █▄█ -> #   ╭─╮ -> +-+   ● -> *",
		"verify_banner_title":   "รอยืนยันตัวตน",
	},
	"ja": {
		"tab_accounts": "アカウント",
		"tab_profiles": "プロファイル",
		"tab_history":  "履歴",
		"tab_settings": "設定",
		"tab_doctor":   "診断",
		"tab_backup":   "保護",

		"subtitle":       "Antigravity コンソール",
		"syncing":        "同期中",
		"synced":         "同期済",
		"idle_0fps":      "0fps 待機",
		"vault_sealed":   "キーチェーン保護",
		"autoswap_armed": "自動切替有効",
		"relay_prefix":   "自動切替",
		"relay_standby":  "待機リレー",
		"active_session": "使用中セッション",
		"live":           "ライブ",
		"local":          "ローカル",
		"motion_subtle":  "モーション: 微細",
		"motion_off":     "モーション: オフ",

		"pool_cg":          "CLAUDE / GPT-OSS",
		"pool_gemini":      "GEMINI",
		"pool_argon":       "ARGON",
		"pool_reserve_sub": "5時間・週間残量",
		"win_5h":           "5h",
		"win_wk":           "週",
		"win_5h_label":     "5時間",
		"win_wk_label":     "週間",
		"resets_in":        "回復まで",
		"back_in":          "復帰まで",
		"paused_weekly":    "週間リセット待ち",
		"still_usable":     "利用可能",
		"used_up":          "上限到達",
		"verify_required":  "認証が必要",

		"status_active":      "使用中",
		"status_ready":       "利用可",
		"status_low":         "残少",
		"status_nearly_out":  "残り僅か",
		"status_limited":     "制限中",
		"status_verify":      "要確認",
		"status_no_token":    "トークン無",
		"status_attention":   "要注意",
		"status_pending":     "…",
		"status_gemini_only": "GEMINIのみ",
		"status_cg_only":     "CLAUDE/GPTのみ",

		"col_accounts":       "登録アカウント",
		"col_saved":          "保存",
		"col_account":        "アカウント",
		"col_tier":           "プラン",
		"col_cg":             "CLAUDE / GPT",
		"col_gemini":         "GEMINI",
		"col_reset":          "回復",
		"col_state":          "状態",
		"col_reserve":        "5時間残量",
		"filter_hint":        "/ 検索 · 1-9 移動",
		"attention_required": "対応が必要",

		"key_swap":        "切替",
		"key_switch":      "切替",
		"key_search":      "検索",
		"key_sync":        "同期",
		"key_palette":     "コマンド",
		"key_actions":     "操作",
		"key_lang":        "言語",
		"key_motion":      "演出",
		"key_verify":      "確認",
		"key_help":        "ヘルプ",
		"key_quit":        "終了",
		"key_move":        "移動",
		"key_choose":      "選択",
		"key_select":      "決定",
		"key_cancel":      "取消",
		"key_apply":       "適用",
		"key_close":       "閉じる",
		"key_run_again":   "再診断",
		"key_back":        "戻る",
		"status_ready_hi": "待機中 · アカウントを選択して残量を表示",

		"lang_modal_title":      "表示言語",
		"lang_modal_footer":     "↑↓ 選択 · ↵ 即時適用 · esc 取消",
		"lang_modal_active":     "使用中",
		"lang_modal_ready":      "選択可",
		"palette_title":         "コマンドパレット",
		"palette_placeholder":   "コマンドを入力して検索...",
		"palette_footer":        "↑↓ 移動 · ↵ 実行 · 入力 絞込 · esc 閉じる",
		"doctor_title":          "システム診断",
		"doctor_contract_title": "ランタイムとUI仕様",
		"doctor_glyph_key":      "状態記号 (色なし識別対応)",
		"doctor_ascii_map":      "ASCII互換: █▄█ -> #   ╭─╮ -> +-+   ● -> *",
		"verify_banner_title":   "本人確認が必要",
	},
	"ko": {
		"tab_accounts": "계정",
		"tab_profiles": "프로필",
		"tab_history":  "기록",
		"tab_settings": "설정",
		"tab_doctor":   "진단",
		"tab_backup":   "백업",

		"subtitle":       "Antigravity 콘솔",
		"syncing":        "동기화 중",
		"synced":         "동기화됨",
		"idle_0fps":      "0fps 대기",
		"vault_sealed":   "키체인 잠금됨",
		"autoswap_armed": "자동 전환 활성",
		"relay_prefix":   "자동 전환",
		"relay_standby":  "릴레이 대기",
		"active_session": "활성 세션",
		"live":           "실시간",
		"local":          "로컬",
		"motion_subtle":  "모션: 미세",
		"motion_off":     "모션: 꺼짐",

		"pool_cg":          "CLAUDE / GPT-OSS",
		"pool_gemini":      "GEMINI",
		"pool_argon":       "ARGON",
		"pool_reserve_sub": "5시간 · 주간 잔여",
		"win_5h":           "5h",
		"win_wk":           "주간",
		"win_5h_label":     "5시간",
		"win_wk_label":     "주간",
		"resets_in":        "초기화",
		"back_in":          "복구까지",
		"paused_weekly":    "주간 초기화 대기",
		"still_usable":     "사용 가능",
		"used_up":          "소진됨",
		"verify_required":  "인증 필요",

		"status_active":      "활성",
		"status_ready":       "준비됨",
		"status_low":         "부족",
		"status_nearly_out":  "거의 소진",
		"status_limited":     "제한됨",
		"status_verify":      "인증필요",
		"status_no_token":    "토큰없음",
		"status_attention":   "주의필요",
		"status_pending":     "…",
		"status_gemini_only": "GEMINI 전용",
		"status_cg_only":     "CLAUDE/GPT 전용",

		"col_accounts":       "저장된 계정",
		"col_saved":          "저장됨",
		"col_account":        "계정",
		"col_tier":           "등급",
		"col_cg":             "CLAUDE / GPT",
		"col_gemini":         "GEMINI",
		"col_reset":          "초기화",
		"col_state":          "상태",
		"col_reserve":        "5시간 잔여",
		"filter_hint":        "/ 검색 · 1-9 이동",
		"attention_required": "확인 필요",

		"key_swap":        "전환",
		"key_switch":      "전환",
		"key_search":      "검색",
		"key_sync":        "동기화",
		"key_palette":     "명령",
		"key_actions":     "작업",
		"key_lang":        "언어",
		"key_motion":      "모션",
		"key_verify":      "인증",
		"key_help":        "도움말",
		"key_quit":        "종료",
		"key_move":        "이동",
		"key_choose":      "선택",
		"key_select":      "확인",
		"key_cancel":      "취소",
		"key_apply":       "적용",
		"key_close":       "닫기",
		"key_run_again":   "재검사",
		"key_back":        "대시보드",
		"status_ready_hi": "대기 중 · 계정을 선택하여 잔여량 확인",

		"lang_modal_title":      "표시 언어",
		"lang_modal_footer":     "↑↓ 선택 · ↵ 즉시 적용 · esc 취소",
		"lang_modal_active":     "사용중",
		"lang_modal_ready":      "선택가능",
		"palette_title":         "명령 팔레트",
		"palette_placeholder":   "명령을 입력해 검색...",
		"palette_footer":        "↑↓ 이동 · ↵ 실행 · 입력 필터 · esc 닫기",
		"doctor_title":          "시스템 진단",
		"doctor_contract_title": "런타임 및 인터페이스 계약",
		"doctor_glyph_key":      "상태 기호 (색상 무관 식별)",
		"doctor_ascii_map":      "ASCII 대체: █▄█ -> #   ╭─╮ -> +-+   ● -> *",
		"verify_banner_title":   "계정 인증 필요",
	},
	"zh": {
		"tab_accounts": "账户",
		"tab_profiles": "配置",
		"tab_history":  "历史",
		"tab_settings": "设置",
		"tab_doctor":   "诊断",
		"tab_backup":   "备份",

		"subtitle":       "Antigravity 控制台",
		"syncing":        "同步中",
		"synced":         "已同步",
		"idle_0fps":      "0fps 空闲",
		"vault_sealed":   "钥匙串已加密",
		"autoswap_armed": "自动切换已就绪",
		"relay_prefix":   "自动切换",
		"relay_standby":  "备用队列",
		"active_session": "当前会话",
		"live":           "实时",
		"local":          "本地",
		"motion_subtle":  "动效: 柔和",
		"motion_off":     "动效: 关闭",

		"pool_cg":          "CLAUDE / GPT-OSS",
		"pool_gemini":      "GEMINI",
		"pool_argon":       "ARGON",
		"pool_reserve_sub": "5小时与每周余量",
		"win_5h":           "5h",
		"win_wk":           "周",
		"win_5h_label":     "5小时",
		"win_wk_label":     "每周",
		"resets_in":        "重置于",
		"back_in":          "恢复于",
		"paused_weekly":    "等待每周重置",
		"still_usable":     "仍可使用",
		"used_up":          "已耗尽",
		"verify_required":  "需要验证",

		"status_active":      "使用中",
		"status_ready":       "就绪",
		"status_low":         "偏低",
		"status_nearly_out":  "即将耗尽",
		"status_limited":     "受限",
		"status_verify":      "待验证",
		"status_no_token":    "无令牌",
		"status_attention":   "需处理",
		"status_pending":     "…",
		"status_gemini_only": "仅 GEMINI",
		"status_cg_only":     "仅 CLAUDE/GPT",

		"col_accounts":       "已保存账户",
		"col_saved":          "账户",
		"col_account":        "账户",
		"col_tier":           "方案",
		"col_cg":             "CLAUDE / GPT",
		"col_gemini":         "GEMINI",
		"col_reset":          "重置",
		"col_state":          "状态",
		"col_reserve":        "5小时余量",
		"filter_hint":        "/ 筛选 · 1-9 跳转",
		"attention_required": "需要处理",

		"key_swap":        "切换",
		"key_switch":      "切换",
		"key_search":      "搜索",
		"key_sync":        "同步",
		"key_palette":     "命令",
		"key_actions":     "操作",
		"key_lang":        "语言",
		"key_motion":      "动效",
		"key_verify":      "验证",
		"key_help":        "帮助",
		"key_quit":        "退出",
		"key_move":        "移动",
		"key_choose":      "选择",
		"key_select":      "确认",
		"key_cancel":      "取消",
		"key_apply":       "应用",
		"key_close":       "关闭",
		"key_run_again":   "重检",
		"key_back":        "主页",
		"status_ready_hi": "就绪 · 选择账户以查看配额详情",

		"lang_modal_title":      "显示语言",
		"lang_modal_footer":     "↑↓ 选择 · ↵ 立即应用 · esc 取消",
		"lang_modal_active":     "当前",
		"lang_modal_ready":      "可用",
		"palette_title":         "命令面板",
		"palette_placeholder":   "输入以筛选操作...",
		"palette_footer":        "↑↓ 移动 · ↵ 执行 · 输入筛选 · esc 关闭",
		"doctor_title":          "系统诊断",
		"doctor_contract_title": "运行时与界面契约",
		"doctor_glyph_key":      "状态符号 (无色可读)",
		"doctor_ascii_map":      "ASCII 映射: █▄█ -> #   ╭─╮ -> +-+   ● -> *",
		"verify_banner_title":   "需要完成验证",
	},
}

// tuiT translates key using the active locale, falling back to English.
func tuiT(lang, key string) string {
	code := normalizeTUILanguage(lang)
	if dict, ok := tuiCatalog[code]; ok {
		if val, found := dict[key]; found {
			return val
		}
	}
	if val, found := tuiCatalog["en"][key]; found {
		return val
	}
	return key
}

func tuiStateLang(state *tuiState) string {
	if state == nil {
		return "en"
	}
	return normalizeTUILanguage(state.lang)
}

func tuiI18nAllKeys() []string {
	keys := make([]string, 0, len(tuiCatalog["en"]))
	for k := range tuiCatalog["en"] {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func tuiKeyExpectsLocalizedDiff(key string) bool {
	switch key {
	case "pool_cg", "pool_gemini", "pool_argon", "col_cg", "col_gemini",
		"win_5h", "status_pending", "idle_0fps":
		return false
	}
	return true
}
