// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package logarchive uploads gzipped logs to the signed targets a station hands
// out. It is stateless: callers track what still needs archiving.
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

const MaxAttempts = 3

type Target struct {
	URL     string
	Method  string
	Headers map[string]string
}

// Archive gzips the segments, joined in order, and uploads them, retrying
// network errors and 5xx. It returns the gzipped size. allowInsecure also
// accepts http:// URLs, which send the log unencrypted; pair it with
// SafeClient(true).
func Archive(ctx context.Context, client *http.Client, target Target, segments []string, allowInsecure bool) (int64, error) {
	if client == nil {
		client = SafeClient(allowInsecure, "")
	}
	// The target comes from an untrusted peer. Refuse non-https ones before
	// touching the disk, so the daemon can't be used for SSRF toward internal
	// services.
	if err := validateTarget(target, allowInsecure); err != nil {
		return 0, &PermanentError{StatusCode: 0, Status: err.Error()}
	}
	return archive(ctx, client, target, segments, uploadRetryDelays)
}

var uploadRetryDelays = [MaxAttempts - 1]time.Duration{2 * time.Second, 4 * time.Second}

// archive does the work without URL validation, so tests can use a loopback
// server and short delays.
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

// PutChunk uploads data once, gzipped. No retries: the log streamer sends the
// same chunk again on its next tick. A 4xx comes back as *PermanentError.
func PutChunk(ctx context.Context, client *http.Client, target Target, data []byte, allowInsecure bool) (int64, error) {
	if client == nil {
		client = SafeClient(allowInsecure, "")
	}
	if err := validateTarget(target, allowInsecure); err != nil {
		return 0, &PermanentError{StatusCode: 0, Status: err.Error()}
	}
	return putChunk(ctx, client, target, data)
}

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

// gzipFile compresses the segments into an unlinked temp file in the layout of
// blocks.go. The block table goes in the header, so the deflate stream is
// spooled to a second file first; memory stays bounded for any log size.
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

// unlinkedTemp removes the file's name at once: the descriptor keeps it
// readable, and a crash can't leave a compressed copy behind. CreateTemp uses
// mode 0600, so it is private while it has a name.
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
	// Sent exactly as given: they can be part of what the URL's signature covers.
	// Without any, gzip-encoded text lets a browser show the archive as plain text.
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
			// A signed upload URL is a bearer credential, and url.Error includes it. Return
			// only the transport cause, so it never reaches the logs.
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

// validateTarget wants PUT or POST and an https URL with a host (http too with
// allowInsecure). Internal addresses are refused at connect time by
// SafeClient's dialer, which also covers DNS rebinding.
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

// SafeClient is the client for peer-supplied upload URLs. It follows no
// redirects (a signed URL could redirect to an internal host) and checks every
// resolved IP at connect time against DNS rebinding. allowInsecure drops the IP
// check; trustedHost ("host:port") is exempt from it, so a Station on a LAN
// address works.
func SafeClient(allowInsecure bool, trustedHost string) *http.Client {
	noRedirect := func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	}
	if allowInsecure {
		return &http.Client{CheckRedirect: noRedirect}
	}
	return &http.Client{
		CheckRedirect: noRedirect,
		Transport:     &http.Transport{DialContext: netguard.DialContext(trustedHost)},
	}
}

// HostPort returns u's "host:port" with the default port filled in, the form
// SafeClient's trustedHost takes.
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
