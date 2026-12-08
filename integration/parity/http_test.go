package parity_test

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sollniss/dokime/ext"
	"github.com/sollniss/dokime/httpenv"
)

// upstreamHost is the host of the upstream that the application calls.
const upstreamHost = "api.example.test"

// serveFunc starts an upstream with a handler and returns the client of the
// application.
type serveFunc func(t *testing.T, h http.Handler) *http.Client

// realServe runs the handler on a real server on loopback TCP, with TLS on 1
// listener and without TLS on another. The client of the application is a
// copy of [http.DefaultTransport]. Its dial function stands in for DNS: port
// 80 reaches the listener without TLS, each other port the listener with TLS.
func realServe(t *testing.T, h http.Handler) *http.Client {
	t.Helper()
	tlsAddr := serveReal(t, h, true)
	plainAddr := serveReal(t, h, false)
	tr := http.DefaultTransport.(*http.Transport).Clone() //nolint:forcetypeassert // The default transport is an *http.Transport.
	tr.TLSClientConfig = &tls.Config{RootCAs: ext.TestCertPool(), MinVersion: tls.VersionTLS12}
	tr.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		target := tlsAddr
		if _, port, _ := net.SplitHostPort(address); port == "80" {
			target = plainAddr
		}
		var d net.Dialer
		return d.DialContext(ctx, network, target)
	}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr}
}

// serveReal starts a real server and returns its address.
func serveReal(t *testing.T, h http.Handler, withTLS bool) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if withTLS {
			srv.TLSConfig = &tls.Config{GetCertificate: ext.GetTestCertificate, MinVersion: tls.VersionTLS12}
			_ = srv.ServeTLS(ln, "", "")
		} else {
			_ = srv.Serve(ln)
		}
	}()
	t.Cleanup(func() { _ = srv.Close() })
	return ln.Addr().String()
}

// dokimeServe returns a serveFunc that sets the handler of the fake upstream
// of the session. The client of the application is the client of the egress.
func dokimeServe(s *httpenv.Session, upstream *swapHandler) serveFunc {
	return func(_ *testing.T, h http.Handler) *http.Client {
		upstream.h.Store(&h)
		return httpenv.EgressClientFor(s)
	}
}

// swapHandler serves with the handler that a scenario sets after the start of
// the environment.
type swapHandler struct {
	h atomic.Pointer[http.Handler]
}

func (s *swapHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	(*s.h.Load()).ServeHTTP(w, r)
}

// serverLog carries the lines that the handler observes to the scenario. The
// scenario takes them after the step that caused them, so the order of the
// lines does not depend on the goroutines.
type serverLog chan string

func newServerLog() serverLog { return make(serverLog, 16) }

func (l serverLog) add(step string, v any) { l <- fmt.Sprintf("server %s: %v", step, v) }

// take moves the next n lines of the handler into the observation.
func (l serverLog) take(t *testing.T, o *observation, n int) {
	t.Helper()
	for range n {
		select {
		case line := <-l:
			*o = append(*o, line)
		case <-time.After(5 * time.Second):
			t.Fatal("the handler sent no observation")
		}
	}
}

// addRequest records what the handler sees of a request.
func (l serverLog) addRequest(r *http.Request) {
	l.add("proto", r.Proto)
	l.add("host", r.Host)
	l.add("request URI", r.RequestURI)
	if r.TLS == nil {
		l.add("tls", "none")
	} else {
		l.add("tls", fmt.Sprintf("server name %q, protocol %q", r.TLS.ServerName, r.TLS.NegotiatedProtocol))
	}
}

const requestLines = 4

// get sends a GET request and records the status, the protocol, and the body.
func get(t *testing.T, o *observation, c *http.Client, req *http.Request) {
	t.Helper()
	resp, err := c.Do(req)
	if err != nil {
		o.addErr("get", err)
		return
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	o.add("response", fmt.Sprintf("%s %s %q", resp.Proto, resp.Status, body))
	o.addErr("read", err)
}

func newRequest(ctx context.Context, t *testing.T, method, url string, body io.Reader) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		t.Fatal(err)
	}
	return req
}

