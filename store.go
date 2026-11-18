package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	bolt "go.etcd.io/bbolt"
)

var ordersBucket = []byte("orders")
var tradesBucket = []byte("trades")
var errNotFound = errors.New("order not found")

type order struct {
	Name        string `json:"name"`
	OrderNo     string `json:"order_no"`
	NotifyURL   string `json:"notify_url"`
	Amount      int64  `json:"amount"`
	Currency    string `json:"currency"`
	TradeNo     string `json:"trade_no,omitempty"`
	Paid        bool   `json:"paid"`
	NotifyState string `json:"notify_state,omitempty"`
	Attempts    int    `json:"attempts"`
	NextNotify  int64  `json:"next_notify"`
	LastError   string `json:"last_error,omitempty"`
}

type store struct{ db *bolt.DB }

func openStore(path string) (*store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	db, err := bolt.Open(path, 0600, &bolt.Options{Timeout: time.Second})
	if err != nil {
		return nil, err
	}
	err = db.Update(func(tx *bolt.Tx) error {
		for _, b := range [][]byte{ordersBucket, tradesBucket} {
			if _, err := tx.CreateBucketIfNotExists(b); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		db.Close()
		return nil, err
	}
	return &store{db}, nil
}
func readOrder(tx *bolt.Tx, no string) (order, error) {
	var o order
	raw := tx.Bucket(ordersBucket).Get([]byte(no))
	if raw == nil {
		return o, errNotFound
	}
	err := json.Unmarshal(raw, &o)
	return o, err
}
func writeOrder(tx *bolt.Tx, o order) error {
	raw, err := json.Marshal(o)
	if err != nil {
		return err
	}
	return tx.Bucket(ordersBucket).Put([]byte(o.OrderNo), raw)
}
func (s *store) get(no string) (order, error) {
	var o order
	err := s.db.View(func(tx *bolt.Tx) error { var err error; o, err = readOrder(tx, no); return err })
	return o, err
}
func (s *store) create(o order) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		existing, err := readOrder(tx, o.OrderNo)
		if err == nil {
			if existing.Amount != o.Amount || existing.Currency != o.Currency || existing.NotifyURL != o.NotifyURL || existing.Name != o.Name {
				return fmt.Errorf("order number already exists with different details")
			}
			return nil
		}
		if !errors.Is(err, errNotFound) {
			return err
		}
		return writeOrder(tx, o)
	})
}
func (s *store) list() ([]order, error) {
	var list []order
	err := s.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket(ordersBucket).ForEach(func(_, v []byte) error {
			var o order
			if err := json.Unmarshal(v, &o); err != nil {
				return err
			}
			list = append(list, o)
			return nil
		})
	})
	return list, err
}
func (s *store) markPaid(a afdianOrder) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		o, err := readOrder(tx, a.CustomOrderID)
		if err != nil {
			return err
		}
		cents, err := parseCents(a.TotalAmount)
		if err != nil || a.Status != 2 || cents != o.Amount || a.TradeNo == "" {
			return fmt.Errorf("payment does not match order")
		}
		trades := tx.Bucket(tradesBucket)
		if no := trades.Get([]byte(a.TradeNo)); no != nil && string(no) != o.OrderNo {
			return fmt.Errorf("trade already used")
		}
		if o.Paid {
			if o.TradeNo != a.TradeNo {
				return fmt.Errorf("order already paid by another trade")
			}
			return nil
		}
		o.Paid = true
		o.TradeNo = a.TradeNo
		o.NextNotify = time.Now().Unix()
		o.NotifyState = "pending"
		if err := trades.Put([]byte(a.TradeNo), []byte(o.OrderNo)); err != nil {
			return err
		}
		return writeOrder(tx, o)
	})
}
func (s *store) notified(no, state, message string) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		o, err := readOrder(tx, no)
		if err != nil {
			return err
		}
		o.Attempts++
		o.NotifyState = state
		o.LastError = message
		delay := int64(5) << min(o.Attempts-1, 9)
		o.NextNotify = time.Now().Unix() + min(delay, 1800)
		return writeOrder(tx, o)
	})
}
