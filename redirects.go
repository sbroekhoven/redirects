package redirects

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Data holds the result of following the redirects of a URL.
type Data struct {
	URL          string       `json:"url,omitempty"`
	Redirects    []*Redirects `json:"redirects,omitempty"`
	Warnings     []string     `json:"warnings,omitempty"`
	Error        bool         `json:"error,omitempty"`
	ErrorMessage string       `json:"errormessage,omitempty"`
}

// Redirects holds a single hop in the redirect chain.
type Redirects struct {
	Number            int    `json:"number"`
	StatusCode        int    `json:"statuscode,omitempty"`
	URL               string `json:"url,omitempty"`
	Protocol          string `json:"protocol,omitempty"`
	TLSVersion        string `json:"tlsversion,omitempty"` // "N/A" when the hop did not use TLS
	InsecureDowngrade bool   `json:"insecure_downgrade,omitempty"`
}

// Final returns the last hop, or nil when there are no hops.
func (d *Data) Final() *Redirects {
	if d == nil || len(d.Redirects) == 0 {
		return nil
	}
	return d.Redirects[len(d.Redirects)-1]
}

const (
	defaultMaxRedirects = 20
	defaultTimeout      = 30 * time.Second
	userAgent           = "Mozilla/5.0 (https://github.com/sbroekhoven/redirects)"
)

// Options changes how GetWithOptions follows redirects. The zero value gives
// the default behaviour.
type Options struct {
	// BlockPrivateIPs refuses to connect to loopback, private, link-local and
	// other non-public addresses. Use this when the URL comes from untrusted
	// users, for example in a web service.
	BlockPrivateIPs bool

	// AllowedPorts limits which ports may be requested when BlockPrivateIPs
	// is set. Defaults to 80 and 443. It is ignored without BlockPrivateIPs.
	AllowedPorts []int

	// MaxRedirects is the most hops that are followed. Defaults to 20.
	MaxRedirects int

	// Timeout is the time limit for each hop. Defaults to 30 seconds. Use
	// GetWithContext to limit the time of the whole lookup.
	Timeout time.Duration
}

// The transports are shared between calls, so connections are reused and
// idle connections don't pile up in long-running programs
var (
	defaultClient = newClient(false)
	blockedClient = newClient(true)
)

// Get follows the redirects of a URL and returns every hop.
func Get(redirecturl string) *Data {
	return GetWithContext(context.Background(), redirecturl, Options{})
}

// GetWithOptions follows the redirects of a URL and returns every hop.
func GetWithOptions(redirecturl string, opts Options) *Data {
	return GetWithContext(context.Background(), redirecturl, opts)
}

// GetWithContext follows the redirects of a URL and returns every hop. It
// stops when ctx is cancelled.
func GetWithContext(ctx context.Context, redirecturl string, opts Options) *Data {
	r := new(Data)
	redirecturl = strings.TrimSpace(redirecturl)
	r.URL = redirecturl

	fail := func(msg string) *Data {
		r.Error = true
		r.ErrorMessage = msg
		return r
	}

	redirecturl, warning, err := normalizeURL(redirecturl)
	if err != nil {
		return fail(err.Error())
	}
	if warning != "" {
		r.Warnings = append(r.Warnings, warning)
	}

	maxRedirects := opts.MaxRedirects
	if maxRedirects <= 0 {
		maxRedirects = defaultMaxRedirects
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	client := defaultClient
	allowedPorts := []int{80, 443}
	if opts.BlockPrivateIPs {
		client = blockedClient
		if len(opts.AllowedPorts) > 0 {
			allowedPorts = opts.AllowedPorts
		}
	}

	previousScheme := ""

	for i := range maxRedirects {
		hop, location, err := doHop(ctx, client, redirecturl, timeout, opts.BlockPrivateIPs, allowedPorts)
		if err != nil {
			return fail(err.Error())
		}
		hop.Number = i

		// Flag if a previous https hop redirected down to http
		scheme := strings.ToLower(strings.SplitN(hop.URL, ":", 2)[0])
		if previousScheme == "https" && scheme == "http" {
			hop.InsecureDowngrade = true
		}
		previousScheme = scheme

		r.Redirects = append(r.Redirects, hop)

		// Any status other than a redirect is the final destination
		if location == "" {
			return r
		}
		redirecturl = location
	}

	return fail(fmt.Sprintf("stopped after %d redirects", maxRedirects))
}

// doHop requests one URL. It returns the hop and, if the response is a
// redirect, the absolute URL of the next hop.
func doHop(ctx context.Context, client *http.Client, rawURL string, timeout time.Duration, checkPort bool, allowedPorts []int) (*Redirects, string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, "", err
	}
	if s := req.URL.Scheme; s != "http" && s != "https" {
		return nil, "", fmt.Errorf("unsupported scheme %q", s)
	}
	if checkPort {
		if err := checkAllowedPort(req.URL, allowedPorts); err != nil {
			return nil, "", err
		}
	}
	req.Header.Set("User-Agent", userAgent)

	resp, err := client.Do(req)
	if err != nil {
		return nil, "", err
	}
	// Only the headers are needed. Read a little of the body so the
	// connection can be reused, then close it.
	io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	resp.Body.Close()

	hop := &Redirects{
		StatusCode: resp.StatusCode,
		URL:        resp.Request.URL.String(),
		Protocol:   resp.Proto,
		TLSVersion: "N/A",
	}
	if resp.TLS != nil {
		hop.TLSVersion = tls.VersionName(resp.TLS.Version)
	}

	if !isRedirect(resp.StatusCode) {
		return hop, "", nil
	}

	// Resolve the Location header against the current URL, so relative
	// redirects like "/path" work too
	location, err := resp.Location()
	if err != nil {
		return nil, "", errors.New("invalid or missing Location header: " + err.Error())
	}
	return hop, location.String(), nil
}