// trailerBody sets a trailer of the request when it reaches its end, as an
// application sets a trailer that it computes from the body.
type trailerBody struct {
	r   io.Reader
	req *http.Request
}

func (b *trailerBody) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if errors.Is(err, io.EOF) {
		b.req.Trailer.Set("X-Sum", "42")
	}
	return n, err
}

// countingBody counts the bytes that the transport reads from a request body.
type countingBody struct {
	r io.Reader
	n atomic.Int64
}

func (b *countingBody) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	b.n.Add(int64(n))
	return n, err
}

//nolint:gochecknoglobals // A table of scenarios for 1 test.
var httpScenarios = []struct {
	name  string
	known divergence
	run   func(t *testing.T, serve serveFunc) observation
}{
	{name: "get", run: func(t *testing.T, serve serveFunc) observation {
		var o observation
		log := newServerLog()
		c := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			log.addRequest(r)
			_, _ = io.WriteString(w, "ok")
		}))
		get(t, &o, c, newRequest(t.Context(), t, http.MethodGet, "https://"+upstreamHost+"/v1/items?id=1", nil))
		log.take(t, &o, requestLines)
		return o
	}},
	{name: "host case and default port", run: func(t *testing.T, serve serveFunc) observation {
		var o observation
		log := newServerLog()
		c := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			log.addRequest(r)
			_, _ = io.WriteString(w, "ok")
		}))
		get(t, &o, c, newRequest(t.Context(), t, http.MethodGet, "https://API.Example.test:443/v1", nil))
		log.take(t, &o, requestLines)
		return o
	}},
	{name: "plain http", run: func(t *testing.T, serve serveFunc) observation {
		var o observation
		log := newServerLog()
		c := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			log.addRequest(r)
			_, _ = io.WriteString(w, "ok")
		}))
		get(t, &o, c, newRequest(t.Context(), t, http.MethodGet, "http://"+upstreamHost+"/v1", nil))
		log.take(t, &o, requestLines)
		return o
	}},
	{name: "host header differs from URL", run: func(t *testing.T, serve serveFunc) observation {
		var o observation
		log := newServerLog()
		c := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			log.addRequest(r)
			_, _ = io.WriteString(w, "ok")
		}))
		req := newRequest(t.Context(), t, http.MethodGet, "https://"+upstreamHost+"/v1", nil)
		req.Host = "other.example.test"
		get(t, &o, c, req)
		log.take(t, &o, requestLines)
		return o
	}},
	{name: "request trailers", run: func(t *testing.T, serve serveFunc) observation {
		var o observation
		log := newServerLog()
		c := serve(t, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			log.add("declared trailers", len(r.Trailer))
			body, _ := io.ReadAll(r.Body)
			log.add("body", string(body))
			log.add("trailer", r.Trailer.Get("X-Sum"))
		}))
		req := newRequest(t.Context(), t, http.MethodPost, "https://"+upstreamHost+"/v1", nil)
		req.Body = io.NopCloser(&trailerBody{r: strings.NewReader("payload"), req: req})
		req.ContentLength = -1
		req.Trailer = http.Header{"X-Sum": nil}
		get(t, &o, c, req)
		log.take(t, &o, 3)
		return o
	}},
	{name: "response trailers", run: func(t *testing.T, serve serveFunc) observation {
		var o observation
		c := serve(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Trailer", "X-Sum")
			_, _ = io.WriteString(w, "payload")
			w.Header().Set("X-Sum", "42")
		}))
		resp, err := c.Do(newRequest(t.Context(), t, http.MethodGet, "https://"+upstreamHost+"/v1", nil))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		o.add("trailer before body", resp.Trailer.Get("X-Sum"))
		_, _ = io.ReadAll(resp.Body)
		o.add("trailer after body", resp.Trailer.Get("X-Sum"))
		return o
	}},
	{name: "expect continue rejected", run: func(t *testing.T, serve serveFunc) observation {
		var o observation
		c := serve(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
		}))
		body := &countingBody{r: strings.NewReader(strings.Repeat("x", 1<<20))}
		req := newRequest(t.Context(), t, http.MethodPost, "https://"+upstreamHost+"/v1", body)
		req.Header.Set("Expect", "100-continue")
		get(t, &o, c, req)
		o.add("body bytes the transport read", body.n.Load())
		return o
	}},
	{name: "expect continue accepted", run: func(t *testing.T, serve serveFunc) observation {
		var o observation
		log := newServerLog()
		c := serve(t, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			log.add("expect", r.Header.Get("Expect"))
			body, _ := io.ReadAll(r.Body)
			log.add("body", len(body))
		}))
		req := newRequest(t.Context(), t, http.MethodPost, "https://"+upstreamHost+"/v1", strings.NewReader("payload"))
		req.Header.Set("Expect", "100-continue")
		start := time.Now()
		get(t, &o, c, req)
		o.add("waited for the timeout", time.Since(start) >= time.Second)
		log.take(t, &o, 2)
		return o
	}},
	{name: "client closes body early", run: func(t *testing.T, serve serveFunc) observation {
		return closeEarly(t, serve, "https://"+upstreamHost+"/v1")
	}},
	{name: "client closes body early over HTTP/1.1", run: func(t *testing.T, serve serveFunc) observation {
		return closeEarly(t, serve, "http://"+upstreamHost+"/v1")
	}},
	{name: "client deadline", run: func(t *testing.T, serve serveFunc) observation {
		var o observation
		log := newServerLog()
		c := serve(t, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
			log.add("context", errorKind(r.Context().Err()))
		}))
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		get(t, &o, c, newRequest(ctx, t, http.MethodGet, "https://"+upstreamHost+"/v1", nil))
		log.take(t, &o, 1)
		return o
	}},
	{name: "connection reuse", run: func(t *testing.T, serve serveFunc) observation {
		var o observation
		addrs := make(chan string, 2)
		c := serve(t, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			addrs <- r.RemoteAddr
		}))
		for range 2 {
			get(t, &o, c, newRequest(t.Context(), t, http.MethodGet, "https://"+upstreamHost+"/v1", nil))
		}
		first, second := <-addrs, <-addrs
		o.add("same connection", first == second)
		return o
	}},
}

