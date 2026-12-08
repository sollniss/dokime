package httpenv_test

import (
	"crypto/x509"
	"io"
	"net/http"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
)

// tlsSeen records what the application and a fake upstream see of TLS.
type tlsSeen struct {
	appTLS, handlerTLS     bool
	appProto, handlerProto string
	requestURL             string
	// serverName is the TLS server name that the handler got.
	serverName string
	// verified reports whether the application checked the certificate.
	verified bool
	// certKey is the algorithm of the public key in the certificate that the
	// application got.
	certKey x509.PublicKeyAlgorithm
}

// tlsApp calls url once for each request and records what it sees.
func tlsApp(client *http.Client, url string, seen *tlsSeen) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, url, nil)
		resp, err := client.Do(req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		seen.appTLS, seen.appProto, seen.requestURL = resp.TLS != nil, resp.Proto, resp.Request.URL.String()
		seen.certKey = x509.UnknownPublicKeyAlgorithm
		if resp.TLS != nil && len(resp.TLS.PeerCertificates) > 0 {
			seen.certKey = resp.TLS.PeerCertificates[0].PublicKeyAlgorithm
		}
		seen.verified = resp.TLS != nil && len(resp.TLS.VerifiedChains) > 0
	})
}

func tlsUpstream(seen *tlsSeen) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.handlerTLS, seen.handlerProto = r.TLS != nil, r.Proto
		if r.TLS != nil {
			seen.serverName = r.TLS.ServerName
		}
		_, _ = io.WriteString(w, "ok")
	})
}

func TestWithUpstream_ServesTLSAndHTTP2ByDefault(t *testing.T) {
	const h1, h2 = "HTTP/1.1", "HTTP/2.0"
	noTLS := []dokime.EnvironmentOption{httpenv.WithoutUpstreamTLS()}
	noH2 := []dokime.EnvironmentOption{httpenv.WithoutUpstreamHTTP2()}
	tests := []struct {
		name      string
		url       string
		opts      []dokime.EnvironmentOption
		rule      bool
		bubble    bool
		wantTLS   bool
		wantProto string
	}{
		{name: "https upstream", url: "https://api.example/x", wantTLS: true, wantProto: h2},
		{name: "https upstream in a bubble", url: "https://api.example/x", bubble: true, wantTLS: true, wantProto: h2},
		{name: "https rule handler", url: "https://api.example/x", rule: true, wantTLS: true, wantProto: h2},
		{name: "http upstream", url: "http://api.example/x", wantTLS: false, wantProto: h1},
		{name: "WithoutUpstreamTLS", url: "https://api.example/x", opts: noTLS, wantTLS: false, wantProto: h1},
		{
			name:      "WithoutUpstreamTLS rule handler",
			url:       "https://api.example/x",
			rule:      true,
			opts:      noTLS,
			wantTLS:   false,
			wantProto: h1,
		},
		{name: "WithoutUpstreamHTTP2", url: "https://api.example/x", opts: noH2, wantTLS: true, wantProto: h1},
		{
			name:      "WithoutUpstreamHTTP2 rule handler",
			url:       "https://api.example/x",
			rule:      true,
			opts:      noH2,
			wantTLS:   true,
			wantProto: h1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var seen tlsSeen
			upstream := httpenv.WithUpstream("api.example", tlsUpstream(&seen))
			opts := append([]dokime.EnvironmentOption{upstream}, tt.opts...)
			env, err := httpenv.New(func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
				return tlsApp(httpenv.EgressClientFor(s), tt.url, &seen)
			}, opts...)
			if err != nil {
				t.Fatal(err)
			}
			run := env.Run
			if tt.bubble {
				run = env.RunInBubble
			}
			run(t, func(s *httpenv.Session) {
				if tt.rule {
					s.Egress().On("GET /x").Handle(tlsUpstream(&seen))
				}
				s.App.GET("/").Expect().Status(http.StatusOK)
				checkTLSSeen(t, s, &seen, tt.url, tt.wantTLS, tt.wantProto)
			})
		})
	}
}

// checkTLSSeen checks what the application and the upstream saw of the call to
// url, and the recorded call.
func checkTLSSeen(t *testing.T, s *httpenv.Session, seen *tlsSeen, url string, wantTLS bool, wantProto string) {
	t.Helper()
	if seen.appTLS != wantTLS || seen.handlerTLS != wantTLS {
		t.Errorf("TLS: application %v, handler %v, want %v", seen.appTLS, seen.handlerTLS, wantTLS)
	}
	if seen.appProto != wantProto || seen.handlerProto != wantProto {
		t.Errorf("protocol: application %s, handler %s, want %s", seen.appProto, seen.handlerProto, wantProto)
	}
	if wantTLS && seen.certKey != x509.ECDSA {
		t.Errorf("certificate key %v, want ECDSA", seen.certKey)
	}
	if wantTLS && (seen.serverName != "api.example" || !seen.verified) {
		t.Errorf("server name %q, certificate checked %v, want %q and true",
			seen.serverName, seen.verified, "api.example")
	}
	if seen.requestURL != url {
		t.Errorf("resp.Request.URL = %s, want the URL of the application %s", seen.requestURL, url)
	}
	h := dokime.MustExchangeOf[*httpenv.HTTPCall](s.Egress().Calls("GET /x").Calls().At(0))
	if (h.Response.TLS != nil) != wantTLS {
		t.Errorf("recorded TLS state: %v, want %v", h.Response.TLS != nil, wantTLS)
	}
}

func TestWithUpstream_WebSocketUpgradeUsesHTTP1(t *testing.T) {
	// HTTP/1.1, as with the transport of Go, while the other requests to the
	// same upstream use HTTP/2.
	protos := map[string]string{}
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		protos[r.URL.Path] = r.Proto
		w.WriteHeader(http.StatusOK)
	})
	env, err := httpenv.New(func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
		client := httpenv.EgressClientFor(s)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			for _, path := range []string{"/plain", "/upgrade"} {
				req, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, "https://api.example"+path, nil)
				if path == "/upgrade" {
					req.Header.Set("Connection", "Upgrade")
					req.Header.Set("Upgrade", "websocket")
				}
				resp, err := client.Do(req)
				if err != nil {
					http.Error(w, err.Error(), http.StatusBadGateway)
					return
				}
				resp.Body.Close()
			}
		})
	}, httpenv.WithUpstream("api.example", upstream))
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *httpenv.Session) {
		s.App.GET("/").Expect().Status(http.StatusOK)
		if protos["/plain"] != "HTTP/2.0" || protos["/upgrade"] != "HTTP/1.1" {
			t.Errorf(
				"protocols: plain %s, upgrade %s; want HTTP/2.0 and HTTP/1.1",
				protos["/plain"],
				protos["/upgrade"],
			)
		}
	})
}
