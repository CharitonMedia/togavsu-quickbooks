package acceptance_test

import (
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
		t.Fatalf("standard books %d %q: %s", books.Code, got, books.Body)
	}

	// The accountant moves the month's books up in the frame, with the frame's csrf.
	edit := s.get(coretest.Accountant, "/books?edit=1", acct)
	csrf, back := layoutCSRFRe.FindStringSubmatch(edit.Body), layoutBackRe.FindStringSubmatch(edit.Body)
	if csrf == nil || back == nil || !strings.Contains(edit.Body, "Move up") {
		t.Fatalf("customize books: %s", edit.Body)
	}
	form := url.Values{"context": {acct}, "csrf": {html.UnescapeString(csrf[1])}, "page": {"books"}, "back": {html.UnescapeString(back[1])},
		"panel": {"books"}, "op": {modulekit.PanelUp}, "past": {"rows"}, "edit": {"1"}}
	if r := s.c.As(coretest.Accountant).Do("POST", "/m/"+id+"/layout/panel", form, "X-CSRF-Token", ""); r.Code != http.StatusSeeOther ||
		!strings.HasPrefix(r.Loc, "/m/"+id+"/books?") {
		t.Fatalf("move: %d %s %s", r.Code, r.Loc, r.Body)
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
		t.Fatalf("staff matter after agent write %q: %s", got, staff)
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
}
