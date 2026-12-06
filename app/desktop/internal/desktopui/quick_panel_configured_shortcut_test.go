package desktopui

import (
	"runtime"
	"slices"
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/uniclipboard/unic/internal/desktopkeys"
	config "github.com/uniclipboard/unic/internal/localconfig"
)

func TestQuickPanelEmptyHistoryShowsConfiguredShortcut(t *testing.T) {
	defaultKeys := "Ctrl+Alt+V"
	if runtime.GOOS == "darwin" {
		defaultKeys = "Ctrl+⌘V"
	}
	for _, tc := range []struct {
		name      string
		usePreset bool
		preset    string
		custom    map[string][]string
		want      string
	}{
		{name: "default", want: defaultKeys},
		{name: "windows_clipboard_key", usePreset: true, preset: "Win+V", want: "Win+V"},
		{name: "one_custom_binding", custom: map[string][]string{desktopkeys.TogglePanel: {"ctrl+shift+j"}}, want: "Ctrl+Shift+J"},
		{name: "two_custom_bindings", custom: map[string][]string{desktopkeys.TogglePanel: {"ctrl+shift+j", "ctrl+alt+k ctrl+alt+l"}}, want: "Ctrl+Shift+J / Ctrl+Alt+K Ctrl+Alt+L"},
		{name: "explicit_empty_override", custom: map[string][]string{desktopkeys.TogglePanel: {}}},
		{name: "disabled_preset", usePreset: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.preset == "Win+V" && runtime.GOOS != "windows" {
				t.Skip("Win+V is a Windows preset")
			}
			p := newQuickResultAccessFixture(t, nil, "zh-CN").panel
			settings := &p.live.d.live.config.Config.Desktop
			settings.QuickPanelShortcut = config.Default().Desktop.QuickPanelShortcut
			if tc.usePreset {
				settings.QuickPanelShortcut = tc.preset
			}
			settings.Shortcuts = tc.custom
			tt := ui.NewTester(p.panel, qpPanelWidth, qpPanelHeight)
			checkQuickPanelConfiguredHint(t, tt, "还没有剪贴板历史", tc.want)
		})
	}
}

func TestQuickPanelEmptyHistoryUsesUpdatedShortcut(t *testing.T) {
	p := newQuickResultAccessFixture(t, nil, "zh-CN").panel
	settings := &p.live.d.live.config.Config.Desktop
	settings.QuickPanelShortcut = "Ctrl+Alt+V"
	tt := ui.NewTester(p.panel, qpPanelWidth, qpPanelHeight)
	checkQuickPanelConfiguredHint(t, tt, "还没有剪贴板历史", "Ctrl+Alt+V")

	// Repaint with the next settings snapshot, as supplied when a view opens.
	settings.QuickPanelShortcut = "Ctrl+`"
	tt.Frame()
	checkQuickPanelConfiguredHint(t, tt, "还没有剪贴板历史", "Ctrl+`")
	if tt.HasText("Ctrl+Alt+V") {
		t.Fatal("previous shortcut is still visible")
	}
	settings.QuickPanelShortcut = ""
	tt.Frame()
	checkQuickPanelConfiguredHint(t, tt, "还没有剪贴板历史", "")
}

func TestQuickPanelShortcutHintOnlyOnEmptyHistory(t *testing.T) {
	for _, tc := range []struct {
		name, title string
		setup       func(*quickPanelState)
	}{
		{"search", "没有匹配“未找到”的内容", func(p *quickPanelState) { p.query = "未找到" }},
		{"filter", "没有符合条件的内容", func(p *quickPanelState) { p.favoriteOnly = true }},
		{"read_failure", "无法完成搜索。请稍后重试。", func(p *quickPanelState) { p.live.d.live.readError = "无法完成搜索。请稍后重试。" }},
		{"disconnected", "同步服务未响应", func(p *quickPanelState) { p.mode = "disconnected" }},
		{"no_config_source", "还没有剪贴板历史", func(p *quickPanelState) { p.live = nil; p.language = "zh-CN" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newQuickResultAccessFixture(t, nil, "zh-CN").panel
			p.live.d.live.config.Config.Desktop.QuickPanelShortcut = "Ctrl+Alt+V"
			tc.setup(p)
			if p.live != nil {
				p.live.d.live.key = p.live.d.liveQueryKey()
			}
			tt := ui.NewTester(p.panel, qpPanelWidth, qpPanelHeight)
			checkQuickPanelConfiguredHint(t, tt, tc.title, "")
			if (tc.name == "search" || tc.name == "filter") && !tt.HasText("试试其他关键词或筛选条件") {
				t.Fatal("the no-results guidance is missing")
			}
		})
	}
}

func checkQuickPanelConfiguredHint(t *testing.T, tt *ui.Tester, title, keys string) {
	t.Helper()
	if !tt.HasText(title) {
		t.Errorf("missing empty-state title %q", title)
	}
	if tt.HasText("随时唤起") || tt.HasText("Ctrl+Ctrl+V") {
		t.Error("the synthetic shortcut is still visible")
	}
	if keys == "" {
		if tt.HasText("已设为打开快捷面板的快捷键") || tt.HasText("Ctrl+Alt+V") {
			t.Error("a configured opening shortcut is visible in this state")
		}
		return
	}
	if want := keys + " 已设为打开快捷面板的快捷键"; !slices.Contains(tt.Texts(), want) {
		t.Errorf("missing configured shortcut hint %q", want)
	}
}
