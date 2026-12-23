// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package station

import (
	"cmp"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"log/slog"
)

const (
	defaultStationURL = "https://app.runwisp.com"
	requestTimeout    = 30 * time.Second
)

type Config struct {
	Enabled      bool
	BaseURL      *url.URL
	StationToken string
	AgentVersion string
	Fingerprint  string
	InstallID    string
	// AllowInsecure (RUNWISP_STATION_ALLOW_INSECURE) allows an http:// station and
	// log uploads to http:// and private-IP URLs. The connection stays encrypted
	// and the token never crosses the wire, but log archives travel in the clear
	// over http://, so use it only on a network you trust.
	AllowInsecure bool
}

// LoadConfig reads the station settings. Flags win over environment variables.
func LoadConfig(agentVersion, tokenOverride, urlOverride, fingerprint string) (Config, error) {
	stationToken := cmp.Or(strings.TrimSpace(tokenOverride), strings.TrimSpace(os.Getenv("RUNWISP_STATION_TOKEN")))
	if stationToken == "" {
		return Config{Enabled: false}, nil
	}

	stationURLRaw := cmp.Or(strings.TrimSpace(urlOverride), strings.TrimSpace(os.Getenv("RUNWISP_STATION_URL")), defaultStationURL)

	baseURL, err := url.Parse(stationURLRaw)
	if err != nil {
		return Config{}, fmt.Errorf("invalid RUNWISP_STATION_URL: %w", err)
	}

	if baseURL.Scheme != "https" && baseURL.Scheme != "http" {
		return Config{}, fmt.Errorf("invalid RUNWISP_STATION_URL scheme %q (expected https or http)", baseURL.Scheme)
	}

	allowInsecure := strings.EqualFold(os.Getenv("RUNWISP_STATION_ALLOW_INSECURE"), "true")
	if baseURL.Scheme == "http" {
		if !allowInsecure {
			return Config{}, fmt.Errorf("insecure http:// station URL rejected; set RUNWISP_STATION_ALLOW_INSECURE=true to allow")
		}
		slog.Warn("RUNWISP_STATION_ALLOW_INSECURE=true: over plain http:// log archives travel unencrypted: fine on a network you trust (localhost, your LAN, a VPN like Tailscale); use HTTPS anywhere else.",
			"url", baseURL.Redacted())
	}

	if baseURL.Host == "" {
		return Config{}, fmt.Errorf("invalid RUNWISP_STATION_URL: host is required")
	}

	if agentVersion == "" {
		agentVersion = "0.0.0"
	}

	return Config{
		Enabled:       true,
		BaseURL:       baseURL,
		StationToken:  stationToken,
		AgentVersion:  agentVersion,
		Fingerprint:   fingerprint,
		AllowInsecure: allowInsecure,
	}, nil
}

func (cfg Config) WebSocketURL() string {
	wsURL := *cfg.BaseURL
	if wsURL.Scheme == "https" {
		wsURL.Scheme = "wss"
	} else {
		wsURL.Scheme = "ws"
	}
	wsURL.Path = "/api/v1/runner/ws"
	wsURL.RawQuery = ""
	wsURL.Fragment = ""
	return wsURL.String()
}

// RunnerURL is this runner's page on the station, or the runner list while its
// id is unknown.
func (cfg Config) RunnerURL(runnerID string) string {
	u := *cfg.BaseURL
	u.Path, u.RawPath = "/runners", ""
	if runnerID != "" {
		u.Path, u.RawPath = "/runners/"+runnerID, "/runners/"+url.PathEscape(runnerID)
	}
	// The link is served to the UI: credentials in the station URL stay out.
	u.User = nil
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}
