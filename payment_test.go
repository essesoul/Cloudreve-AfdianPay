package main

import (
	"context"
	"crypto"
	"crypto/hmac"
	"crypto/md5"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func testDir(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join(".agent", "tmp"))
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(root, "payment-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}
func testStore(t *testing.T) *store {
	t.Helper()
	s, err := openStore(filepath.Join(testDir(t), "orders.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.db.Close() })
	return s
}
func testServer(t *testing.T) *server {
	t.Helper()
	key, err := parsePublicKey()
	if err != nil {
		t.Fatal(err)
	}
	return &server{cfg: config{Key: "secret", SiteURL: "https://cloud.example"}, store: testStore(t), webhookKey: key, afdian: &afdianClient{userID: "creator"}, http: &http.Client{Timeout: time.Second}}
}
func createRequest(body string) *http.Request {
	r := httptest.NewRequest("POST", "http://pay.example/order", strings.NewReader(body))
	r.Header.Set("X-Cr-Site-Url", "https://cloud.example")
	r.Header.Set("X-Cr-Site-Id", "site-1")
	r.Header.Set("X-Cr-Version", "4.0.0")
	// Independent Cloudreve protocol fixture, including HTML escaping of ampersands.
	raw, _ := json.Marshal(struct{ Path, Header, Body string }{"/order", "X-Cr-Site-Id=site-1&X-Cr-Site-Url=https://cloud.example&X-Cr-Version=4.0.0", body})
	stamp := strconv.FormatInt(time.Now().Add(time.Minute).Unix(), 10)
	h := hmac.New(sha256.New, []byte("secret"))
	h.Write([]byte(string(raw) + ":" + stamp))
	r.Header.Set("Authorization", "Bearer Cr "+base64.URLEncoding.EncodeToString(h.Sum(nil))+":"+stamp)
	return r
}
func result(t *testing.T, s *server, r *http.Request) map[string]any {
	t.Helper()
	w := httptest.NewRecorder()
	s.routes().ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("HTTP %d: %s", w.Code, w.Body.String())
	}
	var v map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	return v
}
func sampleOrder() order {
	return order{Name: "Storage <A&B>", OrderNo: "cr-001", Amount: 512, Currency: "CNY", NotifyURL: "https://cloud.example/api/v4/callback/custom/cr-001?sign=abc"}
}

func TestCloudreveCreateQueryAndTampering(t *testing.T) {
	s := testServer(t)
	raw, _ := json.Marshal(sampleOrder())
	body := string(raw)
	got := result(t, s, createRequest(body))
	if got["code"] != float64(0) {
		t.Fatal(got)
	}
	u, err := url.Parse(got["data"].(string))
	if err != nil {
		t.Fatal(err)
	}
	if u.Host != "ifdian.net" || u.Query().Get("custom_order_id") != "cr-001" || u.Query().Get("custom_price") != "5.12" {
		t.Fatal(u)
	}
	query := httptest.NewRequest("GET", "http://pay.example/order?order_no=cr-001", nil)
	stamp := strconv.FormatInt(time.Now().Add(time.Minute).Unix(), 10)
	q := query.URL.Query()
	q.Set("sign", signature("/order", stamp, "secret")+":"+stamp)
	query.URL.RawQuery = q.Encode()
	if v := result(t, s, query); v["data"] != "UNPAID" {
		t.Fatal(v)
	}
	for _, change := range []func(*http.Request){
		func(r *http.Request) { r.Header.Set("X-Cr-Version", "tampered") },
		func(r *http.Request) { r.Header.Set("Authorization", "Bearer invalid") },
		func(r *http.Request) { r.Header.Set("Authorization", "Bearer Cr invalid:not-a-timestamp") },
		func(r *http.Request) {
			r.Header.Set("Authorization", "Bearer Cr "+signature(signContent(r, []byte(body)), "1", "secret")+":1")
		},
		func(r *http.Request) { r.Body = http.NoBody },
	} {
		r := createRequest(body)
		change(r)
		if v := result(t, s, r); v["code"] == float64(0) {
			t.Fatalf("tampering accepted: %v", v)
		}
	}
	if err := s.store.markPaid(afdianOrder{TradeNo: "trade", CustomOrderID: "cr-001", TotalAmount: "5.12", Status: 2}); err != nil {
		t.Fatal(err)
	}
	if v := result(t, s, query); v["data"] != "PAID" {
		t.Fatal(v)
	}
	if v := result(t, s, createRequest(body)); v["code"] != float64(0) {
		t.Fatal(v)
	}
	o, _ := s.store.get("cr-001")
	if !o.Paid {
		t.Fatal("duplicate create reset payment")
	}
}

func TestOrderValidation(t *testing.T) {
	for _, change := range []func(*order){func(o *order) { o.Amount = 499 }, func(o *order) { o.Currency = "USD" }, func(o *order) { o.NotifyURL = "https://evil.example/callback" }, func(o *order) { o.OrderNo = "" }} {
		s := testServer(t)
		o := sampleOrder()
		change(&o)
		raw, _ := json.Marshal(o)
		if v := result(t, s, createRequest(string(raw))); v["code"] == float64(0) {
			t.Fatal("invalid order accepted")
		}
	}
	s := testServer(t)
	o := sampleOrder()
	raw, _ := json.Marshal(o)
	body := strings.TrimSuffix(string(raw), "}") + `,"paid":true,"notify_state":"done"}`
	if v := result(t, s, createRequest(body)); v["code"] != float64(0) {
		t.Fatal(v)
	}
	saved, _ := s.store.get(o.OrderNo)
	if saved.Paid || saved.NotifyState != "" {
		t.Fatal("client injected payment state")
	}
	o.Amount++
	raw, _ = json.Marshal(o)
	if v := result(t, s, createRequest(string(raw))); v["code"] == float64(0) {
		t.Fatal("conflicting order accepted")
	}
}

func TestPaymentPersistenceAndTradeUniqueness(t *testing.T) {
	path := filepath.Join(testDir(t), "orders.db")
	s, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	o := sampleOrder()
	if err = s.create(o); err != nil {
		t.Fatal(err)
	}
	a := afdianOrder{TradeNo: "trade-1", CustomOrderID: o.OrderNo, TotalAmount: "5.12", Status: 2}
	for _, bad := range []afdianOrder{{TradeNo: "trade-1", CustomOrderID: o.OrderNo, TotalAmount: "5.13", Status: 2}, {TradeNo: "trade-1", CustomOrderID: o.OrderNo, TotalAmount: "5.12", Status: 1}} {
		if s.markPaid(bad) == nil {
			t.Fatal("invalid payment accepted")
		}
	}
	if err = s.markPaid(a); err != nil {
		t.Fatal(err)
	}
	if err = s.notified(o.OrderNo, "done", ""); err != nil {
		t.Fatal(err)
	}
	if err = s.markPaid(a); err != nil {
		t.Fatal(err)
	}
	o.OrderNo = "second"
	if err = s.create(o); err != nil {
		t.Fatal(err)
	}
	a.CustomOrderID = "second"
	if s.markPaid(a) == nil {
		t.Fatal("trade reused")
	}
	if err = s.db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.db.Close()
	saved, err := s.get("cr-001")
	if err != nil || !saved.Paid || saved.NotifyState != "done" || saved.Attempts != 1 {
		t.Fatalf("state lost: %+v %v", saved, err)
	}
}

func TestWebhookUsesVerifiedAPIOrder(t *testing.T) {
	s := testServer(t)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	s.webhookKey = &key.PublicKey
	if err = s.store.create(sampleOrder()); err != nil {
		t.Fatal(err)
	}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p struct {
			UserID string `json:"user_id"`
			Params string `json:"params"`
			TS     int64  `json:"ts"`
			Sign   string `json:"sign"`
		}
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			t.Error(err)
		}
		sum := md5.Sum([]byte("tokenparams" + p.Params + "ts" + strconv.FormatInt(p.TS, 10) + "user_idcreator"))
		if p.Sign != hex.EncodeToString(sum[:]) || p.UserID != "creator" || p.Params != `{"out_trade_no":"trade"}` {
			t.Errorf("bad API request: %+v", p)
		}
		respond(w, map[string]any{"ec": 200, "data": map[string]any{"list": []afdianOrder{{TradeNo: "trade", CustomOrderID: "cr-001", TotalAmount: "5.12", Status: 2}}}})
	}))
	defer api.Close()
	s.afdian = &afdianClient{userID: "creator", token: "token", baseURL: api.URL, http: api.Client()}
	event := afdianOrder{TradeNo: "trade", CustomOrderID: "forged-id", UserID: "buyer", TotalAmount: "999.00", Status: 2}
	digest := sha256.Sum256([]byte(event.TradeNo + event.UserID + event.PlanID + event.TotalAmount))
	signed, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	payload := func(sign string) string {
		raw, _ := json.Marshal(map[string]any{"data": map[string]any{"type": "order", "order": event, "sign": sign}})
		return string(raw)
	}
	if v := result(t, s, httptest.NewRequest("POST", "/afdian", strings.NewReader(payload("bad")))); v["ec"] != float64(403) {
		t.Fatal(v)
	}
	for i := 0; i < 2; i++ {
		if v := result(t, s, httptest.NewRequest("POST", "/afdian", strings.NewReader(payload(base64.StdEncoding.EncodeToString(signed))))); v["ec"] != float64(200) {
			t.Fatal(v)
		}
	}
	saved, _ := s.store.get("cr-001")
	if !saved.Paid || saved.Amount != 512 {
		t.Fatalf("incorrect verification: %+v", saved)
	}
}

