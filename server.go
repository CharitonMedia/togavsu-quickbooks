package quickbooks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu-quickbooks/internal/wire"
	"github.com/CharitonMedia/togavsu-quickbooks/qbo"
)

// Config is what the container gets: the core's address, its secrets, its own database
// login and the QuickBooks provider (the Intuit adapter, or the fake in tests).
type Config struct {
	Core          string
	Token         string
	WebhookSecret string
	DB            *sql.DB
	HTTP          *http.Client
	QBO           qbo.Provider
	Now           func() time.Time
	// Log receives operational lines. It never gets a token or the client secret.
	Log io.Writer
}

// Server is the module.
type Server struct {
	c     Config
	core  *core
	store *store
	log   *log.Logger
	// work serializes the worker, the reconcile and the actions that change rows.
	work sync.Mutex
	tok  struct {
		sync.Mutex
		access  string
		expires int64
	}
}

// New returns the module server.
func New(c Config) *Server {
	if c.HTTP == nil {
		c.HTTP = http.DefaultClient
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.Log == nil {
		c.Log = io.Discard
	}
	if c.QBO == nil {
		c.QBO = &qbo.HTTPProvider{Endpoints: qbo.IntuitEndpoints(), HTTP: c.HTTP, PerMinute: limits().PerMinute,
			Concurrent: limits().Concurrent, Now: c.Now}
	}
	return &Server{c: c, core: &core{base: c.Core, token: c.Token, hc: c.HTTP, pageLimit: limits().CorePageLimit},
		store: &store{db: c.DB}, log: log.New(c.Log, "quickbooks ", zero)}
}

func (s *Server) now() time.Time { return s.c.Now().UTC() }

// Handler serves the screens, the agent API, OAuth and the event webhook.
func (s *Server) Handler() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /widget", s.page(s.widgetData, "widget"))
	m.HandleFunc("GET /books", s.page(s.booksData, "books"))
	m.HandleFunc("GET /setup", s.page(s.setupData, "setup"))
	m.HandleFunc("GET /matter", s.page(s.matterData, "matter"))
	for _, rd := range s.reads() {
		m.HandleFunc("GET /api/"+rd.path, s.api(rd.data))
	}
	for _, a := range actions {
		m.HandleFunc("POST /"+a.path, s.formAction(a))
		m.HandleFunc("POST /api/"+a.path, s.apiAction(a))
	}
	m.HandleFunc("GET /api/openapi.json", s.openapi)
	m.HandleFunc("GET /oauth/start", s.oauthStart)
	m.HandleFunc("GET /oauth/callback", s.oauthCallback)
	m.HandleFunc("POST /events", s.events)
	m.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })
	s.layoutRoutes(m)
	s.layoutAPIRoutes(m)
	return m
}

