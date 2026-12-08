package toxiproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"syscall"

	core "github.com/Shopify/toxiproxy/v2"
	toxiclient "github.com/Shopify/toxiproxy/v2/client"
	"github.com/rs/zerolog"
)

// Backend is a TCP proxy that this package controls. The package has 2
// implementations: the in-process Toxiproxy server, and the client for an
// external Toxiproxy server. [WithBackend] sets another implementation.
//
// The package can call AddToxic and RemoveToxic concurrently with other toxic
// calls and with SetEnabled. It never calls SetEnabled and Close concurrently.
type Backend interface {
	// Addr returns the listen address. If the requested port was 0, Addr
	// returns the port that the listener got.
	Addr() string
	// AddToxic applies a toxic that the package already validated. The name
	// is unique in the proxy. [json.Marshal] can encode the attributes of the
	// toxic.
	AddToxic(name string, toxic Toxic) error
	// RemoveToxic removes a toxic. It returns nil if the proxy has no toxic
	// with that name.
	RemoveToxic(name string) error
	// SetEnabled stops the listener and closes its connections, or restarts
	// the listener on the same address. The package can call SetEnabled with
	// the state that the proxy already has.
	SetEnabled(enabled bool) error
	// Close stops the proxy. After Close, the proxy does not start again. If
	// Close fails, the package calls it again.
	Close() error
}

// BackendOpener starts a proxy with the given name. The proxy listens on the
// listen address and forwards to the upstream address. Before BackendOpener
// returns an error, it must stop every proxy that the call started.
type BackendOpener func(name, listen, upstream string) (Backend, error)

func embeddedOpener(logger zerolog.Logger) BackendOpener {
	return func(name, listen, upstream string) (Backend, error) {
		server := core.NewServer(core.NewMetricsContainer(nil), logger)
		host, port, err := net.SplitHostPort(listen)
		if err != nil {
			return nil, fmt.Errorf("start embedded proxy: %w", err)
		}
		// With port 0, the proxy listens on a port below the ephemeral range,
		// so no other socket takes the port during an outage.
		if port == "0" {
			b, stableErr := startOnStablePort(server, name, host, upstream)
			if b != nil || stableErr != nil {
				return b, stableErr
			}
		}
		proxy := core.NewProxy(server, name, listen, upstream)
		if err = proxy.Start(); err != nil {
			return nil, fmt.Errorf("start embedded proxy: %w", err)
		}
		return &embeddedBackend{proxy: proxy}, nil
	}
}

// startOnStablePort starts a proxy on a port below the ephemeral range. If
// each port that it tries is in use, it returns a nil backend and no error.
func startOnStablePort(server *core.ApiServer, name, host, upstream string) (Backend, error) {
	for range maxPortAttempts {
		p, ok := nextStablePort()
		if !ok {
			break
		}
		proxy := core.NewProxy(server, name, net.JoinHostPort(host, strconv.Itoa(p)), upstream)
		err := proxy.Start()
		if err == nil {
			return &embeddedBackend{proxy: proxy}, nil
		}
		if !isAddrInUse(err) && !errors.Is(err, syscall.EACCES) {
			return nil, fmt.Errorf("start embedded proxy: %w", err)
		}
	}
	return nil, nil //nolint:nilnil // No port was free, so the caller uses an ephemeral port.
}

// maxPortAttempts is the number of ports below the ephemeral range that the
// package tries for a proxy, because another process can use a port. After
// these attempts, the proxy listens on an ephemeral port.
const maxPortAttempts = 50

type embeddedBackend struct {
	proxy *core.Proxy
}

// Addr returns the address that Start resolved. The address stays the same
// when the proxy restarts.
func (b *embeddedBackend) Addr() string { return b.proxy.Listen }

func (b *embeddedBackend) AddToxic(name string, toxic Toxic) error {
	payload, err := json.Marshal(struct {
		Toxic

		Name string `json:"name"`
	}{Name: name, Toxic: toxic})
	if err != nil {
		return fmt.Errorf("encode toxic %q: %w", name, err)
	}
	_, err = b.proxy.Toxics.AddToxicJson(bytes.NewReader(payload))
	return err
}