func TestReconcileMissedWebhook(t *testing.T) {
	s := testServer(t)
	if err := s.store.create(sampleOrder()); err != nil {
		t.Fatal(err)
	}
	pages := 0
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pages++
		list := []afdianOrder{}
		if pages == 2 {
			list = append(list, afdianOrder{TradeNo: "reconciled", CustomOrderID: "cr-001", TotalAmount: "5.12", Status: 2})
		}
		respond(w, map[string]any{"ec": 200, "data": map[string]any{"list": list, "total_page": 2}})
	}))
	defer api.Close()
	s.afdian = &afdianClient{baseURL: api.URL, http: api.Client()}
	s.reconcile(context.Background())
	o, _ := s.store.get("cr-001")
	if !o.Paid || pages != 2 {
		t.Fatalf("reconcile failed: %+v pages %d", o, pages)
	}
}

func TestCallbackResponsesAndBackoff(t *testing.T) {
	for _, tc := range []struct {
		body   string
		status int
		state  string
	}{{`{"code":0}`, 200, "done"}, {`{"code":400,"msg":"expired"}`, 200, "stopped"}, {`{"code":400,"error":"invalid"}`, 200, "stopped"}, {`{"code":400}`, 200, "pending"}, {`{}`, 200, "pending"}, {`broken`, 200, "pending"}, {`{"code":0}`, 503, "pending"}} {
		t.Run(fmt.Sprintf("%d_%s", tc.status, tc.body), func(t *testing.T) {
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" {
					t.Error(r.Method)
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer endpoint.Close()
			s := testServer(t)
			s.http = endpoint.Client()
			state, _ := s.notify(context.Background(), endpoint.URL)
			if state != tc.state {
				t.Fatalf("got %s", state)
			}
		})
	}
	s := testServer(t)
	o := sampleOrder()
	if err := s.store.create(o); err != nil {
		t.Fatal(err)
	}
	if err := s.store.markPaid(afdianOrder{TradeNo: "trade", CustomOrderID: o.OrderNo, TotalAmount: "5.12", Status: 2}); err != nil {
		t.Fatal(err)
	}
	before := time.Now().Unix()
	if err := s.store.notified(o.OrderNo, "pending", "offline"); err != nil {
		t.Fatal(err)
	}
	saved, _ := s.store.get(o.OrderNo)
	if saved.NextNotify < before+5 || saved.Attempts != 1 {
		t.Fatalf("bad retry: %+v", saved)
	}
}

func TestParseCents(t *testing.T) {
	for _, tc := range []struct {
		s string
		n int64
	}{{"5", 500}, {"5.1", 510}, {"5.12", 512}, {"0.01", 1}} {
		n, err := parseCents(tc.s)
		if err != nil || n != tc.n {
			t.Fatal(tc, n, err)
		}
	}
	for _, s := range []string{"NaN", "-5", "5.123", "5.", "1e2", "9223372036854775808"} {
		if _, err := parseCents(s); err == nil {
			t.Fatal("accepted", s)
		}
	}
}
