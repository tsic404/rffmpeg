package worker

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var errProxyTargetDenied = errors.New("target is outside the judged address set")

// judgedHTTPProxy is a job-local forward proxy for HTTP-tunneled protocols.
// FFmpeg's RTMPT implementation creates an internal HTTP context with default
// options, so a top-level max_redirects cannot constrain it. Routing that
// context through this proxy keeps every request on the judged address set:
// the proxy refuses a connection before it is attempted, including one caused
// by a redirect.
type judgedHTTPProxy struct {
	listener  net.Listener
	server    *http.Server
	transport *http.Transport
	allowed   map[netip.Addr]struct{}
	host      string

	ctx       context.Context
	cancel    context.CancelFunc
	serveDone chan struct{}

	mu      sync.Mutex
	closed  bool
	tunnels map[*proxyTunnel]struct{}
	work    sync.WaitGroup
	// attemptTarget is the judged host:port this attempt must dial. The
	// request URL keeps its host name, so TLS SNI, certificate verification
	// and HTTP Host still see the name the request used.
	attemptTarget string
	// attemptTLS marks a target whose protocol runs TLS on the tunnelled
	// connection, so a CONNECT that never completed the handshake is not a
	// connection (C-140, C-142).
	attemptTLS bool

	attemptDials       atomic.Int64
	attemptEstablished atomic.Int64
	// attemptForwarded counts request-body bytes the transport consumed, i.e.
	// media actually handed to the judged address. It survives a failed
	// attempt so the caller can tell a receiver that accepted media and then
	// failed (no second address, C-137) from one that failed before any media.
	attemptForwarded atomic.Int64

	// ledger records server-guided redirects that leave the judged set, so the
	// job's connection list carries them as blocked elements (C-130).
	ledger *pushLedger
}

type proxyTunnel struct {
	client   net.Conn
	upstream net.Conn
}

func (t *proxyTunnel) close() {
	_ = t.client.Close()
	_ = t.upstream.Close()
}

func startJudgedHTTPProxy(allowed []netip.Addr, requestHost string, ledger *pushLedger) (*judgedHTTPProxy, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	proxy := &judgedHTTPProxy{
		listener:  listener,
		allowed:   make(map[netip.Addr]struct{}, len(allowed)),
		host:      requestHost,
		ctx:       ctx,
		cancel:    cancel,
		serveDone: make(chan struct{}),
		tunnels:   make(map[*proxyTunnel]struct{}),
		ledger:    ledger,
	}
	for _, addr := range allowed {
		proxy.allowed[addr.Unmap()] = struct{}{}
	}
	proxy.transport = &http.Transport{
		Proxy:              nil,
		DialContext:        proxy.dialJudged,
		DisableCompression: true,
		ForceAttemptHTTP2:  false,
		MaxIdleConns:       4,
		IdleConnTimeout:    30 * time.Second,
	}
	proxy.server = &http.Server{
		Handler:           http.HandlerFunc(proxy.handle),
		ReadHeaderTimeout: 10 * time.Second,
		ErrorLog:          log.New(io.Discard, "", 0),
	}
	go func() {
		defer close(proxy.serveDone)
		_ = proxy.server.Serve(listener)
	}()
	return proxy, nil
}

func (p *judgedHTTPProxy) URL() string {
	return "http://" + p.listener.Addr().String()
}

// BeginAttempt starts a fresh structured dial observation for one ffmpeg
// invocation. The worker reads it after the process exits to decide whether
// the judged address was reachable at all.
func (p *judgedHTTPProxy) BeginAttempt() {
	p.attemptDials.Store(0)
	p.attemptEstablished.Store(0)
	p.attemptForwarded.Store(0)
	p.mu.Lock()
	p.attemptTarget = ""
	p.attemptTLS = false
	p.mu.Unlock()
}

// Forwarded reports how many media bytes the current attempt handed to the
// judged address, even when the attempt later failed.
func (p *judgedHTTPProxy) Forwarded() int64 {
	return p.attemptForwarded.Load()
}

// SetAttemptTarget pins this attempt's judged endpoint. The request host stays
// the name from the target, so every protocol-level name remains the request's.
func (p *judgedHTTPProxy) SetAttemptTarget(target string) {
	p.mu.Lock()
	p.attemptTarget = target
	p.mu.Unlock()
}

// SetAttemptTLS records whether this attempt's protocol runs TLS inside the
// tunnel, which makes the handshake part of the connection evidence.
func (p *judgedHTTPProxy) SetAttemptTLS(tls bool) {
	p.mu.Lock()
	p.attemptTLS = tls
	p.mu.Unlock()
}

