package main

import (
	"fmt"
	"net/url"
	"os"
	"strings"
)

type config struct{ SiteURL, Key, UserID, Token, Listen, DBPath string }

func loadConfig() (config, error) {
	c := config{SiteURL: strings.TrimRight(os.Getenv("SITE_URL"), "/"), Key: os.Getenv("COMMUNICATION_KEY"), UserID: os.Getenv("USER_ID"), Token: os.Getenv("TOKEN"), Listen: ":" + env("PORT", "5000"), DBPath: env("DB_PATH", "data/orders.db")}
	for name, value := range map[string]string{"SITE_URL": c.SiteURL, "COMMUNICATION_KEY": c.Key, "USER_ID": c.UserID, "TOKEN": c.Token} {
		if value == "" {
			return c, fmt.Errorf("%s is required", name)
		}
	}
	if _, err := parseHTTPURL(c.SiteURL); err != nil {
		return c, fmt.Errorf("SITE_URL: %w", err)
	}
	return c, nil
}

func env(key, fallback string) string {
	if s := os.Getenv(key); s != "" {
		return s
	}
	return fallback
}
func parseHTTPURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Fragment != "" {
		return nil, fmt.Errorf("invalid HTTP URL")
	}
	return u, nil
}
