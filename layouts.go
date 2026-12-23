package quickbooks

import (
	"bytes"
	"context"
	"html/template"
	"net/http"
	"net/url"
	"sync"

	"github.com/CharitonMedia/togavsu-quickbooks/internal/wire"
	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

// Screen layouts (PRD 8.6). The books tab, the setup tab and the matter tab are layout
// pages in the manifest (layout_pages). The core keeps each person's arrangement of a
// page's panels and their saved setups; the screen asks for it as the viewer and draws its
// panels in that order, with the core's setup bar and Customize buttons. Staff,
// paralegals, attorneys, accountants and admins all arrange screens the same way. A layout
// never changes who sees what: each panel shows only what the screen showed before.
//
// When the core can't be reached, or the module has no token, the screen draws its panels
// in the order the manifest declares, with no setup bar, so the screen never breaks.

// layoutAction is the frame address the layout form handler is mounted at.
const layoutAction = "/m/" + ID + "/layout"

// screenLayout is a screen's arrangement as its templates use it.
type screenLayout struct {
	v    modulekit.LayoutView
	live bool
}

// Bar is the setup bar, empty when the core gave no arrangement.
func (l *screenLayout) Bar() template.HTML {
	if !l.live {
		return ""
	}
	return l.v.Bar()
}

// Editing reports whether the screen is in Customize mode.
func (l *screenLayout) Editing() bool { return l.live && l.v.Editing }

// layoutOf is the screen's layout, for drawPanels.
func (b Base) layoutOf() *screenLayout { return b.Layout }

func (s *Server) layoutClient() modulekit.LayoutClient {
	hc := http.Client{}
	if s.c.HTTP != nil {
		hc = *s.c.HTTP
	}
	hc.Transport = idempotencyTransport{base: hc.Transport}
	return modulekit.LayoutClient{Core: s.c.Core, Token: s.c.Token, Module: ID, HTTP: &hc}
}

// idempotencyKey carries an agent's Idempotency-Key from a layout endpoint to the core.
type idempotencyKey struct{}

// idempotencyTransport sends the caller's Idempotency-Key, when the request's context
// holds one, with each layout call, so an agent that retries a change gets the core's
// first answer back and the change is made once.
type idempotencyTransport struct{ base http.RoundTripper }

func (t idempotencyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	if key, _ := req.Context().Value(idempotencyKey{}).(string); key != "" {
		req = req.Clone(req.Context())
		req.Header.Set("Idempotency-Key", key)
	}
	return base.RoundTrip(req)
}

// layoutRoutes mounts the setup bar's and Customize buttons' forms (modulekit).
func (s *Server) layoutRoutes(m *http.ServeMux) {
	m.Handle("/layout/", s.layoutForms(modulekit.LayoutFormHandler(s.layoutClient())))
}

// layoutForms checks a layout form's viewer before the kit makes the change: the core
// must verify the context token, and every token the request carries (header, address
// and form field) must be that one, so the change is checked and made as one person.
// The kit then makes the change and sends the frame back with that token.
func (s *Server) layoutForms(kit http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			kit.ServeHTTP(w, r)
			return
		}
		if err := r.ParseForm(); err != nil {
			http.Error(w, "the form could not be read", http.StatusBadRequest)
			return
		}
		v, err := s.viewer(r)
		if err != nil {
			status, msg := viewerErrStatus(err)
			http.Error(w, msg, status)
			return
		}
		for _, tok := range []string{r.Header.Get(wire.ContextHeader), r.URL.Query().Get(modulekit.ContextParam), r.PostForm.Get(modulekit.ContextParam)} {
			if tok != "" && tok != v.Token {
				http.Error(w, "the form's context token is not the one this request was checked with", http.StatusForbidden)
				return
			}
		}
		r.PostForm.Set(modulekit.ContextParam, v.Token)
		kit.ServeHTTP(w, r)
	})
}

// withLayout gives a screen's data its layout. Panels the screen doesn't draw for this
// viewer or this state leave the view, so Move up and Move down pass only drawn panels.
func (s *Server) withLayout(r *http.Request, v Viewer, data any) any {
	switch d := data.(type) {
	case BooksView:
		if d.Note == "" {
			d.Layout = s.layoutFor(r, v, "books")
		}
		return d
	case SetupView:
		var drop []string
		if len(d.Checks) == zero && d.ChartProblem == "" {
			drop = append(drop, "mapping")
		}
		if len(d.Missing) == zero && !d.CanAct {
			drop = append(drop, "defaults")
		}
		if !d.CanAct {
			drop = append(drop, "reset")
		}
		if len(d.Accounts) == zero {
			drop = append(drop, "accounts")
		}
		if len(d.Items) == zero {
			drop = append(drop, "items")
		}
		d.Layout = s.layoutFor(r, v, "setup", drop...)
		return d
	case MatterView:
		d.Layout = s.layoutFor(r, v, "matter")
		return d
	}
	return data
}

// usableArrangement reports an arrangement of page that names at least one panel.
func usableArrangement(a modulekit.LayoutArrangement, page string) bool {
	return a.Page == modulekit.LayoutPageID(ID, page) && len(a.Panels) > zero
}

