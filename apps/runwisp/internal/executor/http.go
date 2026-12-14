// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package executor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/netguard"
)

// blockedMetadataHosts are well-known cloud-metadata endpoints that must never
// be reachable from user-authored tasks. This is a hostname-string guard; the
// IP-literal metadata addresses (169.254.169.254, 100.100.100.200, 192.0.0.192)
// are all inside netguard's blocked prefixes and rejected at IP resolution.
var blockedMetadataHosts = []string{"metadata.google.internal", "169.254.169.254"}

// validateHTTPURL blocks requests to private/internal network addresses (SSRF protection).
func validateHTTPURL(rawURL string) error {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		// url.Parse errors may include the full input string, including a
		// credential-bearing query. The caller surfaces validation errors in run
		// records, so keep parser details out of the error.
		return errors.New("invalid URL")
	}

	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return fmt.Errorf("unsupported URL scheme %q; only http and https are allowed", parsed.Scheme)
	}

	hostname := parsed.Hostname()
	if hostname == "" {
		return fmt.Errorf("URL must have a hostname")
	}

	for _, blocked := range blockedMetadataHosts {
		if strings.EqualFold(hostname, blocked) {
			return fmt.Errorf("requests to %s are blocked", hostname)
		}
	}

	// Resolve and check for private/loopback IPs
	ips, err := net.LookupHost(hostname)
	if err != nil {
		return fmt.Errorf("failed to resolve host %q: %w", hostname, err)
	}
	for _, ipStr := range ips {
		if err := rejectPrivateIP(hostname, ipStr); err != nil {
			return err
		}
	}

	return nil
}

// rejectPrivateIP returns an error unless ipStr is a publicly routable unicast
// address, delegating the range checks to the shared netguard validator.
func rejectPrivateIP(hostname, ipStr string) error {
	ip := net.ParseIP(ipStr)
	if ip == nil {
		return fmt.Errorf("failed to parse IP %q for host %s", ipStr, hostname)
	}
	if err := netguard.RejectNonPublicIP(ip); err != nil {
		return fmt.Errorf("requests to %s (%s) are blocked: %w", hostname, ipStr, err)
	}
	return nil
}

// ssrfSafeDialer returns a DialContext that resolves the hostname at connection
// time and validates all resolved IPs before dialing, preventing DNS rebinding attacks.
// Go's http.Transport still uses the original hostname for TLS SNI and certificate
// verification even though the TCP connection targets the pre-resolved IP.
func ssrfSafeDialer() func(ctx context.Context, network, addr string) (net.Conn, error) {
	base := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}

		ips, err := net.DefaultResolver.LookupHost(ctx, host)
		if err != nil {
			return nil, fmt.Errorf("failed to resolve host %q: %w", host, err)
		}
		if len(ips) == 0 {
			return nil, fmt.Errorf("no addresses found for host %q", host)
		}

		for _, ipStr := range ips {
			if err := rejectPrivateIP(host, ipStr); err != nil {
				return nil, err
			}
		}

		// Dial the pre-resolved IPs directly; the Transport manages TLS using
		// the original hostname for SNI and certificate verification.
		return dialAny(ctx, base.DialContext, network, ips, port)
	}
}

// dialAny tries each validated IP in order and returns the first connection, so
// a multi-record host whose first address is unreachable (a down server, a
// broken IPv6 route) still connects through a later one like a plain net.Dial.
func dialAny(ctx context.Context, dial func(ctx context.Context, network, addr string) (net.Conn, error), network string, ips []string, port string) (net.Conn, error) {
	var errs []error
	for _, ip := range ips {
		conn, err := dial(ctx, network, net.JoinHostPort(ip, port))
		if err == nil {
			return conn, nil
		}
		errs = append(errs, err)
		if ctx.Err() != nil {
			break
		}
	}
	return nil, errors.Join(errs...)
}

// HTTPBackend executes HTTP requests and streams the response as output.
type HTTPBackend struct {
	Client *http.Client
}

