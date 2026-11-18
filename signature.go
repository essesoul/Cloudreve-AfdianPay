package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

func signContent(r *http.Request, body []byte) string {
	path := r.URL.Path
	if path == "" {
		path = "/"
	}
	if r.Method != http.MethodPost {
		return path
	}
	headers := []string{}
	for k := range r.Header {
		if strings.HasPrefix(k, "X-Cr-") {
			headers = append(headers, k+"="+r.Header.Get(k))
		}
	}
	sort.Strings(headers)
	raw, _ := json.Marshal(struct{ Path, Header, Body string }{path, strings.Join(headers, "&"), string(body)})
	return string(raw)
}

func signature(content, timestamp, key string) string {
	h := hmac.New(sha256.New, []byte(key))
	h.Write([]byte(content + ":" + timestamp))
	return base64.URLEncoding.EncodeToString(h.Sum(nil))
}

func verifySignature(r *http.Request, body []byte, key string) error {
	signed := r.URL.Query().Get("sign")
	if r.Method == http.MethodPost {
		header := r.Header.Get("Authorization")
		if !strings.HasPrefix(header, "Bearer Cr ") {
			return fmt.Errorf("invalid Authorization prefix")
		}
		signed = strings.TrimPrefix(header, "Bearer Cr ")
	}
	parts := strings.Split(signed, ":")
	if len(parts) != 2 {
		return fmt.Errorf("invalid signature format")
	}
	expiry, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || expiry < time.Now().Unix() {
		return fmt.Errorf("invalid or expired signature")
	}
	if !hmac.Equal([]byte(parts[0]), []byte(signature(signContent(r, body), parts[1], key))) {
		return fmt.Errorf("invalid signature")
	}
	return nil
}