// layoutFor asks the core for the viewer's arrangement of page, or uses the manifest's.
func (s *Server) layoutFor(r *http.Request, v Viewer, page string, drop ...string) *screenLayout {
	l := &screenLayout{}
	if v.Token != "" && s.c.Token != "" {
		// Only the layout read waits at most layoutWait; the screen's data is read already.
		ctx, cancel := context.WithTimeout(r.Context(), layoutWait)
		defer cancel()
		r2 := r.Clone(ctx)
		q := r.URL.Query()
		// The kit reads the token from the address. It must be the token the screen
		// verified (v.Token, header first), never another one the address carries.
		q.Set(modulekit.ContextParam, v.Token)
		// The return address keeps the screen's state (status, month, matter_id) but
		// not the last action's notice, so a layout change doesn't show it again.
		q.Del("done")
		r2.URL.RawQuery = q.Encode()
		lv, err := modulekit.LayoutViewFor(r2, s.layoutClient(), page, layoutAction)
		switch {
		case err == nil && usableArrangement(lv.Arrangement, page):
			l.v, l.live = lv, true
		case err == nil:
			// An answer with no panels, or for another page, would leave the screen
			// without its panels: draw the declared order with no bar instead.
			s.log.Printf("layout of %s: the core's answer has no usable arrangement", page)
		case modulekit.Code(err) != "not_found":
			s.log.Printf("layout of %s: %v", page, err)
		}
	}
	if !l.live {
		l.v = modulekit.LayoutView{Page: page, Arrangement: declaredArrangement(page)}
	}
	if len(drop) > zero {
		gone := map[string]bool{}
		for _, id := range drop {
			gone[id] = true
		}
		var keep []modulekit.LayoutPanel
		for _, p := range l.v.Arrangement.Panels {
			if !gone[p.ID] {
				keep = append(keep, p)
			}
		}
		l.v.Arrangement.Panels = keep
	}
	return l
}

// declared are the manifest's layout pages by id.
var declared = sync.OnceValue(func() map[string]modulekit.LayoutPage {
	out := map[string]modulekit.LayoutPage{}
	raw, err := packageFS.ReadFile("package/" + modulekit.ManifestFile)
	if err != nil {
		return out
	}
	m, err := modulekit.ParseManifest(raw)
	if err != nil {
		return out
	}
	for _, p := range m.LayoutPages {
		out[p.ID] = p
	}
	return out
})

// declaredArrangement is a page as the manifest declares it: the standard layout.
func declaredArrangement(page string) modulekit.LayoutArrangement {
	p := declared()[page]
	a := modulekit.LayoutArrangement{Page: modulekit.LayoutPageID(ID, page), Title: p.Title}
	first := ""
	if len(p.Tabs) > zero {
		first = p.Tabs[zero].ID
	}
	order := map[bool]int{}
	for _, side := range []bool{false, true} {
		for _, dp := range p.Panels {
			if dp.Side != side {
				continue
			}
			tab := dp.Tab
			if tab == "" {
				tab = first
			}
			col := "main"
			if side {
				col = "side"
			}
			a.Panels = append(a.Panels, modulekit.LayoutPanel{ID: dp.ID, Title: dp.Title, Tab: tab, Column: col,
				Side: side, Hidden: dp.Hidden, Order: order[side]})
			order[side]++
		}
	}
	return a
}

// The page templates draw panels through drawPanelsFn, set at start, because the
// templates' set (pages) is what drawPanels runs each panel's body with.
var drawPanelsFn func(d any, screen string) (template.HTML, error)

func init() { drawPanelsFn = drawPanels }

// drawPanels draws a screen's panels: the main column (empty when only the side has
// panels), the side column when it has panels, and in Customize the hidden panels' list. Each panel's body is the template
// "<screen>.<panel>" run on the screen's data.
func drawPanels(d any, screen string) (template.HTML, error) {
	h, ok := d.(interface{ layoutOf() *screenLayout })
	if !ok || h.layoutOf() == nil {
		return "", nil
	}
	l := h.layoutOf()
	main, side := l.v.Column("", false), l.v.Column("", true)
	var b bytes.Buffer
	grid := "matter-grid"
	if len(side) == zero {
		grid += " one"
	}
	b.WriteString(`<div class="` + grid + ` layout-grid">`)
	for _, col := range []struct {
		class  string
		panels []modulekit.LayoutPanel
	}{{"matter-main", main}, {"matter-side", side}} {
		// The main column is drawn even with no panels when the side has some, so the
		// grid keeps the side panels in the side column.
		if len(col.panels) == zero && (col.class != "matter-main" || len(side) == zero) {
			continue
		}
		b.WriteString(`<div class="` + col.class + `">`)
		for _, p := range col.panels {
			b.WriteString(`<section class="card panel" id="panel-` + url.PathEscape(p.ID) + `"><div class="panel-head"><h2>` +
				template.HTMLEscapeString(p.Title) + `</h2>`)
			if l.live {
				b.WriteString(string(l.v.Buttons(p.ID)))
			}
			b.WriteString(`</div>`)
			if err := pages.ExecuteTemplate(&b, screen+"."+p.ID, d); err != nil {
				return "", err
			}
			b.WriteString(`</section>`)
		}
		b.WriteString(`</div>`)
	}
	b.WriteString(`</div>`)
	if l.Editing() {
		b.WriteString(string(l.v.HiddenPanels("")))
	}
	return template.HTML(b.String()), nil
}
