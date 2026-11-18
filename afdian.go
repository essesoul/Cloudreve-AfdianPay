package main

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type afdianOrder struct {
	UserID        string `json:"user_id"`
	PlanID        string `json:"plan_id"`
	TradeNo       string `json:"out_trade_no"`
	CustomOrderID string `json:"custom_order_id"`
	TotalAmount   string `json:"total_amount"`
	Status        int    `json:"status"`
}
type afdianClient struct {
	userID, token, baseURL string
	http                   *http.Client
}

func (a *afdianClient) query(ctx context.Context, params any) ([]afdianOrder, int, error) {
	p, err := json.Marshal(params)
	if err != nil {
		return nil, 0, err
	}
	ts := time.Now().Unix()
	sum := md5.Sum([]byte(a.token + "params" + string(p) + "ts" + strconv.FormatInt(ts, 10) + "user_id" + a.userID))
	body, _ := json.Marshal(map[string]any{"user_id": a.userID, "params": string(p), "ts": ts, "sign": hex.EncodeToString(sum[:])})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.baseURL+"/api/open/query-order", bytes.NewReader(body))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.http.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, 0, fmt.Errorf("afdian HTTP %d", resp.StatusCode)
	}
	var result struct {
		EC   int `json:"ec"`
		Data struct {
			List      []afdianOrder `json:"list"`
			TotalPage int           `json:"total_page"`
		} `json:"data"`
	}
	if err = json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&result); err != nil {
		return nil, 0, err
	}
	if result.EC != 200 {
		return nil, 0, fmt.Errorf("afdian error %d", result.EC)
	}
	return result.Data.List, result.Data.TotalPage, nil
}
func (a *afdianClient) checkout(o order) string {
	q := url.Values{"user_id": {a.userID}, "custom_order_id": {o.OrderNo}, "custom_price": {fmt.Sprintf("%d.%02d", o.Amount/100, o.Amount%100)}, "month": {"1"}}
	return "https://ifdian.net/order/create?" + q.Encode()
}

// Decimal conversion never passes through floating point or accepts exponents.
func parseCents(s string) (int64, error) {
	parts := strings.Split(s, ".")
	if len(parts) > 2 || parts[0] == "" {
		return 0, fmt.Errorf("invalid amount")
	}
	fraction := "00"
	if len(parts) == 2 {
		if len(parts[1]) < 1 || len(parts[1]) > 2 {
			return 0, fmt.Errorf("invalid precision")
		}
		fraction = (parts[1] + "0")[:2]
	}
	digits := parts[0] + fraction
	for _, r := range digits {
		if r < '0' || r > '9' {
			return 0, fmt.Errorf("invalid amount")
		}
	}
	return strconv.ParseInt(digits, 10, 64)
}
