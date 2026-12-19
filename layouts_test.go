package quickbooks

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu-quickbooks/internal/wire"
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

// fakeToken is a test-only token, made fresh for each run so no token is written in code.
func fakeToken(t *testing.T) string {
	t.Helper()
	b := make([]byte, suffixChars*two)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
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
	ctx := fakeToken(t)
	r := httptest.NewRequest(http.MethodGet, "/books?context="+ctx, nil)
	for _, s := range []*Server{New(Config{}), New(Config{Core: "http://127.0.0.1:1", Token: fakeToken(t)})} {
		v := Viewer{Token: ctx, Roles: []string{"accountant"}}
		books := render(t, "books", s.withLayout(r, v, BooksView{Base: Base{Context: ctx}, Connection: "connected", Status: "exceptions"}))
		if got := drawnPanels(books); got != "status filter rows books" || strings.Contains(books, "page-setups") {
			t.Fatalf("books fallback %q: %s", got, books)
		}
		matter := render(t, "matter", s.withLayout(r, v, MatterView{Base: Base{Context: ctx}}))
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
	v := Viewer{Token: fakeToken(t)}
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

// fakeLayoutCore keeps one viewer's panel order for the books page, as the core does. It
// verifies the viewer's context token, and records each layout call for the agent
// endpoint tests. refuse, when set, is the problem it answers every layout call with.
type fakeLayoutCore struct {
	mu       sync.Mutex
	module   string
	viewer   string
	order    []string
	hidden   map[string]bool
	calls    []string
	bodies   []string
	refuse   int
	problem  string
	writeAck bool
	verify   int
	side     map[string]bool
	keys     []string
}

func (f *fakeLayoutCore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	base := "/api/v1/modules/" + ID + "/layout-pages/books"
	if r.Header.Get("Authorization") != "Bearer "+f.module || r.Header.Get("X-Togavsu-Context-Token") != f.viewer {
		http.Error(w, `{"code":"forbidden"}`, http.StatusForbidden)
		return
	}
	if r.URL.Path == "/api/v1/modules/"+ID+"/context-tokens/verify" {
		if f.verify != zero {
			http.Error(w, `{"code":"internal"}`, f.verify)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"viewer_user_id":"user-staff","roles":["staff"]}`))
		return
	}
	raw, _ := io.ReadAll(r.Body)
	f.keys = append(f.keys, r.Header.Get("Idempotency-Key"))
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	f.bodies = append(f.bodies, string(raw))
	if f.refuse != zero {
		w.WriteHeader(f.refuse)
		_, _ = w.Write([]byte(f.problem))
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == base:
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, base+"/panels/"):
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, base+"/panels/"), "/")
		var in struct{ Past string }
		_ = json.Unmarshal(raw, &in)
		panel, op := parts[zero], parts[one]
		switch op {
		case modulekit.PanelHide:
			f.hidden[panel] = true
		case modulekit.PanelSide:
			f.side[panel] = true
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
	case r.Method != http.MethodGet && strings.HasPrefix(r.URL.Path, base+"/"):
	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"code":"not_found","message":"no such page"}`))
		return
	}
	if f.writeAck && r.Method != http.MethodGet {
		_, _ = w.Write([]byte(`{"acknowledged":true}`))
		return
	}
	a := modulekit.LayoutArrangement{Page: modulekit.LayoutPageID(ID, "books"), Title: "QuickBooks", SetupLimit: suffixChars, CanSave: true,
		Options: []modulekit.LayoutSetup{{ID: modulekit.LayoutStandard, Name: "Standard layout"}}}
	for i, id := range f.order {
		col := "main"
		if f.side[id] {
			col = "side"
		}
		a.Panels = append(a.Panels, modulekit.LayoutPanel{ID: id, Title: id, Column: col, Side: f.side[id], Hidden: f.hidden[id], Order: i})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(a)
}

// newLayoutCore starts a fake core for the books page and a module that uses it.
func newLayoutCore(t *testing.T) (*fakeLayoutCore, *Server) {
	t.Helper()
	fc := &fakeLayoutCore{module: fakeToken(t), viewer: fakeToken(t), order: []string{"status", "filter", "rows", "books"}, hidden: map[string]bool{}, side: map[string]bool{}}
	core := httptest.NewServer(fc)
	t.Cleanup(core.Close)
	return fc, New(Config{Core: core.URL, Token: fc.module})
}

// A Customize button posts to the module's layout handler, which asks the core as the
// viewer; the screen then draws the core's new order with the setup bar.
func TestLayoutPanelOpRoundTrip(t *testing.T) {
	fc, s := newLayoutCore(t)
	ctx, csrf := fc.viewer, fakeToken(t)
	v := Viewer{Token: ctx, Roles: []string{"accountant"}}
	draw := func(query string) string {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "/books?status=failed&done=Retried.&"+query, nil)
		r.Header.Set(modulekit.FrameSessionCSRFHeader, csrf)
		return render(t, "books", s.withLayout(r, v, BooksView{Base: Base{Context: ctx, CSRF: csrf}, Status: "failed"}))
	}
	body := draw("")
	if got := drawnPanels(body); got != "status filter rows books" || !strings.Contains(body, `class="page-setups"`) ||
		!strings.Contains(body, `href="`+modulekit.CoreStylesheet+`"`) || strings.Contains(body, "Move up") {
		t.Fatalf("standard screen %q: %s", got, redact(body))
	}
	body = draw("edit=1")
	// The forms carry the frame's csrf, and return to the same rows without the old notice.
	if !strings.Contains(body, `aria-label="Move up: filter"`) || !strings.Contains(body, `name="csrf" value="`+csrf+`"`) ||
		!strings.Contains(body, `action="/m/quickbooks/layout/panel"`) || !strings.Contains(body, `status=failed`) || strings.Contains(body, "done=") {
		t.Fatalf("customize screen: %s", redact(body))
	}
	post := func(form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		form.Set("context", ctx)
		form.Set("page", "books")
		form.Set("back", "/m/quickbooks/books?context="+ctx)
		r := httptest.NewRequest(http.MethodPost, "/layout/panel", strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	w := post(url.Values{"panel": {"books"}, "op": {"up"}, "past": {"rows"}, "edit": {"1"}})
	if loc := w.Header().Get("Location"); w.Code != http.StatusSeeOther || !strings.HasPrefix(loc, "/m/quickbooks/books?") {
		t.Fatalf("move: %d %s", w.Code, redact(loc))
	}
	if got := drawnPanels(draw("")); got != "status filter books rows" {
		t.Fatalf("after move %q", got)
	}
	post(url.Values{"panel": {"filter"}, "op": {"hide"}})
	if got := drawnPanels(draw("")); got != "status books rows" {
		t.Fatalf("after hide %q", got)
	}
}

// redact hides context tokens and csrf values in a test failure's message.
func redact(s string) string { return secretParam.ReplaceAllString(s, "$1=REDACTED") }

var secretParam = regexp.MustCompile(`(context|csrf)(=|" value=")[^&"\s]*`)

// drawBooks draws the books tab for viewer token tok from request r.
func drawBooks(t *testing.T, s *Server, r *http.Request, tok string) string {
	t.Helper()
	v := Viewer{Token: tok, Roles: []string{"accountant"}}
	return render(t, "books", s.withLayout(r, v, BooksView{Base: Base{Context: tok}, Status: "exceptions"}))
}

// The screen asks for the layout as the viewer it verified: another token in the address
// is replaced, so the setup bar and its forms are that viewer's.
func TestLayoutUsesTheVerifiedToken(t *testing.T) {
	fc, s := newLayoutCore(t)
	other := fakeToken(t)
	r := httptest.NewRequest(http.MethodGet, "/books?status=exceptions&context="+other, nil)
	r.Header.Set(wire.ContextHeader, fc.viewer)
	body := drawBooks(t, s, r, fc.viewer)
	if !strings.Contains(body, `class="page-setups"`) || strings.Contains(body, other) || !strings.Contains(body, fc.viewer) {
		t.Fatal("the layout was not read as the verified viewer")
	}
}

// A layout form carrying a context token other than the one the core verified is
// refused before any change, whether the other token is in the header, the address or
// the form.
func TestLayoutFormsRefuseMixedTokens(t *testing.T) {
	fc, s := newLayoutCore(t)
	other := fakeToken(t)
	for _, c := range []struct{ header, query, form string }{
		{fc.viewer, "", other},
		{"", fc.viewer, other},
		{fc.viewer, other, fc.viewer},
	} {
		path := "/layout/panel"
		if c.query != "" {
			path += "?context=" + c.query
		}
		form := url.Values{"context": {c.form}, "page": {"books"}, "panel": {"filter"}, "op": {"hide"}, "back": {"/m/quickbooks/books"}}
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if c.header != "" {
			r.Header.Set(wire.ContextHeader, c.header)
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != http.StatusForbidden || len(fc.calls) != zero {
			t.Fatalf("mixed tokens: %d, core calls %v", w.Code, fc.calls)
		}
	}
	// A token the core won't verify is 401, with no change.
	form := url.Values{"context": {other}, "page": {"books"}, "panel": {"filter"}, "op": {"hide"}, "back": {"/m/quickbooks/books"}}
	r := httptest.NewRequest(http.MethodPost, "/layout/panel", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized || len(fc.calls) != zero {
		t.Fatalf("unverified form: %d %v", w.Code, fc.calls)
	}
}

// A core that takes the connection and never answers doesn't hold the screen: after
// layoutWait it draws the manifest's order with no setup bar.
func TestLayoutReadIsBounded(t *testing.T) {
	stop := make(chan struct{})
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-stop:
		}
	}))
	t.Cleanup(core.Close)
	t.Cleanup(func() { close(stop) })
	s := New(Config{Core: core.URL, Token: fakeToken(t)})
	r := httptest.NewRequest(http.MethodGet, "/books", nil)
	start := time.Now()
	body := drawBooks(t, s, r, fakeToken(t))
	if took := time.Since(start); took > layoutWait+time.Duration(two)*second {
		t.Fatalf("the screen waited %s for the layout", took)
	}
	if got := drawnPanels(body); got != "status filter rows books" || strings.Contains(body, `class="page-setups"`) {
		t.Fatalf("stalled core drew %q", got)
	}
}

