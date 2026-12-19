package quickbooks

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

var panelRe = regexp.MustCompile(`<section class="card panel" id="panel-([a-z-]+)"`)

// drawnPanels lists the panel ids a page draws, in order.
func drawnPanels(body string) string {
	var ids []string
	for _, m := range panelRe.FindAllStringSubmatch(body, len(body)) {
		ids = append(ids, m[firstGroup])
	}
	return strings.Join(ids, " ")
}

func render(t *testing.T, name string, d any) string {
	t.Helper()
	var b bytes.Buffer
	if err := pages.ExecuteTemplate(&b, name+".html", d); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// Every layout page the manifest declares is a screen, and every panel has a body.
func TestLayoutPagesHaveScreens(t *testing.T) {
	want := map[string]bool{"books": true, "setup": true, "matter": true}
	if len(declared()) != len(want) {
		t.Fatalf("manifest pages %v", declared())
	}
	for id, p := range declared() {
		if !want[id] || pages.Lookup(id+".html") == nil {
			t.Fatalf("layout page %s has no screen", id)
		}
		if len(p.Panels) < two {
			t.Errorf("layout page %s has fewer than two panels", id)
		}
		for _, panel := range p.Panels {
			if pages.Lookup(id+"."+panel.ID) == nil {
				t.Errorf("panel %s of %s has no template", panel.ID, id)
			}
		}
	}
}

// With no core to ask (or no token) each screen draws the manifest's order, with no bar;
// the matter totals start hidden, so the matter tab looks as it did.
func TestLayoutFallbackDrawsDeclaredOrder(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/books?context=ctx-1", nil)
	for _, s := range []*Server{New(Config{}), New(Config{Core: "http://127.0.0.1:1", Token: "t"})} {
		v := Viewer{Token: "ctx-1", Roles: []string{"accountant"}}
		books := render(t, "books", s.withLayout(r, v, BooksView{Base: Base{Context: "ctx-1"}, Connection: "connected", Status: "exceptions"}))
		if got := drawnPanels(books); got != "status filter rows books" || strings.Contains(books, "page-setups") {
			t.Fatalf("books fallback %q: %s", got, books)
		}
		matter := render(t, "matter", s.withLayout(r, v, MatterView{Base: Base{Context: "ctx-1"}}))
		if got := drawnPanels(matter); got != "records" {
			t.Fatalf("matter fallback %q", got)
		}
	}
}

// A screen draws only the panels this viewer and state have: a viewer who can't act
// gets no reset, and an unconnected company no mapping, accounts or items.
func TestLayoutDropsPanelsNotDrawn(t *testing.T) {
	s := New(Config{})
	r := httptest.NewRequest(http.MethodGet, "/setup", nil)
	v := Viewer{Token: "ctx-1"}
	if got := drawnPanels(render(t, "setup", s.withLayout(r, v, SetupView{}))); got != "connection trust" {
		t.Fatalf("accountant setup %q", got)
	}
	if got := drawnPanels(render(t, "setup", s.withLayout(r, v, SetupView{CanAct: true}))); got != "connection trust defaults reset" {
		t.Fatalf("admin setup %q", got)
	}
	note := render(t, "books", s.withLayout(r, v, BooksView{Base: Base{Note: "The QuickBooks books view is for admins and accountants."}}))
	if drawnPanels(note) != "" || !strings.Contains(note, "for admins and accountants") {
		t.Fatalf("books note: %s", note)
	}
}

// fakeLayoutCore keeps one viewer's panel order for the books page, as the core does.
type fakeLayoutCore struct {
	mu     sync.Mutex
	order  []string
	hidden map[string]bool
}

func (f *fakeLayoutCore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	base := "/api/v1/modules/" + ID + "/layout-pages/books"
	if r.Header.Get("Authorization") != "Bearer mod-token" || r.Header.Get("X-Togavsu-Context-Token") != "ctx-1" {
		http.Error(w, `{"code":"forbidden"}`, http.StatusForbidden)
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == base:
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, base+"/panels/"):
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, base+"/panels/"), "/")
		raw, _ := io.ReadAll(r.Body)
		var in struct{ Past string }
		_ = json.Unmarshal(raw, &in)
		panel, op := parts[zero], parts[one]
		switch op {
		case modulekit.PanelHide:
			f.hidden[panel] = true
		case modulekit.PanelUp:
			var out []string
			for _, id := range f.order {
				if id == panel {
					continue
				}
				if id == in.Past {
					out = append(out, panel)
				}
				out = append(out, id)
			}
			f.order = out
		}
	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"code":"not_found","message":"no such page"}`))
		return
	}
	a := modulekit.LayoutArrangement{Page: modulekit.LayoutPageID(ID, "books"), Title: "QuickBooks", SetupLimit: suffixChars, CanSave: true,
		Options: []modulekit.LayoutSetup{{ID: modulekit.LayoutStandard, Name: "Standard layout"}}}
	for i, id := range f.order {
		a.Panels = append(a.Panels, modulekit.LayoutPanel{ID: id, Title: id, Column: "main", Hidden: f.hidden[id], Order: i})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(a)
}

// A Customize button posts to the module's layout handler, which asks the core as the
// viewer; the screen then draws the core's new order with the setup bar.
func TestLayoutPanelOpRoundTrip(t *testing.T) {
	fc := &fakeLayoutCore{order: []string{"status", "filter", "rows", "books"}, hidden: map[string]bool{}}
	core := httptest.NewServer(fc)
	defer core.Close()
	s := New(Config{Core: core.URL, Token: "mod-token"})
	v := Viewer{Token: "ctx-1", Roles: []string{"accountant"}}
	draw := func(query string) string {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "/books?"+query, nil)
		return render(t, "books", s.withLayout(r, v, BooksView{Base: Base{Context: "ctx-1", CSRF: "csrf-1"}, Status: "exceptions"}))
	}
	body := draw("")
	if got := drawnPanels(body); got != "status filter rows books" || !strings.Contains(body, `class="page-setups"`) ||
		!strings.Contains(body, `href="`+modulekit.CoreStylesheet+`"`) || strings.Contains(body, "Move up") {
		t.Fatalf("standard screen %q: %s", got, body)
	}
	body = draw("edit=1")
	if !strings.Contains(body, `aria-label="Move up: filter"`) || !strings.Contains(body, `name="csrf" value="csrf-1"`) ||
		!strings.Contains(body, `action="/m/quickbooks/layout/panel"`) {
		t.Fatalf("customize screen: %s", body)
	}
	post := func(form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		form.Set("context", "ctx-1")
		form.Set("page", "books")
		form.Set("back", "/m/quickbooks/books?context=ctx-1")
		r := httptest.NewRequest(http.MethodPost, "/layout/panel", strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	w := post(url.Values{"panel": {"books"}, "op": {"up"}, "past": {"rows"}, "edit": {"1"}})
	if loc := w.Header().Get("Location"); w.Code != http.StatusSeeOther || !strings.HasPrefix(loc, "/m/quickbooks/books?") {
		t.Fatalf("move: %d %s", w.Code, loc)
	}
	if got := drawnPanels(draw("")); got != "status filter books rows" {
		t.Fatalf("after move %q", got)
	}
	post(url.Values{"panel": {"filter"}, "op": {"hide"}})
	if got := drawnPanels(draw("")); got != "status books rows" {
		t.Fatalf("after hide %q", got)
	}
}
