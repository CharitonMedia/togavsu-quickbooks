package quickbooks_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	quickbooks "github.com/CharitonMedia/togavsu-quickbooks"
	"github.com/CharitonMedia/togavsu-quickbooks/qbo"
)

// E07 · Preserve context through sync and mapping. The frame's context token goes
// stale while a page stays open, and the staff frame sandbox allows no top navigation:
// a form action used to 303 the frame back to a tab with the token it had, and a
// refused token used to land the frame at a dead end that read like a sign-out. These
// tests walk the answers the module gives now: the navigate page that asks the
// frame's parent to reopen the tab with a fresh token and the state it had, the
// recovery page that tries once more, and the connection stories told apart.

// staleToken is a token the core never issued: the viewer check refuses it the way it
// refuses an expired frame token.
const staleToken = "stale000000000000000000000000000000000000000000000000000000"

// formPost posts a browser form the way the frame sends it: the context token and the
// CSRF ride as form fields, never as headers the /m/ proxy strips.
func (e *env) formPost(path string, fields url.Values) resp {
	e.t.Helper()
	return e.do(http.MethodPost, path, "", strings.NewReader(fields.Encode()), "application/x-www-form-urlencoded")
}

// mustNotLogin fails when an answer sends the browser to a login. The module never
// does; the recovery answers bring the person back in place instead.
func mustNotLogin(t *testing.T, r resp) {
	t.Helper()
	if loc := r.header.Get("Location"); strings.Contains(loc, "/login") {
		t.Fatalf("an answer redirects to a login: %s", loc)
	}
}

// nonceFromCSP pulls the script nonce out of a CSP header.
func nonceFromCSP(t *testing.T, csp string) string {
	t.Helper()
	_, rest, ok := strings.Cut(csp, "script-src 'nonce-")
	if !ok {
		t.Fatalf("the CSP has no scripted nonce: %q", csp)
	}
	nonce, _, _ := strings.Cut(rest, "'")
	if nonce == "" {
		t.Fatal("the CSP nonce is empty")
	}
	return nonce
}

// TestE07ScreensCarryTheBridge checks every screen carries the nonce-gated bridge
// script, and the CSP allows that one script and nothing else.
func TestE07ScreensCarryTheBridge(t *testing.T) {
	e := newEnv(t)
	for _, p := range []struct{ path, who string }{
		{"/books", e.ctxFor(e.accountant, "")},
		{"/setup", e.ctxFor(e.admin, "")},
		{"/widget", e.ctxFor(e.admin, "")},
		{"/matter?matter_id=" + e.matter, e.ctxFor(e.attorney, "")},
	} {
		r := e.do(http.MethodGet, p.path, p.who, nil, "")
		if r.status != http.StatusOK {
			t.Fatalf("%s: %d %s", p.path, r.status, r.body)
		}
		csp := r.header.Get("Content-Security-Policy")
		nonce := nonceFromCSP(t, csp)
		if !strings.Contains(r.body, `<script nonce="`+nonce+`">`) {
			t.Fatalf("%s has no bridged script for its nonce", p.path)
		}
		if !strings.Contains(r.body, `type: "togavsu:navigate"`) || !strings.Contains(r.body, `a[data-count]`) {
			t.Fatalf("%s lacks the bridge", p.path)
		}
		if !strings.Contains(csp, "default-src 'none'") || !strings.Contains(csp, "form-action 'self'") {
			t.Fatalf("%s widened the policy: %s", p.path, csp)
		}
	}
	// each render gets its own nonce
	r1 := e.get("/books", e.ctxFor(e.admin, ""))
	r2 := e.get("/books", e.ctxFor(e.admin, ""))
	if nonceFromCSP(t, r1.header.Get("Content-Security-Policy")) == nonceFromCSP(t, r2.header.Get("Content-Security-Policy")) {
		t.Fatal("the nonce is reused across renders")
	}
}

