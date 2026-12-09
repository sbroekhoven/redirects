package redirects

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

func newTestServer(t *testing.T) *httptest.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("/relative", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/final", http.StatusFound)
	})
	mux.HandleFunc("/moved", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/see-other", http.StatusMovedPermanently)
	})
	mux.HandleFunc("/see-other", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/final", http.StatusSeeOther)
	})
	mux.HandleFunc("/temporary", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/permanent", http.StatusTemporaryRedirect)
	})
	mux.HandleFunc("/permanent", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/final", http.StatusPermanentRedirect)
	})
	mux.HandleFunc("/loop", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/loop", http.StatusFound)
	})
	mux.HandleFunc("/no-location", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusFound)
	})
	mux.HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	})
	mux.HandleFunc("/final", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("ok"))
	})
	s := httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s
}

func TestGet(t *testing.T) {
	s := newTestServer(t)

	tests := []struct {
		name      string
		path      string
		wantCodes []int
	}{
		{"relative location", "/relative", []int{302, 200}},
		{"301 and 303", "/moved", []int{301, 303, 200}},
		{"307 and 308", "/temporary", []int{307, 308, 200}},
		{"https in query string", "/final?next=https://example.com", []int{200}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := Get(s.URL + tt.path)
			if d.Error {
				t.Fatalf("unexpected error: %s", d.ErrorMessage)
			}
			if len(d.Redirects) != len(tt.wantCodes) {
				t.Fatalf("got %d hops, want %d", len(d.Redirects), len(tt.wantCodes))
			}
			for i, hop := range d.Redirects {
				if hop.Number != i {
					t.Errorf("hop %d has number %d", i, hop.Number)
				}
				if hop.StatusCode != tt.wantCodes[i] {
					t.Errorf("hop %d has status %d, want %d", i, hop.StatusCode, tt.wantCodes[i])
				}
				if hop.TLSVersion != "N/A" {
					t.Errorf("hop %d has TLS version %q, want N/A", i, hop.TLSVersion)
				}
			}
			if !strings.HasPrefix(d.Final().URL, s.URL+"/final") {
				t.Errorf("final URL is %s", d.Final().URL)
			}
			if len(d.Warnings) != 0 {
				t.Errorf("unexpected warnings: %v", d.Warnings)
			}
		})
	}
}

func TestGetErrors(t *testing.T) {
	s := newTestServer(t)

	tests := []struct {
		name    string
		url     string
		wantErr string
	}{
		{"empty URL", "", "empty URL"},
		{"only spaces", "   ", "empty URL"},
		{"ftp scheme", "ftp://example.com/file", "unsupported scheme"},
		{"javascript scheme", "javascript://alert(1)", "unsupported scheme"},
		{"no host", "http://", "no host"},
		{"redirect loop", s.URL + "/loop", "stopped after 20 redirects"},
		{"missing location", s.URL + "/no-location", "Location header"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := Get(tt.url)
			if !d.Error || !strings.Contains(d.ErrorMessage, tt.wantErr) {
				t.Errorf("got error %v %q, want %q", d.Error, d.ErrorMessage, tt.wantErr)
			}
		})
	}
}

func TestMaxRedirects(t *testing.T) {
	s := newTestServer(t)
	d := GetWithOptions(s.URL+"/loop", Options{MaxRedirects: 3})
	if !d.Error || d.ErrorMessage != "stopped after 3 redirects" || len(d.Redirects) != 3 {
		t.Errorf("got %d hops, error %q", len(d.Redirects), d.ErrorMessage)
	}
}

func TestAddsScheme(t *testing.T) {
	s := newTestServer(t)
	host := strings.TrimPrefix(s.URL, "http://")

	for _, in := range []string{host + "/relative", "  " + host + "/final?next=https://x  "} {
		d := Get(in)
		if d.Error {
			t.Fatalf("%q: unexpected error: %s", in, d.ErrorMessage)
		}
		if len(d.Warnings) != 1 || !strings.Contains(d.Warnings[0], "assumed http://") {
			t.Errorf("%q: warnings are %v", in, d.Warnings)
		}
		if d.URL != strings.TrimSpace(in) {
			t.Errorf("%q: URL is %q", in, d.URL)
		}
	}
}

