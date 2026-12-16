package shim

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRewriteConfigSeparatesMultiInboundEmailsAndPreservesUnknownFields(t *testing.T) {
	raw := []byte(`{
		"log": {"loglevel": "warning"},
		"api": {"tag": "api", "listen": "127.0.0.1", "services": ["HandlerService", "StatsService"]},
		"inbounds": [
			{
				"tag": "api",
				"listen": "127.0.0.1",
				"port": 62789,
				"protocol": "dokodemo-door",
				"settings": {"address": "127.0.0.1"}
			},
			{
				"tag": "inbound-1",
				"port": 443,
				"protocol": "vless",
				"streamSettings": {"security": "reality", "realitySettings": {"dest": "example.com:443"}},
				"settings": {
					"decryption": "none",
					"clients": [
						{"id": "u1", "email": "ali@example.com", "flow": "xtls-rprx-vision"},
						{"id": "u2", "email": "plain@example.com"}
					]
				}
			},
			{
				"tag": "inbound-2",
				"port": 8443,
				"protocol": "trojan",
				"settings": {
					"clients": [
						{"password": "p1", "email": "ali@example.com"}
					]
				}
			},
			{
				"tag": "inbound-3",
				"port": 2053,
				"protocol": "vless",
				"settings": {
					"clients": [
						{"id": "u1", "email": "ali@example.com"}
					]
				}
			},
			{
				"tag": "inbound-ss",
				"port": 9000,
				"protocol": "shadowsocks",
				"settings": {
					"method": "2022-blake3-aes-128-gcm",
					"clients": [{"password": "sp", "email": "ss@example.com"}]
				}
			}
		],
		"outbounds": [{"protocol": "freedom", "tag": "direct"}]
	}`)

	snap := PolicySnapshot{
		Generation: 1,
		Inbounds: map[string]InboundPolicy{
			"inbound-1": {
				InboundID:     1,
				Tag:           "inbound-1",
				HasScope:      true,
				RuleID:        1,
				FactorPPM:     2_000_000,
				ClientExclude: map[string]bool{"plain@example.com": true},
			},
			"inbound-2": {InboundID: 2, Tag: "inbound-2", HasScope: true, RuleID: 2, FactorPPM: 3_000_000},
			// inbound-3 has NO factor (1x).
		},
	}

	backendListen, err := reserveFreeLoopbackPort()
	if err != nil {
		t.Fatal(err)
	}

	rewritten, err := RewriteConfig(raw, snap, backendListen)
	if err != nil {
		t.Fatalf("RewriteConfig: %v", err)
	}

	// Original raw slice must not be modified.
	if !strings.Contains(string(raw), `"listen": "127.0.0.1"`) {
		t.Fatalf("input bytes were unexpectedly mutated")
	}

	var doc map[string]json.RawMessage
	if err := json.Unmarshal(rewritten.JSON, &doc); err != nil {
		t.Fatalf("unmarshal rewritten config: %v", err)
	}

	// API listen moved to private loopback backend port; dokodemo port unchanged (62789) so shim listens on 62789.
	var apiObj struct {
		Listen string `json:"listen"`
	}
	if err := json.Unmarshal(doc["api"], &apiObj); err != nil {
		t.Fatalf("unmarshal api: %v", err)
	}
	if apiObj.Listen != backendListen {
		t.Fatalf("api.listen = %q, want %q", apiObj.Listen, backendListen)
	}
	if rewritten.FrontendListen != "127.0.0.1:62789" {
		t.Fatalf("FrontendListen = %q, want 127.0.0.1:62789", rewritten.FrontendListen)
	}
	if rewritten.BackendNetwork != "tcp" || rewritten.BackendAddress != backendListen {
		t.Fatalf("backend = %s:%s, want tcp:%s", rewritten.BackendNetwork, rewritten.BackendAddress, backendListen)
	}

	// Outbounds preserved verbatim, and the api dokodemo inbound was removed from
	// real Xray's inbounds so only the shim binds 127.0.0.1:62789.
	if !strings.Contains(string(doc["outbounds"]), `"freedom"`) {
		t.Fatalf("outbounds not preserved")
	}
	if strings.Contains(string(doc["inbounds"]), `"dokodemo-door"`) {
		t.Fatalf("dokodemo api inbound should be stripped from real Xray config so shim owns 127.0.0.1:62789")
	}

	// Check emails rewritten distinctly per inbound!
	var inbounds []struct {
		Tag      string `json:"tag"`
		Settings struct {
			Clients []struct {
				Email string `json:"email"`
			} `json:"clients"`
		} `json:"settings"`
	}
	if err := json.Unmarshal(doc["inbounds"], &inbounds); err != nil {
		t.Fatalf("unmarshal inbounds: %v", err)
	}

	byTag := make(map[string][]string)
	for _, ib := range inbounds {
		for _, cl := range ib.Settings.Clients {
			byTag[ib.Tag] = append(byTag[ib.Tag], cl.Email)
		}
	}

	if got := byTag["inbound-1"]; len(got) != 2 || got[0] != EncodeShimEmail("inbound-1", "ali@example.com") || got[1] != "plain@example.com" {
		t.Fatalf("inbound-1 emails = %q", got)
	}
	if got := byTag["inbound-2"]; len(got) != 1 || got[0] != EncodeShimEmail("inbound-2", "ali@example.com") {
		t.Fatalf("inbound-2 emails = %q", got)
	}
	if got := byTag["inbound-3"]; len(got) != 1 || got[0] != "ali@example.com" {
		t.Fatalf("inbound-3 (1x) email should stay unchanged, got %q", got)
	}
	if got := byTag["inbound-ss"]; len(got) != 1 || got[0] != "ss@example.com" {
		t.Fatalf("inbound-ss email should stay unchanged, got %q", got)
	}
}