// TestE07FormsCarryTheReturnState checks the action forms keep the page's own state,
// minus the context token and the last action's notice.
func TestE07FormsCarryTheReturnState(t *testing.T) {
	e := newEnv(t)
	tok := e.ctxFor(e.admin, "")
	r := e.get("/books?status=synced&month=2026-03&done=stale+notice&_recovered=1&context="+tok, "")
	if r.status != http.StatusOK {
		t.Fatalf("%d %s", r.status, r.body)
	}
	if !strings.Contains(r.body, `name="return" value="month=2026-03&amp;status=synced"`) {
		t.Fatalf("the books forms lack the return state: %s", r.body)
	}
	// the setup tab's forms carry the same field, empty when the page holds no state
	s := e.get("/setup", tok)
	if strings.Contains(s.body, `name="return"`) {
		t.Fatalf("an empty state still carries a return field: %s", s.body)
	}
}

// TestE07SyncNowKeepsTheUser is the brief's flow: sync from the books screen answers
// with the navigate page — the parent reopens the tab with a fresh token and the state
// it had — the action runs once, and a second press writes to QuickBooks nothing again.
func TestE07SyncNowKeepsTheUser(t *testing.T) {
	e := newEnv(t)
	inv := e.sentInvoice(e.matter, "INV-E07-1", 5000)
	tok := e.ctxFor(e.admin, "")
	r := e.formPost("/sync-now", url.Values{"context": {tok}, "return": {"status=failed&month=2026-03"}})
	if r.status != http.StatusOK {
		t.Fatalf("sync-now: %d %s", r.status, r.body)
	}
	if loc := r.header.Get("Location"); loc != "" {
		t.Fatalf("sync-now redirects: %s", loc)
	}
	mustNotLogin(t, r)
	for _, want := range []string{
		`type: "togavsu:navigate"`,
		`"/modules/quickbooks/tabs/books"`,
		`"done":"Reconciled`,
		`"month":"2026-03"`,
		`"status":"failed"`,
		"books?context=" + tok,
	} {
		if !strings.Contains(r.body, want) {
			t.Fatalf("the navigate page lacks %q: %s", want, r.body)
		}
	}
	// the action ran: the invoice reached QuickBooks
	if row := e.invoiceRow(inv); row.State != "synced" {
		t.Fatalf("the row after sync-now: %+v", row)
	}
	writes := e.writes()
	// a second press — a retry, or the recovery resubmit — changes nothing there
	r2 := e.formPost("/sync-now", url.Values{"context": {tok}})
	if r2.status != http.StatusOK {
		t.Fatalf("second sync-now: %d %s", r2.status, r2.body)
	}
	if e.writes() != writes {
		t.Fatal("the second sync-now wrote to QuickBooks again")
	}
	if n := len(e.entities(qbo.KindInvoice)); n != 1 {
		t.Fatalf("%d invoices in QuickBooks", n)
	}
}

