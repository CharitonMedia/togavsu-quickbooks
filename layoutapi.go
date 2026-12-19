package quickbooks

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strings"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

// Agent endpoints for screen layouts. Each one does what a setup bar or Customize button
// does on a screen, as JSON under /api/layouts/: the module asks the core as the caller
// (their context token) and answers the core's arrangement. Only the module's declared
// layout pages (books, setup, matter) are accepted.

// layoutCall is one layout endpoint. path is under /api/; run makes the core call.
type layoutCall struct {
	method  string
	path    string
	op      string
	summary string
	body    []string
	run     func(c modulekit.LayoutClient, ctx context.Context, tok, page string, r *http.Request, in layoutBody) (modulekit.LayoutArrangement, error)
}

// layoutBody is every field a layout endpoint reads from its JSON body.
type layoutBody struct {
	Past    string `json:"past"`
	Name    string `json:"name"`
	Default bool   `json:"default"`
	SetupID string `json:"setup_id"`
	Role    string `json:"role"`
}

func setupOf(r *http.Request) modulekit.ID { return modulekit.ID(r.PathValue("setup_id")) }

// layoutCalls lists the layout endpoints, for the routes and openapi.json.
var layoutCalls = []layoutCall{
	{http.MethodGet, "layouts/{page}", "getLayout", "A person's arrangement of one QuickBooks screen: panels in order, saved setups, Reset choices", nil,
		func(c modulekit.LayoutClient, ctx context.Context, tok, page string, _ *http.Request, _ layoutBody) (modulekit.LayoutArrangement, error) {
			return c.Arrangement(ctx, tok, page)
		}},
	{http.MethodPost, "layouts/{page}/panels/{panel}/{op}", "changeLayoutPanel", "Hide, show or move one panel: op is hide, show, up, down, side or main", []string{"past"},
		func(c modulekit.LayoutClient, ctx context.Context, tok, page string, r *http.Request, in layoutBody) (modulekit.LayoutArrangement, error) {
			return c.PanelOp(ctx, tok, page, r.PathValue("panel"), r.PathValue("op"), in.Past)
		}},
	{http.MethodPost, "layouts/{page}/setups", "saveLayoutSetup", "Save the current arrangement as a named setup", []string{"name", "default"},
		func(c modulekit.LayoutClient, ctx context.Context, tok, page string, _ *http.Request, in layoutBody) (modulekit.LayoutArrangement, error) {
			return c.SaveSetup(ctx, tok, page, strings.TrimSpace(in.Name), in.Default)
		}},
	{http.MethodPost, "layouts/{page}/setups/{setup_id}/apply", "applyLayoutSetup", "Open a saved setup, or the standard layout", nil,
		func(c modulekit.LayoutClient, ctx context.Context, tok, page string, r *http.Request, _ layoutBody) (modulekit.LayoutArrangement, error) {
			return c.ApplySetup(ctx, tok, page, setupOf(r))
		}},
	{http.MethodPost, "layouts/{page}/setups/{setup_id}/default", "defaultLayoutSetup", "Make a saved setup the default and open it", nil,
		func(c modulekit.LayoutClient, ctx context.Context, tok, page string, r *http.Request, _ layoutBody) (modulekit.LayoutArrangement, error) {
			return c.DefaultSetup(ctx, tok, page, setupOf(r))
		}},
	{http.MethodPost, "layouts/{page}/setups/{setup_id}/rename", "renameLayoutSetup", "Rename a saved setup", []string{"name"},
		func(c modulekit.LayoutClient, ctx context.Context, tok, page string, r *http.Request, in layoutBody) (modulekit.LayoutArrangement, error) {
			return c.RenameSetup(ctx, tok, page, strings.TrimSpace(in.Name), setupOf(r))
		}},
	{http.MethodPost, "layouts/{page}/setups/{setup_id}/overwrite", "overwriteLayoutSetup", "Replace a saved setup with the current arrangement", nil,
		func(c modulekit.LayoutClient, ctx context.Context, tok, page string, r *http.Request, _ layoutBody) (modulekit.LayoutArrangement, error) {
			return c.OverwriteSetup(ctx, tok, page, setupOf(r))
		}},
	{http.MethodDelete, "layouts/{page}/setups/{setup_id}", "deleteLayoutSetup", "Delete a saved setup", nil,
		func(c modulekit.LayoutClient, ctx context.Context, tok, page string, r *http.Request, _ layoutBody) (modulekit.LayoutArrangement, error) {
			return c.DeleteSetup(ctx, tok, page, setupOf(r))
		}},
	{http.MethodPost, "layouts/{page}/reset", "resetLayout", "Open a Reset choice; with no setup_id, the default setup, else the standard layout", []string{"setup_id"},
		func(c modulekit.LayoutClient, ctx context.Context, tok, page string, _ *http.Request, in layoutBody) (modulekit.LayoutArrangement, error) {
			return c.Reset(ctx, tok, page, modulekit.ID(in.SetupID))
		}},
	{http.MethodPost, "layouts/{page}/role-layout", "setLayoutRole", "Make the current arrangement the starting layout for a role (the core lets only admins)", []string{"role"},
		func(c modulekit.LayoutClient, ctx context.Context, tok, page string, _ *http.Request, in layoutBody) (modulekit.LayoutArrangement, error) {
			return c.SetRoleLayout(ctx, tok, page, in.Role)
		}},
}

