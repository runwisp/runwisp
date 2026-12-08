// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package station

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoadConfigDisabledWhenNoToken(t *testing.T) {
	t.Setenv("RUNWISP_STATION_TOKEN", "")

	cfg, err := LoadConfig("1.0.0", "", "", "fp")
	require.NoError(t, err)
	assert.False(t, cfg.Enabled)
}

func TestLoadConfigEnabledWithTokenOverride(t *testing.T) {
	t.Setenv("RUNWISP_STATION_URL", "")

	cfg, err := LoadConfig("1.0.0", "rt_token", "", "fp")
	require.NoError(t, err)
	assert.True(t, cfg.Enabled)
	assert.Equal(t, "rt_token", cfg.StationToken)
	assert.Equal(t, defaultStationURL, cfg.BaseURL.String())
}

func TestLoadConfigTokenFromEnv(t *testing.T) {
	t.Setenv("RUNWISP_STATION_TOKEN", "station_token")
	t.Setenv("RUNWISP_STATION_URL", "")
	t.Setenv("RUNWISP_STATION_ALLOW_INSECURE", "")

	cfg, err := LoadConfig("1.0.0", "", "", "fp")
	require.NoError(t, err)
	assert.True(t, cfg.Enabled)
	assert.Equal(t, "station_token", cfg.StationToken)
}

func TestLoadConfigInvalidURL(t *testing.T) {
	// A URL with a control character is unparseable.
	_, err := LoadConfig("1.0.0", "tok", "://bad url\x00", "fp")
	require.Error(t, err)
}

func TestLoadConfigHTTPWithoutAllowInsecure(t *testing.T) {
	t.Setenv("RUNWISP_STATION_ALLOW_INSECURE", "")

	_, err := LoadConfig("1.0.0", "tok", "http://localhost:3000", "fp")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "insecure")
}

func TestLoadConfigHTTPWithAllowInsecure(t *testing.T) {
	t.Setenv("RUNWISP_STATION_ALLOW_INSECURE", "true")

	cfg, err := LoadConfig("1.0.0", "tok", "http://localhost:3000", "fp")
	require.NoError(t, err)
	assert.True(t, cfg.Enabled)
	assert.Equal(t, "http", cfg.BaseURL.Scheme)
	assert.True(t, cfg.AllowInsecure)
}

func TestLoadConfigDefaultAgentVersion(t *testing.T) {
	t.Setenv("RUNWISP_STATION_URL", "")

	cfg, err := LoadConfig("", "tok", "", "fp")
	require.NoError(t, err)
	assert.Equal(t, "0.0.0", cfg.AgentVersion)
}

func TestLoadConfigURLFromEnv(t *testing.T) {
	t.Setenv("RUNWISP_STATION_TOKEN", "")
	t.Setenv("RUNWISP_STATION_URL", "https://custom.example.com")

	cfg, err := LoadConfig("1.0.0", "tok", "", "fp")
	require.NoError(t, err)
	assert.Equal(t, "https", cfg.BaseURL.Scheme)
	assert.Equal(t, "custom.example.com", cfg.BaseURL.Host)
}

func TestLoadConfigURLOverrideTakesPrecedenceOverEnv(t *testing.T) {
	t.Setenv("RUNWISP_STATION_URL", "https://env.example.com")

	cfg, err := LoadConfig("1.0.0", "tok", "https://override.example.com", "fp")
	require.NoError(t, err)
	assert.Equal(t, "override.example.com", cfg.BaseURL.Host)
}

func TestLoadConfigInvalidScheme(t *testing.T) {
	_, err := LoadConfig("1.0.0", "tok", "ftp://example.com", "fp")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "scheme")
}

func TestLoadConfigMissingHost(t *testing.T) {
	_, err := LoadConfig("1.0.0", "tok", "https://", "fp")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "host")
}

func TestConfig_WebSocketURL_HTTPS(t *testing.T) {
	cfg, err := LoadConfig("1.0.0", "tok", "https://app.runwisp.com", "fp")
	require.NoError(t, err)
	wsURL := cfg.WebSocketURL()
	assert.Contains(t, wsURL, "wss://")
}

func TestConfig_WebSocketURL_HTTP(t *testing.T) {
	t.Setenv("RUNWISP_STATION_ALLOW_INSECURE", "true")
	cfg, err := LoadConfig("1.0.0", "tok", "http://localhost:8080", "fp")
	require.NoError(t, err)
	wsURL := cfg.WebSocketURL()
	assert.Contains(t, wsURL, "ws://")
}

func TestConfig_WebSocketURL_Path(t *testing.T) {
	cfg, err := LoadConfig("1.0.0", "tok", "https://app.runwisp.com", "fp")
	require.NoError(t, err)
	assert.Contains(t, cfg.WebSocketURL(), "/api/v1/runner/ws")
}

func TestApplyInstallID_GeneratedOncePerDataDir(t *testing.T) {
	db := openDB(t, filepath.Join(t.TempDir(), "runwisp.db"))
	first := Config{Enabled: true}
	require.NoError(t, ApplyInstallID(t.Context(), db, &first))
	assert.Len(t, first.InstallID, 26, "a ULID")

	again := Config{Enabled: true}
	require.NoError(t, ApplyInstallID(t.Context(), db, &again))
	assert.Equal(t, first.InstallID, again.InstallID, "kept across restarts")

	other := Config{Enabled: true}
	require.NoError(t, ApplyInstallID(t.Context(), openDB(t, filepath.Join(t.TempDir(), "runwisp.db")), &other))
	assert.NotEqual(t, first.InstallID, other.InstallID, "another data directory gets its own")
}

func TestRunnerURL(t *testing.T) {
	cfg, err := LoadConfig("1.0.0", "rt_token", "https://station.example/app?x=1#frag", "fp")
	require.NoError(t, err)

	assert.Equal(t, "https://station.example/runners", cfg.RunnerURL(""))
	assert.Equal(t, "https://station.example/runners/01JRUNNER", cfg.RunnerURL("01JRUNNER"))
	assert.Equal(t, "https://station.example/runners/a%2Fb%20c", cfg.RunnerURL("a/b c"))
	assert.Equal(t, "https://station.example/app?x=1#frag", cfg.BaseURL.String(), "BaseURL is left alone")

	withUser, err := LoadConfig("1.0.0", "rt_token", "https://user:secret@station.example", "fp")
	require.NoError(t, err)
	assert.Equal(t, "https://station.example/runners", withUser.RunnerURL(""), "credentials stay out of the UI link")
}
