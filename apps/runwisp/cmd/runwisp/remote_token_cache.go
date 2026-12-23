// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/apiclient"
	"github.com/runwisp/runwisp/apps/runwisp/internal/chap"
	"github.com/runwisp/runwisp/apps/runwisp/internal/server/auth"
)

// The CLI caches a remote daemon's session token, because each handshake costs a
// deliberately slow key derivation on both ends. A stale or unreadable entry
// falls through to a fresh handshake.

// cacheSkew makes us log in again slightly early rather than send a token the
// daemon is about to reject.
const cacheSkew = 60 * time.Second

func tokenCachePath() (string, error) {
	return runwispCacheFile("tokens.json")
}

// loadCachedToken returns "" when no admin token is cached or it is known to be
// expired. A token whose expiry can't be read (an older daemon's JWT) is returned
// as-is, or every call to that daemon would redo the handshake.
func loadCachedToken(baseURL string) string {
	return loadCacheEntry(apiclient.NormalizeBaseURL(baseURL))
}

// loadCachedViewerToken looks a read-only session up by the password that opened
// it, so a later admin login to the same URL never inherits it.
func loadCachedViewerToken(baseURL, password string) string {
	return loadCacheEntry(viewerCacheKey(baseURL, password))
}

func loadCacheEntry(key string) string {
	path, err := tokenCachePath()
	if err != nil {
		return ""
	}
	token := loadJSONCacheMap[string](path)[key]
	if expiry, ok := auth.TokenExpiry(token); ok && !time.Now().Add(cacheSkew).Before(expiry) {
		return ""
	}
	return token
}

// storeCachedToken caches the token that password logged in to baseURL with.
// Failures are only logged.
func storeCachedToken(baseURL, password, token string) {
	path, err := tokenCachePath()
	if err != nil {
		return
	}
	key := apiclient.NormalizeBaseURL(baseURL)
	if auth.IsViewerToken(token) {
		key = viewerCacheKey(baseURL, password)
	}
	storeJSONCacheEntry(path, "token", key, token)
}

// viewerCacheKey binds a viewer token to its password. It uses the CHAP KDF
// salted with the URL, so the cache file is no better an offline oracle for the
// password than a sniffed exchange.
func viewerCacheKey(baseURL, password string) string {
	url := apiclient.NormalizeBaseURL(baseURL)
	return url + " viewer " + chap.Response(password, url)
}
