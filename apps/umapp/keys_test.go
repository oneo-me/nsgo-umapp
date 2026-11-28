//go:build !js

package main

import "testing"

func TestKeychainItem(t *testing.T) {
	accounts := []account{{ID: "a", Endpoint: cloudEndpoint, Key: "api_1"}, {ID: "b", Endpoint: "https://umapp.example/api", Key: "umapp_2"}}
	item := encodeKeys(accounts)
	cfg := config{Accounts: []account{{ID: "a", Endpoint: cloudEndpoint}, {ID: "b", Endpoint: "https://umapp.example/api"}}}
	applyKeys(&cfg, item)
	cfg.migrate()
	if len(cfg.Accounts) != 2 || cfg.Accounts[0].Key != "api_1" || cfg.Accounts[1].Key != "umapp_2" {
		t.Errorf("%+v", cfg.Accounts)
	}
	if w := withoutKeys(config{Accounts: accounts}); w.Accounts[0].Key != "" || accounts[0].Key != "api_1" {
		t.Errorf("the file keeps a key, or the config lost one: %+v, %+v", w.Accounts, accounts)
	}

	// Older versions kept the one key alone, beside the endpoint in the file.
	old := config{Endpoint: "https://umami.example/api"}
	applyKeys(&old, "api_old")
	old.migrate()
	if len(old.Accounts) != 1 || old.Accounts[0].Key != "api_old" || old.Accounts[0].Endpoint != "https://umami.example/api" {
		t.Errorf("%+v", old)
	}
	if encodeKeys(nil) != "" {
		t.Error("no keys make an item")
	}
}