// Observed reports the worker-owned connection evidence for the current
// attempt: whether the proxy dialed any judged upstream and whether one
// established. A dial to the receiver only proves the receiver's TCP port
// answered; the channel the protocol needs (the CONNECT tunnel, and its TLS
// handshake where the protocol has one) has to complete as well (C-140,
// C-142). It first waits for in-flight requests, so a tunnel still finishing
// cannot be mistaken for a pre-connection failure.
func (p *judgedHTTPProxy) Observed() (bool, bool) {
	p.work.Wait()
	return p.attemptDials.Load() > 0, p.attemptEstablished.Load() > 0
}

func (p *judgedHTTPProxy) Close() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		p.work.Wait()
		<-p.serveDone
		return
	}
	p.closed = true
	p.cancel()
	tunnels := make([]*proxyTunnel, 0, len(p.tunnels))
	for tunnel := range p.tunnels {
		tunnels = append(tunnels, tunnel)
	}
	p.tunnels = nil
	p.mu.Unlock()
	_ = p.server.Close()
	for _, tunnel := range tunnels {
		tunnel.close()
	}
	p.transport.CloseIdleConnections()
	p.work.Wait()
	<-p.serveDone
}

func (p *judgedHTTPProxy) handle(w http.ResponseWriter, r *http.Request) {
	if !p.beginWork() {
		http.Error(w, "proxy is closing", http.StatusServiceUnavailable)
		return
	}
	defer p.work.Done()
	if r.Method == http.MethodConnect {
		p.handleConnect(w, r)
		return
	}
	if !r.URL.IsAbs() || r.URL.Host == "" {
		http.Error(w, "proxy requires an absolute URI", http.StatusBadRequest)
		return
	}
	if strings.ToLower(r.URL.Scheme) != "http" {
		http.Error(w, "proxy supports only http requests and CONNECT", http.StatusBadRequest)
		return
	}
	target, err := p.resolveJudged(r.URL.Host)
	if err != nil {
		http.Error(w, "target outside the judged address set", http.StatusForbidden)
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	stop := context.AfterFunc(p.ctx, cancel)
	defer stop()

	requestURL := *r.URL
	// The body is buffered when it fits: a redirect answered before the media
	// was taken can then be followed with the identical payload. A body too
	// large to buffer streams through and is never replayed.
	head, replayable, err := p.readBody(r.Body)
	if err != nil {
		http.Error(w, "cannot read request body", http.StatusBadRequest)
		return
	}
	guided := false
	var response *http.Response
	// A client whose own redirect handling is off (the production ffmpeg)
	// cannot follow a server's guidance, so the proxy follows an in-set target
	// itself. Only bytes the receiver did not take (a redirect response) are
	// replayed: media the address delivered is never sent again (C-137).
	for redirects := 0; ; redirects++ {
		reader := io.Reader(bytes.NewReader(head))
		if !replayable {
			reader = io.MultiReader(bytes.NewReader(head), r.Body)
		}
		rr := &replayBody{rest: reader}
		// A plaintext HTTP session has no tunnel or handshake stage: the
		// transport connection to the judged address is the whole evidence
		// (C-142). Counting it when the request gets its connection keeps a
		// session that was established before the budget ended from being
		// reported unreachable when the response never arrives (AC-64).
		var established atomic.Bool
		trace := &httptrace.ClientTrace{
			GotConn: func(httptrace.GotConnInfo) {
				if established.CompareAndSwap(false, true) {
					p.attemptEstablished.Add(1)
				}
			},
		}
		response, err = p.doRequest(httptrace.WithClientTrace(ctx, trace), r, &requestURL, target, rr, r.ContentLength)
		if err != nil {
			if guided {
				p.ledger.recordSessionOrigin(
					pushConnectionKind{family: redirectFamily(requestURL.Scheme), purpose: "session"},
					target, true, established.Load(), pushOriginServer)
			}
			http.Error(w, "target request failed", http.StatusBadGateway)
			return
		}
		if guided {
			p.ledger.recordSessionOrigin(
				pushConnectionKind{family: redirectFamily(requestURL.Scheme), purpose: "session"},
				target, true, true, pushOriginServer)
		}
		location := response.Header.Get("Location")
		if response.StatusCode < 300 || response.StatusCode > 399 || location == "" {
			// The request was processed: the bytes written to this address are
			// the attempt's delivered media.
			p.attemptForwarded.Add(int64(len(rr.read)))
			break
		}
		guidedURL, guidedTarget, inSet := p.guidance(location)
		if !inSet {
			// Guidance outside the judged set never gets a connection; the
			// element records it as blocked so the address is judged unusable.
			p.recordGuidance(location)
			break
		}
		if redirects >= maxProxyRedirects || !replayable {
			// The guidance loops or the body is too large to replay: the
			// redirect is handed to the client and nothing is re-sent.
			break
		}
		response.Body.Close()
		requestURL = *guidedURL
		target = guidedTarget
		guided = true
	}
	defer response.Body.Close()
	for key, values := range response.Header {
		for _, value := range values {
			w.Header().Add(key, value)
		}
	}
	w.WriteHeader(response.StatusCode)
	_, _ = io.Copy(w, response.Body)
}

const (
	// maxProxyRedirects bounds the guided sessions one request may follow.
	maxProxyRedirects = 5
	// maxProxyReplay bounds the body a guided session may replay.
	maxProxyReplay = 8 << 20
)

// readBody buffers the request body for a guided replay. A body larger than
// maxProxyReplay is returned as a prefix plus the unread stream and cannot be
// replayed.
func (p *judgedHTTPProxy) readBody(body io.ReadCloser) ([]byte, bool, error) {
	if body == nil {
		return nil, true, nil
	}
	head, err := io.ReadAll(io.LimitReader(body, maxProxyReplay+1))
	if err != nil {
		return nil, false, err
	}
	if len(head) <= maxProxyReplay {
		return head, true, nil
	}
	return head, false, nil
}

// replayBody records what one request consumed so the caller can count media
// the judged address received.
type replayBody struct {
	rest io.Reader
	read []byte
}

func (b *replayBody) Read(p []byte) (int, error) {
	n, err := b.rest.Read(p)
	if n > 0 {
		b.read = append(b.read, p[:n]...)
	}
	return n, err
}

// doRequest sends one request to a judged literal. The URL host is carried as
// Host so name-based receivers and request paths see what the original request
// asked for.
func (p *judgedHTTPProxy) doRequest(ctx context.Context, r *http.Request, u *url.URL, target string, body io.Reader, length int64) (*http.Response, error) {
	out := r.Clone(ctx)
	out.RequestURI = ""
	out.URL = &url.URL{Scheme: "http", Host: target, Path: u.Path, RawPath: u.RawPath, RawQuery: u.RawQuery}
	out.Host = u.Host
	if p.host != "" {
		out.Host = p.host
	}
	if r.Body != nil {
		out.Body = io.NopCloser(body)
		out.ContentLength = length
	}
	out.GetBody = nil
	return p.transport.RoundTrip(out)
}

// guidance classifies a redirect target. It returns the parsed URL, the judged
// literal a follow-up request would dial, and whether the guidance stays inside
// the judged set. Only the judged set's own literals and the request's own host
// name map to a judged address; any other name is outside, because resolving it
// would be a fresh address decision (C-130).
func (p *judgedHTTPProxy) guidance(location string) (*url.URL, string, bool) {
	parsed, err := url.Parse(location)
	if err != nil || parsed.Host == "" {
		return nil, "", false
	}
	if strings.ToLower(parsed.Scheme) != "http" {
		return parsed, "", false
	}
	host := parsed.Hostname()
	port := parsed.Port()
	if port == "" {
		port = "80"
	}
	if addr, parseErr := netip.ParseAddr(host); parseErr == nil {
		addr = addr.Unmap()
		if _, ok := p.allowed[addr]; ok {
			return parsed, net.JoinHostPort(addr.String(), port), true
		}
		return parsed, "", false
	}
	if !strings.EqualFold(host, p.requestHostname()) {
		return parsed, "", false
	}
	target := p.attemptJudgedTarget()
	if target == "" {
		return parsed, "", false
	}
	targetHost, _, splitErr := net.SplitHostPort(target)
	if splitErr != nil {
		targetHost = target
	}
	addr, parseErr := netip.ParseAddr(targetHost)
	if parseErr != nil {
		return parsed, "", false
	}
	addr = addr.Unmap()
	if _, ok := p.allowed[addr]; !ok {
		return parsed, "", false
	}
	return parsed, net.JoinHostPort(addr.String(), port), true
}

func (p *judgedHTTPProxy) handleConnect(w http.ResponseWriter, r *http.Request) {
	target, err := p.resolveJudged(r.Host)
	if err != nil {
		http.Error(w, "target outside the judged address set", http.StatusForbidden)
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	stop := context.AfterFunc(p.ctx, cancel)
	defer stop()
	upstream, err := p.dialTarget(ctx, target)
	if err != nil {
		http.Error(w, "target connection failed", http.StatusBadGateway)
		return
	}
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		upstream.Close()
		http.Error(w, "proxy cannot tunnel", http.StatusInternalServerError)
		return
	}
	client, _, err := hijacker.Hijack()
	if err != nil {
		upstream.Close()
		return
	}
	tunnel := &proxyTunnel{client: client, upstream: upstream}
	if !p.trackTunnel(tunnel) {
		tunnel.close()
		return
	}
	defer p.untrackTunnel(tunnel)
	_, _ = client.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))

	// The 200 above is this proxy's own answer, so the channel to the receiver
	// is open; what remains unknown is whether the protocol's TLS handshake
	// completed inside it. The observer reads both directions and decides.
	observer := newEstablishedTunnelObserver(p.attemptTunnelTLS())

	var copies sync.WaitGroup
	copies.Add(2)
	go func() {
		defer copies.Done()
		_, _ = forwardObserved(upstream, client, observer.ClientBytes)
		_ = upstream.Close()
	}()
	go func() {
		defer copies.Done()
		_, _ = forwardObserved(client, upstream, observer.ServerBytes)
		_ = client.Close()
	}()
	copies.Wait()
	if observer.Established() {
		p.attemptEstablished.Add(1)
	}
}

