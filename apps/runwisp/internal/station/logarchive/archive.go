// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package logarchive uploads gzipped logs to the signed upload targets a
// station hands out. It is intentionally stateless: callers track which
// executions still need archiving.
package logarchive

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/netguard"
)

// MaxAttempts caps the retries on transient PUT failures.
const MaxAttempts = 3

// Target is where one upload goes: the station's signed URL, the method and
// the headers to send with it.
type Target struct {
	URL     string
	Method  string
	Headers map[string]string
}

// Archive gzips the log segments, joined in order, and uploads them to target. Returns the gzipped
// byte count on success. Retries up to MaxAttempts on network errors and
// 5xx responses with exponential backoff. allowInsecure also accepts http://
// upload URLs; pair it with SafeClient(true). Plain http:// sends the runner
// token and every command unencrypted: fine on a network you trust
// (localhost, your LAN, a VPN like Tailscale); use HTTPS anywhere else.
func Archive(ctx context.Context, client *http.Client, target Target, segments []string, allowInsecure bool) (int64, error) {
	if client == nil {
		client = SafeClient(allowInsecure, "")
	}
	// The target comes from the (untrusted) station peer. Reject non-https
	// and internal targets before touching the disk so the daemon cannot be
	// used as an SSRF egress toward internal services.
	if err := validateTarget(target, allowInsecure); err != nil {
		return 0, &PermanentError{StatusCode: 0, Status: err.Error()}
	}
	return archive(ctx, client, target, segments, uploadRetryDelays)
}

// uploadRetryDelays are the waits between upload attempts: 2s, then 4s.
var uploadRetryDelays = [MaxAttempts - 1]time.Duration{2 * time.Second, 4 * time.Second}

// archive performs the gzip + retrying PUT without URL validation, waiting
// delays between attempts. Split out of Archive so transport tests can
// exercise the mechanics against a loopback test server, which
// validateTarget rejects, without real-time waits.
func archive(ctx context.Context, client *http.Client, target Target, segments []string, delays [MaxAttempts - 1]time.Duration) (int64, error) {
	compressed, size, err := gzipFile(segments...)
	if err != nil {
		return 0, err
	}
	defer compressed.Close()

	for attempt := 0; ; attempt++ {
		err = putOnce(ctx, client, target, compressed, size)
		if err == nil {
			return size, nil
		}
		if _, perm := errors.AsType[*PermanentError](err); perm {
			return 0, err
		}
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		if attempt == len(delays) {
			return 0, fmt.Errorf("logarchive: upload failed after %d attempts: %w", MaxAttempts, err)
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(delays[attempt]):
		}
	}
}

// PutChunk gzips data as one member and uploads it to target once, returning
// the gzipped byte count. No retries: the incremental log streamer retries the
// same chunk on its next tick, by which time it may have grown. A 4xx comes
// back as *PermanentError.
func PutChunk(ctx context.Context, client *http.Client, target Target, data []byte, allowInsecure bool) (int64, error) {
	if client == nil {
		client = SafeClient(allowInsecure, "")
	}
	if err := validateTarget(target, allowInsecure); err != nil {
		return 0, &PermanentError{StatusCode: 0, Status: err.Error()}
	}
	return putChunk(ctx, client, target, data)
}

// putChunk is PutChunk without URL validation, for loopback transport tests.
func putChunk(ctx context.Context, client *http.Client, target Target, data []byte) (int64, error) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	if _, err := gz.Write(data); err != nil {
		return 0, fmt.Errorf("logarchive: gzip chunk: %w", err)
	}
	if err := gz.Close(); err != nil {
		return 0, fmt.Errorf("logarchive: close gzip writer: %w", err)
	}
	size := int64(buf.Len())
	if err := putOnce(ctx, client, target, bytes.NewReader(buf.Bytes()), size); err != nil {
		return 0, err
	}
	return size, nil
}