func TestInsecureDowngrade(t *testing.T) {
	plain := newTestServer(t)
	secure := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL+"/final", http.StatusFound)
	}))
	t.Cleanup(secure.Close)

	// Use the test server's certificate for the shared client
	orig := defaultClient
	defaultClient = secure.Client()
	defaultClient.CheckRedirect = orig.CheckRedirect
	t.Cleanup(func() { defaultClient = orig })

	// Upper case scheme on purpose: the check must not depend on case
	d := Get(strings.Replace(secure.URL, "https://", "HTTPS://", 1))
	if d.Error {
		t.Fatalf("unexpected error: %s", d.ErrorMessage)
	}
	if len(d.Redirects) != 2 {
		t.Fatalf("got %d hops, want 2", len(d.Redirects))
	}
	if first := d.Redirects[0]; first.InsecureDowngrade || !strings.HasPrefix(first.TLSVersion, "TLS") {
		t.Errorf("first hop: downgrade %v, TLS %q", first.InsecureDowngrade, first.TLSVersion)
	}
	if second := d.Redirects[1]; !second.InsecureDowngrade || second.TLSVersion != "N/A" {
		t.Errorf("second hop: downgrade %v, TLS %q", second.InsecureDowngrade, second.TLSVersion)
	}
}

func TestContextCancel(t *testing.T) {
	s := newTestServer(t)

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	d := GetWithContext(ctx, s.URL+"/slow", Options{})
	if !d.Error {
		t.Fatal("expected an error")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("took %s, context was not respected", elapsed)
	}

	d = GetWithOptions(s.URL+"/slow", Options{Timeout: 100 * time.Millisecond})
	if !d.Error || !strings.Contains(d.ErrorMessage, "deadline") {
		t.Errorf("per hop timeout: got %v %q", d.Error, d.ErrorMessage)
	}
}

func TestBlockPrivateIPs(t *testing.T) {
	s := newTestServer(t)
	u, _ := url.Parse(s.URL)
	port, _ := strconv.Atoi(u.Port())

	// Allow the test server's port, so the address check is what blocks it
	d := GetWithOptions(s.URL+"/final", Options{BlockPrivateIPs: true, AllowedPorts: []int{port}})
	if !d.Error || !strings.Contains(d.ErrorMessage, "not a public address") {
		t.Errorf("got error %v %q, want blocked", d.Error, d.ErrorMessage)
	}

	blocked := []string{
		"127.0.0.1:80", "10.0.0.1:80", "192.168.1.1:443", "169.254.169.254:80",
		"100.64.0.1:80", "0.1.2.3:80", "192.0.0.8:80", "198.18.0.1:80", "240.0.0.1:80",
		"[::1]:80", "[fd00::1]:80", "[::ffff:127.0.0.1]:80", "[64:ff9b::a00:1]:80",
		"[2002:a00:1::1]:80", "[2001:0:4136:e378::1]:80",
	}
	for _, addr := range blocked {
		if blockPrivateIPs("tcp", addr, nil) == nil {
			t.Errorf("%s was not blocked", addr)
		}
	}
	for _, addr := range []string{"1.1.1.1:443", "[2606:4700:4700::1111]:443"} {
		if err := blockPrivateIPs("tcp", addr, nil); err != nil {
			t.Errorf("%s was blocked: %v", addr, err)
		}
	}
}

func TestAllowedPorts(t *testing.T) {
	for _, tt := range []struct {
		url     string
		allowed []int
		ok      bool
	}{
		{"http://example.com/", []int{80, 443}, true},
		{"https://example.com/", []int{80, 443}, true},
		{"http://example.com:22/", []int{80, 443}, false},
		{"https://example.com:8443/", []int{80, 443, 8443}, true},
	} {
		u, _ := url.Parse(tt.url)
		if err := checkAllowedPort(u, tt.allowed); (err == nil) != tt.ok {
			t.Errorf("%s: got %v, want ok=%v", tt.url, err, tt.ok)
		}
	}

	// A redirect to a port that isn't allowed is stopped as well
	d := GetWithOptions("http://example.com:22/", Options{BlockPrivateIPs: true})
	if !d.Error || !strings.Contains(d.ErrorMessage, "port 22 is not allowed") {
		t.Errorf("got %v %q", d.Error, d.ErrorMessage)
	}
}