func (p *judgedHTTPProxy) dialJudged(ctx context.Context, network, address string) (net.Conn, error) {
	target, err := p.resolveJudged(address)
	if err != nil {
		return nil, err
	}
	return p.dialTarget(ctx, target)
}

func (p *judgedHTTPProxy) dialTarget(ctx context.Context, target string) (net.Conn, error) {
	p.attemptDials.Add(1)
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	return dialer.DialContext(ctx, "tcp", target)
}

func (p *judgedHTTPProxy) attemptTunnelTLS() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.attemptTLS
}

// recordGuidance adds a blocked element when a redirect names a target outside
// the judged set. A relative Location is same-host and needs no element.
func (p *judgedHTTPProxy) recordGuidance(location string) {
	parsed, err := url.Parse(location)
	if err != nil || parsed.Host == "" {
		return
	}
	host, port, err := net.SplitHostPort(parsed.Host)
	if err != nil {
		host, port = strings.Trim(parsed.Host, "[]"), "80"
		if strings.EqualFold(parsed.Scheme, "https") {
			port = "443"
		}
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if _, ok := p.allowed[addr.Unmap()]; ok {
			return
		}
	} else {
		// After the address decision a name is not resolved again. Only the
		// request's own host maps back to this attempt's judged address; any
		// other name is outside the judged set (C-130, C-133).
		requestHost, _, splitErr := net.SplitHostPort(p.host)
		if splitErr != nil {
			requestHost = strings.Trim(p.host, "[]")
		}
		if strings.EqualFold(host, requestHost) {
			return
		}
	}
	if p.ledger == nil {
		return
	}
	p.ledger.recordBlocked(
		pushConnectionKind{family: redirectFamily(parsed.Scheme), purpose: "session"},
		net.JoinHostPort(host, port), pushOriginServer)
}

