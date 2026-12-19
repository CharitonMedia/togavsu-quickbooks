package acceptance_test

import (
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// Screen layouts (PRD 8.6) against the real core: the books, setup and matter tabs are
// layout pages the core lists for agents, each person's arrangement is theirs, and a
// Customize button in the frame changes the drawn order.

var (
	layoutPanelRe = regexp.MustCompile(`<section class="card panel" id="panel-([a-z-]+)"`)
	layoutCSRFRe  = regexp.MustCompile(`name="csrf" value="([^"]+)"`)
	layoutBackRe  = regexp.MustCompile(`name="back" value="([^"]+)"`)
)

func layoutDrawn(body string) string {
	var ids []string
	for _, m := range layoutPanelRe.FindAllStringSubmatch(body, len(body)) {
		ids = append(ids, m[1])
	}
	return strings.Join(ids, " ")
}

func TestLayoutScreens(t *testing.T) {
	s := newSuite(t)
	listed := s.c.Staff.Must(http.StatusOK, http.MethodGet, "/api/v1/layout-pages?limit=200", nil).Body
	for _, p := range []string{"books", "setup", "matter"} {
		if !strings.Contains(listed, `"id":"`+modulekit.LayoutPageID(id, p)+`"`) {
			t.Fatalf("layout page %s not listed: %s", p, listed)
		}
	}

	acct := s.ctxFor(coretest.Accountant, "")
	books := s.get(coretest.Accountant, "/books", acct)
	if got := layoutDrawn(books.Body); books.Code != http.StatusOK || got != "status filter rows books" || !strings.Contains(books.Body, `class="page-setups"`) {
		t.Fatalf("standard books %d %q: %s", books.Code, got, redact(books.Body))
	}

	// The accountant moves the month's books up in the frame, with the frame's csrf.
	edit := s.get(coretest.Accountant, "/books?edit=1", acct)
	csrf, back := layoutCSRFRe.FindStringSubmatch(edit.Body), layoutBackRe.FindStringSubmatch(edit.Body)
	if csrf == nil || back == nil || !strings.Contains(edit.Body, "Move up") {
		t.Fatalf("customize books: %s", redact(edit.Body))
	}
	form := url.Values{"context": {acct}, "csrf": {html.UnescapeString(csrf[1])}, "page": {"books"}, "back": {html.UnescapeString(back[1])},
		"panel": {"books"}, "op": {modulekit.PanelUp}, "past": {"rows"}, "edit": {"1"}}
	if r := s.c.As(coretest.Accountant).Do("POST", "/m/"+id+"/layout/panel", form, "X-CSRF-Token", ""); r.Code != http.StatusSeeOther ||
		!strings.HasPrefix(r.Loc, "/m/"+id+"/books?") {
		t.Fatalf("move: %d %s %s", r.Code, redact(r.Loc), redact(r.Body))
	}
	if got := layoutDrawn(s.get(coretest.Accountant, "/books", acct).Body); got != "status filter books rows" {
		t.Fatalf("accountant after move %q", got)
	}
	if got := layoutDrawn(s.get(coretest.Admin, "/books", s.ctxFor(coretest.Admin, "")).Body); got != "status filter rows books" {
		t.Fatalf("admin changed by the accountant's move %q", got)
	}

	// An agent shows the totals on staff's matter tab; the attorney keeps the standard tab.
	matter := s.c.Open
	if got := layoutDrawn(s.get(coretest.Staff, "/matter", s.ctxFor(coretest.Staff, matter)).Body); got != "records" {
		t.Fatalf("standard matter %q", got)
	}
	s.c.Staff.Must(http.StatusOK, http.MethodPut, "/api/v1/me/layout?page="+modulekit.LayoutPageID(id, "matter"), map[string]any{"widgets": []map[string]any{
		{"widget_id": "totals", "x": 0, "y": 0, "w": 8, "h": 1}, {"widget_id": "records", "x": 0, "y": 1, "w": 8, "h": 1}}})
	staff := s.get(coretest.Staff, "/matter", s.ctxFor(coretest.Staff, matter)).Body
	if got := layoutDrawn(staff); got != "totals records" || !strings.Contains(staff, "data-totals") {
		t.Fatalf("staff matter after agent write %q: %s", got, redact(staff))
	}
	if got := layoutDrawn(s.get(coretest.Attorney, "/matter", s.ctxFor(coretest.Attorney, matter)).Body); got != "records" {
		t.Fatalf("attorney matter changed %q", got)
	}

	// The module's agent endpoints: with layouts:read and layouts:write the core answers
	// the arrangement after a change, and the screen draws it.
	hide := s.act(coretest.Accountant, "layouts/books/panels/filter/hide", acct, nil)
	if hide.Code != http.StatusOK || !strings.Contains(hide.Body, `"panels"`) || strings.Contains(hide.Body, "acknowledged") {
		t.Fatalf("agent hide: %d %s", hide.Code, hide.Body)
	}
	if got := layoutDrawn(s.get(coretest.Accountant, "/books", acct).Body); got != "status books rows" {
		t.Fatalf("accountant after agent hide %q", got)
	}
	read := s.get(coretest.Accountant, "/api/layouts/books", acct)
	if read.Code != http.StatusOK || !strings.Contains(read.Body, `"page":"`+modulekit.LayoutPageID(id, "books")+`"`) {
		t.Fatalf("agent read: %d %s", read.Code, read.Body)
	}
	if r := s.get(coretest.Accountant, "/api/layouts/widget", acct); r.Code != http.StatusNotFound {
		t.Fatalf("unknown page: %d %s", r.Code, r.Body)
	}

	// A named default through the agent endpoints: save the arrangement with the rows
	// hidden as the default, show them again, and Reset with no choice opens the default.
	// A second setup with the same name is a conflict, and the page's setups have a limit.
	if r := s.act(coretest.Accountant, "layouts/books/panels/rows/hide", acct, nil); r.Code != http.StatusOK {
		t.Fatalf("hide rows: %d %s", r.Code, r.Body)
	}
	saved := s.act(coretest.Accountant, "layouts/books/setups", acct, map[string]any{"name": "Month end", "default": true})
	var arr modulekit.LayoutArrangement
	if err := json.Unmarshal([]byte(saved.Body), &arr); saved.Code != http.StatusOK || err != nil || arr.SetupLimit < 1 {
		t.Fatalf("save default: %d %s", saved.Code, saved.Body)
	}
	if r := s.act(coretest.Accountant, "layouts/books/panels/rows/show", acct, nil); r.Code != http.StatusOK {
		t.Fatalf("show rows: %d %s", r.Code, r.Body)
	}
	if got := layoutDrawn(s.get(coretest.Accountant, "/books", acct).Body); !strings.Contains(got, "rows") {
		t.Fatalf("after show %q", got)
	}
	if r := s.act(coretest.Accountant, "layouts/books/reset", acct, nil); r.Code != http.StatusOK {
		t.Fatalf("reset: %d %s", r.Code, r.Body)
	}
	if got := layoutDrawn(s.get(coretest.Accountant, "/books", acct).Body); got != "status books" {
		t.Fatalf("Reset to the named default %q", got)
	}
	if r := s.act(coretest.Accountant, "layouts/books/setups", acct, map[string]any{"name": "Month end"}); r.Code != http.StatusConflict {
		t.Fatalf("duplicate name: %d %s", r.Code, r.Body)
	}
	for i := 2; i <= arr.SetupLimit; i++ {
		if r := s.act(coretest.Accountant, "layouts/books/setups", acct, map[string]any{"name": fmt.Sprintf("Setup %d", i)}); r.Code != http.StatusOK {
			t.Fatalf("save %d: %d %s", i, r.Code, r.Body)
		}
	}
	if r := s.act(coretest.Accountant, "layouts/books/setups", acct, map[string]any{"name": "One too many"}); r.Code != http.StatusConflict {
		t.Fatalf("setup limit: %d %s", r.Code, r.Body)
	}
	if r := s.act(coretest.Accountant, "layouts/books/reset", acct, map[string]any{"setup_id": string(modulekit.LayoutStandard)}); r.Code != http.StatusOK {
		t.Fatalf("reset to standard: %d %s", r.Code, r.Body)
	}
	if got := layoutDrawn(s.get(coretest.Accountant, "/books", acct).Body); got != "status filter rows books" {
		t.Fatalf("standard after reset %q", got)
	}
}

// redact hides context tokens and csrf values in a test failure's message.
func redact(s string) string { return secretParam.ReplaceAllString(s, "$1=REDACTED") }

var secretParam = regexp.MustCompile(`(context|csrf)(=|%3D|" value=")[^&"\s]*`)

// agentLayouts is an agent with a bearer token that got who's context token from the
// core (on matter when set) and calls this module's layout endpoints with it.
type agentLayouts struct {
	t    *testing.T
	who  string
	call func(method, path string, body any) coretest.Resp
}

func (s *suite) agentLayouts(who, matter string) agentLayouts {
	s.t.Helper()
	cl := s.c.AgentToken(who, "modules:read")
	body := map[string]any{}
	if matter != "" {
		body["matter_id"] = matter
	}
	tok, _ := cl.Must(http.StatusCreated, http.MethodPost, "/api/v1/modules/"+id+"/context-tokens", body).JSON["token"].(string)
	if tok == "" {
		s.t.Fatalf("%s: the agent got no context token", who)
	}
	return agentLayouts{t: s.t, who: who, call: func(method, path string, body any) coretest.Resp {
		return cl.Do(method, "/m/"+id+"/api/layouts/"+path, body, coretest.ContextHeader, tok)
	}}
}

// do makes one call and wants status; an OK answer is the arrangement after it.
func (a agentLayouts) do(method, path string, body any, want int) modulekit.LayoutArrangement {
	a.t.Helper()
	r := a.call(method, path, body)
	if r.Code != want {
		a.t.Fatalf("%s %s %s: %d %s", a.who, method, path, r.Code, r.Body)
	}
	var arr modulekit.LayoutArrangement
	if want == http.StatusOK {
		if err := json.Unmarshal([]byte(r.Body), &arr); err != nil || len(arr.Panels) == 0 {
			a.t.Fatalf("%s %s %s: no arrangement in the answer", a.who, method, path)
		}
	}
	return arr
}

// order is the drawn order: each panel's id, with :side or :hidden where it applies.
func order(a modulekit.LayoutArrangement) string {
	var out []string
	for _, p := range a.Panels {
		v := p.ID
		if p.Column == "side" {
			v += ":side"
		}
		if p.Hidden {
			v += ":hidden"
		}
		out = append(out, v)
	}
	return strings.Join(out, " ")
}

func setupNamed(a modulekit.LayoutArrangement, name string) (modulekit.LayoutSetup, bool) {
	for _, st := range a.Setups {
		if st.Name == name {
			return st, true
		}
	}
	return modulekit.LayoutSetup{}, false
}

// Every layout action through this module's JSON endpoints, as an agent: the agent's
// bearer token gets a context token from the core, and the module calls the real core
// with it. Save, apply, default, rename, overwrite, delete, Reset to the default and to
// the standard layout, a duplicate name, the setup limit, and a role's starting layout
// that an admin may set, an attorney and staff may not, and Reset to standard restores
// exactly. The pinned core gives API tokens the modules:read scope only for admins and
// attorneys, so the agents here act for those two; staff is refused through the frame.
func TestAgentLayoutActions(t *testing.T) {
	s := newSuite(t)
	acct := s.agentLayouts(coretest.Admin, "")

	standard := acct.do(http.MethodGet, "books", nil, http.StatusOK)
	if got := order(standard); got != "status filter rows books" {
		t.Fatalf("standard books %q", got)
	}
	acct.do(http.MethodPost, "books/panels/books/up", map[string]any{"past": "rows"}, http.StatusOK)
	saved := acct.do(http.MethodPost, "books/setups", map[string]any{"name": "Month end", "default": true}, http.StatusOK)
	monthEnd, ok := setupNamed(saved, "Month end")
	if !ok || !monthEnd.Default || saved.Current != "Month end" || order(saved) != "status filter books rows" {
		t.Fatalf("save default: ok %v default %v current %q order %q", ok, monthEnd.Default, saved.Current, order(saved))
	}
	acct.do(http.MethodPost, "books/panels/filter/hide", map[string]any{}, http.StatusOK)
	saved = acct.do(http.MethodPost, "books/setups", map[string]any{"name": "Quick look"}, http.StatusOK)
	quick, ok := setupNamed(saved, "Quick look")
	if !ok || quick.Default {
		t.Fatalf("save second: ok %v default %v", ok, quick.Default)
	}
	quickOrder := order(saved)

	// Rename keeps the setup and changes its name.
	renamed := acct.do(http.MethodPost, "books/setups/"+string(quick.ID)+"/rename", map[string]any{"name": "Quick check"}, http.StatusOK)
	if st, ok := setupNamed(renamed, "Quick check"); !ok || st.ID != quick.ID {
		t.Fatalf("rename: found %v", ok)
	}
	if _, ok := setupNamed(renamed, "Quick look"); ok {
		t.Fatal("rename kept the old name")
	}

	// Apply opens a setup exactly as saved.
	if got := order(acct.do(http.MethodPost, "books/setups/"+string(monthEnd.ID)+"/apply", map[string]any{}, http.StatusOK)); got != "status filter books rows" {
		t.Fatalf("apply Month end %q", got)
	}

	// Overwrite replaces Month end with the arrangement on screen now.
	acct.do(http.MethodPost, "books/panels/status/hide", map[string]any{}, http.StatusOK)
	acct.do(http.MethodPost, "books/setups/"+string(monthEnd.ID)+"/overwrite", map[string]any{}, http.StatusOK)
	acct.do(http.MethodPost, "books/setups/"+string(quick.ID)+"/apply", map[string]any{}, http.StatusOK)
	overwritten := order(acct.do(http.MethodPost, "books/setups/"+string(monthEnd.ID)+"/apply", map[string]any{}, http.StatusOK))
	if overwritten != "status:hidden filter books rows" {
		t.Fatalf("after overwrite %q", overwritten)
	}

	// Make Quick check the default; Reset with no choice opens it, offered first.
	def := acct.do(http.MethodPost, "books/setups/"+string(quick.ID)+"/default", map[string]any{}, http.StatusOK)
	if st, _ := setupNamed(def, "Quick check"); !st.Default || order(def) != quickOrder {
		t.Fatalf("make default: default %v order %q", st.Default, order(def))
	}
	reset := acct.do(http.MethodPost, "books/reset", map[string]any{}, http.StatusOK)
	if order(reset) != quickOrder || len(reset.Options) == 0 || reset.Options[0].ID != quick.ID {
		t.Fatalf("reset to the default: order %q, offered first is the default %v", order(reset), len(reset.Options) > 0 && reset.Options[0].ID == quick.ID)
	}

	// Delete takes Month end off the list.
	if _, ok := setupNamed(acct.do(http.MethodDelete, "books/setups/"+string(monthEnd.ID), nil, http.StatusOK), "Month end"); ok {
		t.Fatal("delete kept the setup")
	}

	// Reset to the standard layout puts the page back as the module ships it.
	if got := order(acct.do(http.MethodPost, "books/reset", map[string]any{"setup_id": string(modulekit.LayoutStandard)}, http.StatusOK)); got != order(standard) {
		t.Fatalf("reset to standard %q", got)
	}

	// A duplicate name and one setup past the limit are each 409.
	acct.do(http.MethodPost, "books/setups", map[string]any{"name": "Quick check"}, http.StatusConflict)
	full := acct.do(http.MethodGet, "books", nil, http.StatusOK)
	for i := len(full.Setups); i < full.SetupLimit; i++ {
		acct.do(http.MethodPost, "books/setups", map[string]any{"name": fmt.Sprintf("Extra %d", i)}, http.StatusOK)
	}
	acct.do(http.MethodPost, "books/setups", map[string]any{"name": "One too many"}, http.StatusConflict)

	// An admin gives attorneys a starting layout of the matter tab with the totals first.
	matter := s.c.Open
	admin := s.agentLayouts(coretest.Admin, matter)
	declared := order(admin.do(http.MethodGet, "matter", nil, http.StatusOK))
	if declared != "records totals:hidden" {
		t.Fatalf("standard matter %q", declared)
	}
	admin.do(http.MethodPost, "matter/panels/totals/show", map[string]any{}, http.StatusOK)
	role := order(admin.do(http.MethodPost, "matter/panels/totals/up", map[string]any{"past": "records"}, http.StatusOK))
	if role != "totals records" {
		t.Fatalf("admin matter %q", role)
	}
	admin.do(http.MethodPost, "matter/role-layout", map[string]any{"role": "attorney"}, http.StatusOK)

	// An attorney's agent may arrange the tab but may not set a role's starting layout,
	// and neither may staff.
	atty := s.agentLayouts(coretest.Attorney, matter)
	atty.do(http.MethodPost, "matter/role-layout", map[string]any{"role": "attorney"}, http.StatusForbidden)
	if r := s.act(coretest.Staff, "layouts/matter/role-layout", s.ctxFor(coretest.Staff, matter), map[string]any{"role": "staff"}); r.Code != http.StatusForbidden {
		t.Fatalf("staff role layout: %d", r.Code)
	}
	if got := order(atty.do(http.MethodGet, "matter", nil, http.StatusOK)); got != role {
		t.Fatalf("attorney starts from %q, want the role layout %q", got, role)
	}
	// The attorney saves a different default; Reset to standard restores the role layout.
	atty.do(http.MethodPost, "matter/panels/totals/hide", map[string]any{}, http.StatusOK)
	mine := atty.do(http.MethodPost, "matter/setups", map[string]any{"name": "Mine", "default": true}, http.StatusOK)
	if order(mine) == role {
		t.Fatalf("attorney default matches the role layout %q", order(mine))
	}
	offered := false
	for _, o := range mine.Options {
		offered = offered || o.ID == modulekit.LayoutStandard
	}
	if !offered {
		t.Fatal("Reset does not offer the role layout")
	}
	if got := order(atty.do(http.MethodPost, "matter/reset", map[string]any{"setup_id": string(modulekit.LayoutStandard)}, http.StatusOK)); got != role {
		t.Fatalf("attorney reset to standard %q, want the role layout %q", got, role)
	}
	if got := layoutDrawn(s.get(coretest.Attorney, "/matter", s.ctxFor(coretest.Attorney, matter)).Body); got != "totals records" {
		t.Fatalf("attorney matter drawn %q", got)
	}
	// Staff has no starting layout from the admin and keeps the declared tab.
	if got := layoutDrawn(s.get(coretest.Staff, "/matter", s.ctxFor(coretest.Staff, matter)).Body); got != "records" {
		t.Fatalf("staff matter drawn %q", got)
	}
}
