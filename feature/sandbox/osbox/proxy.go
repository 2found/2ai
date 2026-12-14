package osbox

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"
)

// DeniedCode is the code a refused destination carries, in the proxy's 403
// body and in the note the sandbox appends to the command's stderr.
const DeniedCode = "egress_denied"

// proxy is the host-side HTTP and CONNECT forward proxy one sandboxed call
// reaches the network through. It lives as long as the call: its allowlist
// is the call's, and the hosts it refused are the call's to report.
type proxy struct {
	allow    Allowlist
	ln       net.Listener
	srv      *http.Server
	dialer   *net.Dialer
	onDenied func(host string)
	hint     string // Options.AllowHint

	mu     sync.Mutex
	denied []string // host[:port], first refusal order
	conns  sync.WaitGroup
	closed chan struct{}
}

// startProxy serves allow on ln until stop; hint follows every refusal.
func startProxy(ln net.Listener, allow Allowlist, onDenied func(string), hint string) *proxy {
	p := &proxy{allow: allow, ln: ln, dialer: &net.Dialer{Timeout: 10 * time.Second}, onDenied: onDenied, hint: hint, closed: make(chan struct{})}
	p.srv = &http.Server{Handler: http.HandlerFunc(p.handle), ReadHeaderTimeout: 30 * time.Second}
	go func() { _ = p.srv.Serve(ln) }()
	return p
}

// stop closes the listener and every open tunnel.
func (p *proxy) stop() {
	if p == nil {
		return
	}
	select {
	case <-p.closed:
		return
	default:
		close(p.closed)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = p.srv.Shutdown(ctx)
	_ = p.srv.Close()
}

// deniedHosts is every destination refused so far, in order.
func (p *proxy) deniedHosts() []string {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.denied)
}

// note is what the model reads after a call whose requests were refused: the
// clients print only "403" or "tunnel failed", so the sandbox says why.
func (p *proxy) note() string {
	hosts := p.deniedHosts()
	if len(hosts) == 0 {
		return ""
	}
	var b strings.Builder
	for _, h := range hosts {
		fmt.Fprintf(&b, "\n%s: %s is not in this sandbox's network allowlist; the request was refused.%s", DeniedCode, h, p.hintText())
	}
	return b.String() + "\n"
}

func (p *proxy) refuse(w http.ResponseWriter, host, port, why string) {
	name := host
	if port != "80" && port != "443" {
		name = net.JoinHostPort(host, port)
	}
	p.mu.Lock()
	first := !slices.Contains(p.denied, name)
	if first {
		p.denied = append(p.denied, name)
	}
	p.mu.Unlock()
	if first && p.onDenied != nil && askable(host, why) {
		p.onDenied(strings.ToLower(name))
	}
	http.Error(w, fmt.Sprintf("%s: %s %s.%s", DeniedCode, name, why, p.hintText()), http.StatusForbidden)
}

// hintText is the host's AllowHint after a space, or nothing.
func (p *proxy) hintText() string {
	if h := strings.TrimSpace(p.hint); h != "" {
		return " " + h
	}
	return ""
}

// askable reports a refusal a person may be asked to lift: a public name
// that is simply not listed. Loopback, private and link-local destinations
// (the runtime's own API among them) are never offered: allowing one needs a
// deliberate exact entry in the allowlist.
func askable(host, why string) bool {
	if why != "is not allowed" {
		return false
	}
	h := strings.ToLower(strings.Trim(host, "[]"))
	if h == "localhost" || strings.HasSuffix(h, ".localhost") || strings.HasSuffix(h, ".local") || strings.HasSuffix(h, ".internal") {
		return false
	}
	if a, err := netip.ParseAddr(h); err == nil && blockedAddr(a) {
		return false
	}
	return true
}

func (p *proxy) handle(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		p.connect(w, r)
		return
	}
	p.forward(w, r)
}

