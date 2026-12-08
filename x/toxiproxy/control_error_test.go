package toxiproxy_test

import (
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"path"
	"slices"
	"strings"
	"sync"
	"testing"

	core "github.com/Shopify/toxiproxy/v2"
	toxiclient "github.com/Shopify/toxiproxy/v2/client"
	"github.com/rs/zerolog"

	"github.com/sollniss/dokime/x/toxiproxy"
)

func TestControlAdd_ErrorRollsBack(t *testing.T) {
	server := newControlErrorServer(t)
	p := newProxy(t, httpUpstream(t), toxiproxy.WithClient(server.client))
	parentFault := addFault(t, p, toxiproxy.Latency(0, 0))
	server.failNext(http.MethodPost, "/proxies/*/toxics", true)

	t.Run("child", func(t *testing.T) {
		fault, err := p.ForTest(t).Add(toxiproxy.Timeout(0))
		if fault != nil {
			t.Fatal("failed Add returned a fault")
		}
		assertInjectedControlError(t, err)
		assertControlToxics(t, server, p.Name(), parentFault.Name())
	})

	assertControlToxics(t, server, p.Name(), parentFault.Name())
	if got := server.calls(http.MethodDelete, "/proxies/*/toxics/*"); got != 1 {
		t.Fatalf("toxic removals = %d, want one immediate rollback without another cleanup request", got)
	}
	assertHTTPForwarding(t, p)
}

func TestControlAdd_FailedRollbackRetriesAtCleanup(t *testing.T) {
	server := newControlErrorServer(t)
	p := newProxy(t, httpUpstream(t), toxiproxy.WithClient(server.client))
	parentFault := addFault(t, p, toxiproxy.Latency(0, 0))
	server.failNext(http.MethodPost, "/proxies/*/toxics", true)
	server.failNext(http.MethodDelete, "/proxies/*/toxics/*", false)

	t.Run("child", func(t *testing.T) {
		fault, err := p.ForTest(t).Add(toxiproxy.Timeout(0))
		if fault != nil {
			t.Fatal("failed Add returned a fault")
		}
		assertInjectedControlError(t, err)
		pending := controlProxy(t, server, p.Name()).ActiveToxics
		if len(pending) != 2 {
			t.Fatalf("blocked rollback should leave both toxics until child cleanup: %+v", pending)
		}
	})

	assertControlToxics(t, server, p.Name(), parentFault.Name())
	if got := server.calls(http.MethodDelete, "/proxies/*/toxics/*"); got != 2 {
		t.Fatalf("toxic removals = %d, want failed rollback and child cleanup retry", got)
	}
	assertHTTPForwarding(t, p)
}

func TestControlDown_ErrorRollsBack(t *testing.T) {
	server := newControlErrorServer(t)
	p := newProxy(t, httpUpstream(t), toxiproxy.WithClient(server.client))
	server.failNext(http.MethodPost, "/proxies/*", true)

	t.Run("child", func(t *testing.T) {
		outage, err := p.ForTest(t).Down()
		if outage != nil {
			t.Fatal("failed Down returned an outage")
		}
		assertInjectedControlError(t, err)
		assertControlEnabled(t, server, p, true)
	})

	assertControlEnabled(t, server, p, true)
	if got := server.calls(http.MethodPost, "/proxies/*"); got != 2 {
		t.Fatalf("proxy updates = %d, want disable and immediate restore only", got)
	}
	assertHTTPForwarding(t, p)
}

func TestControlDown_FailedRollbackRetriesAtCleanup(t *testing.T) {
	server := newControlErrorServer(t)
	p := newProxy(t, httpUpstream(t), toxiproxy.WithClient(server.client))
	server.failNext(http.MethodPost, "/proxies/*", true)
	server.failNext(http.MethodPost, "/proxies/*", false)

	t.Run("child", func(t *testing.T) {
		outage, err := p.ForTest(t).Down()
		if outage != nil {
			t.Fatal("failed Down returned an outage")
		}
		assertInjectedControlError(t, err)
		assertControlEnabled(t, server, p, false)
		assertNotListening(t, p.Addr())
	})

	assertControlEnabled(t, server, p, true)
	if got := server.calls(http.MethodPost, "/proxies/*"); got != 3 {
		t.Fatalf("proxy updates = %d, want disable, failed rollback, and child cleanup retry", got)
	}
	assertHTTPForwarding(t, p)
}

