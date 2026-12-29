// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package auth is the daemon's CHAP login and session tokens: the Service, its
// single-use nonces and launch tickets, and the cookies. The server package owns
// routes, rate limits and the local-trusted check, so nothing here depends on a
// router.
package auth

import (
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/chap"
	"github.com/runwisp/runwisp/apps/runwisp/internal/datadir"
)

const (
	SessionDuration = 24 * time.Hour

	// MaxRequestBodySize is plenty for the login's tiny JSON object.
	MaxRequestBodySize = 1024 // 1 KB

	// CookieName's cookie has a path that covers API requests only, not UI
	// assets.
	CookieName = "runwisp_jwt"
	CookiePath = "/api/"

	// DeviceCookieName marks a browser that signed in before, so its logins skip
	// the per-IP throttle. It only rides on auth requests and grants no access by
	// itself.
	DeviceCookieName = "runwisp_device"
	deviceCookiePath = "/api/auth/"
	// deviceDuration is the longest browsers keep a cookie (400 days).
	deviceDuration = 400 * 24 * time.Hour

	nonceTTL        = 5 * time.Minute
	launchTicketTTL = 60 * time.Second

	// sessionKDFInfo is part of the session key's salt. Bumping it revokes every
	// session at the next restart without a new RUNWISP_PASSWORD.
	sessionKDFInfo = "runwisp-session-v1"

	// viewerKDFInfo namespaces the viewer key, which derives from the session key
	// and the viewer password, so changing either revokes viewer sessions.
	viewerKDFInfo = "runwisp-viewer-v1"

	// viewerRole tags a read-only token: "<exp>.viewer.<mac>". Admin tokens are
	// "<exp>.<mac>", so sessions from before viewer passwords stay valid.
	viewerRole = "viewer"

	// deviceRole keeps a device token's MAC from passing as a session token's,
	// whose "<exp>" is all digits.
	deviceRole = "device"
)

var ErrEmptySessionKey = errors.New("auth: sessionKey must not be empty")

// DeriveSessionKey derives the HMAC key of session tokens from the daemon password
// and the per-install fingerprint. Sessions survive a restart while both stay the
// same, a new password revokes them all, and the same password on another host
// gives another key.
//
// The KDF must cost as much as the CHAP login's (PBKDF2 at chap.Iterations).
// Without TLS the token travels in cleartext and the salt isn't secret, so a
// cheaper one would turn any captured token into a fast offline oracle for a weak
// password.
func DeriveSessionKey(password, fingerprint string) ([]byte, error) {
	salt := []byte(sessionKDFInfo + "\x00" + fingerprint)
	key, err := pbkdf2.Key(sha256.New, password, salt, chap.Iterations, 32)
	if err != nil {
		return nil, fmt.Errorf("derive session key: %w", err)
	}
	return key, nil
}

// TrustedProxyChecker reports whether r's immediate TCP peer is a trusted proxy.
// nil trusts none.
type TrustedProxyChecker func(*http.Request) bool

// Service is safe for concurrent use.
type Service struct {
	sessionKey     []byte
	password       string
	nonces         *ttlStore
	launchTickets  *ttlStore
	trustedProxies TrustedProxyChecker
	viewer         atomic.Pointer[viewerSecret] // nil: no read-only password configured
	apiTokens      atomic.Pointer[apiTokens]    // nil: no static API tokens configured
	cookiePath     string
	devicePath     string
	basePath       string
}

// viewerSecret is the read-only password and the key its tokens are signed with.
type viewerSecret struct {
	password string
	key      []byte
}

// NewService needs a sessionKey from DeriveSessionKey. trustedProxies decides
// whose X-Forwarded-Proto counts when a cookie is issued.
func NewService(password string, sessionKey []byte, trustedProxies TrustedProxyChecker) (*Service, error) {
	if len(sessionKey) == 0 {
		return nil, ErrEmptySessionKey
	}
	return &Service{
		sessionKey:     sessionKey,
		password:       password,
		nonces:         newNonceStore(),
		launchTickets:  newLaunchTicketStore(),
		trustedProxies: trustedProxies,
		cookiePath:     CookiePath,
		devicePath:     deviceCookiePath,
	}, nil
}

