package main

import (
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"slices"
	"strings"
)

// config is what the app remembers between launches: a file, with the API keys in the macOS keychain and elsewhere in the file, readable by the user alone (platform_native.go), or in a browser the site's storage (platform_js.go).
type config struct {
	// Accounts are the Umami servers and keys whose websites the app shows together.
	Accounts []account `json:"accounts,omitempty"`
	// Endpoint and Key are the one account of versions before Accounts, which load moves into them.
	Endpoint string `json:"endpoint,omitempty"`
	Key      string `json:"key,omitempty"`
	Range    int    `json:"range"`
	HideLive bool   `json:"hideLive,omitempty"` // no count of live visitors in the menu bar
	// Sort is how the list orders websites: by visitors, views or name.
	Sort int `json:"sort,omitempty"`
	// Language is the catalog the app shows, such as "zh-Hans"; "" follows
	// the system.
	Language string `json:"language,omitempty"`
	// NoAnalytics stops the app counting its own use (analytics.go).
	NoAnalytics bool `json:"noAnalytics,omitempty"`
}

// account is an Umami server and the API key the app reads it with.
type account struct {
	ID       string `json:"id"`
	Endpoint string `json:"endpoint"`
	Key      string `json:"key,omitempty"`
}

// legacyAccount is the ID of the account a config of an older version had.
const legacyAccount = "default"

// migrate moves the one account of an older config into Accounts.
func (c *config) migrate() {
	if len(c.Accounts) == 0 && c.Key != "" {
		endpoint := c.Endpoint
		if endpoint == "" {
			endpoint = cloudEndpoint
		}
		c.Accounts = []account{{ID: legacyAccount, Endpoint: endpoint, Key: c.Key}}
	}
	c.Endpoint, c.Key = "", ""
	c.Accounts = slices.DeleteFunc(c.Accounts, func(ac account) bool { return ac.ID == "" || ac.Key == "" })
}

// newAccountID names an account the user adds.
func newAccountID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// endpointHost is how an account is named: its server's host.
func endpointHost(endpoint string) string {
	if u, err := url.Parse(endpoint); err == nil && u.Host != "" {
		return u.Host
	}
	return endpoint
}

// The orders of the list.
const (
	sortByVisitors = 0
	sortByViews    = 1
	sortByName     = 2
)

// normalizeEndpoint completes what the user typed: a scheme, and the /api
// of a server of their own given by its address alone.
func normalizeEndpoint(s string) string {
	s = strings.TrimRight(strings.TrimSpace(s), "/")
	if s == "" {
		return cloudEndpoint
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return s
	}
	if u.Host == "cloud.umami.is" {
		return cloudEndpoint
	}
	if u.Host != "api.umami.is" && u.Path == "" {
		u.Path = "/api"
	}
	return u.String()
}
