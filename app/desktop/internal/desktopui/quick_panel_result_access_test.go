package desktopui

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/uniclipboard/unic/engine"
	api "github.com/uniclipboard/unic/internal/localapi"
)

type quickResultAccessFixture struct {
	panel    *quickPanelState
	store    map[string]entry
	requests []string
}

func newQuickResultAccessFixture(t *testing.T, rows []entry, language string) *quickResultAccessFixture {
	t.Helper()
	f := &quickResultAccessFixture{store: make(map[string]entry, len(rows))}
	for _, row := range rows {
		f.store[row.id] = row
	}
	client := api.NewClient("unused")
	client.WrapTransport(func(http.RoundTripper) http.RoundTripper {
		return historySendTransport(func(r *http.Request) (*http.Response, error) {
			f.requests = append(f.requests, r.Method+" "+r.URL.RequestURI())
			id, ok := strings.CutPrefix(r.URL.Path, "/v1/history/")
			if r.Method != http.MethodDelete || !ok {
				return &http.Response{StatusCode: http.StatusNotFound, Body: http.NoBody}, nil
			}
			delete(f.store, id)
			return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody}, nil
		})
	})
	live := &liveState{
		ctx:           t.Context(),
		client:        client,
		loaded:        true,
		jobs:          make(chan func(context.Context) func(), 1),
		catalogueBase: map[string][]engine.HistorySearchCandidate{},
	}
	live.config.Config.Desktop.Language = language
	d := &viewState{live: live}
	f.panel = &quickPanelState{theme: "light", mode: "history", visible: true, keyboard: true, hovered: -1, live: &quickLive{d: d}}
	live.queryOverride = f.panel.searchQuery
	live.key = d.liveQueryKey()
	f.refresh(rows)
	return f
}

func (f *quickResultAccessFixture) refresh(rows []entry) {
	d := f.panel.live.d
	d.entries = rows
	d.live.appliedSerial++
	d.live.catalogueBaseSerial = d.live.appliedSerial
	d.live.nextRefresh = time.Now().Add(time.Hour)
	f.panel.live.poll(f.panel)
}

func (f *quickResultAccessFixture) removeFromMenu(t *testing.T, id string) {
	t.Helper()
	p := f.panel
	if selected := p.active(); selected == nil || selected.id != id || p.menu != "main" {
		t.Fatalf("action menu is not bound to %q", id)
	}
	live := p.live.d.live
	// Feed the selected record's metadata only while executing the menu.
	// Rendering the synthetic rows does not schedule content reads.
	live.items = map[string]api.HistoryItem{id: {ID: id, Revision: 7}}
	width, height := p.satelliteSize()
	menu := ui.NewTester(p.satellite, width, height)
	if err := menu.Click("从本机历史移除"); err != nil {
		t.Fatal(err)
	}
	select {
	case job := <-live.jobs:
		job(t.Context())()
	default:
		t.Fatal("delete did not reach the live action queue")
	}
	live.items = nil
	want := []string{"DELETE /v1/history/" + id + "?revision=7"}
	if !slices.Equal(f.requests, want) {
		t.Fatalf("requests = %v, want %v", f.requests, want)
	}
}

func quickResultAccess(t *testing.T, tt *ui.Tester, label string) ui.AccessInfo {
	t.Helper()
	row, ok := tt.AccessByRole(ui.RoleButton, label)
	count := 0
	for _, info := range tt.AccessAll() {
		if info.Role == ui.RoleButton && info.Name == label {
			count++
		}
	}
	if !ok || count != 1 {
		t.Fatalf("accessible result %q matched %d rows, want one", label, count)
	}
	return row
}

func sameQuickResultPair() []entry {
	rows := testQuickEntries(2, "result")
	rows[0].title, rows[0].text = "会议记录", "同一份合成正文"
	otherID := rows[1].id
	rows[1] = rows[0]
	rows[1].id = otherID
	return rows
}

func TestQuickPanelRepeatedResultNamesSelectDistinctHistoryIDs(t *testing.T) {
	for _, target := range []int{0, 1} {
		t.Run(fmt.Sprint(target+1), func(t *testing.T) {
			rows := sameQuickResultPair()
			f := newQuickResultAccessFixture(t, rows, "zh-CN")
			tt := ui.NewTester(f.panel.panel, qpPanelWidth, qpPanelHeight)
			first := quickResultAccess(t, tt, "历史：会议记录，第 1 项")
			second := quickResultAccess(t, tt, "历史：会议记录，第 2 项")
			if first.Bounds.Y >= second.Bounds.Y {
				t.Fatal("accessibility numbering must follow the row order")
			}
			bounds := []ui.Rect{first.Bounds, second.Bounds}[target]
			tt.RightClickAt(bounds.X+bounds.W/2, bounds.Y+bounds.H/2)
			f.removeFromMenu(t, rows[target].id)

			remaining := rows[1-target]
			if len(f.store) != 1 || f.store[remaining.id].text != remaining.text {
				t.Fatal("removal changed the same-text entry with a different ID")
			}
			f.refresh([]entry{remaining})
			tt.Frame()
			quickResultAccess(t, tt, "历史：会议记录")
		})
	}
}

