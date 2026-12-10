package hud

type rgb struct {
	r, g, b int
}

// ThemeCategory groups built-in palettes for display and filtering.
type ThemeCategory string

const (
	ThemeCategoryDark    ThemeCategory = "dark"
	ThemeCategoryLight   ThemeCategory = "light"
	ThemeCategorySpecial ThemeCategory = "special"
)

// ThemeInfo describes a built-in HUD color theme.
type ThemeInfo struct {
	Name        string
	Category    ThemeCategory
	Description string
}

// ThemePalette defines the 24-bit (or ANSI-16) color tokens and pill backgrounds for a HUD theme.
type ThemePalette struct {
	Name         string
	Category     ThemeCategory
	Description  string
	Mono         bool
	ANSI16       bool
	Text         rgb
	Muted        rgb
	Dim          rgb
	Track        rgb
	Orange       rgb
	Cyan         rgb
	Blue         rgb
	Green        rgb
	Amber        rgb
	Red          rgb
	Purple       rgb
	TipBlue      rgb
	TipGreen     rgb
	TipAmber     rgb
	TipRed       rgb
	BgActivePill rgb
	BgWorkPill   rgb
	BgAlertPill  rgb
	BgSwapPill   rgb
	BgChipPill   rgb
}

var builtinThemeOrder = []string{
	// Dark
	"tokyo-night",
	"horizon",
	"catppuccin",
	"catppuccin-frappe",
	"gruvbox",
	"nord",
	"dracula",
	"rose-pine",
	"kanagawa",
	"everforest",
	"one-dark",
	"solarized-dark",
	"github-dark",
	"cyberpunk",
	// Light
	"catppuccin-latte",
	"solarized-light",
	"github-light",
	"rose-pine-dawn",
	// Accessibility & Native
	"colorblind-dark",
	"colorblind-light",
	"terminal",
	"mono",
}

