package quickbooks

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

type apiOp struct {
	OperationID string `json:"operationId"`
	Summary     string `json:"summary"`
}

func served(t *testing.T) (map[string]map[string]apiOp, []map[string]string) {
	t.Helper()
	w := httptest.NewRecorder()
	New(Config{}).Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/openapi.json", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("openapi.json: %d", w.Code)
	}
	var doc struct {
		Servers []map[string]string         `json:"servers"`
		Paths   map[string]map[string]apiOp `json:"paths"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	return doc.Paths, doc.Servers
}

// Every operation the module serves becomes an agent tool named after its operationId,
// so each one needs a unique operationId and a summary, and every /api/ route needs an
// operation.
func TestOpenAPIListsEveryAPIRoute(t *testing.T) {
	paths, servers := served(t)
	if len(servers) != 1 || servers[0]["url"] != "/m/"+ID {
		t.Fatalf("servers: %v", servers)
	}
	seen := map[string]string{}
	for p, methods := range paths {
		for m, op := range methods {
			if op.OperationID == "" || op.Summary == "" {
				t.Errorf("%s %s lacks an operationId or a summary", m, p)
			}
			if prev, dup := seen[op.OperationID]; dup {
				t.Errorf("operationId %s is on %s and %s %s", op.OperationID, prev, m, p)
			}
			seen[op.OperationID] = m + " " + p
		}
	}
	want := func(method, path string) {
		if _, ok := paths[path][strings.ToLower(method)]; !ok {
			t.Errorf("%s %s is registered but not in openapi.json", method, path)
		}
	}
	for _, rd := range New(Config{}).reads() {
		want(http.MethodGet, "/api/"+rd.path)
	}
	for _, a := range actions {
		want(http.MethodPost, "/api/"+a.path)
	}
	for _, lc := range layoutCalls {
		want(lc.method, "/api/"+lc.path)
	}
	// A route registered with a literal pattern outside the two tables must be listed
	// too, and a pattern built any other way must go through the tables.
	for _, pat := range registeredPatterns(t) {
		if pat == "GET /api/openapi.json" || !strings.Contains(pat, " /api/") {
			continue
		}
		if strings.HasSuffix(pat, "+") {
			if pat != "GET /api/+" && pat != "POST /api/+" && pat != "DELETE /api/+" {
				t.Errorf("route %q is built outside reads(), actions and layoutCalls", pat)
			}
			continue
		}
		method, path, _ := strings.Cut(pat, " ")
		want(method, path)
	}
}

// registeredPatterns reads every HandleFunc and Handle pattern in the module's Go files.
// A pattern made by adding to a literal comes back as the literal and a "+".
func registeredPatterns(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	fs := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		f, err := parser.ParseFile(fs, name, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || (sel.Sel.Name != "HandleFunc" && sel.Sel.Name != "Handle") {
				return true
			}
			arg, suffix := call.Args[0], ""
			if bin, ok := arg.(*ast.BinaryExpr); ok && bin.Op == token.ADD {
				arg, suffix = bin.X, "+"
			}
			if lit, ok := arg.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				s, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Fatal(err)
				}
				out = append(out, s+suffix)
			} else {
				t.Errorf("%s: a route pattern that is not a string literal", fs.Position(call.Pos()))
			}
			return true
		})
	}
	return out
}

// Every listed operation refuses a call without a context token.
func TestAPIRefusesWithoutContextToken(t *testing.T) {
	paths, _ := served(t)
	h := New(Config{}).Handler()
	for p, methods := range paths {
		for m := range methods {
			r := httptest.NewRequest(strings.ToUpper(m), p, strings.NewReader("{}"))
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), `"error"`) {
				t.Errorf("%s %s without a token: %d %s", m, p, w.Code, w.Body.String())
			}
		}
	}
}