// SetBasePath moves the auth cookies under the daemon's public URL prefix.
func (s *Service) SetBasePath(base string) {
	s.basePath = base
	s.cookiePath = base + CookiePath
	s.devicePath = base + deviceCookiePath
}

// LegacyCookies expires the root-path cookies a prefix deployment used to set,
// so the browser does not keep sending an old session next to the new one.
func (s *Service) LegacyCookies(secure bool) []http.Cookie {
	if s.basePath == "" {
		return nil
	}
	expire := func(name, path string) http.Cookie {
		return http.Cookie{
			Name: name, Path: path, MaxAge: -1, HttpOnly: true, Secure: secure,
			SameSite: http.SameSiteStrictMode,
		}
	}
	return []http.Cookie{expire(CookieName, CookiePath), expire(DeviceCookieName, deviceCookiePath)}
}

// Password is for the local-credentials endpoint, which decides who may see it.
func (s *Service) Password() string { return s.password }

// SetViewerPassword enables read-only logins; "" leaves them off.
func (s *Service) SetViewerPassword(password string) {
	if password == "" {
		return
	}
	s.viewer.Store(s.newViewerSecret(password))
}

// apiTokens holds SHA-256 digests, so tokens of any length compare in the same
// time.
type apiTokens struct {
	operator, viewer [][sha256.Size]byte
}

// SetAPITokens replaces the static bearer tokens. Operator tokens grant what a
// password session does, viewer tokens are read-only. Safe during verification.
func (s *Service) SetAPITokens(operator, viewer []string) {
	digests := func(tokens []string) (out [][sha256.Size]byte) {
		for _, t := range tokens {
			if t != "" {
				out = append(out, sha256.Sum256([]byte(t)))
			}
		}
		return out
	}
	s.apiTokens.Store(&apiTokens{operator: digests(operator), viewer: digests(viewer)})
}

// matchAPIToken checks every digest without stopping at a hit, so timing doesn't
// reveal which one matched.
func (s *Service) matchAPIToken(token string) (readOnly, ok bool) {
	set := s.apiTokens.Load()
	if set == nil || token == "" {
		return false, false
	}
	sum := sha256.Sum256([]byte(token))
	var op, view int
	for _, d := range set.operator {
		op |= subtle.ConstantTimeCompare(sum[:], d[:])
	}
	for _, d := range set.viewer {
		view |= subtle.ConstantTimeCompare(sum[:], d[:])
	}
	return op == 0 && view == 1, op == 1 || view == 1
}

// MintViewerPassword returns the read-only password, generating one if none is
// set. Concurrent callers all get the same value.
func (s *Service) MintViewerPassword() (string, error) {
	if v := s.viewer.Load(); v != nil {
		return v.password, nil
	}
	pw, err := datadir.GeneratePassword()
	if err != nil {
		return "", err
	}
	s.viewer.CompareAndSwap(nil, s.newViewerSecret(pw))
	return s.viewer.Load().password, nil
}

func (s *Service) newViewerSecret(password string) *viewerSecret {
	mac := hmac.New(sha256.New, s.sessionKey)
	mac.Write([]byte(viewerKDFInfo + "\x00" + password))
	return &viewerSecret{password: password, key: mac.Sum(nil)}
}

// IssueChallenge mints a single-use nonce, which the client answers with
// chap.Response.
func (s *Service) IssueChallenge() (string, error) {
	return s.nonces.create()
}

// CreateLaunchTicket mints a single-use, short-lived ticket with which a browser
// gets a session cookie, so no password appears in a URL.
func (s *Service) CreateLaunchTicket() (string, error) {
	return s.launchTickets.create()
}

func (s *Service) ConsumeLaunchTicket(ticket string) bool {
	return s.launchTickets.consume(ticket)
}

