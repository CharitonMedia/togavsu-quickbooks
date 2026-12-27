package quickbooks

import (
	"context"
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"net/url"
	"strings"
)

// action is one thing a person or agent can do. Each one is a form post from the frame
// and a JSON endpoint under /api/, both verified by the context token.
type action struct {
	path string
	// op is the operationId in openapi.json; the core names the agent tool after it.
	op      string
	summary string
	tab     string
	roles   []string
	params  []string
	run     func(s *Server, ctx context.Context, v Viewer, f url.Values) (string, error)
}

var actions = []action{
	{"retry", "retryRow", "Retry a failed row now", "books", moneyRoles, []string{"kind", "id"}, (*Server).actRetry},
	{"repush", "repushRow", "Re-push Togavsu's version over a drift row", "books", moneyRoles, []string{"kind", "id"}, (*Server).actRepush},
	{"acknowledge", "acknowledgeRow", "Keep a drift row quiet until the Togavsu record changes", "books", moneyRoles, []string{"kind", "id"}, (*Server).actAcknowledge},
	{"sync-now", "syncNow", "Run the reconcile now", "books", moneyRoles, nil, (*Server).actSyncNow},
	{"disconnect", "disconnect", "Disconnect QuickBooks (revokes the sign-in; sync rows stay)", "setup", []string{"admin"}, nil, (*Server).actDisconnect},
	{"create-missing", "createMissing", "Create the default accounts and items QuickBooks lacks (never a bank)", "setup", []string{"admin"}, nil, (*Server).actCreateMissing},
	{"trust-bank-map", "setTrustBankMap", "Map a Togavsu trust account to a QuickBooks bank (empty clears it)", "setup", []string{"admin"}, []string{"trust_account_id", "qbo_account"}, (*Server).actTrustBankMap},
	{"client-secret", "setClientSecret", "Store the Intuit app's client secret in the core secret store", "setup", []string{"admin"}, []string{"client_secret"}, (*Server).actClientSecret},
	{"reset", "resetSync", "Clear the five sync tables (keeps the sync log); needs confirm=RESET", "setup", []string{"admin"}, []string{"confirm"}, (*Server).actReset},
}

// actionRow finds the row a person names. Only rows whose record the books reader
// returns can be acted on.
func (s *Server) actionRow(ctx context.Context, f url.Values) (*Row, error) {
	t := tableFor(f.Get("kind"))
	if t == nil || f.Get("id") == "" {
		return nil, errStatus(http.StatusBadRequest, "kind and id name the row")
	}
	var r *Row
	var err error
	if t == tCustomer {
		rows, e := s.store.customerRows(ctx, f.Get("id"))
		if len(rows) > 0 {
			r = rows[0]
		}
		err = e
	} else {
		r, err = s.store.row(ctx, t, f.Get("id"))
	}
	if err != nil {
		return nil, err
	}
	if r == nil || r.State == stateHidden {
		return nil, errNotFound
	}
	ok, err := s.visibleToReader(ctx, r)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errNotFound
	}
	return r, nil
}

func (s *Server) logAction(ctx context.Context, r *Row, op string, v Viewer) error {
	return s.store.log(ctx, s.now(), r.RealmID, r.T, r.RecordID(), logEntry{Op: op, Outcome: "ok", Actor: v.UserID})
}

func (s *Server) actRetry(ctx context.Context, v Viewer, f url.Values) (string, error) {
	r, err := s.actionRow(ctx, f)
	if err != nil {
		return "", err
	}
	if r.State != stateFailed {
		return "", errStatus(http.StatusConflict, "only a failed row can be retried")
	}
	now := s.now().UnixMicro()
	r.State, r.Attempts, r.NextAttemptAt, r.UpdatedAt = statePending, zero, now, now
	if err := s.store.save(ctx, r); err != nil {
		return "", err
	}
	if err := s.logAction(ctx, r, "retry_requested", v); err != nil {
		return "", err
	}
	if err := s.pushDue(ctx); err != nil && !errors.Is(err, errPaused) {
		return "Queued; the push will try again.", nil
	}
	return "Retried.", nil
}