var builtinPalettes = map[string]ThemePalette{
	"tokyo-night": {
		Name:         "tokyo-night",
		Category:     ThemeCategoryDark,
		Description:  "Cool indigo storm with neon cyan & magenta accents",
		Text:         rgb{192, 202, 245}, // #c0caf5
		Muted:        rgb{120, 124, 153}, // #787c99
		Dim:          rgb{86, 95, 137},   // #565f89
		Track:        rgb{52, 59, 84},    // #343b54
		Orange:       rgb{255, 158, 100}, // #ff9e64
		Cyan:         rgb{125, 207, 255}, // #7dcfff
		Blue:         rgb{122, 162, 247}, // #7aa2f7
		Green:        rgb{115, 218, 202}, // #73daca
		Amber:        rgb{224, 175, 104}, // #e0af68
		Red:          rgb{247, 118, 142}, // #f7768e
		Purple:       rgb{187, 154, 247}, // #bb9af7
		TipBlue:      rgb{180, 220, 255},
		TipGreen:     rgb{158, 240, 224},
		TipAmber:     rgb{255, 212, 138},
		TipRed:       rgb{255, 163, 179},
		BgActivePill: rgb{26, 31, 48}, // #1a1f30
		BgWorkPill:   rgb{28, 40, 68}, // #1c2844
		BgAlertPill:  rgb{58, 34, 24}, // #3a2218
		BgSwapPill:   rgb{19, 38, 36}, // #132624
		BgChipPill:   rgb{20, 23, 34}, // #141722
	},
	"horizon": {
		Name:         "horizon",
		Category:     ThemeCategoryDark,
		Description:  "Obsidian agy-swap Horizon v7 slate with signal orange & seafoam",
		Text:         rgb{243, 246, 252}, // #f3f6fc
		Muted:        rgb{136, 149, 176}, // #8895b0
		Dim:          rgb{123, 136, 163}, // #7b88a3
		Track:        rgb{35, 42, 59},    // #232a3b
		Orange:       rgb{255, 137, 26},  // #ff891a
		Cyan:         rgb{91, 155, 255},  // #5b9bff
		Blue:         rgb{91, 155, 255},  // #5b9bff
		Green:        rgb{119, 156, 137}, // #779c89
		Amber:        rgb{191, 163, 115}, // #bfa373
		Red:          rgb{189, 126, 122}, // #bd7e7a
		Purple:       rgb{138, 180, 248}, // #8ab4f8
		TipBlue:      rgb{168, 206, 255},
		TipGreen:     rgb{164, 208, 184},
		TipAmber:     rgb{232, 204, 152},
		TipRed:       rgb{228, 168, 164},
		BgActivePill: rgb{19, 23, 34}, // #131722
		BgWorkPill:   rgb{28, 40, 68},
		BgAlertPill:  rgb{58, 34, 24},
		BgSwapPill:   rgb{23, 39, 33},
		BgChipPill:   rgb{25, 31, 46}, // #191f2e
	},
	"catppuccin": {
		Name:         "catppuccin",
		Category:     ThemeCategoryDark,
		Description:  "Catppuccin Mocha pastels on velvety dark slate",
		Text:         rgb{205, 214, 244}, // #cdd6f4
		Muted:        rgb{166, 173, 200}, // #a6adc8
		Dim:          rgb{108, 112, 134}, // #6c7086
		Track:        rgb{69, 71, 90},    // #45475a
		Orange:       rgb{250, 179, 135}, // #fab387
		Cyan:         rgb{137, 220, 235}, // #89dceb
		Blue:         rgb{137, 180, 250}, // #89b4fa
		Green:        rgb{166, 227, 161}, // #a6e3a1
		Amber:        rgb{249, 226, 175}, // #f9e2af
		Red:          rgb{243, 139, 168}, // #f38ba8
		Purple:       rgb{203, 166, 247}, // #cba6f7
		TipBlue:      rgb{194, 222, 255},
		TipGreen:     rgb{202, 245, 198},
		TipAmber:     rgb{255, 240, 200},
		TipRed:       rgb{255, 184, 204},
		BgActivePill: rgb{30, 30, 46}, // #1e1e2e
		BgWorkPill:   rgb{36, 40, 66},
		BgAlertPill:  rgb{58, 36, 36},
		BgSwapPill:   rgb{24, 42, 36},
		BgChipPill:   rgb{24, 24, 37}, // #181825
	},
	"catppuccin-frappe": {
		Name:         "catppuccin-frappe",
		Category:     ThemeCategoryDark,
		Description:  "Catppuccin Frappe muted dusk tones",
		Text:         rgb{198, 208, 245}, // #c6d0f5
		Muted:        rgb{165, 173, 206}, // #a5adce
		Dim:          rgb{115, 121, 148}, // #737994
		Track:        rgb{81, 87, 109},   // #51576d
		Orange:       rgb{239, 159, 118}, // #ef9f76
		Cyan:         rgb{153, 209, 219}, // #99d1db
		Blue:         rgb{140, 170, 238}, // #8caaee
		Green:        rgb{166, 209, 137}, // #a6d189
		Amber:        rgb{229, 200, 144}, // #e5c890
		Red:          rgb{231, 130, 132}, // #e78284
		Purple:       rgb{202, 158, 230}, // #ca9ee6
		TipBlue:      rgb{188, 210, 255},
		TipGreen:     rgb{198, 234, 176},
		TipAmber:     rgb{247, 224, 176},
		TipRed:       rgb{250, 174, 176},
		BgActivePill: rgb{48, 52, 70}, // #303446
		BgWorkPill:   rgb{56, 62, 92},
		BgAlertPill:  rgb{86, 54, 56},
		BgSwapPill:   rgb{43, 67, 59},
		BgChipPill:   rgb{41, 44, 60}, // #292c3c
	},
	"gruvbox": {
		Name:         "gruvbox",
		Category:     ThemeCategoryDark,
		Description:  "Warm retro earth tones with crisp ochre highlights",
		Text:         rgb{235, 219, 178}, // #ebdbb2
		Muted:        rgb{189, 174, 147}, // #bdae93
		Dim:          rgb{146, 131, 116}, // #928374
		Track:        rgb{80, 73, 69},    // #504945
		Orange:       rgb{254, 128, 25},  // #fe8019
		Cyan:         rgb{142, 192, 124}, // #8ec07c
		Blue:         rgb{131, 165, 152}, // #83a598
		Green:        rgb{184, 187, 38},  // #b8bb26
		Amber:        rgb{250, 189, 47},  // #fabd2f
		Red:          rgb{251, 73, 52},   // #fb4934
		Purple:       rgb{211, 134, 155}, // #d3869b
		TipBlue:      rgb{182, 214, 202},
		TipGreen:     rgb{218, 224, 108},
		TipAmber:     rgb{255, 218, 122},
		TipRed:       rgb{255, 132, 112},
		BgActivePill: rgb{40, 40, 40}, // #282828
		BgWorkPill:   rgb{48, 52, 50},
		BgAlertPill:  rgb{66, 36, 26},
		BgSwapPill:   rgb{38, 48, 30},
		BgChipPill:   rgb{32, 32, 32},
	},
	"nord": {
		Name:         "nord",
		Category:     ThemeCategoryDark,
		Description:  "Arctic frost blues & muted polar slate",
		Text:         rgb{236, 239, 244}, // #eceff4
		Muted:        rgb{216, 222, 233}, // #d8dee9
		Dim:          rgb{126, 142, 170}, // #7e8eaa
		Track:        rgb{67, 76, 94},    // #434c5e
		Orange:       rgb{208, 135, 112}, // #d08770
		Cyan:         rgb{136, 192, 208}, // #88c0d0
		Blue:         rgb{129, 161, 193}, // #81a1c1
		Green:        rgb{163, 190, 140}, // #a3be8c
		Amber:        rgb{235, 203, 139}, // #ebcb8b
		Red:          rgb{191, 97, 106},  // #bf616a
		Purple:       rgb{180, 142, 173}, // #b48ead
		TipBlue:      rgb{182, 212, 235},
		TipGreen:     rgb{198, 222, 178},
		TipAmber:     rgb{248, 226, 178},
		TipRed:       rgb{228, 146, 154},
		BgActivePill: rgb{46, 52, 64}, // #2e3440
		BgWorkPill:   rgb{52, 62, 82},
		BgAlertPill:  rgb{72, 46, 48},
		BgSwapPill:   rgb{42, 62, 54},
		BgChipPill:   rgb{38, 43, 54},
	},
	"dracula": {
		Name:         "dracula",
		Category:     ThemeCategoryDark,
		Description:  "High-contrast midnight purple & electric green",
		Text:         rgb{248, 248, 242}, // #f8f8f2
		Muted:        rgb{189, 194, 222},
		Dim:          rgb{98, 114, 164},  // #6272a4
		Track:        rgb{68, 71, 90},    // #44475a
		Orange:       rgb{255, 184, 108}, // #ffb86c
		Cyan:         rgb{139, 233, 253}, // #8be9fd
		Blue:         rgb{139, 233, 253},
		Green:        rgb{80, 250, 123},  // #50fa7b
		Amber:        rgb{241, 250, 140}, // #f1fa8c
		Red:          rgb{255, 85, 85},   // #ff5555
		Purple:       rgb{189, 147, 249}, // #bd93f9
		TipBlue:      rgb{194, 245, 255},
		TipGreen:     rgb{152, 255, 180},
		TipAmber:     rgb{250, 255, 186},
		TipRed:       rgb{255, 148, 148},
		BgActivePill: rgb{40, 42, 54}, // #282a36
		BgWorkPill:   rgb{48, 52, 74},
		BgAlertPill:  rgb{74, 38, 38},
		BgSwapPill:   rgb{28, 52, 42},
		BgChipPill:   rgb{33, 35, 45},
	},
	"rose-pine": {
		Name:         "rose-pine",
		Category:     ThemeCategoryDark,
		Description:  "Soho twilight plum with muted rose & foam teal",
		Text:         rgb{224, 222, 244}, // #e0def4
		Muted:        rgb{144, 140, 170}, // #908caa
		Dim:          rgb{110, 106, 134}, // #6e6a86
		Track:        rgb{64, 61, 82},    // #403d52
		Orange:       rgb{235, 188, 186}, // #ebbcba
		Cyan:         rgb{156, 207, 216}, // #9ccfd8
		Blue:         rgb{49, 116, 143},  // #31748f
		Green:        rgb{156, 207, 216}, // #9ccfd8
		Amber:        rgb{246, 193, 119}, // #f6c177
		Red:          rgb{235, 111, 146}, // #eb6f92
		Purple:       rgb{196, 167, 231}, // #c4a7e7
		TipBlue:      rgb{116, 178, 204},
		TipGreen:     rgb{198, 234, 240},
		TipAmber:     rgb{255, 222, 165},
		TipRed:       rgb{255, 165, 190},
		BgActivePill: rgb{31, 29, 46}, // #1f1d2e
		BgWorkPill:   rgb{38, 35, 58}, // #26233a
		BgAlertPill:  rgb{71, 37, 54},
		BgSwapPill:   rgb{29, 50, 56},
		BgChipPill:   rgb{25, 23, 36}, // #191724
	},
	"kanagawa": {
		Name:         "kanagawa",
		Category:     ThemeCategoryDark,
		Description:  "Ink-wash indigo with sumi gold & spring moss",
		Text:         rgb{220, 215, 186}, // #dcd7ba
		Muted:        rgb{166, 166, 156}, // #a6a69c
		Dim:          rgb{114, 113, 105}, // #727169
		Track:        rgb{84, 84, 109},   // #54546d
		Orange:       rgb{255, 160, 102}, // #ffa066
		Cyan:         rgb{127, 180, 202}, // #7fb4ca
		Blue:         rgb{126, 156, 216}, // #7e9cd8
		Green:        rgb{152, 187, 108}, // #98bb6c
		Amber:        rgb{230, 195, 132}, // #e6c384
		Red:          rgb{228, 104, 118}, // #e46876
		Purple:       rgb{149, 127, 184}, // #957fb8
		TipBlue:      rgb{174, 198, 245},
		TipGreen:     rgb{188, 218, 148},
		TipAmber:     rgb{248, 220, 168},
		TipRed:       rgb{248, 152, 162},
		BgActivePill: rgb{42, 42, 55}, // #2a2a37
		BgWorkPill:   rgb{45, 53, 76},
		BgAlertPill:  rgb{76, 40, 48},
		BgSwapPill:   rgb{36, 53, 42},
		BgChipPill:   rgb{31, 31, 40}, // #1f1f28
	},
	"everforest": {
		Name:         "everforest",
		Category:     ThemeCategoryDark,
		Description:  "Calm mossy forest green & soft parchment ink",
		Text:         rgb{211, 198, 170}, // #d3c6aa
		Muted:        rgb{157, 169, 160}, // #9da9a0
		Dim:          rgb{122, 132, 120}, // #7a8478
		Track:        rgb{79, 88, 94},    // #4f585e
		Orange:       rgb{230, 152, 117}, // #e69875
		Cyan:         rgb{131, 192, 146}, // #83c092
		Blue:         rgb{127, 187, 179}, // #7fbbb3
		Green:        rgb{167, 192, 128}, // #a7c080
		Amber:        rgb{219, 188, 127}, // #dbbc7f
		Red:          rgb{230, 126, 128}, // #e67e80
		Purple:       rgb{214, 153, 182}, // #d699b6
		TipBlue:      rgb{174, 218, 212},
		TipGreen:     rgb{198, 220, 162},
		TipAmber:     rgb{242, 215, 165},
		TipRed:       rgb{248, 168, 170},
		BgActivePill: rgb{52, 63, 68}, // #343f44
		BgWorkPill:   rgb{58, 73, 76},
		BgAlertPill:  rgb{84, 55, 58},
		BgSwapPill:   rgb{50, 69, 58},
		BgChipPill:   rgb{45, 53, 59}, // #2d353b
	},
	"one-dark": {
		Name:         "one-dark",
		Category:     ThemeCategoryDark,
		Description:  "Classic Atom charcoal with balanced cyan & coral",
		Text:         rgb{171, 178, 191}, // #abb2bf
		Muted:        rgb{130, 137, 151}, // #828997
		Dim:          rgb{92, 99, 112},   // #5c6370
		Track:        rgb{62, 68, 81},    // #3e4451
		Orange:       rgb{209, 154, 102}, // #d19a66
		Cyan:         rgb{86, 182, 194},  // #56b6c2
		Blue:         rgb{97, 175, 239},  // #61afef
		Green:        rgb{152, 195, 121}, // #98c379
		Amber:        rgb{229, 192, 123}, // #e5c07b
		Red:          rgb{224, 108, 117}, // #e06c75
		Purple:       rgb{198, 120, 221}, // #c678dd
		TipBlue:      rgb{154, 208, 252},
		TipGreen:     rgb{188, 224, 162},
		TipAmber:     rgb{247, 218, 160},
		TipRed:       rgb{246, 154, 161},
		BgActivePill: rgb{44, 49, 60}, // #2c313c
		BgWorkPill:   rgb{42, 58, 82},
		BgAlertPill:  rgb{81, 47, 52},
		BgSwapPill:   rgb{37, 61, 46},
		BgChipPill:   rgb{33, 37, 43}, // #21252b
	},
	"solarized-dark": {
		Name:         "solarized-dark",
		Category:     ThemeCategoryDark,
		Description:  "Precision Ethan Schoonover dark teal base",
		Text:         rgb{238, 232, 213}, // #eee8d5
		Muted:        rgb{147, 161, 161}, // #93a1a1
		Dim:          rgb{101, 123, 131}, // #657b83
		Track:        rgb{7, 54, 66},     // #073642
		Orange:       rgb{203, 75, 22},   // #cb4b16
		Cyan:         rgb{42, 161, 152},  // #2aa198
		Blue:         rgb{38, 139, 210},  // #268bd2
		Green:        rgb{133, 153, 0},   // #859900
		Amber:        rgb{181, 137, 0},   // #b58900
		Red:          rgb{220, 50, 47},   // #dc322f
		Purple:       rgb{108, 113, 196}, // #6c71c4
		TipBlue:      rgb{102, 180, 240},
		TipGreen:     rgb{174, 196, 48},
		TipAmber:     rgb{222, 174, 42},
		TipRed:       rgb{248, 108, 102},
		BgActivePill: rgb{7, 54, 66}, // #073642
		BgWorkPill:   rgb{10, 66, 84},
		BgAlertPill:  rgb{74, 35, 28},
		BgSwapPill:   rgb{12, 63, 52},
		BgChipPill:   rgb{0, 43, 54}, // #002b36
	},
	"github-dark": {
		Name:         "github-dark",
		Category:     ThemeCategoryDark,
		Description:  "Crisp GitHub Primer dark slate & clear status tones",
		Text:         rgb{230, 237, 243}, // #e6edf3
		Muted:        rgb{139, 148, 158}, // #8b949e
		Dim:          rgb{110, 118, 129}, // #6e7681
		Track:        rgb{48, 54, 61},    // #30363d
		Orange:       rgb{255, 166, 87},  // #ffa657
		Cyan:         rgb{121, 192, 255}, // #79c0ff
		Blue:         rgb{88, 166, 255},  // #58a6ff
		Green:        rgb{63, 185, 80},   // #3fb950
		Amber:        rgb{210, 153, 34},  // #d29922
		Red:          rgb{248, 81, 73},   // #f85149
		Purple:       rgb{188, 140, 255}, // #bc8cff
		TipBlue:      rgb{150, 202, 255},
		TipGreen:     rgb{120, 224, 134},
		TipAmber:     rgb{242, 192, 84},
		TipRed:       rgb{255, 138, 132},
		BgActivePill: rgb{22, 27, 34}, // #161b22
		BgWorkPill:   rgb{27, 42, 65},
		BgAlertPill:  rgb{73, 33, 35},
		BgSwapPill:   rgb{18, 45, 32},
		BgChipPill:   rgb{13, 17, 23}, // #0d1117
	},
	"cyberpunk": {
		Name:         "cyberpunk",
		Category:     ThemeCategoryDark,
		Description:  "Electric synthwave neon cyan, laser mint & hot pink",
		Text:         rgb{240, 246, 255}, // #f0f6ff
		Muted:        rgb{154, 167, 214}, // #9aa7d6
		Dim:          rgb{108, 111, 156}, // #6c6f9c
		Track:        rgb{55, 44, 92},    // #372c5c
		Orange:       rgb{255, 158, 44},  // #ff9e2c
		Cyan:         rgb{0, 240, 255},   // #00f0ff
		Blue:         rgb{77, 157, 255},  // #4d9dff
		Green:        rgb{57, 255, 136},  // #39ff88
		Amber:        rgb{255, 230, 0},   // #ffe600
		Red:          rgb{255, 42, 133},  // #ff2a85
		Purple:       rgb{199, 125, 255}, // #c77dff
		TipBlue:      rgb{152, 200, 255},
		TipGreen:     rgb{148, 255, 190},
		TipAmber:     rgb{255, 245, 128},
		TipRed:       rgb{255, 122, 180},
		BgActivePill: rgb{26, 19, 54}, // #1a1336
		BgWorkPill:   rgb{18, 45, 74},
		BgAlertPill:  rgb{74, 18, 48},
		BgSwapPill:   rgb{13, 54, 41},
		BgChipPill:   rgb{18, 13, 38}, // #120d26
	},
}