// IssueToken mints an admin token "<exp>.<mac>". exp is the expiry in unix
// seconds, readable so clients can drop a stale token (see TokenExpiry). mac is
// its HMAC-SHA256 under the session key, so only this daemon can mint or extend
// one and a new password revokes them all.
func (s *Service) IssueToken(ttl time.Duration) string {
	exp := expiryString(ttl)
	return exp + "." + sign(s.sessionKey, exp)
}

// issueToken mints a read-only token, "<exp>.viewer.<mac>", with the viewer key.
func (v *viewerSecret) issueToken(ttl time.Duration) string {
	payload := expiryString(ttl) + "." + viewerRole
	return payload + "." + sign(v.key, payload)
}

func expiryString(ttl time.Duration) string {
	return strconv.FormatInt(time.Now().Add(ttl).Unix(), 10)
}

func sign(key []byte, payload string) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// VerifyToken reports whether token is valid and whether it is read-only. It takes
// session tokens and the static API tokens. A viewer session is invalid while no
// viewer password is set.
func (s *Service) VerifyToken(token string) (readOnly, ok bool) {
	if readOnly, ok := s.matchAPIToken(token); ok {
		return readOnly, true
	}
	expiry, ok := TokenExpiry(token)
	if !ok || !time.Now().Before(expiry) {
		return false, false
	}
	exp, rest, _ := strings.Cut(token, ".")
	role, mac, hasRole := strings.Cut(rest, ".")
	if !hasRole {
		return false, hmac.Equal([]byte(rest), []byte(sign(s.sessionKey, exp)))
	}
	v := s.viewer.Load()
	if role != viewerRole || v == nil {
		return false, false
	}
	return true, hmac.Equal([]byte(mac), []byte(sign(v.key, exp+"."+viewerRole)))
}

// IssueDeviceToken mints "<id>.<mac>" for a browser that just signed in. The mac
// covers "device.<id>" under the session key, so a new password forgets every
// device.
func (s *Service) IssueDeviceToken() string {
	id := rand.Text()
	return id + "." + sign(s.sessionKey, deviceRole+"."+id)
}

// DeviceID returns the id of a device token this daemon minted.
func (s *Service) DeviceID(token string) (string, bool) {
	id, mac, ok := strings.Cut(token, ".")
	return id, ok && id != "" && hmac.Equal([]byte(mac), []byte(sign(s.sessionKey, deviceRole+"."+id)))
}

func (s *Service) BuildDeviceCookie(token string, secure bool) http.Cookie {
	c := s.BuildAuthCookie(token, deviceDuration, secure)
	c.Name, c.Path = DeviceCookieName, s.devicePath
	return c
}

// IsViewerToken doesn't check the MAC. Clients use it to recognise a read-only
// session.
func IsViewerToken(token string) bool {
	_, rest, _ := strings.Cut(token, ".")
	role, _, ok := strings.Cut(rest, ".")
	return ok && role == viewerRole
}

// LooksLikeSessionToken goes by the shape only. Static API tokens may not have it,
// so the server can tell a failed API token from a stale session.
func LooksLikeSessionToken(token string) bool {
	_, ok := TokenExpiry(token)
	return ok
}

// TokenExpiry doesn't check the MAC. Clients use it to drop a cached token the
// daemon is about to reject.
func TokenExpiry(token string) (time.Time, bool) {
	exp, _, ok := strings.Cut(token, ".")
	unix, err := strconv.ParseInt(exp, 10, 64)
	return time.Unix(unix, 0), ok && err == nil
}

// BuildAuthCookie takes secure from the caller (see IsSecureRequest), since huma
// handlers have no *http.Request.
func (s *Service) BuildAuthCookie(token string, ttl time.Duration, secure bool) http.Cookie {
	return http.Cookie{
		Name:     CookieName,
		Value:    token,
		Path:     s.cookiePath,
		MaxAge:   int(ttl.Seconds()),
		HttpOnly: true,
		Secure:   secure, // NOSONAR: intentionally dynamic — true when direct TLS or trusted-proxy TLS, false for plain HTTP dev setups
		SameSite: http.SameSiteStrictMode,
	}
}