func (s *Server) actRepush(ctx context.Context, v Viewer, f url.Values) (string, error) {
	r, err := s.actionRow(ctx, f)
	if err != nil {
		return "", err
	}
	if r.State != stateDrift {
		return "", errStatus(http.StatusConflict, "only a drift row can be re-pushed")
	}
	now := s.now().UnixMicro()
	// An empty SyncToken makes the push read the current one and send Togavsu's version.
	r.State, r.SyncToken, r.PushedHash, r.CreditMemoTok, r.Attempts, r.NextAttemptAt, r.UpdatedAt = statePending, "", "", "", zero, now, now
	if r.LastErrorCode == "drift" && strings.Contains(r.LastError, "deleted") {
		r.QBOID = "" // deleted in QBO: create it again
	}
	if err := s.store.save(ctx, r); err != nil {
		return "", err
	}
	if err := s.logAction(ctx, r, "retry_requested", v); err != nil {
		return "", err
	}
	if err := s.pushDue(ctx); err != nil && !errors.Is(err, errPaused) {
		return "Queued; the push will try again.", nil
	}
	return "Re-pushed.", nil
}

func (s *Server) actAcknowledge(ctx context.Context, v Viewer, f url.Values) (string, error) {
	r, err := s.actionRow(ctx, f)
	if err != nil {
		return "", err
	}
	if r.State != stateDrift {
		return "", errStatus(http.StatusConflict, "only a drift row can be acknowledged")
	}
	r.State, r.UpdatedAt = stateAcknowledged, s.now().UnixMicro()
	if err := s.store.save(ctx, r); err != nil {
		return "", err
	}
	return "Acknowledged.", s.logAction(ctx, r, "acknowledge", v)
}

func (s *Server) actSyncNow(ctx context.Context, v Viewer, _ url.Values) (string, error) {
	run, err := s.reconcile(ctx, "manual", v.UserID)
	if errors.Is(err, errPaused) {
		return "Read the records; pushes wait until QuickBooks is connected.", nil
	}
	if err != nil {
		return "", err
	}
	return "Reconciled " + itoa(run.Examined) + " records.", nil
}

func (s *Server) actDisconnect(ctx context.Context, _ Viewer, _ url.Values) (string, error) {
	return "Disconnected.", s.disconnect(ctx)
}

func (s *Server) actCreateMissing(ctx context.Context, _ Viewer, _ url.Values) (string, error) {
	return s.createMissing(ctx)
}

func (s *Server) actTrustBankMap(ctx context.Context, v Viewer, f url.Values) (string, error) {
	id, val := f.Get("trust_account_id"), strings.TrimSpace(f.Get("qbo_account"))
	if id == "" {
		return "", errStatus(http.StatusBadRequest, "trust_account_id names the trust account")
	}
	if val == "" {
		_, err := s.c.DB.ExecContext(ctx, `DELETE FROM trust_bank_map WHERE trust_account_id = $1`, id)
		return "Cleared.", err
	}
	// The link to core.trust_accounts waits on CORE-22 (migration 0004), so check the
	// account against the core's list too: no row may name an account the core lacks, or
	// that migration could not add the link once it installs.
	accts, err := listAll[TrustAccount](ctx, s.core, "/api/v1/trust-accounts", nil, v.Token)
	if err != nil {
		return "", err
	}
	known := false
	for _, a := range accts {
		known = known || a.ID == id
	}
	if !known {
		return "", errStatus(http.StatusBadRequest, "that trust account is not in Togavsu")
	}
	_, err = s.c.DB.ExecContext(ctx, `INSERT INTO trust_bank_map (trust_account_id, qbo_account, set_by, set_at) VALUES ($1, $2, $3, $4)
ON CONFLICT (trust_account_id) DO UPDATE SET qbo_account = $2, set_by = $3, set_at = $4`, id, val, v.UserID, s.now().UnixMicro())
	if err != nil {
		return "", errStatus(http.StatusBadRequest, "that trust account is not in Togavsu")
	}
	return "Saved.", nil
}

func (s *Server) actClientSecret(ctx context.Context, _ Viewer, f url.Values) (string, error) {
	v := strings.TrimSpace(f.Get("client_secret"))
	if v == "" {
		return "", errStatus(http.StatusBadRequest, "enter the client secret")
	}
	return "Client secret saved.", s.core.putSecret(ctx, secretClient, v)
}

