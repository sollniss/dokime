package dokime

import (
	"errors"
	"slices"

	"github.com/sollniss/dokime/internal/engine"
)

// NameOption is the value that [WithName] returns. It implements
// [StoreOption] and [UpstreamOption]. 2 values with the same name are equal.
type NameOption struct {
	name string
}

// WithName sets the name of a store or of an upstream. For a store, the name
// separates 2 or more stores of the same type. [Core.Store] without a name
// also finds a store with a name, if it is the only store of its type. For an
// HTTP upstream, the host stays valid as an alias. For an upstream of
// [WithUpstream], WithName replaces the name argument.
func WithName(name string) NameOption { return NameOption{name: name} }

// ApplyUpstream implements [UpstreamOption].
func (n NameOption) ApplyUpstream(c *UpstreamConfig) error {
	c.cfg.name = n.name
	return nil
}

// ApplyStore implements [StoreOption].
func (n NameOption) ApplyStore(c *StoreConfig) error {
	if err := c.claim(engine.SettingName, "WithName"); err != nil {
		return err
	}
	c.cfg.name = n.name
	return nil
}

// AliasesOption is the value that [WithAliases] returns. It implements
// [UpstreamOption].
type AliasesOption struct {
	aliases []string
}

// WithAliases registers more names for an upstream. [Core.Upstream]
// and [github.com/sollniss/dokime/httpenv.UpstreamFor] resolve each of these
// names. If another upstream already uses an alias, the function that creates
// the environment returns an error.
//
// An HTTP upstream always has its host as an alias. WithAliases adds names to
// it.
func WithAliases(aliases ...string) AliasesOption { return AliasesOption{aliases: aliases} }

// ApplyUpstream implements [UpstreamOption].
func (a AliasesOption) ApplyUpstream(c *UpstreamConfig) error {
	if slices.Contains(a.aliases, "") {
		return errors.New("dokime: WithAliases: alias must not be empty")
	}
	c.cfg.aliases = append(c.cfg.aliases, a.aliases...)
	return nil
}
