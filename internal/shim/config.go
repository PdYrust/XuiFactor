package shim

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
)

const maxConfigBytes = 16 << 20 // 16 MiB

// ErrNoAPISection signals that the Xray config omits or nulls the api block,
// so the wrapper should run the real Xray binary unchanged as passthrough.
var ErrNoAPISection = errors.New("xray config has no api section")

type RewrittenConfig struct {
	JSON           []byte
	FrontendListen string
	BackendNetwork string // "tcp"
	BackendAddress string
	Tags           []string
}

// RewriteConfig prepares an in-memory Xray config for the real Xray binary:
//   - redirects api.listen to a private loopback TCP backendListen address while
//     the shim immediately binds the original 127.0.0.1:<apiPort>,
//   - rewrites factored (>1x) client emails to collision-free per-inbound labels,
//   - preserves all other fields, outbounds, routing, and stream settings verbatim.
func RewriteConfig(raw []byte, snap PolicySnapshot, backendListen string) (RewrittenConfig, error) {
	if len(raw) == 0 {
		return RewrittenConfig{}, errors.New("empty xray config")
	}
	if len(raw) > maxConfigBytes {
		return RewrittenConfig{}, fmt.Errorf("xray config exceeds %d bytes", maxConfigBytes)
	}
	if err := validateLoopbackListen(backendListen); err != nil {
		return RewrittenConfig{}, err
	}

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var doc map[string]json.RawMessage
	if err := dec.Decode(&doc); err != nil {
		return RewrittenConfig{}, fmt.Errorf("parse xray config: %w", err)
	}
	if doc == nil {
		return RewrittenConfig{}, errors.New("xray config must be a JSON object")
	}

	table := Compile(snap)
	out := RewrittenConfig{
		BackendNetwork: "tcp",
		BackendAddress: backendListen,
	}

	// Redirect api.listen to our private loopback backend port.
	// If the panel wrote "api": null or omitted it (e.g. after custom template edits),
	// return ErrNoAPISection so RunWrapper passes the original config straight through
	// instead of failing Xray startup.
	apiRaw, hasAPI := doc["api"]
	if !hasAPI || bytes.Equal(bytes.TrimSpace(apiRaw), []byte("null")) {
		return RewrittenConfig{}, ErrNoAPISection
	}
	var apiDoc map[string]json.RawMessage
	if err := decodeObject(apiRaw, &apiDoc); err != nil {
		return RewrittenConfig{}, fmt.Errorf("parse xray api section: %w", err)
	}
	apiTag, frontendListen, err := rewriteAPI(apiDoc, doc["inbounds"], backendListen)
	if err != nil {
		return RewrittenConfig{}, err
	}
	out.FrontendListen = frontendListen
	updatedAPI, err := json.Marshal(apiDoc)
	if err != nil {
		return RewrittenConfig{}, fmt.Errorf("marshal api section: %w", err)
	}
	doc["api"] = updatedAPI

	// Rewrite client emails inside every user inbound, and drop the legacy
	// dokodemo/tunnel API inbound from real Xray's config so real Xray only
	// listens on our private loopback backend port while our shim owns 127.0.0.1:<apiPort>.
	inboundsRaw, hasInbounds := doc["inbounds"]
	if hasInbounds && !bytes.Equal(bytes.TrimSpace(inboundsRaw), []byte("null")) {
		updatedInbounds, tags, err := rewriteInbounds(inboundsRaw, apiTag, table)
		if err != nil {
			return RewrittenConfig{}, err
		}
		doc["inbounds"] = updatedInbounds
		out.Tags = tags
	}

	finalJSON, err := json.Marshal(doc)
	if err != nil {
		return RewrittenConfig{}, fmt.Errorf("marshal rewritten config: %w", err)
	}
	out.JSON = finalJSON
	return out, nil
}

func validateLoopbackListen(addr string) error {
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid backend listen address %q: %w", addr, err)
	}
	if host != "127.0.0.1" && host != "::1" {
		return fmt.Errorf("backend listen address %q must bind loopback only", addr)
	}
	if portStr == "" {
		return fmt.Errorf("backend listen address %q missing port", addr)
	}
	var port int
	if _, err := fmt.Sscanf(portStr, "%d", &port); err != nil || port < 1 || port > 65535 {
		return fmt.Errorf("invalid backend listen port in %q", addr)
	}
	return nil
}