// redirectFamily is the C-141 session family a redirect target's scheme names.
// The list has no family for an unknown scheme, so only the schemes the table
// lists keep their own name and everything else falls back to the transport
// the request itself used.
func redirectFamily(scheme string) string {
	if kind, ok := pushSessionKind(strings.ToLower(scheme)); ok {
		return kind.family
	}
	return "http"
}

func (p *judgedHTTPProxy) beginWork() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return false
	}
	p.work.Add(1)
	return true
}

func (p *judgedHTTPProxy) trackTunnel(tunnel *proxyTunnel) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return false
	}
	p.tunnels[tunnel] = struct{}{}
	return true
}

func (p *judgedHTTPProxy) untrackTunnel(tunnel *proxyTunnel) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.tunnels, tunnel)
}

// resolveJudged maps a host:port to one literal judged address. A host name is
// resolved once and every answer must be in the judged set; a caller never
// gets a second chance to resolve into a denied address.
func (p *judgedHTTPProxy) resolveJudged(hostport string) (string, error) {
	host, port, err := net.SplitHostPort(hostport)
	if err != nil {
		host, port = strings.Trim(hostport, "[]"), "80"
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		addr = addr.Unmap()
		if _, ok := p.allowed[addr]; !ok {
			return "", errProxyTargetDenied
		}
		return net.JoinHostPort(addr.String(), port), nil
	}
	if target := p.attemptJudgedTarget(); target != "" && strings.EqualFold(host, p.requestHostname()) {
		targetHost, _, splitErr := net.SplitHostPort(target)
		if splitErr != nil {
			targetHost = target
		}
		addr, parseErr := netip.ParseAddr(targetHost)
		if parseErr != nil {
			return "", errProxyTargetDenied
		}
		addr = addr.Unmap()
		if _, ok := p.allowed[addr]; !ok {
			return "", errProxyTargetDenied
		}
		return net.JoinHostPort(addr.String(), port), nil
	}
	// C-130 judges addresses, not names: a name the job never asked for is
	// not resolved here, because a second DNS answer would be an address the
	// caller could steer the proxy to after the judged set was frozen.
	return "", errProxyTargetDenied
}

func (p *judgedHTTPProxy) attemptJudgedTarget() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.attemptTarget
}

// requestHostname is the host part of the target the job asked to push to.
func (p *judgedHTTPProxy) requestHostname() string {
	host, _, err := net.SplitHostPort(p.host)
	if err != nil {
		return strings.Trim(p.host, "[]")
	}
	return host
}
