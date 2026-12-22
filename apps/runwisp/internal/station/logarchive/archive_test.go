// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package logarchive

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeLog(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "test.log")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write log: %v", err)
	}
	return path
}

func TestArchiveSuccess(t *testing.T) {
	logPath := writeLog(t, "hello world\nline two\n")

	var receivedBody bytes.Buffer
	var gotEncoding, gotType string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			t.Errorf("got method=%q want PUT", r.Method)
		}
		gotEncoding = r.Header.Get("Content-Encoding")
		gotType = r.Header.Get("Content-Type")
		if _, err := io.Copy(&receivedBody, r.Body); err != nil {
			t.Fatalf("copy body: %v", err)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	size, err := archive(context.Background(), srv.Client(), put(srv.URL), []string{logPath}, noDelays)
	if err != nil {
		t.Fatalf("archive: %v", err)
	}
	if size <= 0 {
		t.Errorf("size=%d want >0", size)
	}

	// The body is gzip-compressed but advertised as gzip-encoded text so a
	// browser fetching the signed GET URL auto-decompresses it to plain text.
	if gotEncoding != "gzip" {
		t.Errorf("Content-Encoding=%q want gzip", gotEncoding)
	}
	if gotType != "text/plain; charset=utf-8" {
		t.Errorf("Content-Type=%q want text/plain; charset=utf-8", gotType)
	}

	gz, err := gzip.NewReader(&receivedBody)
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	defer gz.Close()
	got, err := io.ReadAll(gz)
	if err != nil {
		t.Fatalf("read gunzipped: %v", err)
	}
	if string(got) != "hello world\nline two\n" {
		t.Errorf("got %q", string(got))
	}
}

func TestGzipFileKeepsSpoolUnlinkedAndReadable(t *testing.T) {
	logPath := writeLog(t, "private output\n")
	compressed, size, err := gzipFile(logPath)
	require.NoError(t, err)
	defer compressed.Close()

	_, err = os.Stat(compressed.Name())
	assert.ErrorIs(t, err, os.ErrNotExist, "compressed spool must not leave a directory entry")
	info, err := compressed.Stat()
	require.NoError(t, err)
	assert.Equal(t, info.Size(), size)

	gz, err := gzip.NewReader(io.NewSectionReader(compressed, 0, size))
	require.NoError(t, err)
	defer gz.Close()
	got, err := io.ReadAll(gz)
	require.NoError(t, err)
	assert.Equal(t, "private output\n", string(got))
}

func TestArchiveRetriesOn5xx(t *testing.T) {
	logPath := writeLog(t, "data")
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		if n < 2 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	if _, err := archive(context.Background(), srv.Client(), put(srv.URL), []string{logPath}, noDelays); err != nil {
		t.Fatalf("archive: %v", err)
	}
	if got := attempts.Load(); got != 2 {
		t.Errorf("attempts=%d want 2", got)
	}
}

func TestArchiveGivesUpAfterMaxAttempts(t *testing.T) {
	logPath := writeLog(t, "data")
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()

	_, err := archive(context.Background(), srv.Client(), put(srv.URL), []string{logPath}, noDelays)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "upload failed after 3 attempts")
	assert.Equal(t, int32(MaxAttempts), attempts.Load())
}

func TestArchivePermanentError(t *testing.T) {
	logPath := writeLog(t, "data")
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()

	_, err := archive(context.Background(), srv.Client(), put(srv.URL), []string{logPath}, noDelays)
	if err == nil {
		t.Fatal("expected error")
	}
	var perm *PermanentError
	if !errors.As(err, &perm) {
		t.Errorf("expected PermanentError, got %v", err)
	}
	if got := attempts.Load(); got != 1 {
		t.Errorf("attempts=%d want 1 (no retry on 4xx)", got)
	}
}