// closeEarly reads the first part of a response body, closes the body, and
// records what the handler sees.
func closeEarly(t *testing.T, serve serveFunc, url string) observation {
	t.Helper()
	var o observation
	log := newServerLog()
	c := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "first")
		w.(http.Flusher).Flush() //nolint:forcetypeassert // Both servers flush.
		select {
		case <-r.Context().Done():
			log.add("context", errorKind(r.Context().Err()))
		case <-time.After(5 * time.Second):
			log.add("context", "still open")
		}
	}))
	resp, err := c.Do(newRequest(t.Context(), t, http.MethodGet, url, nil))
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 5)
	_, err = io.ReadFull(resp.Body, buf)
	o.add("first", string(buf))
	o.addErr("read", err)
	o.addErr("close", resp.Body.Close())
	_, err = resp.Body.Read(buf)
	o.add("read after close", err)
	log.take(t, &o, 1)
	return o
}

func TestHTTP(t *testing.T) {
	for _, sc := range httpScenarios {
		t.Run(sc.name, func(t *testing.T) {
			want := sc.run(t, realServe)
			var dokime observation
			upstream := &swapHandler{}
			httpenv.Run(t, nil, func(s *httpenv.Session) {
				dokime = sc.run(t, dokimeServe(s, upstream))
			}, httpenv.WithUpstream(upstreamHost, upstream))
			compare(t, want, dokime, sc.known)
		})
	}
}
