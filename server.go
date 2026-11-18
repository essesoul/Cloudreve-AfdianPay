package main

import (
	"context"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

type server struct {
	cfg        config
	store      *store
	afdian     *afdianClient
	http       *http.Client
	webhookKey *rsa.PublicKey
}

func respond(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(value)
}
func fail(w http.ResponseWriter, code int, message string) {
	respond(w, map[string]any{"code": code, "error": message})
}
func (s *server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/order", s.handleOrder)
	mux.HandleFunc("POST /afdian", s.handleWebhook)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { respond(w, map[string]string{"status": "ok"}) })
	return mux
}
func (s *server) handleOrder(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET, POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	if err != nil {
		fail(w, 400, "request body too large or unreadable")
		return
	}
	if err = verifySignature(r, body, s.cfg.Key); err != nil {
		fail(w, 403, err.Error())
		return
	}
	if r.Method == http.MethodPost {
		if strings.TrimRight(r.Header.Get("X-Cr-Site-Url"), "/") != s.cfg.SiteURL {
			fail(w, 403, "site URL mismatch")
			return
		}
		// Never decode payment state from a creation request.
		var input struct {
			Name      string `json:"name"`
			OrderNo   string `json:"order_no"`
			NotifyURL string `json:"notify_url"`
			Amount    int64  `json:"amount"`
			Currency  string `json:"currency"`
		}
		if err = json.Unmarshal(body, &input); err != nil {
			fail(w, 400, "invalid order JSON")
			return
		}
		o := order{Name: input.Name, OrderNo: input.OrderNo, NotifyURL: input.NotifyURL, Amount: input.Amount, Currency: input.Currency}
		if o.OrderNo == "" || len(o.OrderNo) > 200 || strings.TrimSpace(o.OrderNo) != o.OrderNo || o.Name == "" {
			fail(w, 400, "invalid order number or name")
			return
		}
		if o.Currency != "CNY" || o.Amount < 500 {
			fail(w, 400, "only CNY orders of at least 500 cents are supported")
			return
		}
		notify, e := parseHTTPURL(o.NotifyURL)
		site, _ := parseHTTPURL(s.cfg.SiteURL)
		if e != nil || notify.Scheme != site.Scheme || !strings.EqualFold(notify.Host, site.Host) {
			fail(w, 400, "notify_url must use the configured site origin")
			return
		}
		if err = s.store.create(o); err != nil {
			fail(w, 409, "cannot create order: "+err.Error())
			return
		}
		respond(w, map[string]any{"code": 0, "data": s.afdian.checkout(o)})
		return
	}
	o, err := s.store.get(r.URL.Query().Get("order_no"))
	if err != nil {
		if errors.Is(err, errNotFound) {
			fail(w, 404, "order not found")
		} else {
			fail(w, 500, "cannot query order")
		}
		return
	}
	state := "UNPAID"
	if o.Paid {
		state = "PAID"
	}
	respond(w, map[string]any{"code": 0, "data": state})
}

func (s *server) handleWebhook(w http.ResponseWriter, r *http.Request) {
	var event struct {
		Data struct {
			Sign  string      `json:"sign"`
			Type  string      `json:"type"`
			Order afdianOrder `json:"order"`
		} `json:"data"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&event); err != nil {
		respond(w, map[string]any{"ec": 400, "em": "invalid JSON"})
		return
	}
	// A dashboard test event or unrelated event requires no payment action.
	if event.Data.Type != "order" || event.Data.Order.TradeNo == "" {
		respond(w, map[string]any{"ec": 200, "em": ""})
		return
	}
	trade := event.Data.Order.TradeNo
	if len(trade) > 128 || strings.Contains(trade, ",") {
		respond(w, map[string]any{"ec": 400, "em": "invalid trade number"})
		return
	}
	if err := verifyWebhook(s.webhookKey, event.Data.Order, event.Data.Sign); err != nil {
		respond(w, map[string]any{"ec": 403, "em": "invalid webhook signature"})
		return
	}
	list, _, err := s.afdian.query(r.Context(), map[string]string{"out_trade_no": trade})
	if err != nil {
		slog.Warn("webhook verification failed", "error", err)
		respond(w, map[string]any{"ec": 500, "em": "order verification unavailable"})
		return
	}
	for _, a := range list {
		if a.TradeNo != trade {
			continue
		}
		// Only API results determine the custom ID, amount and payment status.
		if err = s.store.markPaid(a); err != nil && !errors.Is(err, errNotFound) {
			slog.Warn("payment rejected", "trade", trade, "error", err)
			respond(w, map[string]any{"ec": 400, "em": "payment does not match order"})
			return
		}
	}
	respond(w, map[string]any{"ec": 200, "em": ""})
}

func (s *server) reconcile(ctx context.Context) {
	orders, err := s.store.list()
	if err != nil {
		slog.Error("load orders", "error", err)
		return
	}
	pending := map[string]bool{}
	for _, o := range orders {
		if !o.Paid {
			pending[o.OrderNo] = true
		}
	}
	if len(pending) == 0 {
		return
	}
	for page := 1; ; page++ {
		list, total, err := s.afdian.query(ctx, map[string]int{"page": page})
		if err != nil {
			slog.Warn("reconcile failed", "page", page, "error", err)
			return
		}
		for _, a := range list {
			if pending[a.CustomOrderID] && a.Status == 2 {
				if err := s.store.markPaid(a); err != nil {
					slog.Warn("reconcile payment rejected", "order", a.CustomOrderID, "error", err)
				} else {
					delete(pending, a.CustomOrderID)
				}
			}
		}
		if page >= total || len(pending) == 0 {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}
func (s *server) notifyDue(ctx context.Context) {
	orders, err := s.store.list()
	if err != nil {
		slog.Error("load notification jobs", "error", err)
		return
	}
	for _, o := range orders {
		if ctx.Err() != nil {
			return
		}
		if !o.Paid || o.NotifyState != "pending" || o.NextNotify > time.Now().Unix() {
			continue
		}
		state, message := s.notify(ctx, o.NotifyURL)
		if err := s.store.notified(o.OrderNo, state, message); err != nil {
			slog.Error("persist notification result", "error", err)
		}
		if state != "done" {
			slog.Warn("Cloudreve callback", "order", o.OrderNo, "state", state, "error", message)
		}
	}
}
func (s *server) notify(ctx context.Context, target string) (string, string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return "stopped", "invalid callback URL"
	}
	resp, err := s.http.Do(req)
	if err != nil {
		return "pending", "callback transport error"
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "pending", resp.Status
	}
	var result struct {
		Code  *int   `json:"code"`
		Error string `json:"error"`
		Msg   string `json:"msg"`
	}
	if err = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&result); err != nil || result.Code == nil {
		return "pending", "invalid callback response"
	}
	if *result.Code == 0 {
		return "done", ""
	}
	if result.Error != "" || result.Msg != "" {
		return "stopped", "Cloudreve explicitly rejected callback"
	}
	return "pending", "callback returned nonzero code without error message"
}