func isRedirect(statusCode int) bool {
	switch statusCode {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	}
	return false
}

// normalizeURL checks the URL the user gave, and adds http:// when the
// scheme is missing.
func normalizeURL(raw string) (normalized, warning string, err error) {
	if raw == "" {
		return "", "", errors.New("empty URL")
	}
	// Only count "://" as a scheme separator when it comes before any path,
	// query or fragment, so "example.com/?next=https://x" still gets one
	i := strings.Index(raw, "://")
	if i <= 0 || strings.ContainsAny(raw[:i], "/?#") {
		raw = "http://" + raw
		warning = "no scheme given, assumed http://"
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", "", err
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", "", fmt.Errorf("unsupported scheme %q, only http and https are allowed", u.Scheme)
	}
	if u.Hostname() == "" {
		return "", "", errors.New("URL has no host")
	}
	return u.String(), warning, nil
}

func checkAllowedPort(u *url.URL, allowed []int) error {
	port := u.Port()
	if port == "" {
		port = "80"
		if u.Scheme == "https" {
			port = "443"
		}
	}
	p, err := strconv.Atoi(port)
	if err != nil || !slices.Contains(allowed, p) {
		return fmt.Errorf("port %s is not allowed", port)
	}
	return nil
}

func newClient(blockPrivate bool) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if blockPrivate {
		// Check the address after DNS resolution, so hostnames that resolve
		// to internal addresses are blocked too
		dialer := &net.Dialer{
			Timeout:   30 * time.Second,
			KeepAlive: 30 * time.Second,
			Control:   blockPrivateIPs,
		}
		transport.DialContext = dialer.DialContext
		// A proxy would hide the real destination from the check above
		transport.Proxy = nil
	}

	return &http.Client{
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// blockedPrefixes are non-public ranges that netip's IsPrivate and
// IsGlobalUnicast don't cover
var blockedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),      // "this network"
	netip.MustParsePrefix("100.64.0.0/10"),  // carrier-grade NAT
	netip.MustParsePrefix("192.0.0.0/24"),   // IETF protocol assignments
	netip.MustParsePrefix("198.18.0.0/15"),  // benchmarking
	netip.MustParsePrefix("240.0.0.0/4"),    // reserved
	netip.MustParsePrefix("64:ff9b::/96"),   // NAT64, can reach internal IPv4
	netip.MustParsePrefix("64:ff9b:1::/48"), // local-use NAT64
	netip.MustParsePrefix("2001::/32"),      // Teredo
	netip.MustParsePrefix("2002::/16"),      // 6to4
}

func blockPrivateIPs(network, address string, _ syscall.RawConn) error {
	addrPort, err := netip.ParseAddrPort(address)
	if err != nil {
		return err
	}
	ip := addrPort.Addr().Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return fmt.Errorf("connection to %s blocked: not a public address", ip)
	}
	for _, p := range blockedPrefixes {
		if p.Contains(ip) {
			return fmt.Errorf("connection to %s blocked: not a public address", ip)
		}
	}
	return nil
}
