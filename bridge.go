package quickbooks

import (
	"context"
	"encoding/json"
	"html/template"
	"net/http"
	"net/url"
)

// The frame bridge (E07). A module page runs in the core's sandboxed frame: the staff
// frame sandbox allows no top navigation, and the context token the page was rendered
// with goes stale while the page stays open. The module cannot renew that token itself
// — the core's bridge on the parent page holds the viewer's session — so the module's
// pages speak to it with postMessage, in the CORE-09 message shapes:
//
//   - togavsu:navigate {page, params}: the parent opens page in the top window; the
//     core's tab page then issues a fresh context token and copies params into the
//     frame's URL, so the screen reopens with the user and the state it had.
//   - togavsu:context.refresh {request_id}: the parent fetches a fresh token for the
//     frame; it answers togavsu:context.token {request_id, token}, or
//     togavsu:context.error {request_id, code} with code "session_expired".
//
// The client half of the bridge is an inline script gated by a per-render CSP nonce,
// the way the core gates its own bridge. A page opened outside a frame has no parent
// to ask, and keeps the plain answers it gave before.

// nonceKey carries the per-render CSP nonce to the screen's Base.
type nonceKey struct{}

// withFrameNonce puts a screen's nonce in the request context, for s.base to render.
func withFrameNonce(ctx context.Context, nonce string) context.Context {
	return context.WithValue(ctx, nonceKey{}, nonce)
}

// frameNonceFrom reads the nonce page() put in the context; empty off a screen.
func frameNonceFrom(ctx context.Context) string {
	n, _ := ctx.Value(nonceKey{}).(string)
	return n
}

// bridgeJS is the client half of the CORE-09 bridge, on every screen. It only
// intercepts the widget's links: the staff frame sandbox blocks target=_top, so the
// parent's bridge navigates the top window instead. The href stays for the no-script
// and frame-less cases.
const bridgeJS = `(function () {
  var framed = !!(window.parent && window.parent !== window);
  document.addEventListener("click", function (ev) {
    var a = ev.target && ev.target.closest ? ev.target.closest("a[data-count]") : null;
    if (!a || !framed) { return; }
    ev.preventDefault();
    var href = a.getAttribute("href") || "";
    var cut = href.indexOf("?");
    var page = cut >= 0 ? href.slice(0, cut) : href;
    var params = {};
    if (cut >= 0) {
      href.slice(cut + 1).split("&").forEach(function (kv) {
        var p = kv.split("=");
        if (p[0]) { params[decodeURIComponent(p[0])] = decodeURIComponent(p[1] || ""); }
      });
    }
    window.parent.postMessage({ type: "togavsu:navigate", page: page, params: params }, "*");
  });
})();`