// With no shown panel in the main column, the side panels still sit in the side column:
// the empty main column is drawn first so the grid keeps them on the side.
func TestLayoutSideOnlyScreen(t *testing.T) {
	fc, s := newLayoutCore(t)
	fc.hidden["status"], fc.hidden["filter"], fc.hidden["rows"] = true, true, true
	fc.side["books"] = true
	body := drawBooks(t, s, httptest.NewRequest(http.MethodGet, "/books", nil), fc.viewer)
	main := strings.Index(body, `<div class="matter-main"></div>`)
	side := strings.Index(body, `<div class="matter-side">`)
	books := strings.Index(body, `id="panel-books"`)
	if main < zero || side < main || books < side || strings.Contains(body, "matter-grid one") {
		t.Fatalf("side-only screen: %q", drawnPanels(body))
	}
}

// A core answer with no panels, or for another page, is not usable: the screen draws
// the declared order with no bar instead of an empty screen.
func TestLayoutUnusableAnswerFallsBack(t *testing.T) {
	for name, answer := range map[string]modulekit.LayoutArrangement{
		"no panels":  {Page: modulekit.LayoutPageID(ID, "books")},
		"other page": {Page: modulekit.LayoutPageID(ID, "setup"), Panels: []modulekit.LayoutPanel{{ID: "connection", Column: "main"}}},
	} {
		t.Run(name, func(t *testing.T) {
			core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(answer)
			}))
			t.Cleanup(core.Close)
			s := New(Config{Core: core.URL, Token: fakeToken(t)})
			body := drawBooks(t, s, httptest.NewRequest(http.MethodGet, "/books", nil), fakeToken(t))
			if got := drawnPanels(body); got != "status filter rows books" || strings.Contains(body, `class="page-setups"`) {
				t.Fatalf("drew %q, bar shown %v", got, strings.Contains(body, `class="page-setups"`))
			}
		})
	}
}