// dial resolves host once, refuses an address an exact entry does not name
// when it is not public, and connects to the address it checked (no second
// lookup a rebinding name could answer differently).
func (p *proxy) dial(ctx context.Context, host, port string, exact bool) (net.Conn, string, error) {
	var addrs []netip.Addr
	if a, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
		addrs = []netip.Addr{a}
	} else {
		ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if err != nil || len(ips) == 0 {
			return nil, "", fmt.Errorf("cannot resolve %s", host)
		}
		addrs = ips
	}
	for _, a := range addrs {
		if blockedAddr(a) && !exact {
			return nil, "resolves to a private or loopback address and is not listed exactly", nil
		}
	}
	conn, err := p.dialer.DialContext(ctx, "tcp", net.JoinHostPort(addrs[0].Unmap().String(), port))
	return conn, "", err
}

func (p *proxy) connect(w http.ResponseWriter, r *http.Request) {
	host, port, err := net.SplitHostPort(r.Host)
	if err != nil {
		http.Error(w, "CONNECT target must be host:port", http.StatusBadRequest)
		return
	}
	ok, exact := p.allow.Permits(host, port)
	if !ok {
		p.refuse(w, host, port, "is not allowed")
		return
	}
	dst, why, err := p.dial(r.Context(), host, port, exact)
	if why != "" {
		p.refuse(w, host, port, why)
		return
	}
	if err != nil {
		http.Error(w, "upstream dial failed: "+err.Error(), http.StatusBadGateway)
		return
	}
	hj, okHJ := w.(http.Hijacker)
	if !okHJ {
		_ = dst.Close()
		http.Error(w, "hijack unsupported", http.StatusInternalServerError)
		return
	}
	client, buf, err := hj.Hijack()
	if err != nil {
		_ = dst.Close()
		return
	}
	_, _ = client.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
	if n := buf.Reader.Buffered(); n > 0 {
		pending, _ := buf.Reader.Peek(n)
		_, _ = dst.Write(pending)
	}
	p.pipe(client, dst)
}

// pipe copies both ways until either side closes or the proxy stops.
func (p *proxy) pipe(a, b net.Conn) {
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(a, b); done <- struct{}{} }()
	go func() { _, _ = io.Copy(b, a); done <- struct{}{} }()
	select {
	case <-done:
	case <-p.closed:
	}
	_ = a.Close()
	_ = b.Close()
}

var hopHeaders = []string{"Connection", "Keep-Alive", "Proxy-Authorization", "Proxy-Connection", "Te", "Trailer", "Transfer-Encoding", "Upgrade"}

func (p *proxy) forward(w http.ResponseWriter, r *http.Request) {
	if !r.URL.IsAbs() || r.URL.Scheme != "http" || r.URL.Hostname() == "" {
		http.Error(w, "only absolute http:// URLs are proxied; https goes through CONNECT", http.StatusBadRequest)
		return
	}
	host, port := r.URL.Hostname(), r.URL.Port()
	if port == "" {
		port = "80"
	}
	ok, exact := p.allow.Permits(host, port)
	if !ok {
		p.refuse(w, host, port, "is not allowed")
		return
	}
	var why string
	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			conn, reason, err := p.dial(ctx, host, port, exact)
			if reason != "" {
				why = reason
				return nil, fmt.Errorf("%s", reason)
			}
			return conn, err
		},
	}
	defer transport.CloseIdleConnections()
	out, err := http.NewRequestWithContext(r.Context(), r.Method, r.URL.String(), r.Body)
	if err != nil {
		http.Error(w, "bad proxied request", http.StatusBadRequest)
		return
	}
	out.Header = r.Header.Clone()
	for _, h := range hopHeaders {
		out.Header.Del(h)
	}
	out.ContentLength = r.ContentLength
	client := &http.Client{Transport: transport, Timeout: 5 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(out)
	if why != "" {
		p.refuse(w, host, port, why)
		return
	}
	if err != nil {
		http.Error(w, "upstream request failed", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	for k, vs := range resp.Header {
		if slices.Contains(hopHeaders, http.CanonicalHeaderKey(k)) {
			continue
		}
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}