// navigateTmpl answers a form action that ran: it asks the parent to open the
// action's tab, where the core issues a fresh token and copies the query back into
// the frame. The notice and the page's own state ride along as params.
var navigateTmpl = template.Must(template.New("navigate").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>QuickBooks</title>
<script nonce="{{.Nonce}}">
(function () {
  var page = {{.Page}};
  var params = {{.Params}};
  var fallback = {{.Fallback}};
  if (window.parent && window.parent !== window) {
    window.parent.postMessage({ type: "togavsu:navigate", page: page, params: params }, "*");
  } else {
    window.location.replace(fallback);
  }
})();
</script>
</head><body>
<p>{{.Message}}</p>
<p><a href="{{.FallbackHref}}">Continue to QuickBooks</a></p>
</body></html>`))

// recoveredParam marks a request that already went through one automatic bridge
// refresh, so a repeated 401 stops looping and shows manual recovery guidance.
const recoveredParam = "_recovered"

// recoverTmpl answers a request whose context token the core refused. Neither the
// action nor the page ran, so nothing is lost by trying once more: in a frame the
// page asks the parent for a fresh token — the same form goes once more for an
// action, the page reopens itself for a screen. Each retry carries _recovered=1 so a
// second refusal stops automatic recovery instead of looping. An expired session
// cannot be renewed from here; the page says so and offers a way back in that escapes
// the sandbox (allow-popups), where the core signs the window in if the session is gone.
var recoverTmpl = template.Must(template.New("recover").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>QuickBooks</title>
</head><body>
<h1>QuickBooks</h1>
<p id="msg">{{.Message}}</p>
<p><a href="{{.TabLink}}" target="_blank" rel="noopener">Open QuickBooks in a new window</a></p>{{if .Auto}}
<script nonce="{{.Nonce}}">
(function () {
  var framed = !!(window.parent && window.parent !== window);
  var msg = document.getElementById("msg");
  var fields = {{.Fields}};
  if (!framed) {
    msg.textContent = {{.Unframed}};
    return;
  }
  var rid = "{{.Nonce}}";
  var settled = false;
  var timer = window.setTimeout(function () {
    if (settled) { return; }
    settled = true;
    msg.textContent = "Togavsu did not answer the fresh check. Open QuickBooks again from Togavsu, or use the link below.";
  }, {{.Wait}});
  window.addEventListener("message", function (ev) {
    var d = ev.data;
    if (settled || !d || typeof d !== "object" || d.request_id !== rid) { return; }
    if (d.type === "togavsu:context.token" && d.token) {
      settled = true;
      window.clearTimeout(timer);
      if (fields) {
        // The action never ran (the core refused the page's old token), so the
        // same form goes once more, carrying the fresh token and a retry marker.
        var form = document.createElement("form");
        form.method = "post";
        form.action = window.location.pathname;
        var hasContext = false;
        for (var name in fields) {
          if (!Object.prototype.hasOwnProperty.call(fields, name) || name === "_recovered") { continue; }
          var input = document.createElement("input");
          input.type = "hidden";
          input.name = name;
          if (name === "context") {
            hasContext = true;
            input.value = d.token;
          } else {
            input.value = fields[name];
          }
          form.appendChild(input);
        }
        if (!hasContext) {
          var ctx = document.createElement("input");
          ctx.type = "hidden";
          ctx.name = "context";
          ctx.value = d.token;
          form.appendChild(ctx);
        }
        var marker = document.createElement("input");
        marker.type = "hidden";
        marker.name = "_recovered";
        marker.value = "1";
        form.appendChild(marker);
        document.body.appendChild(form);
        form.submit();
      } else {
        var q = new URLSearchParams(window.location.search);
        q.set("context", d.token);
        q.set("_recovered", "1");
        window.location.replace(window.location.pathname + "?" + q.toString());
      }
    } else if (d.type === "togavsu:context.error") {
      settled = true;
      window.clearTimeout(timer);
      if (d.code === "session_expired") {
        msg.textContent = "Your Togavsu session has expired. Sign in to Togavsu, then open QuickBooks again — or use the link below.";
      } else {
        msg.textContent = "Togavsu could not renew the page check. Open QuickBooks again from Togavsu, or use the link below.";
      }
    }
  });
  window.parent.postMessage({ type: "togavsu:context.refresh", request_id: rid }, "*");
})();
</script>{{end}}
</body></html>`))

// frameNonce is the per-render CSP nonce for an inline bridge script.
func frameNonce() string { return randomToken() }

// bridgeCSP is the policy for a page that carries the client bridge: the one inline
// script is allowed by its nonce, and nothing else may run, load or post. 'self'
// keeps the core's stylesheet, which draws the setup bar and the panels' Customize
// buttons.
func bridgeCSP(nonce string) string {
	return "default-src 'none'; style-src 'self' 'unsafe-inline'; script-src 'nonce-" + nonce + "'; form-action 'self'"
}

// bridgeJSON renders a value for the JSON position inside an inline script. The
// encoder escapes <, > and &, so no value can close the script element.
func bridgeJSON(v any) template.JS {
	b, err := json.Marshal(v)
	if err != nil {
		return "null"
	}
	return template.JS(b)
}

func (s *Server) writeBridgePage(w http.ResponseWriter, status int, t *template.Template, nonce string, data map[string]any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", bridgeCSP(nonce))
	w.WriteHeader(status)
	if err := t.Execute(w, data); err != nil {
		s.log.Printf("render %s: %v", t.Name(), err)
	}
}