// layoutBodyAbout says in plain words what a layout endpoint's body field holds.
var layoutBodyAbout = map[string]string{
	"past":     "The shown panel to move past; leave it out to move past the next shown panel",
	"name":     "The setup's name",
	"default":  "true to make the setup the default for this screen",
	"setup_id": "A Reset choice's id; leave it out for the default setup, else the standard layout",
	"role":     "The role that starts from this arrangement",
}

// layoutOps are the panel changes changeLayoutPanel takes.
var layoutOps = []string{modulekit.PanelHide, modulekit.PanelShow, modulekit.PanelUp, modulekit.PanelDown, modulekit.PanelSide, modulekit.PanelMain}

// sortedPages are the declared layout page ids, sorted.
func sortedPages() []string {
	var out []string
	for id := range declared() {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// layoutAPIRoutes mounts the layout endpoints.
func (s *Server) layoutAPIRoutes(m *http.ServeMux) {
	for _, lc := range layoutCalls {
		switch lc.method {
		case http.MethodGet:
			m.HandleFunc("GET /api/"+lc.path, s.layoutAPI(lc))
		case http.MethodPost:
			m.HandleFunc("POST /api/"+lc.path, s.layoutAPI(lc))
		case http.MethodDelete:
			m.HandleFunc("DELETE /api/"+lc.path, s.layoutAPI(lc))
		}
	}
}

func (s *Server) layoutAPI(lc layoutCall) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tok := contextToken(r)
		if tok == "" {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "a context token is required"})
			return
		}
		if s.c.Core == "" || s.c.Token == "" {
			status, msg := statusOf(errors.New("no core"))
			writeJSON(w, status, map[string]string{"error": msg})
			return
		}
		page := r.PathValue("page")
		if _, ok := declared()[page]; !ok {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "no QuickBooks screen is called " + page})
			return
		}
		var in layoutBody
		if r.Method != http.MethodGet {
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil && !errors.Is(err, io.EOF) {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "the body is a JSON object"})
				return
			}
		}
		v, err := s.viewer(r)
		if err != nil {
			status, msg := viewerErrStatus(err)
			writeJSON(w, status, map[string]string{"error": msg})
			return
		}
		ctx := r.Context()
		if key := r.Header.Get("Idempotency-Key"); key != "" {
			ctx = context.WithValue(ctx, idempotencyKey{}, key)
		}
		a, err := lc.run(s.layoutClient(), ctx, v.Token, page, r, in)
		if err != nil {
			status, msg := layoutErrStatus(err)
			writeJSON(w, status, map[string]string{"error": msg})
			return
		}
		// A token with layouts:write and not layouts:read gets {"acknowledged": true} from
		// the core, which reads as an arrangement with no page; answer it as the core did.
		if a.Page == "" {
			writeJSON(w, http.StatusOK, map[string]bool{"acknowledged": true})
			return
		}
		writeJSON(w, http.StatusOK, a)
	}
}

// layoutErrStatus maps the core's refusal of a layout call to the module's status and a
// line for the caller: the core's message when it has one.
func layoutErrStatus(err error) (int, string) {
	status := http.StatusBadGateway
	switch modulekit.Code(err) {
	case "validation":
		status = http.StatusBadRequest
	case "unauthenticated":
		status = http.StatusUnauthorized
	case "forbidden", "scope_denied":
		status = http.StatusForbidden
	case "not_found":
		status = http.StatusNotFound
	case "layout_limit", "conflict", "idempotency_conflict":
		status = http.StatusConflict
	default:
		_, msg := statusOf(err)
		return status, msg
	}
	return status, layoutMessage(err)
}

// layoutMessage is the core's message in a layout refusal: the innermost error of the
// chain is the core's problem, written "code: message".
func layoutMessage(err error) string {
	inner := err
	for u := errors.Unwrap(inner); u != nil; u = errors.Unwrap(inner) {
		inner = u
	}
	msg := strings.TrimSpace(strings.TrimPrefix(inner.Error(), modulekit.Code(err)+":"))
	if msg == "" {
		return "Togavsu refused the layout change (" + modulekit.Code(err) + ")"
	}
	return msg
}

// viewerErrStatus is the answer when the context check fails. Only the core's refusal of
// the token (a 4xx) is 401; a core that can't be reached or fails is the module's "can't
// reach the core", so an agent can tell an outage from a bad token.
func viewerErrStatus(err error) (int, string) {
	var ce *CoreError
	if errors.As(err, &ce) && ce.Status < http.StatusInternalServerError {
		return http.StatusUnauthorized, "a context token is required"
	}
	if errors.Is(err, errNoViewer) {
		return http.StatusUnauthorized, "a context token is required"
	}
	return http.StatusBadGateway, "QuickBooks Sync can't reach the core right now"
}
