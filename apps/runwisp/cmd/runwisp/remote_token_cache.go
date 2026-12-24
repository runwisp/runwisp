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

// loadCachedToken returns the session password opened, so a mistyped password
// never rides on an earlier login. Without a password it returns the last admin
// session. It is "" when there is none or it is known to be expired. A token
// whose expiry can't be read (an older daemon's JWT) is returned as-is, or every
// call to that daemon would redo the handshake.
func loadCachedToken(baseURL, password string) string {
	path, err := tokenCachePath()
	if err != nil {
		return ""
	}
	cache := loadJSONCacheMap[string](path)
	if len(cache) == 0 {
		return ""
	}
	token := cache[tokenCacheKey(baseURL, password)]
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
	if password != "" {
		storeJSONCacheEntry(path, "token", tokenCacheKey(baseURL, password), token)
	}
	if !auth.IsViewerToken(token) {
		storeJSONCacheEntry(path, "token", tokenCacheKey(baseURL, ""), token)
	}
}

// tokenCacheKey binds a token to its password with the CHAP KDF salted with the
// URL, so the cache file is no better an offline oracle for the password than a
// sniffed exchange.
func tokenCacheKey(baseURL, password string) string {
	url := apiclient.NormalizeBaseURL(baseURL)
	if password == "" {
		return url
	}
	return url + " password " + chap.Response(password, url)
}