func (b *embeddedBackend) RemoveToxic(name string) error {
	// The context holds only the logger. It does not come from a test,
	// because the cleanup must work after the test ends.
	err := b.proxy.Toxics.RemoveToxic(b.proxy.Logger.WithContext(context.Background()), name)
	if errors.Is(err, core.ErrToxicNotFound) {
		return nil
	}
	return err
}

func (b *embeddedBackend) SetEnabled(enabled bool) error {
	if enabled == b.proxy.Enabled {
		return nil
	}
	if enabled {
		return b.proxy.Start()
	}
	b.proxy.Stop()
	return nil
}

func (b *embeddedBackend) Close() error {
	b.proxy.Stop()
	return nil
}

func clientOpener(client *toxiclient.Client) BackendOpener {
	return func(name, listen, upstream string) (Backend, error) {
		// The outgoing connections of the external server use the ephemeral
		// ports of the host of the server. So use a port below the ephemeral
		// range there too.
		if host, port, splitErr := net.SplitHostPort(listen); splitErr == nil && port == "0" {
			for range maxPortAttempts {
				p, ok := nextStablePort()
				if !ok {
					break
				}
				b, err := createClientProxy(client, name, net.JoinHostPort(host, strconv.Itoa(p)), upstream)
				if !isAddrInUse(err) {
					return b, err
				}
			}
		}
		return createClientProxy(client, name, listen, upstream)
	}
}

func createClientProxy(client *toxiclient.Client, name, listen, upstream string) (Backend, error) {
	proxy := client.NewProxy()
	proxy.Name, proxy.Listen, proxy.Upstream, proxy.Enabled = name, listen, upstream, true
	b := &clientBackend{proxy: proxy}
	err := proxy.Save()
	if err == nil {
		return b, nil
	}
	err = fmt.Errorf("create proxy: %w", err)
	// The response can fail to arrive after the server applied the request.
	// A listener then continues to run, so delete the proxy. But if the
	// server returned 409 Conflict, the name belongs to another proxy, so do
	// not delete it.
	if isAPIStatus(err, http.StatusConflict) {
		return nil, err
	}
	if closeErr := b.Close(); closeErr != nil {
		return nil, errors.Join(err, fmt.Errorf("roll back proxy creation: %w", closeErr))
	}
	return nil, err
}

func isAddrInUse(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, syscall.EADDRINUSE) {
		return true
	}
	apiErr, ok := errors.AsType[*toxiclient.ApiError](err)
	return ok && strings.Contains(apiErr.Message, "address already in use")
}

type clientBackend struct {
	proxy *toxiclient.Proxy
}

func (b *clientBackend) Addr() string { return b.proxy.Listen }

func (b *clientBackend) AddToxic(name string, toxic Toxic) error {
	_, err := b.proxy.AddToxic(name, toxic.Type, string(toxic.Stream), toxic.Toxicity, toxic.Attributes)
	return err
}

func (b *clientBackend) RemoveToxic(name string) error {
	err := b.proxy.RemoveToxic(name)
	// If the proxy does not exist, its toxic also does not exist.
	if isAPIStatus(err, http.StatusNotFound) {
		return nil
	}
	return err
}

// SetEnabled always sends the change. The client updates its local Enabled
// field before it knows the result of the request. That field therefore does
// not show the state of the server.
func (b *clientBackend) SetEnabled(enabled bool) error {
	if enabled {
		return b.proxy.Enable()
	}
	return b.proxy.Disable()
}

func (b *clientBackend) Close() error {
	err := b.proxy.Delete()
	// If the response does not arrive, a Close call can delete the proxy and
	// still return an error. The next Close call then finds no proxy, which
	// is not an error.
	if isAPIStatus(err, http.StatusNotFound) {
		return nil
	}
	return err
}

func isAPIStatus(err error, status int) bool {
	apiErr, ok := errors.AsType[*toxiclient.ApiError](err)
	return ok && apiErr.Status == status
}
