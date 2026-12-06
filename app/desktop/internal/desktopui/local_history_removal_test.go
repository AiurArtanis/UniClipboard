package desktopui

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/uniclipboard/unic/app/desktop/internal/desktopkit"
	api "github.com/uniclipboard/unic/internal/localapi"
)

func TestLocalHistoryRemovalInHistoryView(t *testing.T) {
	const label = "从本机历史移除"
	for _, route := range []struct {
		name, menu string
		drawer     bool
	}{
		{name: "list context menu"},
		{name: "detail button", drawer: true},
		{name: "detail actions", menu: "更多动作", drawer: true},
	} {
		t.Run(route.name, func(t *testing.T) {
			d := newDemo("history", "light")
			d.language = "zh-CN"
			first := d.entries[1]
			other := first
			other.id = "same-text-other"
			d.entries = []entry{first, other}
			d.selectEntry(first.id)
			if route.drawer {
				d.layout, d.detailOpen, d.inspector = "grid", true, true
			} else {
				d.layout = "list"
			}

			tt := ui.NewTester(d.view, 1180, 760)
			tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 80})
			tt.Advance(350 * time.Millisecond)
			role := ui.RoleButton
			switch {
			case !route.drawer:
				target, ok := tt.AccessByRole(ui.RoleListItem, "HTTP 服务示例")
				if !ok {
					t.Fatal("history list item is missing")
				}
				tt.RightClickAt(target.Bounds.X+target.Bounds.W/2, target.Bounds.Y+target.Bounds.H/2)
				role = ui.RoleMenuItem
			case route.menu != "":
				if err := tt.Click(route.menu); err != nil {
					t.Fatal(err)
				}
				role = ui.RoleMenuItem
			}
			if role == ui.RoleMenuItem && !tt.HasText(label) {
				t.Fatal("the menu must show the local removal scope")
			}
			action, ok := tt.AccessByRole(role, label)
			if !ok || action.Disabled {
				t.Fatal("the local removal action does not have an enabled accessible name")
			}
			if role == ui.RoleButton && action.Description != label {
				t.Fatalf("the detail button tooltip must show the local scope, got %q", action.Description)
			}
			tt.ClickAt(action.Bounds.X+action.Bounds.W/2, action.Bounds.Y+action.Bounds.H/2)
			tt.Advance(250 * time.Millisecond)
			if !tt.HasText("从本机历史移除 1 条记录？") || !slices.Equal(d.confirmEntries, []string{first.id}) || len(d.entries) != 2 {
				t.Fatal("the existing confirmation must show the local scope and keep only the selected ID")
			}
			if err := tt.Click("移除"); err != nil {
				t.Fatal(err)
			}
			if len(d.entries) != 1 || d.entries[0].id != other.id || d.entries[0].text != first.text {
				t.Fatal("removing one history ID changed or removed the other entry with the same text")
			}
		})
	}
}

func TestLocalHistoryRemovalUsesSelectedID(t *testing.T) {
	t.Run("history confirmation", func(t *testing.T) {
		testLocalHistoryRemovalRequest(t, func(d *viewState) {
			d.selectEntry("second")
			d.requestDelete(d.list.Selection())
			d.selectEntry("first")
			k := desktopkit.Kit{}
			tt := ui.NewTester(func(c *ui.Context) {
				k.Apply(c)
				d.confirmDialog(c, k)
			}, 600, 450)
			if !tt.HasText("Remove from local history (1 selected)?") {
				t.Fatal("the existing confirmation must identify the local scope")
			}
			if err := tt.Click("Remove"); err != nil {
				t.Fatal(err)
			}
		})
	})
	t.Run("quick panel", func(t *testing.T) {
		testLocalHistoryRemovalRequest(t, func(d *viewState) {
			testQuickPanelLocalRemovalAction(t, d)
		})
	})
}

func testLocalHistoryRemovalRequest(t *testing.T, trigger func(*viewState)) {
	t.Helper()
	items := map[string]string{"first": "same text", "second": "same text"}
	var requests []string
	client := api.NewClient("unused")
	client.WrapTransport(func(http.RoundTripper) http.RoundTripper {
		return historySendTransport(func(r *http.Request) (*http.Response, error) {
			requests = append(requests, r.Method+" "+r.URL.RequestURI())
			switch r.Method {
			case http.MethodDelete:
				if id, ok := strings.CutPrefix(r.URL.Path, "/v1/history/"); ok {
					delete(items, id)
				}
				return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody}, nil
			default:
				return &http.Response{StatusCode: http.StatusNotFound, Body: http.NoBody}, nil
			}
		})
	})
	d := &viewState{
		language: "en",
		live: &liveState{
			ctx: t.Context(), client: client, jobs: make(chan func(context.Context) func(), 1),
			items: map[string]api.HistoryItem{
				"first": {ID: "first", Revision: 1}, "second": {ID: "second", Revision: 7},
			},
		},
	}
	trigger(d)
	select {
	case work := <-d.live.jobs:
		work(t.Context())()
	default:
		t.Fatal("the history action did not queue removal")
	}
	if !slices.Equal(requests, []string{"DELETE /v1/history/second?revision=7"}) || len(items) != 1 || items["first"] != "same text" {
		t.Fatalf("removal must target solely the selected ID and revision, got %v", requests)
	}
}

func testQuickPanelLocalRemovalAction(t *testing.T, d *viewState) {
	t.Helper()
	const label = "Remove from local history"
	p := newQuickDemo("light", "history")
	p.entries = []qpEntry{
		{id: "first", title: "same text", text: "same text", kind: "文本"},
		{id: "second", title: "same text", text: "same text", kind: "文本"},
	}
	p.applySearch()
	p.selectRow(1)
	p.live = &quickLive{d: d}

	actions := p.actions()
	at := slices.IndexFunc(actions, func(a qpAction) bool { return a.id == "delete" })
	if at < 0 || actions[at].shortcut != p.commandLabel()+"⇧⌫" {
		t.Fatal("the existing quick-panel deletion ID or shortcut changed")
	}
	p.openActions()
	width, height := p.satelliteSize()
	tt := ui.NewTester(p.satellite, width, height)
	if !tt.HasText(label) {
		t.Fatal("the quick-panel row must display the local removal scope")
	}
	if action, ok := tt.AccessByRole(ui.RoleButton, label); !ok || action.Disabled {
		t.Fatal("the quick-panel removal action does not have an enabled accessible name")
	}
	if err := tt.Click(label); err != nil {
		t.Fatal(err)
	}
}
