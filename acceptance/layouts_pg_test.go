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