func TestArchiveEmptyURL(t *testing.T) {
	logPath := writeLog(t, "x")
	if _, err := Archive(context.Background(), nil, put(""), []string{logPath}, false); err == nil {
		t.Fatal("expected error")
	}
}

func TestValidateTarget(t *testing.T) {
	cases := []struct {
		name    string
		url     string
		wantErr bool
	}{
		{"https public host", "https://uploads.example.com/key?sig=abc", false},
		{"https public host with port", "https://uploads.example.com:443/key", false},
		{"http rejected", "http://uploads.example.com/key", true},
		{"empty scheme rejected", "uploads.example.com/key", true},
		{"no host rejected", "https:///key", true},
		{"empty rejected", "", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := validateTarget(put(c.url), false)
			if c.wantErr && err == nil {
				t.Fatalf("validateTarget(%q) = nil, want error", c.url)
			}
			if !c.wantErr && err != nil {
				t.Fatalf("validateTarget(%q) = %v, want nil", c.url, err)
			}
		})
	}
}

func TestArchiveRejectsNonHTTPSURL(t *testing.T) {
	logPath := writeLog(t, "secret log data")
	// A non-https URL is rejected as a permanent failure before any network
	// call, so the daemon can't be used as a plaintext SSRF egress.
	_, err := Archive(context.Background(), nil, put("http://169.254.169.254/steal"), []string{logPath}, false)
	if err == nil {
		t.Fatal("expected error for non-https URL")
	}
	var perm *PermanentError
	if !errors.As(err, &perm) {
		t.Fatalf("expected PermanentError, got %v", err)
	}
}

func TestArchiveAllowInsecureReachesLoopbackHTTP(t *testing.T) {
	logPath := writeLog(t, "dev stack log")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	// A local dev stack's object storage is plain http on a private address:
	// hardened by default, reachable only with the insecure opt-in.
	_, err := Archive(context.Background(), nil, put(srv.URL+"/key"), []string{logPath}, false)
	require.Error(t, err)
	_, err = Archive(context.Background(), nil, put(srv.URL+"/key"), []string{logPath}, true)
	require.NoError(t, err)
}

func TestArchiveInvalidSignedURLDoesNotEchoCredentials(t *testing.T) {
	_, err := Archive(context.Background(), nil, put("https://upload.example/%zz?token=secret"), []string{"/does/not/exist"}, false)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "token")
	assert.NotContains(t, err.Error(), "secret")
}

func TestPutOnceDoesNotEchoSignedURLOnTransportError(t *testing.T) {
	compressed, err := os.CreateTemp(t.TempDir(), "archive-*.gz")
	require.NoError(t, err)
	defer compressed.Close()
	defer os.Remove(compressed.Name())
	_, err = compressed.Write([]byte("body"))
	require.NoError(t, err)

	client := &http.Client{Transport: errorRoundTripper{err: errors.New("dial failed")}}
	err = putOnce(context.Background(), client, put("https://upload.example/put?X-Amz-Signature=secret"), compressed, 4)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "dial failed")
	assert.NotContains(t, err.Error(), "X-Amz-Signature")
	assert.NotContains(t, err.Error(), "secret")
}

type errorRoundTripper struct {
	err error
}

func (rt errorRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, rt.err
}

func TestSafeClientRejectsInternalAddress(t *testing.T) {
	// The hardened client's dialer must refuse to connect to internal
	// addresses even when the URL passed scheme/host validation — this is the
	// guard for IP-literal and DNS-rebind SSRF targets.
	client := SafeClient(false, "")
	for _, target := range []string{
		"https://127.0.0.1:9/key",
		"https://169.254.169.254/latest/meta-data",
		"https://10.0.0.1/key",
	} {
		req, err := http.NewRequest(http.MethodPut, target, nil)
		if err != nil {
			t.Fatalf("new request: %v", err)
		}
		if _, err := client.Do(req); err == nil {
			t.Fatalf("expected dial rejection for %q", target)
		}
	}
}