// navigateResponse answers a form action that ran. The frame keeps the user: the
// page asks the parent's bridge to open the action's tab, where the core issues a
// fresh context token and copies the query back into the frame. The action's notice
// and the page's own state (status, month, matter_id) ride along, so the return
// keeps them. The old-style address is the fallback for a frame-less open.
func (s *Server) navigateResponse(w http.ResponseWriter, r *http.Request, a action, msg string) {
	params := url.Values{}
	if ret, err := url.ParseQuery(r.PostForm.Get("return")); err == nil {
		for k, vs := range ret {
			if k == "context" || k == "done" || k == recoveredParam {
				continue
			}
			params[k] = vs
		}
	}
	params.Set("done", msg)
	flat := map[string]string{}
	for k, vs := range params {
		if len(vs) > zero {
			flat[k] = vs[zero]
		}
	}
	q := url.Values{"context": {contextToken(r)}}
	for k, vs := range params {
		q[k] = vs
	}
	fallback := a.tab + "?" + q.Encode()
	nonce := frameNonce()
	data := map[string]any{
		"Nonce":        nonce,
		"Message":      msg,
		"Page":         bridgeJSON("/modules/" + ID + "/tabs/" + a.tab),
		"Params":       bridgeJSON(flat),
		"Fallback":     bridgeJSON(fallback),
		"FallbackHref": fallback,
	}
	s.writeBridgePage(w, http.StatusOK, navigateTmpl, nonce, data)
}

// recoveryPage answers a request whose context token the core refused. link is the
// core page the recovery offers as a way back in; unframed is the plain answer a
// frame-less open keeps. fields, when set, is the action's form: it is sent once
// more with the fresh token, because the core refused the old one before the action
// ran. When alreadyRetried is true, automatic refresh is skipped so the frame never
// loops across page loads.
func (s *Server) recoveryPage(w http.ResponseWriter, r *http.Request, link, message, unframed string, fields url.Values, alreadyRetried bool) {
	if alreadyRetried {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'none'")
		w.WriteHeader(http.StatusUnauthorized)
		if err := recoverTmpl.Execute(w, map[string]any{
			"Auto":    false,
			"Message": message,
			"TabLink": link,
		}); err != nil {
			s.log.Printf("render %s: %v", recoverTmpl.Name(), err)
		}
		return
	}
	var jsFields template.JS = "null"
	if fields != nil {
		flat := map[string]string{}
		for k, vs := range fields {
			if len(vs) > zero {
				flat[k] = vs[zero]
			}
		}
		jsFields = bridgeJSON(flat)
	}
	nonce := frameNonce()
	data := map[string]any{
		"Auto":     true,
		"Nonce":    nonce,
		"Message":  message,
		"Fields":   jsFields,
		"Unframed": bridgeJSON(unframed),
		"TabLink":  link,
		// The page's own nonce is the refresh request_id (no randomness in the
		// page), and the wait comes from the module, not a literal in the script.
		"Wait": recoveryWait.Milliseconds(),
	}
	s.writeBridgePage(w, http.StatusUnauthorized, recoverTmpl, nonce, data)
}

// recoveryLink is the core page a recovery offers as a way back in: the tab the
// screen belongs to, with the matter a matter screen was opened on.
func recoveryLink(name string, r *http.Request) string {
	tab := name
	switch name {
	case "widget":
		tab = "books"
	case "matter":
		if id := r.URL.Query().Get("matter_id"); id != "" {
			return "/modules/" + ID + "/tabs/matter?matter_id=" + url.QueryEscape(id)
		}
		tab = "books"
	}
	return "/modules/" + ID + "/tabs/" + tab
}

// returnState is the page's own query without the context token, the retry marker,
// and the last action's notice: the state an action's return keeps.
func returnState(r *http.Request) string {
	q := url.Values{}
	for k, vs := range r.URL.Query() {
		if k == "context" || k == "done" || k == recoveredParam {
			continue
		}
		q[k] = vs
	}
	return q.Encode()
}
