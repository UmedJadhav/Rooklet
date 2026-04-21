package command

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// api exposes the same bounded API as the console. Credentials stay in the
// environment, never flags or a persisted CLI config. Redirects are forbidden.
func api(args []string, out, stderr io.Writer) int {
	if len(args) < 2 || len(args) > 3 {
		fmt.Fprintln(stderr, "rooklet api METHOD /v1/path [body-file|-]; ROOKLET_URL, ROOKLET_TOKEN, ROOKLET_TENANT, ROOKLET_PROJECT, ROOKLET_CA, ROOKLET_KEY")
		return 2
	}
	base, e := url.Parse(os.Getenv("ROOKLET_URL"))
	if e != nil || base.Scheme != "https" || base.Host == "" || base.User != nil || !strings.HasPrefix(args[1], "/v1/") || strings.Contains(args[1], "://") {
		fmt.Fprintln(stderr, "HTTPS ROOKLET_URL and /v1/ path required")
		return 2
	}
	var body io.Reader
	var f *os.File
	if len(args) == 3 {
		if args[2] == "-" {
			body = os.Stdin
		} else {
			f, e = os.Open(args[2])
			if e != nil {
				fmt.Fprintln(stderr, "cannot open request file")
				return 1
			}
			defer f.Close()
			body = f
		}
	}
	target := strings.TrimRight(base.String(), "/") + args[1]
	req, e := http.NewRequest(args[0], target, body)
	if e != nil {
		fmt.Fprintln(stderr, "invalid request")
		return 2
	}
	if f != nil {
		info, e := f.Stat()
		if e != nil || info.Size() > 10<<20 {
			fmt.Fprintln(stderr, "request exceeds 10 MiB")
			return 2
		}
		req.ContentLength = info.Size()
	}
	req.Header.Set("Authorization", "Bearer "+os.Getenv("ROOKLET_TOKEN"))
	req.Header.Set("X-Tenant-ID", os.Getenv("ROOKLET_TENANT"))
	req.Header.Set("X-Project-ID", os.Getenv("ROOKLET_PROJECT"))
	req.Header.Set("Idempotency-Key", os.Getenv("ROOKLET_KEY"))
	req.Header.Set("Content-Type", "application/json")
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if path := os.Getenv("ROOKLET_CA"); path != "" {
		pem, e := os.ReadFile(path)
		pool := x509.NewCertPool()
		if e != nil || !pool.AppendCertsFromPEM(pem) {
			fmt.Fprintln(stderr, "invalid CA file")
			return 2
		}
		transport.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	}
	client := http.Client{Transport: transport, Timeout: 35 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, e := client.Do(req)
	if e != nil {
		fmt.Fprintln(stderr, "request failed; check server and CA")
		return 1
	}
	defer res.Body.Close()
	defer transport.CloseIdleConnections()
	if _, e = io.Copy(out, io.LimitReader(res.Body, 12<<20)); e != nil {
		return 1
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		fmt.Fprintln(stderr, "HTTP", res.StatusCode)
		return 1
	}
	return 0
}
