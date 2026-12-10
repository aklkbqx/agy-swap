package hud

var extraPalettes = map[string]ThemePalette{
	"catppuccin-latte": {
		Name:         "catppuccin-latte",
		Category:     ThemeCategoryLight,
		Description:  "Soft daytime Catppuccin cream with deep legible ink",
		Text:         rgb{76, 79, 105},   // #4c4f69
		Muted:        rgb{108, 111, 133}, // #6c6f85
		Dim:          rgb{140, 143, 161}, // #8c8fa1
		Track:        rgb{204, 208, 218}, // #ccd0da
		Orange:       rgb{254, 100, 11},  // #fe640b
		Cyan:         rgb{4, 165, 229},   // #04a5e5
		Blue:         rgb{30, 102, 245},  // #1e66f5
		Green:        rgb{64, 160, 43},   // #40a02b
		Amber:        rgb{223, 142, 29},  // #df8e1d
		Red:          rgb{210, 15, 57},   // #d20f39
		Purple:       rgb{136, 57, 239},  // #8839ef
		TipBlue:      rgb{16, 72, 196},
		TipGreen:     rgb{38, 120, 24},
		TipAmber:     rgb{176, 104, 12},
		TipRed:       rgb{168, 8, 42},
		BgActivePill: rgb{230, 233, 239}, // #e6e9ef
		BgWorkPill:   rgb{220, 230, 249},
		BgAlertPill:  rgb{248, 223, 226},
		BgSwapPill:   rgb{221, 241, 223},
		BgChipPill:   rgb{239, 241, 245}, // #eff1f5
	},
	"solarized-light": {
		Name:         "solarized-light",
		Category:     ThemeCategoryLight,
		Description:  "Warm Solarized cream paper with calibrated accents",
		Text:         rgb{7, 54, 66},     // #073642
		Muted:        rgb{88, 110, 117},  // #586e75
		Dim:          rgb{131, 148, 150}, // #839496
		Track:        rgb{214, 206, 183}, // #d6ceb7
		Orange:       rgb{203, 75, 22},   // #cb4b16
		Cyan:         rgb{42, 161, 152},  // #2aa198
		Blue:         rgb{38, 139, 210},  // #268bd2
		Green:        rgb{133, 153, 0},   // #859900
		Amber:        rgb{181, 137, 0},   // #b58900
		Red:          rgb{220, 50, 47},   // #dc322f
		Purple:       rgb{108, 113, 196}, // #6c71c4
		TipBlue:      rgb{22, 102, 168},
		TipGreen:     rgb{96, 115, 0},
		TipAmber:     rgb{142, 104, 0},
		TipRed:       rgb{178, 30, 28},
		BgActivePill: rgb{238, 232, 213}, // #eee8d5
		BgWorkPill:   rgb{223, 234, 240},
		BgAlertPill:  rgb{245, 223, 217},
		BgSwapPill:   rgb{227, 235, 216},
		BgChipPill:   rgb{243, 238, 223},
	},
	"github-light": {
		Name:         "github-light",
		Category:     ThemeCategoryLight,
		Description:  "Clean high-contrast Primer light palette",
		Text:         rgb{31, 35, 40},    // #1f2328
		Muted:        rgb{89, 99, 110},   // #59636e
		Dim:          rgb{129, 139, 152}, // #818b98
		Track:        rgb{208, 215, 222}, // #d0d7de
		Orange:       rgb{188, 76, 0},    // #bc4c00
		Cyan:         rgb{9, 105, 218},   // #0969da
		Blue:         rgb{9, 105, 218},   // #0969da
		Green:        rgb{26, 127, 55},   // #1a7f37
		Amber:        rgb{154, 103, 0},   // #9a6700
		Red:          rgb{207, 34, 46},   // #cf222e
		Purple:       rgb{130, 80, 223},  // #8250df
		TipBlue:      rgb{5, 74, 168},
		TipGreen:     rgb{17, 99, 41},
		TipAmber:     rgb{120, 78, 0},
		TipRed:       rgb{164, 14, 38},
		BgActivePill: rgb{234, 238, 242}, // #eaeef2
		BgWorkPill:   rgb{221, 244, 255}, // #ddf4ff
		BgAlertPill:  rgb{255, 235, 233}, // #ffebe9
		BgSwapPill:   rgb{218, 251, 225}, // #dafbe1
		BgChipPill:   rgb{246, 248, 250}, // #f6f8fa
	},
	"rose-pine-dawn": {
		Name:         "rose-pine-dawn",
		Category:     ThemeCategoryLight,
		Description:  "Warm ivory paper with dusty rose & slate pine",
		Text:         rgb{87, 82, 121},   // #575279
		Muted:        rgb{121, 117, 147}, // #797593
		Dim:          rgb{152, 147, 165}, // #9893a5
		Track:        rgb{223, 218, 217}, // #dfdad9
		Orange:       rgb{215, 130, 126}, // #d7827e
		Cyan:         rgb{40, 105, 131},  // #286983
		Blue:         rgb{86, 148, 159},  // #56949f
		Green:        rgb{40, 105, 131},  // #286983
		Amber:        rgb{234, 157, 52},  // #ea9d34
		Red:          rgb{180, 99, 122},  // #b4637a
		Purple:       rgb{144, 122, 169}, // #907aa9
		TipBlue:      rgb{48, 108, 120},
		TipGreen:     rgb{24, 78, 100},
		TipAmber:     rgb{188, 118, 24},
		TipRed:       rgb{142, 66, 88},
		BgActivePill: rgb{242, 233, 225}, // #f2e9e1
		BgWorkPill:   rgb{228, 238, 240},
		BgAlertPill:  rgb{247, 226, 231},
		BgSwapPill:   rgb{227, 239, 236},
		BgChipPill:   rgb{250, 244, 237}, // #faf4ed
	},
	"colorblind-dark": {
		Name:         "colorblind-dark",
		Category:     ThemeCategorySpecial,
		Description:  "Okabe-Ito colorblind-safe dark palette (blue/teal/vermilion)",
		Text:         rgb{242, 244, 248}, // #f2f4f8
		Muted:        rgb{180, 188, 200}, // #b4bcc8
		Dim:          rgb{125, 135, 150}, // #7d8796
		Track:        rgb{60, 68, 82},    // #3c4452
		Orange:       rgb{230, 159, 0},   // #e69f00
		Cyan:         rgb{86, 180, 233},  // #56b4e9
		Blue:         rgb{0, 114, 178},   // #0072b2
		Green:        rgb{0, 158, 115},   // #009e73
		Amber:        rgb{240, 228, 66},  // #f0e442
		Red:          rgb{213, 94, 0},    // #d55e00
		Purple:       rgb{204, 121, 167}, // #cc79a7
		TipBlue:      rgb{110, 178, 232},
		TipGreen:     rgb{86, 214, 170},
		TipAmber:     rgb{255, 248, 148},
		TipRed:       rgb{255, 146, 68},
		BgActivePill: rgb{28, 34, 45}, // #1c222d
		BgWorkPill:   rgb{23, 48, 70},
		BgAlertPill:  rgb{70, 38, 20},
		BgSwapPill:   rgb{20, 56, 45},
		BgChipPill:   rgb{22, 27, 36}, // #161b24
	},
	"colorblind-light": {
		Name:         "colorblind-light",
		Category:     ThemeCategorySpecial,
		Description:  "Okabe-Ito colorblind-safe light palette (high contrast)",
		Text:         rgb{24, 28, 36},    // #181c24
		Muted:        rgb{75, 85, 99},    // #4b5563
		Dim:          rgb{115, 125, 140}, // #737d8c
		Track:        rgb{212, 218, 227}, // #d4dae3
		Orange:       rgb{196, 123, 0},   // #c47b00
		Cyan:         rgb{0, 114, 178},   // #0072b2
		Blue:         rgb{0, 90, 141},    // #005a8d
		Green:        rgb{0, 122, 90},    // #007a5a
		Amber:        rgb{181, 137, 0},   // #b58900
		Red:          rgb{199, 74, 0},    // #c74a00
		Purple:       rgb{158, 71, 123},  // #9e477b
		TipBlue:      rgb{0, 62, 102},
		TipGreen:     rgb{0, 92, 66},
		TipAmber:     rgb{136, 100, 0},
		TipRed:       rgb{154, 52, 0},
		BgActivePill: rgb{234, 238, 244}, // #eaeef4
		BgWorkPill:   rgb{220, 236, 248},
		BgAlertPill:  rgb{250, 228, 216},
		BgSwapPill:   rgb{216, 240, 232},
		BgChipPill:   rgb{243, 246, 250}, // #f3f6fa
	},
	"terminal": {
		Name:         "terminal",
		Category:     ThemeCategorySpecial,
		Description:  "Adaptive ANSI-16 colors inheriting your terminal's own palette",
		ANSI16:       true,
		Text:         rgb{39, 0, 1},
		Muted:        rgb{90, 0, 2},
		Dim:          rgb{90, 0, 3},
		Track:        rgb{90, 0, 4},
		Orange:       rgb{33, 0, 5},
		Cyan:         rgb{36, 0, 6},
		Blue:         rgb{34, 0, 7},
		Green:        rgb{32, 0, 8},
		Amber:        rgb{33, 0, 9},
		Red:          rgb{31, 0, 10},
		Purple:       rgb{35, 0, 11},
		TipBlue:      rgb{94, 0, 12},
		TipGreen:     rgb{92, 0, 13},
		TipAmber:     rgb{93, 0, 14},
		TipRed:       rgb{91, 0, 15},
		BgActivePill: rgb{0, 0, 16},
		BgWorkPill:   rgb{0, 0, 17},
		BgAlertPill:  rgb{0, 0, 18},
		BgSwapPill:   rgb{0, 0, 19},
		BgChipPill:   rgb{0, 0, 20},
	},
	"mono": {
		Name:         "mono",
		Category:     ThemeCategorySpecial,
		Description:  "Minimalist monochrome grayscale",
		Mono:         true,
		Text:         rgb{238, 238, 242},
		Muted:        rgb{176, 178, 186},
		Dim:          rgb{116, 118, 126},
		Track:        rgb{64, 66, 74},
		Orange:       rgb{245, 245, 248},
		Cyan:         rgb{232, 232, 236},
		Blue:         rgb{218, 218, 224},
		Green:        rgb{228, 228, 234},
		Amber:        rgb{242, 242, 246},
		Red:          rgb{255, 255, 255},
		Purple:       rgb{206, 206, 214},
		TipBlue:      rgb{255, 255, 255},
		TipGreen:     rgb{255, 255, 255},
		TipAmber:     rgb{255, 255, 255},
		TipRed:       rgb{255, 255, 255},
		BgActivePill: rgb{28, 29, 34},
		BgWorkPill:   rgb{36, 38, 44},
		BgAlertPill:  rgb{52, 52, 58},
		BgSwapPill:   rgb{34, 38, 38},
		BgChipPill:   rgb{22, 23, 27},
	},
}

