package desktopui

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/uniclipboard/unic/engine"
	api "github.com/uniclipboard/unic/internal/localapi"
	config "github.com/uniclipboard/unic/internal/localconfig"
)

func TestQuickPanelSQLiteSearchRemovesOnlySelectedHistory(t *testing.T) {
	const (
		query = "unicneedle"
		title = "unicneedle same copied text"
		other = "unrelated clipboard record"
	)
	db, err := engine.New(t.Context(), engine.Options{DataDir: t.TempDir(), MigrationMode: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	seed := func(record, body string, ms int64) engine.HistoryID {
		t.Helper()
		result, err := db.ImportHistory(t.Context(), engine.HistoryImportRequest{
			Source: "panel-test", RecordID: record, CreatedAtMs: ms,
			Content: engine.ContentInput{Representations: []engine.RepresentationInput{{
				MIME: engine.MimeText, Size: int64(len(body)), Reader: strings.NewReader(body),
			}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return result.HistoryID
	}
	now := time.Now().UnixMilli()
	secondID := seed("older", title, now-2)
	firstID := seed("newer", title, now-1)
	controlID := seed("unmatched", other, now)
	selected, err := db.GetItem(t.Context(), secondID)
	if err != nil {
		t.Fatal(err)
	}

	transport := sqlitePanelTransport{db: db, searches: make(chan engine.HistorySearchQuery, 4)}
	client := api.NewClient("unused")
	client.WrapTransport(func(http.RoundTripper) http.RoundTripper { return historySendTransport(transport.send) })
	ctx, cancel := context.WithCancel(t.Context())
	live := &liveState{
		ctx: ctx, client: client, loaded: true, nextRefresh: time.Now().Add(time.Hour),
		jobs: make(chan func(context.Context) func(), 1), results: make(chan func(), 16),
		details:       map[string]entry{},
		catalogueBase: map[string][]engine.HistorySearchCandidate{},
	}
	t.Cleanup(func() {
		cancel()
		live.stopWake()
	})
	live.config.Config.Desktop.Language = "zh-CN"
	d := &viewState{live: live, options: map[string]bool{}}
	panel := &quickPanelState{theme: "light", mode: "history", visible: true, keyboard: true, hovered: -1, live: &quickLive{d: d}}
	live.queryOverride = panel.searchQuery
	live.key = d.liveQueryKey()
	tt := ui.NewTester(panel.panel, qpPanelWidth, qpPanelHeight)

	waitForPage := func(want ...engine.HistoryID) {
		t.Helper()
		deadline := time.NewTimer(5 * time.Second)
		defer deadline.Stop()
		for live.loading {
			select {
			case apply := <-live.results:
				apply()
			case <-deadline.C:
				t.Fatal("timed out waiting for the quick-panel history page")
			}
		}
		tt.Frame()
		if live.readError != "" {
			t.Fatalf("history page failed: %s", live.readError)
		}
		got := make([]engine.HistoryID, len(panel.rows))
		for i, row := range panel.rows {
			got[i] = engine.HistoryID(row.id)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("panel history IDs = %v, want %v", got, want)
		}
		select {
		case gotQuery := <-transport.searches:
			if !slices.Equal(gotQuery.TextTerms, []string{query}) {
				t.Fatalf("search terms = %v, want the panel query", gotQuery.TextTerms)
			}
		default:
			t.Fatal("expected a real history search for the displayed page")
		}
	}

	tt.Type(query)
	tt.Advance(350 * time.Millisecond)
	waitForPage(firstID, secondID)
	first := quickResultAccess(t, tt, "历史："+title+"，第 1 项")
	second := quickResultAccess(t, tt, "历史："+title+"，第 2 项")
	if first.Bounds.Y >= second.Bounds.Y {
		t.Fatal("accessible rows are out of order")
	}
	tt.Key(0, ui.KeyDown)
	if active := panel.active(); active == nil || active.id != string(secondID) {
		t.Fatal("the second row did not select its HistoryID")
	}
	if err := tt.Click("操作"); err != nil {
		t.Fatal(err)
	}
	width, height := panel.satelliteSize()
	if err := ui.NewTester(panel.satellite, width, height).Click("从本机历史移除"); err != nil {
		t.Fatal(err)
	}
	select {
	case job := <-live.jobs:
		job(ctx)()
	default:
		t.Fatal("removal did not reach the action queue")
	}
	if want := []engine.DeleteItemRequest{{ID: secondID, ExpectedRevision: selected.Revision}}; !slices.Equal(transport.removals, want) {
		t.Fatalf("removal requests = %+v, want %+v", transport.removals, want)
	}
	if d.notice != "已删除" || live.message != "" {
		t.Fatalf("removal did not succeed: %s", live.message)
	}

	tt.Frame()
	waitForPage(firstID)
	quickResultAccess(t, tt, "历史："+title)
	if _, ok := tt.AccessByRole(ui.RoleButton, "历史："+title+"，第 1 项"); ok {
		t.Fatal("the remaining row still has a disambiguation suffix")
	}
	page, err := db.ListHistory(t.Context(), engine.ListHistoryRequest{Limit: 3})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 2 || page.Items[0].ID != controlID || page.Items[1].ID != firstID {
		t.Fatal("the database did not retain exactly the unmatched record and the first result")
	}
}

// Only the transport is substituted. Search, history reads and deletion operate
// on the same isolated Engine database used by the panel throughout the test.
type sqlitePanelTransport struct {
	db       *engine.Engine
	searches chan engine.HistorySearchQuery
	removals []engine.DeleteItemRequest // Only used by the inline mutation job.
}

func (s *sqlitePanelTransport) send(r *http.Request) (*http.Response, error) {
	ctx := r.Context()
	switch r.Method + " " + r.URL.Path {
	case "POST /v1/history/search":
		var in engine.HistorySearchRequest
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			return nil, err
		}
		page, err := s.db.SearchHistory(ctx, in)
		if err != nil {
			return nil, err
		}
		out := api.HistorySearchPage{HistoryRevision: page.HistoryRevision, IndexIncomplete: page.IndexIncomplete}
		for _, hit := range page.Hits {
			out.Hits = append(out.Hits, api.HistorySearchHit{Item: sqlitePanelItem(hit.Item), Preview: hit.Preview})
		}
		select {
		case s.searches <- in.Query:
		default:
			return nil, fmt.Errorf("too many panel history search requests")
		}
		return sqlitePanelJSON(out)
	case "GET /v1/history":
		page, err := s.db.ListHistory(ctx, engine.ListHistoryRequest{Limit: 1})
		if err != nil {
			return nil, err
		}
		return sqlitePanelJSON(api.HistoryPage{Revision: page.HistoryRevision})
	case "GET /v1/status":
		return sqlitePanelJSON(api.Status{})
	case "GET /v1/config":
		var saved config.State
		saved.Config.Desktop.Language = "zh-CN"
		return sqlitePanelJSON(saved)
	case "GET /v1/history/tags", "GET /v1/candidates":
		return sqlitePanelJSON([]string{})
	case "GET /v1/actions", "POST /v1/history/search/candidates":
		return sqlitePanelJSON(struct{}{})
	}
	path, ok := strings.CutPrefix(r.URL.Path, "/v1/history/")
	if ok {
		id := engine.HistoryID(path)
		switch {
		case r.Method == http.MethodDelete && !strings.Contains(path, "/"):
			revision, err := strconv.ParseUint(r.URL.Query().Get("revision"), 10, 64)
			if err != nil {
				return nil, err
			}
			request := engine.DeleteItemRequest{ID: id, ExpectedRevision: revision}
			s.removals = append(s.removals, request)
			if err := s.db.DeleteItem(ctx, request); err != nil {
				return nil, err
			}
			return sqlitePanelJSON(map[string]bool{"ok": true})
		case r.Method == http.MethodGet && !strings.Contains(path, "/"):
			item, err := s.db.GetItem(ctx, id)
			if err != nil {
				return nil, err
			}
			return sqlitePanelJSON(sqlitePanelItem(item))
		case r.Method == http.MethodGet && strings.HasSuffix(path, "/content") && r.URL.Query().Get("part") == "0":
			return s.textContent(ctx, engine.HistoryID(strings.TrimSuffix(path, "/content")))
		}
	}
	return &http.Response{StatusCode: http.StatusNotFound, Body: http.NoBody}, nil
}

func (s *sqlitePanelTransport) textContent(ctx context.Context, id engine.HistoryID) (*http.Response, error) {
	handle, err := s.db.RetainHistoryContent(ctx, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = s.db.ReleaseContent(context.Background(), handle.LeaseID) }()
	if len(handle.Content.Parts) != 1 {
		return nil, fmt.Errorf("expected one text representation in the fixture")
	}
	part := handle.Content.Parts[0]
	reader, err := s.db.ReadContent(ctx, handle.LeaseID, part.ID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = reader.Close() }()
	body, err := io.ReadAll(reader)
	if err != nil {
		return nil, err
	}
	return &http.Response{
		StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{part.MIME}},
		ContentLength: int64(len(body)), Body: io.NopCloser(bytes.NewReader(body)),
	}, nil
}

func sqlitePanelItem(item engine.HistoryItem) api.HistoryItem {
	out := api.HistoryItem{
		ID: string(item.ID), Revision: item.Revision, Kind: string(item.Kind), Origin: string(item.Origin.Kind),
		CreatedAt: item.CreatedAtMs, UpdatedAt: item.UpdatedAtMs, TotalBytes: item.TotalBytes,
	}
	for _, part := range item.Parts {
		out.Parts = append(out.Parts, api.HistoryPart{
			Kind: string(part.Kind), MIME: part.MIME, Size: part.Size, Available: part.Available,
		})
	}
	return out
}

func sqlitePanelJSON(value any) (*http.Response, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(data))}, nil
}