// gzipFile compresses the log segments at paths, joined in order, into an
// unlinked temp file in the block layout described in blocks.go. Every
// segment ends at a line end, so the join is the run's log. The header holds
// the block table, so the deflate stream is spooled to a second temp file
// first; memory stays bounded for any log size.
func gzipFile(paths ...string) (*os.File, int64, error) {
	readers := make([]io.Reader, 0, len(paths))
	for _, path := range paths {
		f, err := os.Open(path)
		if err != nil {
			return nil, 0, fmt.Errorf("logarchive: open log file: %w", err)
		}
		defer f.Close()
		readers = append(readers, f)
	}
	src := io.MultiReader(readers...)

	deflated, err := unlinkedTemp("runwisp-log-*.deflate")
	if err != nil {
		return nil, 0, fmt.Errorf("logarchive: create compressed log spool: %w", err)
	}
	defer deflated.Close()
	blocks, crc, rawSize, err := deflateBlocks(deflated, src)
	if err != nil {
		return nil, 0, fmt.Errorf("logarchive: gzip log file: %w", err)
	}

	tmp, err := unlinkedTemp("runwisp-log-*.gz")
	if err != nil {
		return nil, 0, fmt.Errorf("logarchive: create compressed log spool: %w", err)
	}
	if err := writeMember(tmp, deflated, blocks, crc, rawSize); err != nil {
		_ = tmp.Close()
		return nil, 0, fmt.Errorf("logarchive: gzip log file: %w", err)
	}
	info, err := tmp.Stat()
	if err != nil {
		_ = tmp.Close()
		return nil, 0, fmt.Errorf("logarchive: stat compressed log spool: %w", err)
	}
	return tmp, info.Size(), nil
}

// writeMember writes the gzip member: header, the spooled deflate stream,
// trailer.
func writeMember(dst io.Writer, deflated io.ReadSeeker, blocks []archiveBlock, crc uint32, rawSize int64) error {
	if _, err := dst.Write(gzipHeader(blocks)); err != nil {
		return err
	}
	if _, err := deflated.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if _, err := io.Copy(dst, deflated); err != nil {
		return err
	}
	_, err := dst.Write(gzipTrailer(crc, rawSize))
	return err
}

// unlinkedTemp creates a temp file and removes its directory entry at once:
// the open descriptor keeps it readable for retries, and a crash can't leave
// a stale compressed copy on disk. CreateTemp uses mode 0600, so the spool
// is private while it has a name.
func unlinkedTemp(pattern string) (*os.File, error) {
	f, err := os.CreateTemp("", pattern)
	if err != nil {
		return nil, err
	}
	if err := os.Remove(f.Name()); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

func putOnce(ctx context.Context, client *http.Client, target Target, compressed io.ReaderAt, size int64) error {
	body := io.NopCloser(io.NewSectionReader(compressed, 0, size))
	req, err := http.NewRequestWithContext(ctx, strings.ToUpper(target.Method), target.URL, body)
	if err != nil {
		// The error may echo the signed URL, a bearer credential.
		return errors.New("logarchive: can't build the upload request")
	}
	// The target's headers are sent exactly as given: they can be part of
	// what the URL's signature covers. A target that names none gets the
	// body described as gzip-encoded text, so a browser fetching the archive
	// back decompresses it and renders the log as plain text.
	if len(target.Headers) == 0 {
		req.Header.Set("Content-Encoding", "gzip")
		req.Header.Set("Content-Type", "text/plain; charset=utf-8")
	}
	for k, v := range target.Headers {
		req.Header.Set(k, v)
	}
	req.ContentLength = size

	resp, err := client.Do(req)
	if err != nil {
		if urlErr, ok := errors.AsType[*url.Error](err); ok {
			// A signed upload URL is a bearer credential. net/http includes the
			// complete URL in url.Error, so unwrap only the transport cause before
			// the error reaches daemon logs.
			return fmt.Errorf("logarchive: upload request failed: %w", urlErr.Err)
		}
		return err
	}
	defer func() {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}()

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	if resp.StatusCode >= 400 && resp.StatusCode < 500 {
		return &PermanentError{StatusCode: resp.StatusCode, Status: resp.Status}
	}
	return fmt.Errorf("upload failed: %s", resp.Status)
}

// PermanentError signals a non-retryable upload response (4xx).
type PermanentError struct {
	StatusCode int
	Status     string
}

func (e *PermanentError) Error() string {
	return fmt.Sprintf("logarchive: permanent failure: %s", e.Status)
}

// validateTarget rejects an upload target whose method isn't PUT or POST or
// whose URL isn't https with a host (http is also accepted when
// allowInsecure). Scheme/host are checked
// offline here; the resolved IPs (including IP-literal hosts and DNS-rebind
// targets) are rejected at connect time by SafeClient's dialer, so the daemon
// never PUTs to an internal address.
func validateTarget(target Target, allowInsecure bool) error {
	switch strings.ToUpper(target.Method) {
	case http.MethodPut, http.MethodPost:
	default:
		return fmt.Errorf("logarchive: upload method must be PUT or POST, got %q", target.Method)
	}
	parsed, err := url.Parse(target.URL)
	if err != nil {
		// url.Parse may echo a signed URL, including its query credentials.
		return errors.New("logarchive: invalid upload URL")
	}
	if !strings.EqualFold(parsed.Scheme, "https") && (!allowInsecure || !strings.EqualFold(parsed.Scheme, "http")) {
		return fmt.Errorf("logarchive: upload URL must use https, got %q", parsed.Scheme)
	}
	if parsed.Hostname() == "" {
		return errors.New("logarchive: upload URL has no host")
	}
	return nil
}

// rejectInternalIP fails unless ip is a publicly routable unicast address,
// delegating the range checks to the shared netguard validator.
func rejectInternalIP(ip net.IP) error {
	if err := netguard.RejectNonPublicIP(ip); err != nil {
		return fmt.Errorf("logarchive: upload URL resolves to non-public address: %w", err)
	}
	return nil
}

// SafeClient returns the hardened http.Client used for peer-supplied uploads:
// it refuses to follow redirects (a signed upload URL that 302s to an internal
// host is a red flag) and re-validates every resolved IP at connect time to
// defeat DNS rebinding. allowInsecure (RUNWISP_STATION_ALLOW_INSECURE) drops
// the IP check so a private upload target is reachable; redirects stay refused. trustedHost ("host:port", see HostPort),
// when non-empty, is exempt from the IP check: it is the configured Station,
// which the daemon already trusts with a bearer-authenticated WebSocket, so a
// Station on a LAN or Tailscale address can still receive archives. Every
// other host keeps the full guard.
func SafeClient(allowInsecure bool, trustedHost string) *http.Client {
	noRedirect := func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	}
	if allowInsecure {
		return &http.Client{CheckRedirect: noRedirect}
	}
	return &http.Client{
		CheckRedirect: noRedirect,
		Transport:     &http.Transport{DialContext: guardedDial(trustedHost)},
	}
}