func TestControlDown_DisablesAfterFailedRestore(t *testing.T) {
	t.Parallel()
	server := newControlErrorServer(t)
	p := newProxy(t, httpUpstream(t), toxiproxy.WithClient(server.client))
	first := down(t, p)
	server.failNext(http.MethodPost, "/proxies/*", true)
	assertInjectedControlError(t, first.Restore())
	assertControlEnabled(t, server, p, true)
	assertHTTPForwarding(t, p)

	second := down(t, p)
	assertControlEnabled(t, server, p, false)
	assertNotListening(t, p.Addr())
	if err := first.Restore(); err != nil {
		t.Fatal(err)
	}
	assertControlEnabled(t, server, p, false)
	assertNotListening(t, p.Addr())
	if err := second.Restore(); err != nil {
		t.Fatal(err)
	}
	assertControlEnabled(t, server, p, true)
	if got := server.calls(http.MethodPost, "/proxies/*"); got != 4 {
		t.Fatalf("proxy updates = %d, want 2 disables and 2 restores", got)
	}
	assertHTTPForwarding(t, p)
}

func TestControlClose_RetryAcceptsDeletedProxy(t *testing.T) {
	t.Parallel()
	server := newControlErrorServer(t)
	upstream := httpUpstream(t)
	unrelated := newProxy(t, upstream, toxiproxy.WithClient(server.client))
	p := newProxy(t, upstream, toxiproxy.WithClient(server.client))
	server.failNext(http.MethodDelete, "/proxies/"+p.Name(), true)

	assertInjectedControlError(t, p.Close())
	assertControlProxies(t, server, unrelated.Name())
	assertNotListening(t, p.Addr())
	for range 2 {
		if err := p.Close(); err != nil {
			t.Fatalf("close retry after committed deletion: %v", err)
		}
	}
	if got := server.calls(http.MethodDelete, "/proxies/"+p.Name()); got != 2 {
		t.Fatalf("proxy deletions = %d, want failed reply, 404 retry, then local no-op", got)
	}
	assertControlProxies(t, server, unrelated.Name())
	assertHTTPForwarding(t, unrelated)
}

func TestWithClient_CreateErrorDeletesProxy(t *testing.T) {
	t.Parallel()
	server := newControlErrorServer(t)
	upstream := httpUpstream(t)
	unrelated := newProxy(t, upstream, toxiproxy.WithClient(server.client))
	server.failNext(http.MethodPost, "/proxies", true)

	p, err := toxiproxy.NewControl(t, upstream, toxiproxy.WithClient(server.client))
	if p != nil {
		t.Fatal("failed creation returned a public proxy")
	}
	assertInjectedControlError(t, err)
	created := server.committedProxy(t)
	assertControlProxies(t, server, unrelated.Name())
	assertNotListening(t, created.Listen)
	if got := server.calls(http.MethodDelete, "/proxies/"+created.Name); got != 1 {
		t.Fatalf("proxy deletions = %d, want one creation rollback", got)
	}
	assertHTTPForwarding(t, unrelated)
}

func TestWithClient_FailedRollbackReturnsError(t *testing.T) {
	t.Parallel()
	server := newControlErrorServer(t)
	upstream := httpUpstream(t)
	server.failNext(http.MethodPost, "/proxies", true)
	server.failNext(http.MethodDelete, "/proxies/*", false)

	p, err := toxiproxy.NewControl(t, upstream, toxiproxy.WithClient(server.client))
	if p != nil || err == nil || !strings.Contains(err.Error(), "roll back") {
		t.Fatalf("failed creation and rollback = %v, %v", p, err)
	}
	assertInjectedControlError(t, err)
	// The caller must delete the proxy that the server kept. The BackendOpener
	// has no test, so it cannot register a cleanup that tries the delete again.
	created := server.committedProxy(t)
	assertControlProxies(t, server, created.Name)
	if err = controlProxy(t, server, created.Name).Delete(); err != nil {
		t.Fatal(err)
	}
}

type controlFailure struct {
	method string
	path   string
	after  bool
}

type controlRequest struct {
	method string
	path   string
}

type controlErrorServer struct {
	t       *testing.T
	handler http.Handler
	client  *toxiclient.Client

	mu        sync.Mutex
	failures  []controlFailure
	requests  []controlRequest
	committed []byte
}

func newControlErrorServer(t *testing.T) *controlErrorServer {
	t.Helper()
	server := core.NewServer(core.NewMetricsContainer(nil), zerolog.Nop())
	control := &controlErrorServer{t: t, handler: server.Routes()}
	httpServer := httptest.NewServer(control)
	control.client = toxiclient.NewClient(httpServer.URL)
	t.Cleanup(httpServer.Close)
	t.Cleanup(func() {
		for _, proxy := range server.Collection.Proxies() {
			proxy.Stop()
		}
	})
	t.Cleanup(func() {
		control.mu.Lock()
		defer control.mu.Unlock()
		if len(control.failures) != 0 {
			t.Errorf("unused control failures: %+v", control.failures)
		}
	})
	return control
}

