package qbo

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"sync"
	"testing"
)

// ProxyFromEnvironment caches its environment, so exercise the production defaults
// in a fresh process. The local proxy refuses CONNECT and never contacts a provider.
func TestOutboundHTTPSProxy(t *testing.T) {
	if os.Getenv("MODULE_PROXY_TEST_CHILD") == "1" {
		exerciseOutboundProxy(t)
		return
	}
	var mu sync.Mutex
	connects := map[string]int{}
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			t.Errorf("proxy method %s, want CONNECT", r.Method)
		}
		mu.Lock()
		connects[r.Host]++
		mu.Unlock()
		w.WriteHeader(http.StatusForbidden)
	}))
	defer proxy.Close()
	cmd := exec.Command(os.Args[0], "-test.run=^TestOutboundHTTPSProxy$")
	cmd.Env = []string{"MODULE_PROXY_TEST_CHILD=1", "HTTPS_PROXY=" + proxy.URL, "NO_PROXY=core"}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("proxy subprocess: %v\n%s", err, out)
	}
	mu.Lock()
	defer mu.Unlock()
	want := map[string]int{"quickbooks.api.intuit.com:443": 1, "sandbox-quickbooks.api.intuit.com:443": 1, "oauth.platform.intuit.com:443": 2, "developer.api.intuit.com:443": 1}
	if len(connects) != len(want) {
		t.Errorf("proxy destinations = %v, want %v", connects, want)
	}
	for host, count := range want {
		if connects[host] != count {
			t.Errorf("proxy CONNECT count for %s: %d, want %d", host, connects[host], count)
		}
	}
}

func exerciseOutboundProxy(t *testing.T) {
	ctx := context.Background()
	p := &HTTPProvider{Endpoints: IntuitEndpoints(), PerMinute: 400, Concurrent: 4}
	auth := p.Auth("production", t.Name(), t.Name())
	if _, err := auth.Exchange(ctx, t.Name(), "https://core/callback"); err == nil {
		t.Fatal("token exchange passed the refusing proxy")
	}
	if _, err := auth.Refresh(ctx, t.Name()); err == nil {
		t.Fatal("token refresh passed the refusing proxy")
	}
	if err := auth.Revoke(ctx, t.Name()); err == nil {
		t.Fatal("token revoke passed the refusing proxy")
	}
	for _, environment := range []string{"production", "sandbox"} {
		books := p.Open(Conn{Environment: environment, RealmID: environment}, &fakeTokens{tok: t.Name()})
		if _, err := books.Company(ctx); err == nil {
			t.Fatalf("%s API passed the refusing proxy", environment)
		}
	}
}