func rewriteAPI(apiDoc map[string]json.RawMessage, inboundsRaw json.RawMessage, backendListen string) (apiTag string, frontendListen string, err error) {
	apiDoc["listen"] = mustMarshalString(backendListen)
	_ = json.Unmarshal(apiDoc["tag"], &apiTag)

	var inbounds []json.RawMessage
	trimmedInbounds := bytes.TrimSpace(inboundsRaw)
	if len(trimmedInbounds) > 0 && !bytes.Equal(trimmedInbounds, []byte("null")) {
		if err := json.Unmarshal(trimmedInbounds, &inbounds); err != nil {
			return "", "", fmt.Errorf("parse inbounds for api port: %w", err)
		}
	}

	for _, rawIB := range inbounds {
		var ib struct {
			Tag      string `json:"tag"`
			Listen   string `json:"listen"`
			Port     int    `json:"port"`
			Protocol string `json:"protocol"`
		}
		if err := json.Unmarshal(rawIB, &ib); err != nil {
			return "", "", fmt.Errorf("parse inbound entry: %w", err)
		}
		if apiTag != "" && ib.Tag == apiTag {
			if ib.Port < 0 || ib.Port > 65535 {
				return "", "", fmt.Errorf("invalid api inbound port %d", ib.Port)
			}
			host := strings.TrimSpace(ib.Listen)
			if host == "" || host == "0.0.0.0" || host == "::" {
				host = "127.0.0.1"
			}
			return apiTag, net.JoinHostPort(host, fmt.Sprintf("%d", ib.Port)), nil
		}
	}

	// Modern Xray api.listen without dokodemo-door inbound: listen on original TCP address if specified.
	if listenRaw, ok := apiDoc["listen"]; ok {
		var origListen string
		if err := json.Unmarshal(listenRaw, &origListen); err == nil && origListen != "" && !strings.HasPrefix(origListen, "/") && !strings.HasPrefix(origListen, "@") {
			return apiTag, origListen, nil
		}
	}
	return apiTag, "127.0.0.1:0", nil
}

func rewriteInbounds(inboundsRaw json.RawMessage, apiTag string, table *CompiledTable) (json.RawMessage, []string, error) {
	var inbounds []json.RawMessage
	if err := json.Unmarshal(inboundsRaw, &inbounds); err != nil {
		return nil, nil, fmt.Errorf("parse inbounds: %w", err)
	}

	tags := make([]string, 0, len(inbounds))
	filtered := make([]json.RawMessage, 0, len(inbounds))
	for i, rawIB := range inbounds {
		var ibDoc map[string]json.RawMessage
		if err := decodeObject(rawIB, &ibDoc); err != nil {
			return nil, nil, fmt.Errorf("parse inbound[%d]: %w", i, err)
		}
		var tag, proto string
		_ = json.Unmarshal(ibDoc["tag"], &tag)
		_ = json.Unmarshal(ibDoc["protocol"], &proto)
		if apiTag != "" && tag == apiTag && isTunnelProtocol(proto) {
			// Drop the loopback API dokodemo/tunnel inbound from real Xray; the
			// routing rule (inboundTag: api -> outboundTag: api) stays intact so
			// traffic proxied to Xray's api.listen unix socket still routes to Commander.
			continue
		}
		filtered = append(filtered, rawIB)
		idx := len(filtered) - 1
		if tag != "" && tag != apiTag {
			tags = append(tags, tag)
		}
		if tag == "" || tag == apiTag || isTunnelProtocol(proto) {
			continue
		}

		settingsRaw, ok := ibDoc["settings"]
		if !ok || len(settingsRaw) == 0 {
			continue
		}
		var settingsDoc map[string]json.RawMessage
		if err := decodeObject(settingsRaw, &settingsDoc); err != nil {
			continue
		}
		clientsRaw, ok := settingsDoc["clients"]
		if !ok || len(clientsRaw) == 0 {
			continue
		}

		updatedClients, changed, err := rewriteClients(clientsRaw, tag, table)
		if err != nil {
			return nil, nil, fmt.Errorf("rewrite clients for inbound %q: %w", tag, err)
		}
		if !changed {
			continue
		}
		settingsDoc["clients"] = updatedClients
		updatedSettings, err := json.Marshal(settingsDoc)
		if err != nil {
			return nil, nil, err
		}
		ibDoc["settings"] = updatedSettings
		updatedIB, err := json.Marshal(ibDoc)
		if err != nil {
			return nil, nil, err
		}
		filtered[idx] = updatedIB
	}

	out, err := json.Marshal(filtered)
	return out, tags, err
}

func rewriteClients(clientsRaw json.RawMessage, inboundTag string, table *CompiledTable) (json.RawMessage, bool, error) {
	var clients []json.RawMessage
	if err := json.Unmarshal(clientsRaw, &clients); err != nil {
		return nil, false, err
	}
	changed := false
	for i, rawClient := range clients {
		var clDoc map[string]json.RawMessage
		if err := decodeObject(rawClient, &clDoc); err != nil {
			continue
		}
		emailRaw, ok := clDoc["email"]
		if !ok {
			continue
		}
		var email string
		if err := json.Unmarshal(emailRaw, &email); err != nil || email == "" {
			continue
		}
		rewritten := table.RewriteEmailForInbound(inboundTag, email)
		if rewritten == email {
			continue
		}
		clDoc["email"] = mustMarshalString(rewritten)
		updatedClient, err := json.Marshal(clDoc)
		if err != nil {
			return nil, false, err
		}
		clients[i] = updatedClient
		changed = true
	}
	if !changed {
		return clientsRaw, false, nil
	}
	out, err := json.Marshal(clients)
	return out, true, err
}

func isTunnelProtocol(proto string) bool {
	switch strings.ToLower(strings.TrimSpace(proto)) {
	case "dokodemo-door", "tunnel":
		return true
	default:
		return false
	}
}

func decodeObject(raw json.RawMessage, dst *map[string]json.RawMessage) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("expected JSON object")
	}
	return json.Unmarshal(trimmed, dst)
}

func mustMarshalString(s string) json.RawMessage {
	b, _ := json.Marshal(s)
	return b
}