var themeAliases = map[string]string{
	"tokyo-night":               "tokyo-night",
	"horizon":                   "horizon",
	"horizon-v7":                "horizon",
	"agy-swap":                  "horizon",
	"tokyo":                     "tokyo-night",
	"tokyonight":                "tokyo-night",
	"dark":                      "tokyo-night",
	"default":                   "tokyo-night",
	"catppuccin":                "catppuccin",
	"catppuccin-mocha":          "catppuccin",
	"mocha":                     "catppuccin",
	"catppuccin-frappe":         "catppuccin-frappe",
	"frappe":                    "catppuccin-frappe",
	"catppuccin-latte":          "catppuccin-latte",
	"latte":                     "catppuccin-latte",
	"gruvbox":                   "gruvbox",
	"gruvbox-dark":              "gruvbox",
	"nord":                      "nord",
	"dracula":                   "dracula",
	"rose-pine":                 "rose-pine",
	"rosepine":                  "rose-pine",
	"rose-pine-dawn":            "rose-pine-dawn",
	"rosepine-dawn":             "rose-pine-dawn",
	"dawn":                      "rose-pine-dawn",
	"kanagawa":                  "kanagawa",
	"kanagawa-wave":             "kanagawa",
	"everforest":                "everforest",
	"everforest-dark":           "everforest",
	"one-dark":                  "one-dark",
	"onedark":                   "one-dark",
	"solarized-dark":            "solarized-dark",
	"solarized":                 "solarized-dark",
	"solarized-light":           "solarized-light",
	"github-dark":               "github-dark",
	"gh-dark":                   "github-dark",
	"github-light":              "github-light",
	"gh-light":                  "github-light",
	"light":                     "github-light",
	"cyberpunk":                 "cyberpunk",
	"synthwave":                 "cyberpunk",
	"neon":                      "cyberpunk",
	"colorblind-dark":           "colorblind-dark",
	"colorblind-friendly-dark":  "colorblind-dark",
	"colorblind":                "colorblind-dark",
	"okabe-ito":                 "colorblind-dark",
	"okabe-ito-dark":            "colorblind-dark",
	"colorblind-light":          "colorblind-light",
	"colorblind-friendly-light": "colorblind-light",
	"okabe-ito-light":           "colorblind-light",
	"terminal":                  "terminal",
	"ansi":                      "terminal",
	"ansi16":                    "terminal",
	"native":                    "terminal",
	"mono":                      "mono",
	"monochrome":                "mono",
	"plain":                     "mono",
}