// guardedDial resolves the target and refuses to connect unless every address
// is public (or the target is the trusted host), so a rebinding DNS answer
// can't slip an internal address past the URL-level checks.
func guardedDial(trustedHost string) func(ctx context.Context, network, addr string) (net.Conn, error) {
	base := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		ips, err := net.DefaultResolver.LookupHost(ctx, host)
		if err != nil {
			return nil, err
		}
		if len(ips) == 0 {
			return nil, fmt.Errorf("logarchive: no addresses for host %q", host)
		}
		trusted := trustedHost != "" && strings.EqualFold(net.JoinHostPort(host, port), trustedHost)
		if err := checkResolved(ips, trusted); err != nil {
			return nil, err
		}
		return dialAddresses(ctx, base.DialContext, network, ips, port)
	}
}

// dialAddresses tries each validated IP in order so a host with both A and AAAA
// records still connects when the first is unreachable.
func dialAddresses(
	ctx context.Context,
	dial func(context.Context, string, string) (net.Conn, error),
	network string,
	ips []string,
	port string,
) (net.Conn, error) {
	var lastErr error
	for _, ip := range ips {
		conn, err := dial(ctx, network, net.JoinHostPort(ip, port))
		if err == nil {
			return conn, nil
		}
		lastErr = err
		if ctx.Err() != nil {
			break
		}
	}
	return nil, lastErr
}

// checkResolved rejects any non-public address among ips unless the target is
// the trusted Station host (whose addresses still have to parse).
func checkResolved(ips []string, trusted bool) error {
	for _, ipStr := range ips {
		ip := net.ParseIP(ipStr)
		if ip == nil {
			return fmt.Errorf("logarchive: unparseable address %q", ipStr)
		}
		if !trusted {
			if err := rejectInternalIP(ip); err != nil {
				return err
			}
		}
	}
	return nil
}

// HostPort returns u's "host:port" with the scheme's default port filled in,
// the form SafeClient's trustedHost compares against the dialed address.
func HostPort(u *url.URL) string {
	port := u.Port()
	if port == "" {
		port = "443"
		if strings.EqualFold(u.Scheme, "http") {
			port = "80"
		}
	}
	return net.JoinHostPort(u.Hostname(), port)
}