// IsSecureRequest reports whether r arrived over TLS. X-Forwarded-Proto counts
// only from a trusted proxy, or any client could claim TLS and get a Secure cookie
// on a cleartext connection.
func (s *Service) IsSecureRequest(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	if s.trustedProxies != nil && s.trustedProxies(r) {
		return strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
	}
	return false
}

// ErrInvalidNonce: the nonce is unknown, expired or already used.
var ErrInvalidNonce = errors.New("invalid or expired challenge")

// ErrInvalidPassword: the response fits neither the admin nor the viewer password.
var ErrInvalidPassword = errors.New("invalid password")

// Login consumes the nonce, checks response against the admin password and then
// the viewer password, and issues a session token. readOnly means the viewer
// password matched.
func (s *Service) Login(nonce, response string) (token string, readOnly bool, err error) {
	if !s.nonces.consume(nonce) {
		return "", false, ErrInvalidNonce
	}

	if matchesProof(response, s.password, nonce) {
		return s.IssueToken(SessionDuration), false, nil
	}
	if v := s.viewer.Load(); v != nil && matchesProof(response, v.password, nonce) {
		return v.issueToken(SessionDuration), true, nil
	}
	return "", false, ErrInvalidPassword
}

func matchesProof(response, password, nonce string) bool {
	return subtle.ConstantTimeCompare([]byte(response), []byte(chap.Response(password, nonce))) == 1
}

// BearerToken returns the token of an "Authorization: Bearer" value (scheme
// case-insensitive), "" for anything else.
func BearerToken(authorization string) string {
	scheme, token, found := strings.Cut(authorization, " ")
	if !found || !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	return strings.TrimSpace(token)
}

// TokenFromRequest prefers a Bearer header over the session cookie. Other schemes,
// such as a proxy's Basic auth, are ignored.
func TokenFromRequest(r *http.Request) string {
	if token := BearerToken(r.Header.Get("Authorization")); token != "" {
		return token
	}
	c, err := r.Cookie(CookieName)
	if err != nil {
		return ""
	}
	return c.Value
}

// ttlStore holds random tokens that can be redeemed once before they expire. A
// full store drops the expired ones, or else the oldest, so a flood of requests
// can't grow it.
type ttlStore struct {
	// mu makes consume's lookup and delete atomic, so two requests can't both
	// redeem a token. This is the login boundary.
	mu      sync.Mutex
	entries map[string]time.Time // token → expiry
	size    int
	ttl     time.Duration
	gen     func() (string, error)
}

func newTTLStore(size int, ttl time.Duration, gen func() (string, error)) *ttlStore {
	return &ttlStore{entries: make(map[string]time.Time, size), size: size, ttl: ttl, gen: gen}
}

func (s *ttlStore) create() (string, error) {
	token, err := s.gen()
	if err != nil {
		return "", err
	}
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.entries) >= s.size {
		s.evict(now)
	}
	s.entries[token] = now.Add(s.ttl)
	return token, nil
}

// evict drops every expired token, or the oldest when none had expired.
func (s *ttlStore) evict(now time.Time) {
	var oldest string
	var oldestExp time.Time
	for token, exp := range s.entries {
		if now.After(exp) {
			delete(s.entries, token)
		} else if oldest == "" || exp.Before(oldestExp) {
			oldest, oldestExp = token, exp
		}
	}
	if len(s.entries) >= s.size {
		delete(s.entries, oldest)
	}
}

func (s *ttlStore) consume(token string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	exp, ok := s.entries[token]
	delete(s.entries, token)
	return ok && !time.Now().After(exp)
}

func newNonceStore() *ttlStore {
	return newTTLStore(1000, nonceTTL, func() (string, error) {
		buf := make([]byte, 32)
		if _, err := rand.Read(buf); err != nil {
			return "", err
		}
		return hex.EncodeToString(buf), nil
	})
}

// newLaunchTicketStore's 43 base62 characters are about 256 bits.
func newLaunchTicketStore() *ttlStore {
	return newTTLStore(100, launchTicketTTL, func() (string, error) {
		return datadir.RandBase62(43)
	})
}