// Start runs def with its `${NAME}` references resolved against the run's
// env (see interpolateHTTP). The resolved values print in the request dump
// like any other output, so the executor's redactor masks a secret's value.
func (b *HTTPBackend) Start(ctx context.Context, task *model.Task, run *model.Run, def model.ExecutionDef) (*Process, error) {
	httpDef, ok := def.(*model.HTTPExecution)
	if !ok {
		return nil, fmt.Errorf("HTTPBackend received non-http execution: %s", def.ExecType())
	}
	if task != nil {
		var params map[string]string
		if run != nil {
			params = run.Params
		}
		httpDef = interpolateHTTP(httpDef, task.EnvOverlay(params))
	}

	if httpDef.URL == "" {
		return nil, fmt.Errorf("HTTP URL is required")
	}

	if err := validateHTTPURL(httpDef.URL); err != nil {
		return nil, err
	}

	return b.startProcess(ctx, httpDef), nil
}

// envRefPattern matches `$${` (an escaped literal `${`) or a `${NAME}` reference.
var envRefPattern = regexp.MustCompile(`\$\$\{|\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// interpolateEnv replaces each `${NAME}` in s with env's NAME and each `$${`
// with `${`. A NAME env doesn't hold stays as written, so text that already
// contained `${...}` before references existed is unchanged.
func interpolateEnv(s string, env map[string]string) string {
	if !strings.Contains(s, "${") {
		return s
	}
	return envRefPattern.ReplaceAllStringFunc(s, func(m string) string {
		if m == "$${" {
			return "${"
		}
		if v, ok := env[m[2:len(m)-1]]; ok {
			return v
		}
		return m
	})
}

// interpolateHTTP returns a copy of def with env references resolved in its
// URL, header values, JSON body and form field values. Keys stay literal.
func interpolateHTTP(def *model.HTTPExecution, env map[string]string) *model.HTTPExecution {
	out := *def
	out.URL = interpolateEnv(def.URL, env)
	out.Headers = interpolateValues(def.Headers, env)
	if def.Body != nil {
		body := *def.Body
		body.JSON = interpolateEnv(body.JSON, env)
		body.Fields = interpolateValues(body.Fields, env)
		out.Body = &body
	}
	return &out
}

func interpolateValues(in []model.KeyValue, env map[string]string) []model.KeyValue {
	if in == nil {
		return nil
	}
	out := make([]model.KeyValue, len(in))
	for i, kv := range in {
		out[i] = model.KeyValue{Key: kv.Key, Value: interpolateEnv(kv.Value, env)}
	}
	return out
}

// startProcess wires up a pipe, kicks off the execute goroutine, and packages
// the result into a Process. Extracted from Start so unit tests can exercise
// the goroutine/Process bookkeeping without going through validateHTTPURL,
// which rejects loopback addresses used by httptest.
func (b *HTTPBackend) startProcess(ctx context.Context, httpDef *model.HTTPExecution) *Process {
	pr, pw := io.Pipe()
	var exitCode int

	done := make(chan struct{})
	go func() {
		defer close(done)
		defer pw.Close()
		exitCode = b.execute(ctx, httpDef, pw)
	}()

	return &Process{
		Stdout: pr,
		Wait: func() (int, error) {
			<-done
			return exitCode, nil
		},
	}
}

func (b *HTTPBackend) execute(ctx context.Context, def *model.HTTPExecution, out io.Writer) int {
	body, contentType, err := b.buildBody(def.Body)
	if err != nil {
		fmt.Fprintf(out, "[ERROR] Failed to build request body: %v\n", err)
		return 1
	}

	req, err := http.NewRequestWithContext(ctx, def.Method, def.URL, body)
	if err != nil {
		fmt.Fprintf(out, "[ERROR] Failed to create request for %s\n", redactURL(def.URL))
		return 1
	}

	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}

	for _, h := range def.Headers {
		req.Header.Set(h.Key, h.Value)
	}

	fmt.Fprintf(out, "%s %s\n", def.Method, redactURL(def.URL))
	for _, h := range def.Headers {
		fmt.Fprintf(out, "> %s: %s\n", h.Key, redactHeaderValue(h.Key, h.Value))
	}
	if contentType != "" {
		fmt.Fprintf(out, "> Content-Type: %s\n", contentType)
	}
	fmt.Fprintln(out)

	client := b.httpClient()
	start := time.Now()
	resp, err := client.Do(req)
	elapsed := time.Since(start)
	if err != nil {
		fmt.Fprintf(out, "[ERROR] Request failed: %s\n", redactRequestError(err))
		return 1
	}
	defer resp.Body.Close()

	fmt.Fprintf(out, "< %s (%s)\n", resp.Status, elapsed.Round(time.Millisecond))
	for key, vals := range resp.Header {
		for _, v := range vals {
			fmt.Fprintf(out, "< %s: %s\n", key, redactHeaderValue(key, v))
		}
	}
	fmt.Fprintln(out)

	const maxResponseBody = 100 * 1024 * 1024 // 100 MB
	if _, copyErr := io.Copy(out, io.LimitReader(resp.Body, maxResponseBody)); copyErr != nil {
		fmt.Fprintf(out, "\n[ERROR] Failed to read response body: %v\n", copyErr)
	}
	fmt.Fprintln(out)

	if resp.StatusCode >= 200 && resp.StatusCode < 400 {
		return 0
	}
	return 1
}

func (b *HTTPBackend) buildBody(body *model.HTTPBody) (io.Reader, string, error) {
	if body == nil || body.Kind == "none" || body.Kind == "" {
		return nil, "", nil
	}

	switch body.Kind {
	case "json":
		return strings.NewReader(body.JSON), "application/json", nil
	case "formData":
		form := url.Values{}
		for _, field := range body.Fields {
			form.Set(field.Key, field.Value)
		}
		return strings.NewReader(form.Encode()), "application/x-www-form-urlencoded", nil
	default:
		return nil, "", fmt.Errorf("unsupported body kind: %q", body.Kind)
	}
}

// redactURL removes URL credentials before they reach a run log. Query values
// often carry API keys, signatures, or access tokens, so only the parameter
// names stay visible; the path stays so tasks hitting one host remain
// distinguishable. The URL was already validated by validateHTTPURL; returning
// the raw string on parse error would leak, so the whole value is blanked.
func redactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "[redacted]"
	}
	if u.RawQuery != "" {
		query := u.Query()
		for key, values := range query {
			for i := range values {
				values[i] = "[redacted]"
			}
			query[key] = values
		}
		u.RawQuery = query.Encode()
	}
	// Usernames often hold API keys when a URL omits a password. URL.Redacted
	// only masks the password, so remove all userinfo before logging.
	u.User = nil
	u.Fragment = ""
	return u.Redacted()
}

// redactRequestError removes the URL carried by net/http's url.Error. Query
// values can contain credentials and are already printed separately in
// redacted form above; emitting url.Error directly would persist them.
func redactRequestError(err error) string {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return fmt.Sprintf("%s: %v", urlErr.Op, urlErr.Err)
	}
	return err.Error()
}

// redactHeaderValue hides the values of headers that commonly carry
// credentials, so request/response header dumps in the run log don't persist
// bearer tokens, cookies, or API keys to disk (viewable over API/SSE).
func redactHeaderValue(key, value string) string {
	switch strings.ToLower(key) {
	case "location", "content-location", "referer":
		return redactURL(value)
	}
	if isSensitiveHeader(key) {
		return "[redacted]"
	}
	return value
}

func isSensitiveHeader(key string) bool {
	k := strings.ToLower(key)
	switch k {
	case "authorization", "proxy-authorization", "cookie", "set-cookie":
		return true
	}
	return strings.Contains(k, "token") || strings.Contains(k, "secret") || strings.Contains(k, "password") ||
		strings.Contains(k, "credential") ||
		strings.Contains(k, "api-key") || strings.Contains(k, "apikey")
}

func (b *HTTPBackend) httpClient() *http.Client {
	if b.Client != nil {
		return b.Client
	}
	return &http.Client{
		Timeout:   5 * time.Minute,
		Transport: &http.Transport{DialContext: ssrfSafeDialer()},
		// Re-validate each redirect destination to prevent redirect-based SSRF.
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return fmt.Errorf("stopped after 10 redirects")
			}
			if len(via) > 0 && !strings.EqualFold(via[0].URL.Hostname(), req.URL.Hostname()) {
				stripCrossHostHeaders(req.Header)
			}
			return validateHTTPURL(req.URL.String())
		},
	}
}

// stripCrossHostHeaders drops credential-looking headers and the Referer before
// a redirect leaves the configured host. net/http strips only Authorization and
// Cookie there, so a custom X-API-Key would otherwise follow an open redirect,
// and its Referer would carry the original URL's query to the new host.
func stripCrossHostHeaders(h http.Header) {
	for key := range h {
		if isSensitiveHeader(key) || strings.EqualFold(key, "Referer") {
			h.Del(key)
		}
	}
}
