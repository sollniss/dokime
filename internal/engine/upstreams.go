package engine

import (
	"fmt"
	"slices"
	"strings"
)

// Upstreams is the namespace of the upstreams of an environment: the
// registered name and the aliases of each upstream. All protocols share the
// namespace. The environment keeps the open function and the other parts of
// an upstream under its registered name.
//
// Upstreams does not change after the options, so its methods take no lock.
// The methods of a nil *Upstreams find no upstream.
type Upstreams struct {
	// keys maps each registered name and each alias to the registered name.
	keys map[string]string
	// aliases holds the aliases of each registered name, in the order of the
	// options. Each registered name has an entry.
	aliases map[string][]string
}

// RegisterUpstream adds an upstream with the name and the aliases to the
// configuration. If the name or an alias already belongs to an upstream,
// RegisterUpstream returns an error.
func RegisterUpstream[C, E any](c *Config[C, E], name string, aliases []string) error {
	u := &c.upstreams
	keys := append([]string{name}, aliases...)
	for _, k := range keys {
		if prev, ok := u.keys[k]; ok {
			return fmt.Errorf("dokime: WithUpstream: %q is already registered by upstream %q", k, prev)
		}
	}
	if u.keys == nil {
		u.keys = map[string]string{}
		u.aliases = map[string][]string{}
	}
	for _, k := range keys {
		u.keys[k] = name
	}
	u.aliases[name] = slices.Clone(aliases)
	return nil
}

// ConfigUpstreams returns the upstreams of the configuration. The environment
// reads them after the options.
func ConfigUpstreams[C, E any](c *Config[C, E]) *Upstreams { return &c.upstreams }

// UpstreamsOf returns the upstreams of the environment of s, or nil.
func UpstreamsOf[C any](s *Session[C]) *Upstreams { return s.upstreams }

// Name returns the registered name of the upstream with the name or the
// alias.
func (u *Upstreams) Name(nameOrAlias string) (string, bool) {
	if u == nil {
		return "", false
	}
	name, ok := u.keys[nameOrAlias]
	return name, ok
}

// Names returns the registered names in order. Each name has its aliases in
// parentheses, for example "payments (pay, billing)". Failure messages use
// Names.
func (u *Upstreams) Names() []string {
	if u == nil {
		return []string{}
	}
	out := make([]string, 0, len(u.aliases))
	for name, aliases := range u.aliases {
		entry := name
		if len(aliases) > 0 {
			entry += " (" + strings.Join(aliases, ", ") + ")"
		}
		out = append(out, entry)
	}
	slices.Sort(out)
	return out
}

// Registered returns the registered names for a failure message: [Upstreams.Names]
// joined with commas, or "none".
func (u *Upstreams) Registered() string {
	names := u.Names()
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ", ")
}