// TestE07StaleTokenRecovers checks the frame's stale token gets the recovery page,
// not a dead end: the action never ran, the same form is offered once more with a
// fresh token, and an expired session gets a way back in.
func TestE07StaleTokenRecovers(t *testing.T) {
	e := newEnv(t)
	inv := e.sentInvoice(e.matter, "INV-E07-2", 5000)
	// the action: the form's token is stale
	r := e.formPost("/sync-now", url.Values{"context": {staleToken}, "return": {"status=failed"}})
	if r.status != http.StatusUnauthorized {
		t.Fatalf("stale sync-now: %d %s", r.status, r.body)
	}
	mustNotLogin(t, r)
	for _, want := range []string{
		`togavsu:context.refresh`,
		`togavsu:context.token`,
		`togavsu:context.error`,
		`session_expired`,
		`"context":"` + staleToken + `"`,
		`"return":"status=failed"`,
		"/modules/quickbooks/tabs/books",
	} {
		if !strings.Contains(r.body, want) {
			t.Fatalf("the recovery page lacks %q: %s", want, r.body)
		}
	}
	// the recovery script must follow #msg so getElementById("msg") resolves in browsers
	if msgIdx, scriptIdx := strings.Index(r.body, `id="msg"`), strings.Index(r.body, `<script nonce=`); msgIdx < 0 || scriptIdx < msgIdx {
		t.Fatalf("the recovery script ran before #msg: msg=%d script=%d", msgIdx, scriptIdx)
	}
	// the action never ran: the row waits, QuickBooks hears nothing
	if row := e.invoiceRow(inv); row.State != "pending" {
		t.Fatalf("the stale-token action ran: %+v", row)
	}
	if n := e.writes(); n != 0 {
		t.Fatalf("%d QuickBooks writes from a stale-token action", n)
	}
	// a form with no token at all recovers by resubmitting a POST (fields is {}, not null)
	r2 := e.formPost("/sync-now", url.Values{})
	if r2.status != http.StatusUnauthorized || !strings.Contains(r2.body, `togavsu:context.refresh`) || !strings.Contains(r2.body, `var fields = {};`) {
		t.Fatalf("tokenless sync-now: %d %s", r2.status, r2.body)
	}
	// a second refusal after recovery already ran stops automatic retries
	r3 := e.formPost("/sync-now", url.Values{"context": {staleToken}, "return": {"status=failed"}, "_recovered": {"1"}})
	if r3.status != http.StatusUnauthorized {
		t.Fatalf("retried stale sync-now: %d %s", r3.status, r3.body)
	}
	if strings.Contains(r3.body, `togavsu:context.refresh`) || strings.Contains(r3.body, `<script`) {
		t.Fatalf("retried stale sync-now looped automatic recovery: %s", r3.body)
	}
	if !strings.Contains(r3.body, "/modules/quickbooks/tabs/books") || !strings.Contains(r3.body, "could not verify") {
		t.Fatalf("retried stale sync-now lacks manual guidance: %s", r3.body)
	}
	// the screen: the stale token in the address recovers into the screen itself
	g := e.do(http.MethodGet, "/books?context="+staleToken+"&status=synced", "", nil, "")
	if g.status != http.StatusUnauthorized {
		t.Fatalf("stale screen: %d %s", g.status, g.body)
	}
	mustNotLogin(t, g)
	for _, want := range []string{`togavsu:context.refresh`, `session_expired`, `q.set("_recovered", "1")`, "/modules/quickbooks/tabs/books", "QuickBooks is checking this page again."} {
		if !strings.Contains(g.body, want) {
			t.Fatalf("the screen recovery lacks %q: %s", want, g.body)
		}
	}
	// a retried screen refusal also stops automatic recovery
	g2 := e.do(http.MethodGet, "/books?context="+staleToken+"&_recovered=1&status=synced", "", nil, "")
	if g2.status != http.StatusUnauthorized || strings.Contains(g2.body, `togavsu:context.refresh`) || strings.Contains(g2.body, `<script`) {
		t.Fatalf("retried stale screen looped automatic recovery: %d %s", g2.status, g2.body)
	}
	// no token at all keeps the plain guidance
	n := e.do(http.MethodGet, "/books", "", nil, "")
	if n.status != http.StatusUnauthorized || !strings.Contains(n.body, "open this page through Togavsu") {
		t.Fatalf("tokenless screen: %d %s", n.status, n.body)
	}
}

// TestE07MappingSaveKeepsTheUser is the brief's mapping flow: the setup tab's bank map
// saves and answers with the navigate page back to the setup tab, and the sync that
// follows answers back to the books tab. No answer is a login redirect.
func TestE07MappingSaveKeepsTheUser(t *testing.T) {
	e := newEnv(t)
	tok := e.ctxFor(e.admin, "")
	r := e.formPost("/trust-bank-map", url.Values{"context": {tok}, "trust_account_id": {e.trust}, "qbo_account": {"IOLTA Trust"}})
	if r.status != http.StatusOK {
		t.Fatalf("trust-bank-map: %d %s", r.status, r.body)
	}
	mustNotLogin(t, r)
	for _, want := range []string{`type: "togavsu:navigate"`, `"/modules/quickbooks/tabs/setup"`, `"done":"Saved."`} {
		if !strings.Contains(r.body, want) {
			t.Fatalf("the mapping answer lacks %q: %s", want, r.body)
		}
	}
	if n := e.count(`SELECT count(*) FROM trust_bank_map WHERE trust_account_id = $1 AND qbo_account = $2`, e.trust, "IOLTA Trust"); n != 1 {
		t.Fatalf("the map held %d rows", n)
	}
	// the sync that follows answers back to the books tab, keeping the state it had
	s := e.formPost("/sync-now", url.Values{"context": {tok}, "return": {"status=exceptions"}})
	if s.status != http.StatusOK || !strings.Contains(s.body, `"/modules/quickbooks/tabs/books"`) || !strings.Contains(s.body, `"status":"exceptions"`) {
		t.Fatalf("sync-now after mapping: %d %s", s.status, s.body)
	}
	mustNotLogin(t, s)
}