func (s *Server) actReset(ctx context.Context, _ Viewer, f url.Values) (string, error) {
	if f.Get("confirm") != "RESET" {
		return "", errStatus(http.StatusBadRequest, "type RESET to clear the sync tables")
	}
	return "Sync tables cleared; the sync log is kept.", s.store.reset(ctx)
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// authorize verifies the viewer and the action's roles.
func (s *Server) authorize(r *http.Request, a action) (Viewer, error) {
	v, err := s.viewer(r)
	if err != nil {
		status, msg := viewerErrStatus(err)
		return Viewer{}, errStatus(status, msg)
	}
	if !v.Has(a.roles...) {
		return Viewer{}, errStatus(http.StatusForbidden, "only "+strings.Join(a.roles, " or ")+" can do this")
	}
	return v, nil
}

func (s *Server) perform(r *http.Request, a action, f url.Values) (string, error) {
	v, err := s.authorize(r, a)
	if err != nil {
		return "", err
	}
	s.work.Lock()
	defer s.work.Unlock()
	return a.run(s, r.Context(), v, f)
}

func (s *Server) formAction(a action) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		msg, err := s.perform(r, a, r.PostForm)
		if err != nil {
			if status, _ := statusOf(err); status == http.StatusUnauthorized {
				// The core refused the frame's token before the action ran — the only
				// 401 in perform is the viewer check — so the change was not made and
				// sending the same form once more with a fresh token is safe. The old
				// answer, a plain 401, left the frame at a dead end; this one asks the
				// frame's parent for a fresh token and resubmits once (bridge.go).
				alreadyRetried := r.PostForm.Get(recoveredParam) != ""
				message := "The page's check had expired; QuickBooks is trying the change once more."
				if alreadyRetried {
					message = "This change was not made: QuickBooks could not verify the refreshed page check. Open QuickBooks again from Togavsu, or use the link below."
				}
				s.recoveryPage(w, r, recoveryLink(a.tab, r),
					message,
					"This change was not made: the page's check had expired. Open QuickBooks through Togavsu and try again.",
					r.PostForm, alreadyRetried)
				return
			}
			status, m := statusOf(err)
			http.Error(w, m, status)
			return
		}
		// The action ran. The old answer — a 303 to the tab carrying the form's own
		// token — landed the frame on that token once it went stale, and the staff
		// frame sandbox forbids the module navigating the top window itself. The page
		// instead asks the frame's parent (the core's bridge) to open the tab, where
		// the core issues a fresh token and copies the return state back into the
		// frame (bridge.go). A frame-less open keeps the old-style address as the
		// fallback.
		s.navigateResponse(w, r, a, msg)
	}
}

func (s *Server) apiAction(a action) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		f := url.Values{}
		if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt == "application/json" {
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "the body is a JSON object of strings"})
				return
			}
			for k, v := range body {
				f.Set(k, v)
			}
		} else if err := r.ParseForm(); err == nil {
			f = r.PostForm
		}
		msg, err := s.perform(r, a, f)
		if err != nil {
			status, m := statusOf(err)
			writeJSON(w, status, map[string]string{"error": m})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": msg})
	}
}

// read is one screen's data as a JSON endpoint under /api/.
type read struct {
	path    string
	op      string
	summary string
	query   []queryParam
	data    dataFunc
}

type queryParam struct{ name, about string }

// reads lists the screens' data endpoints. The screens and these endpoints share each
// data function, so a bot reads what a person sees.
func (s *Server) reads() []read {
	return []read{
		{"status", "getStatus", "Sync counts and connection state (admin, accountant)", nil, s.widgetData},
		{"books", "getBooks", "Exceptions and the books view (admin, accountant)", []queryParam{
			{"status", "Which rows to list: exceptions (the default), synced, pending, failed, drift or skipped"},
			{"month", "The month for the books table, as YYYY-MM; the current month when left out"},
		}, s.booksData},
		{"setup", "getSetup", "Connection, mapping checks, chart of accounts, the trust bank map and, for an admin, a one-use connect_url", nil, s.setupData},
		{"matter", "getMatter", "One matter's records with their QuickBooks state (admin, attorney, staff)", []queryParam{
			{"matter_id", "The matter; a context token made for a matter names it already"},
		}, s.matterData},
	}
}

// paramAbout says in plain words what an action's field holds.
var paramAbout = map[string]string{
	"kind":             "The row's kind: customer, invoice, payment, trust_entry or expense",
	"id":               "The Togavsu record id (the contact id for a customer)",
	"trust_account_id": "The Togavsu trust account",
	"qbo_account":      "The QuickBooks bank account; an empty string clears the map so the default trust bank is used",
	"client_secret":    "The Intuit app's client secret",
	"confirm":          "Must be RESET",
}