func TestSafeClientTrustedHostBypassesIPGuard(t *testing.T) {
	// A TLS server on loopback (a private address): the dial guard refuses it
	// by default, but lets the configured Station host through. The test
	// server's cert is untrusted, so a trusted dial fails at the TLS
	// handshake, never at the address check.
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	defer srv.Close()
	u, err := url.Parse(srv.URL)
	require.NoError(t, err)

	put := func(client *http.Client, target string) error {
		req, err := http.NewRequest(http.MethodPut, target, nil)
		require.NoError(t, err)
		_, err = client.Do(req)
		return err
	}

	err = put(SafeClient(false, HostPort(u)), srv.URL)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "non-public")

	// Same private IP, but not the trusted host: still rejected.
	err = put(SafeClient(false, "station.example:443"), srv.URL)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "non-public")

	// Same host, different port: not trusted.
	other := *u
	other.Host = u.Hostname() + ":1"
	err = put(SafeClient(false, HostPort(&other)), srv.URL)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "non-public")
}

func TestDialAddressesFallsBackToNextAddress(t *testing.T) {
	var attempts []string
	dial := func(_ context.Context, _, addr string) (net.Conn, error) {
		attempts = append(attempts, addr)
		if len(attempts) == 1 {
			return nil, errors.New("unreachable")
		}
		server, client := net.Pipe()
		go func() { _ = server.Close() }()
		return client, nil
	}

	conn, err := dialAddresses(context.Background(), dial, "tcp", []string{"2001:db8::1", "93.184.216.34"}, "443")
	require.NoError(t, err)
	_ = conn.Close()
	assert.Equal(t, []string{"[2001:db8::1]:443", "93.184.216.34:443"}, attempts)
}

func TestHostPortFillsDefaultPort(t *testing.T) {
	for in, want := range map[string]string{
		"https://s.example":      "s.example:443",
		"http://s.example":       "s.example:80",
		"https://10.0.0.5:8443":  "10.0.0.5:8443",
		"https://[fd00::1]/path": "[fd00::1]:443",
	} {
		u, err := url.Parse(in)
		require.NoError(t, err)
		assert.Equal(t, want, HostPort(u), in)
	}
}

func TestPermanentError_Error(t *testing.T) {
	e := &PermanentError{StatusCode: 403, Status: "403 Forbidden"}
	msg := e.Error()
	if msg == "" {
		t.Fatal("expected non-empty error message")
	}
	if msg != "logarchive: permanent failure: 403 Forbidden" {
		t.Fatalf("unexpected error message: %q", msg)
	}
}

// noDelays retries immediately so tests don't wait out the real 2s/4s delays.
var noDelays [MaxAttempts - 1]time.Duration

func put(url string) Target { return Target{URL: url, Method: http.MethodPut} }

func TestArchiveSendsTargetMethodAndHeadersExactly(t *testing.T) {
	var gotMethod, gotEncoding, gotType, gotCustom string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotEncoding = r.Header.Get("Content-Encoding")
		gotType = r.Header.Get("Content-Type")
		gotCustom = r.Header.Get("X-Upload-Token")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	target := Target{URL: srv.URL, Method: "post", Headers: map[string]string{"X-Upload-Token": "abc", "Content-Type": "application/gzip"}}
	_, err := archive(context.Background(), srv.Client(), target, []string{writeLog(t, "line\n")}, noDelays)
	require.NoError(t, err)
	assert.Equal(t, http.MethodPost, gotMethod)
	assert.Equal(t, "abc", gotCustom)
	assert.Equal(t, "application/gzip", gotType)
	assert.Empty(t, gotEncoding, "a target with headers gets exactly those headers")
}

func TestValidateTargetRejectsOtherMethods(t *testing.T) {
	err := validateTarget(Target{URL: "https://uploads.example.com/key", Method: "DELETE"}, false)
	require.Error(t, err)
}