func (s *controlErrorServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	failure, inject := s.takeFailure(r)
	if inject && !failure.after {
		writeControlFailure(w)
		return
	}

	recorder := httptest.NewRecorder()
	s.handler.ServeHTTP(recorder, r)
	if inject {
		if recorder.Code < http.StatusOK || recorder.Code >= http.StatusMultipleChoices {
			s.t.Errorf("mutation did not succeed before failure injection: %s %s: %d %s",
				r.Method, r.URL.Path, recorder.Code, recorder.Body.String())
		}
		s.mu.Lock()
		s.committed = slices.Clone(recorder.Body.Bytes())
		s.mu.Unlock()
		writeControlFailure(w)
		return
	}

	maps.Copy(w.Header(), recorder.Header())
	w.WriteHeader(recorder.Code)
	w.Write(recorder.Body.Bytes())
}

func (s *controlErrorServer) failNext(method, pattern string, after bool) {
	s.t.Helper()
	if _, err := path.Match(pattern, ""); err != nil {
		s.t.Fatal(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failures = append(s.failures, controlFailure{method: method, path: pattern, after: after})
}

func (s *controlErrorServer) takeFailure(r *http.Request) (controlFailure, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, controlRequest{method: r.Method, path: r.URL.Path})
	if len(s.failures) == 0 {
		return controlFailure{}, false
	}
	failure := s.failures[0]
	matched, _ := path.Match(failure.path, r.URL.Path)
	if failure.method != r.Method || !matched {
		return controlFailure{}, false
	}
	s.failures = s.failures[1:]
	return failure, true
}

func (s *controlErrorServer) calls(method, pattern string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	count := 0
	for _, request := range s.requests {
		matched, _ := path.Match(pattern, request.path)
		if request.method == method && matched {
			count++
		}
	}
	return count
}

func (s *controlErrorServer) committedProxy(t *testing.T) *toxiclient.Proxy {
	t.Helper()
	s.mu.Lock()
	data := slices.Clone(s.committed)
	s.mu.Unlock()
	var proxy toxiclient.Proxy
	if err := json.Unmarshal(data, &proxy); err != nil {
		t.Fatalf("decode committed proxy response: %v", err)
	}
	if proxy.Name == "" || proxy.Listen == "" {
		t.Fatalf("committed response lacks proxy identity: %s", data)
	}
	return &proxy
}

func writeControlFailure(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusInternalServerError)
	json.NewEncoder(w).Encode(&toxiclient.ApiError{
		Message: "injected control failure",
		Status:  http.StatusInternalServerError,
	})
}

func assertInjectedControlError(t *testing.T, err error) {
	t.Helper()
	apiErr, ok := errors.AsType[*toxiclient.ApiError](err)
	if !ok || apiErr.Status != http.StatusInternalServerError {
		t.Fatalf("got %v, want a typed injected HTTP 500", err)
	}
}

func controlProxy(t *testing.T, server *controlErrorServer, name string) *toxiclient.Proxy {
	t.Helper()
	proxy, err := server.client.Proxy(name)
	if err != nil {
		t.Fatal(err)
	}
	return proxy
}

func assertControlEnabled(t *testing.T, server *controlErrorServer, p *toxiproxy.Control, enabled bool) {
	t.Helper()
	proxy := controlProxy(t, server, p.Name())
	if proxy.Enabled != enabled || proxy.Listen != p.ListenAddr() {
		t.Fatalf("remote proxy: enabled=%v, listen=%q; want enabled=%v, listen=%q",
			proxy.Enabled, proxy.Listen, enabled, p.ListenAddr())
	}
}

func assertControlToxics(t *testing.T, server *controlErrorServer, name string, want ...string) {
	t.Helper()
	proxy := controlProxy(t, server, name)
	got := make([]string, 0, len(proxy.ActiveToxics))
	for _, toxic := range proxy.ActiveToxics {
		got = append(got, toxic.Name)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("remote toxics = %v, want %v", got, want)
	}
}

func assertControlProxies(t *testing.T, server *controlErrorServer, want ...string) {
	t.Helper()
	proxies, err := server.client.Proxies()
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(proxies))
	for name := range proxies {
		got = append(got, name)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("remote proxies = %v, want %v", got, want)
	}
}