// TestE07ConnectionStates walks the connection stories the brief names: a missing
// connection, a cancelled sign-in, an expired connect link and a QuickBooks sign-in
// that went away. None claims a success that did not happen, each says how to
// recover, and the signed-out frame never reads like any of them.
func TestE07ConnectionStates(t *testing.T) {
	e := newUnconnected(t)
	admin := e.ctxFor(e.admin, "")
	e.mustAct("client-secret", admin, map[string]string{"client_secret": e.clientSecret})
	// a missing connection reads as one, in plain words, with the way to fix it
	page := e.get("/setup", admin)
	if !strings.Contains(page.body, "Connection: Not connected") || !strings.Contains(page.body, `data-connect`) {
		t.Fatalf("the setup page: %s", page.body)
	}
	// the connect link, an expired one, then a cancellation at QuickBooks
	setup := decode[quickbooks.SetupView](t, e.get("/api/setup", admin))
	// the link outlives its window: the state is unused but past its TTL, and the
	// start refuses it with the recovery, not a redirect to Intuit
	e.clock.Advance(11 * time.Minute)
	if r := e.get("/"+setup.ConnectURL, ""); r.status != http.StatusForbidden || !strings.Contains(r.body, `data-notice="expired"`) {
		t.Fatalf("expired link: %d %s", r.status, r.body)
	}
	// a fresh link starts, and the cancellation at QuickBooks is told apart
	setup2 := decode[quickbooks.SetupView](t, e.get("/api/setup", admin))
	start := e.get("/"+setup2.ConnectURL, "")
	if start.status != http.StatusFound {
		t.Fatalf("start: %d %s", start.status, start.body)
	}
	loc, _ := url.Parse(start.header.Get("Location"))
	state := loc.Query().Get("state")
	cb := e.get("/oauth/callback?"+url.Values{"state": {state}, "error": {"access_denied"}}.Encode(), "")
	if cb.status != http.StatusBadRequest {
		t.Fatalf("cancelled: %d %s", cb.status, cb.body)
	}
	for _, want := range []string{`data-notice="cancelled"`, "Nothing was connected", "/modules/quickbooks/tabs/setup"} {
		if !strings.Contains(cb.body, want) {
			t.Fatalf("the cancelled notice lacks %q: %s", want, cb.body)
		}
	}
	if strings.Contains(cb.body, "Connected to") {
		t.Fatal("a cancellation claimed a connection")
	}
	if v := decode[quickbooks.SetupView](t, e.get("/api/setup", admin)); v.Connection.State != "disconnected" {
		t.Fatalf("state after cancelling: %s", v.Connection.State)
	}
	if e.core.Secrets["qbo/access_token"] != "" {
		t.Fatal("a cancelled sign-in stored a token")
	}
	// the signed-out frame is not the connection's story: its recovery says nothing
	// about the QuickBooks connection
	g := e.do(http.MethodGet, "/setup?context="+staleToken, "", nil, "")
	if g.status != http.StatusUnauthorized {
		t.Fatalf("stale setup: %d %s", g.status, g.body)
	}
	if strings.Contains(g.body, "Not connected") || strings.Contains(g.body, "data-connect") {
		t.Fatal("the recovery mixed the session with the connection")
	}
	// a QuickBooks sign-in that goes away reads as "Needs reconnect", never as a
	// success: the sync says pushes wait.
	if r := e.connect(realmA); r.status != http.StatusOK {
		t.Fatalf("connect: %d %s", r.status, r.body)
	}
	e.qb.RevokeRefresh()
	e.clock.Advance(2 * time.Hour)
	e.sentInvoice(e.matter, "INV-E07-3", 1000)
	e.tick()
	if v := decode[quickbooks.SetupView](t, e.get("/api/setup", admin)); v.Connection.State != "reconnect_needed" {
		t.Fatalf("state: %s", v.Connection.State)
	}
	if page := e.get("/setup", admin); !strings.Contains(page.body, "Connection: Needs reconnect") {
		t.Fatalf("the setup page: %s", page.body)
	}
	s := e.formPost("/sync-now", url.Values{"context": {e.ctxFor(e.admin, "")}})
	if s.status != http.StatusOK || !strings.Contains(s.body, "pushes wait") {
		t.Fatalf("sync while paused: %d %s", s.status, s.body)
	}
	mustNotLogin(t, s)
}