// openapi describes the agent endpoints. Every operation has an operationId: the core
// turns each one into an agent tool named after it.
func (s *Server) openapi(w http.ResponseWriter, _ *http.Request) {
	paths := map[string]any{}
	ctxParam := map[string]any{"name": "X-Togavsu-Context-Token", "in": "header", "required": true, "schema": map[string]string{"type": "string"}}
	errBody := map[string]any{"application/json": map[string]any{"schema": map[string]any{"type": "object",
		"properties": map[string]any{"error": map[string]string{"type": "string"}}}}}
	errResp := func(d string) map[string]any { return map[string]any{"description": d, "content": errBody} }
	for _, rd := range s.reads() {
		params := []any{ctxParam}
		for _, q := range rd.query {
			params = append(params, map[string]any{"name": q.name, "in": "query", "required": false, "description": q.about,
				"schema": map[string]string{"type": "string"}})
		}
		paths["/api/"+rd.path] = map[string]any{"get": map[string]any{"operationId": rd.op, "summary": rd.summary, "parameters": params,
			"responses": map[string]any{"200": map[string]string{"description": "OK"}, "401": errResp("No valid context token"),
				"404": errResp("Not for this viewer")}}}
	}
	for _, a := range actions {
		props := map[string]any{}
		for _, p := range a.params {
			props[p] = map[string]string{"type": "string", "description": paramAbout[p]}
		}
		schema := map[string]any{"type": "object", "properties": props}
		if len(a.params) > 0 {
			schema["required"] = a.params
		}
		paths["/api/"+a.path] = map[string]any{"post": map[string]any{
			"operationId": a.op, "summary": a.summary + " (" + strings.Join(a.roles, ", ") + ")", "parameters": []any{ctxParam},
			"requestBody": map[string]any{"content": map[string]any{"application/json": map[string]any{
				"schema": schema}}},
			"responses": map[string]any{"200": map[string]string{"description": "Done"}, "400": errResp("A field is missing or wrong"),
				"401": errResp("No valid context token"), "403": errResp("Role not allowed"), "404": errResp("Not for this viewer"),
				"409": errResp("The row is not in a state this action takes")},
		}}
	}
	pageIDs := sortedPages()
	pathParam := map[string]map[string]any{
		"page":     {"description": "The screen: " + strings.Join(pageIDs, ", "), "schema": map[string]any{"type": "string", "enum": pageIDs}},
		"panel":    {"description": "The panel id, as the arrangement lists it", "schema": map[string]string{"type": "string"}},
		"op":       {"description": "hide, show, up, down, side or main", "schema": map[string]any{"type": "string", "enum": layoutOps}},
		"setup_id": {"description": "A saved setup's id, as the arrangement lists it", "schema": map[string]string{"type": "string"}},
	}
	for _, lc := range layoutCalls {
		params := []any{ctxParam}
		for _, name := range []string{"page", "panel", "op", "setup_id"} {
			if strings.Contains(lc.path, "{"+name+"}") {
				params = append(params, map[string]any{"name": name, "in": "path", "required": true,
					"description": pathParam[name]["description"], "schema": pathParam[name]["schema"]})
			}
		}
		if lc.method != http.MethodGet {
			params = append(params, map[string]any{"name": "Idempotency-Key", "in": "header", "required": false,
				"description": "Sent on to the core: a retry with the same key makes the change once", "schema": map[string]string{"type": "string"}})
		}
		op := map[string]any{"operationId": lc.op, "summary": lc.summary + " (anyone who can open the screen)", "parameters": params,
			"responses": map[string]any{"200": map[string]string{"description": "The arrangement after the call"},
				"400": errResp("A field is missing or wrong"), "401": errResp("No valid context token"),
				"403": errResp("Not allowed for this person"), "404": errResp("No such screen, panel or setup"),
				"409": errResp("The screen's saved setups are full, another setup has that name, or the Idempotency-Key was used for another change"),
				"502": errResp("The core can't be reached")}}
		if len(lc.body) > zero {
			props := map[string]any{}
			for _, f := range lc.body {
				typ := "string"
				if f == "default" {
					typ = "boolean"
				}
				props[f] = map[string]string{"type": typ, "description": layoutBodyAbout[f]}
			}
			op["requestBody"] = map[string]any{"content": map[string]any{"application/json": map[string]any{
				"schema": map[string]any{"type": "object", "properties": props}}}}
		}
		methods, _ := paths["/api/"+lc.path].(map[string]any)
		if methods == nil {
			methods = map[string]any{}
		}
		methods[strings.ToLower(lc.method)] = op
		paths["/api/"+lc.path] = methods
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"openapi": "3.0.3",
		"info":    map[string]string{"title": "QuickBooks Sync", "version": "1.0.4"},
		"servers": []map[string]string{{"url": "/m/" + ID}},
		"paths":   paths,
	})
}