func TestQuickPanelRepeatedResultKeepsSelectedIDOnRefresh(t *testing.T) {
	rows := sameQuickResultPair()
	f := newQuickResultAccessFixture(t, rows, "zh-CN")
	p := f.panel
	tt := ui.NewTester(p.panel, qpPanelWidth, qpPanelHeight)
	tt.Key(0, ui.KeyDown)
	if selected := p.active(); selected == nil || selected.id != rows[1].id {
		t.Fatal("keyboard navigation did not select the second history ID")
	}

	f.refresh([]entry{rows[1], rows[0]})
	tt.Frame()
	first := quickResultAccess(t, tt, "历史：会议记录，第 1 项")
	second := quickResultAccess(t, tt, "历史：会议记录，第 2 项")
	if first.Bounds.Y >= second.Bounds.Y || p.selected != 0 || p.active().id != rows[1].id {
		t.Fatal("refresh must update position while preserving the selected history ID")
	}
	if err := tt.Click("操作"); err != nil {
		t.Fatal(err)
	}
	f.removeFromMenu(t, rows[1].id)
}

func TestQuickPanelRepeatedResultNamesUseLoadedListPositions(t *testing.T) {
	rows := testQuickEntries(14, "unique")
	pair := sameQuickResultPair()
	rows[8], rows[9] = pair[0], pair[1]
	f := newQuickResultAccessFixture(t, rows, "en")
	tt := ui.NewTester(f.panel.panel, qpPanelWidth, qpPanelHeight)
	quickResultAccess(t, tt, "History: unique item 00")
	tt.Scroll(qpPanelWidth/2, qpPanelHeight/2, 0, 260)
	tt.Frame()
	ninth := quickResultAccess(t, tt, "History: 会议记录, item 9")
	tenth := quickResultAccess(t, tt, "History: 会议记录, item 10")
	if ninth.Bounds.Y >= tenth.Bounds.Y || tenth.Bounds.Y+tenth.Bounds.H > qpPanelHeight-34 {
		t.Fatalf("tenth result must be in the scrolled viewport: %+v", tenth.Bounds)
	}
}

func TestQuickPanelRepeatedResultNameDoesNotShadowLiteralTitle(t *testing.T) {
	rows := sameQuickResultPair()
	other := testQuickEntries(1, "literal")[0]
	other.title = "会议记录，第 2 项"
	f := newQuickResultAccessFixture(t, append(rows, other), "zh-CN")
	tt := ui.NewTester(f.panel.panel, qpPanelWidth, qpPanelHeight)
	quickResultAccess(t, tt, "历史：会议记录，第 1 项")
	quickResultAccess(t, tt, "第 2 项：历史：会议记录")
	quickResultAccess(t, tt, "历史：会议记录，第 2 项")
}

func TestQuickPanelRepeatedResultsKeepActionsAndResetSelection(t *testing.T) {
	rows := sameQuickResultPair()
	p := newQuickDemo("light", "history")
	p.language = "zh-CN"
	p.entries = []qpEntry{
		{id: rows[0].id, title: rows[0].title, text: rows[0].text, kind: "文本"},
		{id: rows[1].id, title: rows[1].title, text: rows[1].text, kind: "文本"},
	}
	p.applySearch()
	tt := ui.NewTester(p.panel, qpPanelWidth, qpPanelHeight)
	tt.Key(0, ui.KeyDown)
	if selected := p.active(); selected == nil || selected.id != rows[1].id {
		t.Fatal("expected the second history ID before the action")
	}
	p.runAction("favorite")
	if p.entries[0].favorite || !p.entries[1].favorite {
		t.Fatal("favorite must only apply to the selected history ID")
	}
	p.runAction("copy")
	if len(p.effects) != 1 || p.effects[0].Action != "copy" || p.effects[0].Entry != rows[1].id {
		t.Fatal("copy must only use the selected history ID")
	}
	tt.Frame()
	if err := tt.Click("重新唤起"); err != nil {
		t.Fatal(err)
	}
	if selected := p.active(); selected == nil || selected.id != rows[0].id {
		t.Fatal("reopening must select the first result")
	}

	tt.Key(0, ui.KeyDown)
	p.entries[1].text = "separate result"
	p.query = "separate"
	p.applySearch()
	tt.Frame()
	if selected := p.active(); selected == nil || selected.id != rows[1].id || p.selected != 0 {
		t.Fatal("a new search must select its first result")
	}
	quickResultAccess(t, tt, "历史：会议记录")
}