// Run drives the worker every tick until ctx ends.
func (s *Server) Run(ctx context.Context) {
	t := time.NewTicker(seconds(limits().TickSeconds))
	defer t.Stop()
	for {
		if err := s.Tick(ctx); err != nil {
			s.log.Printf("worker: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// contextToken finds the frame's or agent's context token.
func contextToken(r *http.Request) string {
	if t := r.Header.Get(wire.ContextHeader); t != "" {
		return t
	}
	if t := r.URL.Query().Get("context"); t != "" {
		return t
	}
	if r.Method == http.MethodPost {
		return r.FormValue("context")
	}
	return ""
}

// errNoViewer is a request with no context token, or one that names no viewer.
var errNoViewer = errors.New("no valid context token")

func (s *Server) viewer(r *http.Request) (Viewer, error) {
	tok := contextToken(r)
	if tok == "" {
		return Viewer{}, errNoViewer
	}
	return s.core.verify(r.Context(), tok)
}

// httpError is an error with the status the module answers.
type httpError struct {
	status int
	msg    string
}

func (e *httpError) Error() string { return e.msg }

func errStatus(status int, msg string) error { return &httpError{status: status, msg: msg} }

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func statusOf(err error) (int, string) {
	if he, ok := err.(*httpError); ok {
		return he.status, he.msg
	}
	if isNotFound(err) {
		return http.StatusNotFound, "not found"
	}
	return http.StatusBadGateway, "QuickBooks Sync can't reach the core right now"
}

// events receives the core's signed webhooks: verified, recorded once, and turned into a
// pending sync row.
func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, limits().EventBodyBytes))
	if err != nil {
		http.Error(w, "bad body", http.StatusBadRequest)
		return
	}
	if err := wire.VerifyWebhook(s.c.WebhookSecret, r.Header.Get(wire.SignatureHeader), body, s.now(), seconds(limits().SkewSeconds)); err != nil {
		http.Error(w, "bad signature", http.StatusUnauthorized)
		return
	}
	var ev wire.EventPayload
	if err := json.Unmarshal(body, &ev); err != nil || ev.ID == "" {
		http.Error(w, "bad event", http.StatusBadRequest)
		return
	}
	if err := s.receive(r.Context(), ev); err != nil {
		s.log.Printf("event %s: %v", ev.Action, err)
		http.Error(w, "not stored", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// eventRecord is the record type each event family carries when it names one of the
// module's records.
var eventRecord = map[string]string{"invoice": "invoice", "payment": "payment", "expense": "expense"}

// refundedPayments lists, through the books reader, the payments on a matter that carry a
// completed refund. A refund event names the refund, not its payment; requeueing every
// refunded payment on the matter is safe because an unchanged payload makes no QBO call.
func (s *Server) refundedPayments(ctx context.Context, matterID string) ([]string, error) {
	if matterID == "" {
		return nil, nil
	}
	list, err := listAll[Payment](ctx, s.core, "/api/v1/payments", url.Values{"matter_id": {matterID}}, "")
	if err != nil {
		return nil, err
	}
	var out []string
	for _, pm := range list {
		if pm.RefundedCents > zero64 {
			out = append(out, pm.ID)
		}
	}
	return out, nil
}

func (s *Server) receive(ctx context.Context, ev wire.EventPayload) error {
	now := s.now().UnixMicro()
	var customers []*Row
	if strings.HasPrefix(ev.Action, "contact.") {
		// contact.updated names the contact; an address, email or phone event names its
		// row, whose contact the core tells us.
		contactID := ev.RecordID
		if ev.Action != "contact.updated" {
			var err error
			contactID, err = s.core.channelContact(ctx, ev.RecordType, ev.RecordID)
			if isNotFound(err) {
				contactID, err = "", nil
			}
			if err != nil {
				return err
			}
		}
		if contactID != "" {
			var err error
			if customers, err = s.store.customerRows(ctx, contactID); err != nil {
				return err
			}
		}
	}
	prefix, _, _ := strings.Cut(ev.Action, ".")
	keys := []string{ev.RecordID}
	if want := eventRecord[prefix]; want != "" && ev.RecordType != "" && ev.RecordType != want {
		// Not one of the module's records: a refund (payment_refund) changes its payment,
		// which the event doesn't name; anything else is recorded and left alone.
		keys = nil
		if ev.RecordType == "payment_refund" {
			var err error
			if keys, err = s.refundedPayments(ctx, ev.MatterID); err != nil {
				return err
			}
		}
	}
	// The event is recorded and its rows queued together, so an event whose queueing
	// failed is taken again when the core redelivers it.
	tx, err := s.c.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `INSERT INTO received_events (event_id, type, record_id, received_at) VALUES ($1, $2, $3, $4) ON CONFLICT (event_id) DO NOTHING`,
		ev.ID, ev.Action, ev.RecordID, now)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == zero64 {
		return nil // delivered before
	}
	queue := func(t *table) error {
		for _, k := range keys {
			if err := queueOn(ctx, tx, t, k, now); err != nil {
				return err
			}
		}
		return nil
	}
	switch {
	case prefix == "invoice":
		err = queue(tInvoice)
	case prefix == "payment":
		err = queue(tPayment)
	case prefix == "expense":
		err = queue(tExpense)
	case ev.Action == "trust.entry_posted":
		err = queue(tTrust)
	case prefix == "contact":
		for _, r := range customers {
			if err = queueOn(ctx, tx, tCustomer, r.Key, now); err != nil {
				break
			}
		}
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}
