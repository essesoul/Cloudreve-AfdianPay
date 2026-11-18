package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	bolt "go.etcd.io/bbolt"
)

func TestNotificationWorkerRestartAndIdempotency(t *testing.T) {
	calls := 0
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			w.WriteHeader(503)
			return
		}
		respond(w, map[string]int{"code": 0})
	}))
	defer endpoint.Close()
	path := filepath.Join(testDir(t), "orders.db")
	db, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.db.Close() })
	o := sampleOrder()
	o.NotifyURL = endpoint.URL
	if err = db.create(o); err != nil {
		t.Fatal(err)
	}
	a := afdianOrder{TradeNo: "trade", CustomOrderID: o.OrderNo, Status: 2, TotalAmount: "5.12"}
	if err = db.markPaid(a); err != nil {
		t.Fatal(err)
	}
	s := &server{store: db, http: endpoint.Client()}
	s.notifyDue(context.Background())
	saved, _ := db.get(o.OrderNo)
	if saved.NotifyState != "pending" || saved.Attempts != 1 {
		t.Fatalf("lost retry job: %+v", saved)
	}
	s.notifyDue(context.Background())
	if calls != 1 {
		t.Fatal("backoff ignored")
	}
	if err = db.db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	s.store = db
	// Advance the persisted job's due time without sleeping in the test.
	if err = db.db.Update(func(tx *bolt.Tx) error {
		o, err := readOrder(tx, "cr-001")
		if err != nil {
			return err
		}
		o.NextNotify = 0
		return writeOrder(tx, o)
	}); err != nil {
		t.Fatal(err)
	}
	s.notifyDue(context.Background())
	saved, _ = db.get(o.OrderNo)
	if calls != 2 || saved.NotifyState != "done" || saved.Attempts != 2 {
		t.Fatalf("retry failed: %+v calls %d", saved, calls)
	}
	if err = db.markPaid(a); err != nil {
		t.Fatal(err)
	}
	s.notifyDue(context.Background())
	if calls != 2 {
		t.Fatal("duplicate payment re-enqueued completed notification")
	}
}
