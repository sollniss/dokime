package toxiproxy

import (
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"

	toxiclient "github.com/Shopify/toxiproxy/v2/client"
	"github.com/rs/zerolog"
)

// Option configures a proxy that [New] creates or that [WithUpstream]
// registers. Options are plain values, so more than 1 [WithUpstream] call can
// share the same slice of options.
type Option func(*config) error

// The options of type [Option].
func _() {
	_ = []Option{
		WithListen(""),
		WithClient(nil),
		WithBackend(nil),
		WithAddress(nil),
		WithLogger(zerolog.Nop()),
		WithNamePrefix(""),
	}
}

type config struct {
	open       BackendOpener
	logger     zerolog.Logger
	listen     string
	namePrefix string
	address    func(listen string) string
}

// WithListen sets the listen address. The default is 127.0.0.1:0. If the port
// is 0, the proxy gets a free port below the ephemeral range, so no other
// socket takes the port during an outage. If the operating system has no such
// range, the proxy gets an ephemeral port.
//
// If the port is not 0, tests with the same configuration cannot run
// concurrently. For an external Toxiproxy server, the address is on the
// network of that server.
func WithListen(address string) Option {
	return func(c *config) error {
		if err := validateListenAddress(address); err != nil {
			return fmt.Errorf("listen address: %w", err)
		}
		c.listen = address
		return nil
	}
}

// WithClient creates the proxies on an external Toxiproxy server instead of
// the in-process server. Each test creates a proxy with a unique name and
// deletes only that proxy. The caller is responsible for the server. Control
// requests use the HTTP configuration of the client. The default timeout of
// the client is 30 s.
func WithClient(client *toxiclient.Client) Option {
	return func(c *config) error {
		if client == nil {
			return errors.New("client must not be nil")
		}
		c.open = clientOpener(client)
		return nil
	}
}

// WithBackend uses the open function to start each proxy, instead of the 2
// backends of the package.
func WithBackend(open BackendOpener) Option {
	return func(c *config) error {
		if open == nil {
			return errors.New("backend opener must not be nil")
		}
		c.open = open
		return nil
	}
}

// WithAddress converts the listen address into the address that the
// application dials. If Docker maps the port or the Toxiproxy server is on
// another host, use this option. The resolve function runs once for each
// proxy, after the proxy starts. It can run concurrently for more than 1 test.
func WithAddress(resolve func(listen string) string) Option {
	return func(c *config) error {
		if resolve == nil {
			return errors.New("address resolver must not be nil")
		}
		c.address = resolve
		return nil
	}
}

// WithLogger sets the logger of the in-process Toxiproxy server. The default
// logger does not write logs. The option has no effect on other backends.
func WithLogger(logger zerolog.Logger) Option {
	return func(c *config) error {
		c.logger = logger
		return nil
	}
}

// WithNamePrefix sets the prefix of the names that the package creates for
// proxies. The default is "dokime". Use it to see which group of tests created
// a proxy on a shared Toxiproxy server.
func WithNamePrefix(prefix string) Option {
	return func(c *config) error {
		if prefix == "" || strings.ContainsAny(prefix, " /") {
			return fmt.Errorf("name prefix %q must be non-empty and contain no spaces or slashes", prefix)
		}
		c.namePrefix = prefix
		return nil
	}
}

func configure(opts []Option) (config, error) {
	c := config{listen: "127.0.0.1:0", logger: zerolog.Nop(), namePrefix: "dokime"}
	for _, opt := range opts {
		if opt == nil {
			return config{}, errors.New("toxiproxy: nil option")
		}
		if err := opt(&c); err != nil {
			return config{}, fmt.Errorf("toxiproxy: %w", err)
		}
	}
	if c.open == nil {
		c.open = embeddedOpener(c.logger)
	}
	return c, nil
}

// validateListenAddress accepts an empty host and the port 0, because a
// listener then gets a default host or a free port.
func validateListenAddress(address string) error {
	_, port, err := splitNumericPort(address)
	if err != nil {
		return err
	}
	if port < 0 || port > 65535 {
		return fmt.Errorf("invalid TCP address %q: use host:numeric-port", address)
	}
	return nil
}

func validateDialAddress(address string) error {
	host, port, err := splitNumericPort(address)
	if err != nil {
		return err
	}
	if host == "" || port <= 0 || port > 65535 {
		return fmt.Errorf("invalid TCP address %q: use host:numeric-port", address)
	}
	return nil
}

func splitNumericPort(address string) (string, int, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return "", 0, err
	}
	n, err := strconv.Atoi(port)
	if err != nil {
		return "", 0, fmt.Errorf("invalid TCP address %q: use host:numeric-port", address)
	}
	return host, n, nil
}
