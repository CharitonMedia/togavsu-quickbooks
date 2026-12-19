package quickbooks

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// callLayoutAPI calls one of the module's layout endpoints with a context token.
func callLayoutAPI(t *testing.T, s *Server, tok, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	if tok != "" {
		r.Header.Set("X-Togavsu-Context-Token", tok)
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

// Each layout endpoint calls the core's matching layout call as the caller, forwards the
// body, and answers the core's arrangement.
func TestLayoutAPICallsTheCore(t *testing.T) {
	base := "/api/v1/modules/" + ID + "/layout-pages/books"
	for _, c := range []struct {
		method, path, body, core, forwarded string
	}{
		{http.MethodGet, "/api/layouts/books", "", "GET " + base, ""},
		{http.MethodPost, "/api/layouts/books/panels/books/up", `{"past":"rows"}`, "POST " + base + "/panels/books/up", `"past":"rows"`},
		{http.MethodPost, "/api/layouts/books/panels/filter/hide", "", "POST " + base + "/panels/filter/hide", `"past":""`},
		{http.MethodPost, "/api/layouts/books/setups", `{"name":" Month end ","default":true}`, "POST " + base + "/setups", `"default":true,"name":"Month end"`},
		{http.MethodPost, "/api/layouts/books/setups/setup-1/apply", "", "POST " + base + "/setups/setup-1/apply", ""},
		{http.MethodPost, "/api/layouts/books/setups/setup-1/default", "", "POST " + base + "/setups/setup-1/default", ""},
		{http.MethodPost, "/api/layouts/books/setups/setup-1/rename", `{"name":"Quarter end"}`, "POST " + base + "/setups/setup-1/rename", `"name":"Quarter end"`},
		{http.MethodPost, "/api/layouts/books/setups/setup-1/overwrite", "", "POST " + base + "/setups/setup-1/overwrite", "{}"},
		{http.MethodDelete, "/api/layouts/books/setups/setup-1", "", "DELETE " + base + "/setups/setup-1", ""},
		{http.MethodPost, "/api/layouts/books/reset", `{"setup_id":"setup-2"}`, "POST " + base + "/reset", `"setup_id":"setup-2"`},
		{http.MethodPost, "/api/layouts/books/role-layout", `{"role":"staff"}`, "POST " + base + "/role-layout", `"role":"staff"`},
	} {
		fc, s := newLayoutCore(t)
		w := callLayoutAPI(t, s, fc.viewer, c.method, c.path, c.body)
		if w.Code != http.StatusOK {
			t.Fatalf("%s %s: %d %s", c.method, c.path, w.Code, w.Body.String())
		}
		var a struct {
			Page   string `json:"page"`
			Panels []struct {
				ID string `json:"id"`
			} `json:"panels"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil || a.Page != "m."+ID+".books" || len(a.Panels) != len(fc.order) {
			t.Fatalf("%s %s answer: %s", c.method, c.path, w.Body.String())
		}
		if len(fc.calls) != one || fc.calls[zero] != c.core {
			t.Fatalf("%s %s called %v", c.method, c.path, fc.calls)
		}
		if c.forwarded != "" && !strings.Contains(fc.bodies[zero], c.forwarded) {
			t.Fatalf("%s %s forwarded %s", c.method, c.path, fc.bodies[zero])
		}
	}
}

// A move through the endpoint changes what the screen then draws.
func TestLayoutAPIMoveChangesTheScreen(t *testing.T) {
	fc, s := newLayoutCore(t)
	if w := callLayoutAPI(t, s, fc.viewer, http.MethodPost, "/api/layouts/books/panels/books/up", `{"past":"rows"}`); w.Code != http.StatusOK {
		t.Fatalf("move: %d %s", w.Code, w.Body.String())
	}
	r := httptest.NewRequest(http.MethodGet, "/books", nil)
	v := Viewer{Token: fc.viewer, Roles: []string{"accountant"}}
	if got := drawnPanels(render(t, "books", s.withLayout(r, v, BooksView{Base: Base{Context: fc.viewer}, Status: "exceptions"}))); got != "status filter books rows" {
		t.Fatalf("after move %q", got)
	}
}

// The core's refusal comes back with a fitting status and the core's message.
func TestLayoutAPIMapsCoreErrors(t *testing.T) {
	for _, c := range []struct {
		status int
		code   string
		want   int
	}{
		{http.StatusBadRequest, "validation", http.StatusBadRequest},
		{http.StatusForbidden, "forbidden", http.StatusForbidden},
		{http.StatusNotFound, "not_found", http.StatusNotFound},
		{http.StatusConflict, "layout_limit", http.StatusConflict},
		{http.StatusConflict, "conflict", http.StatusConflict},
		{http.StatusConflict, "idempotency_conflict", http.StatusConflict},
		{http.StatusForbidden, "scope_denied", http.StatusForbidden},
		{http.StatusUnauthorized, "unauthenticated", http.StatusUnauthorized},
		{http.StatusInternalServerError, "", http.StatusBadGateway},
	} {
		fc, s := newLayoutCore(t)
		fc.refuse, fc.problem = c.status, `{"code":"`+c.code+`","message":"Sample refusal line."}`
		w := callLayoutAPI(t, s, fc.viewer, http.MethodPost, "/api/layouts/books/setups", `{"name":"Sample"}`)
		if w.Code != c.want || !strings.Contains(w.Body.String(), `"error"`) {
			t.Fatalf("%s: %d %s", c.code, w.Code, w.Body.String())
		}
		if c.code != "" && !strings.Contains(w.Body.String(), "Sample refusal line.") {
			t.Fatalf("%s lost the core's message: %s", c.code, w.Body.String())
		}
	}
}

// An unknown screen is 404 without a core call; no token is 401; a module with no core
// or token says the core can't be reached; a bad body is 400; an acknowledged write is
// answered as the core answered it.
func TestLayoutAPIRefusals(t *testing.T) {
	fc, s := newLayoutCore(t)
	if w := callLayoutAPI(t, s, fc.viewer, http.MethodGet, "/api/layouts/widget", ""); w.Code != http.StatusNotFound || len(fc.calls) != zero {
		t.Fatalf("unknown page: %d %s %v", w.Code, w.Body.String(), fc.calls)
	}
	if w := callLayoutAPI(t, s, "", http.MethodGet, "/api/layouts/books", ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("no token: %d", w.Code)
	}
	if w := callLayoutAPI(t, s, fc.viewer, http.MethodPost, "/api/layouts/books/setups", "{"); w.Code != http.StatusBadRequest {
		t.Fatalf("bad body: %d", w.Code)
	}
	if w := callLayoutAPI(t, s, fakeToken(t), http.MethodGet, "/api/layouts/books", ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("unverified token: %d", w.Code)
	}
	for _, bare := range []*Server{New(Config{}), New(Config{Core: "http://127.0.0.1:1"})} {
		w := callLayoutAPI(t, bare, fakeToken(t), http.MethodGet, "/api/layouts/books", "")
		if w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), "can't reach the core") {
			t.Fatalf("no core: %d %s", w.Code, w.Body.String())
		}
	}
	fc.writeAck = true
	if w := callLayoutAPI(t, s, fc.viewer, http.MethodPost, "/api/layouts/books/reset", ""); w.Code != http.StatusOK ||
		strings.TrimSpace(w.Body.String()) != `{"acknowledged":true}` {
		t.Fatalf("acknowledged: %d %s", w.Code, w.Body.String())
	}
}

// A context check the core can't answer (it is down, or fails) is "can't reach the
// core", not a sign-in problem; only the core's refusal of the token is 401.
func TestLayoutAPIVerifyOutageIsNotUnauthorized(t *testing.T) {
	fc, s := newLayoutCore(t)
	fc.verify = http.StatusInternalServerError
	if w := callLayoutAPI(t, s, fc.viewer, http.MethodGet, "/api/layouts/books", ""); w.Code != http.StatusBadGateway {
		t.Fatalf("core 500 on verify: %d %s", w.Code, w.Body.String())
	}
	down := httptest.NewServer(http.NotFoundHandler())
	down.Close()
	s = New(Config{Core: down.URL, Token: fakeToken(t)})
	if w := callLayoutAPI(t, s, fakeToken(t), http.MethodPost, "/api/layouts/books/setups", `{"name":"Sample"}`); w.Code != http.StatusBadGateway {
		t.Fatalf("core unreachable on verify: %d %s", w.Code, w.Body.String())
	}
}

// The caller's Idempotency-Key goes on to the core with a layout change, and the OpenAPI
// document lists the header on every layout change and on no read.
func TestLayoutAPIPassesIdempotencyKey(t *testing.T) {
	fc, s := newLayoutCore(t)
	key := fakeToken(t)
	r := httptest.NewRequest(http.MethodPost, "/api/layouts/books/panels/filter/hide", strings.NewReader("{}"))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Togavsu-Context-Token", fc.viewer)
	r.Header.Set("Idempotency-Key", key)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != http.StatusOK || len(fc.keys) != one || fc.keys[zero] != key {
		t.Fatalf("key not forwarded: %d", w.Code)
	}
	doc := callLayoutAPI(t, s, fc.viewer, http.MethodGet, "/api/openapi.json", "")
	var spec struct {
		Paths map[string]map[string]struct {
			Parameters []struct{ Name, In string } `json:"parameters"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(doc.Body.Bytes(), &spec); err != nil {
		t.Fatal(err)
	}
	seen := zero
	for path, ops := range spec.Paths {
		if !strings.HasPrefix(path, "/api/layouts/") {
			continue
		}
		for method, op := range ops {
			has := false
			for _, p := range op.Parameters {
				has = has || (p.Name == "Idempotency-Key" && p.In == "header")
			}
			if has != (method != "get") {
				t.Fatalf("%s %s: Idempotency-Key listed %v", method, path, has)
			}
			seen++
		}
	}
	if seen != len(layoutCalls) {
		t.Fatalf("openapi lists %d layout operations, want %d", seen, len(layoutCalls))
	}
}
