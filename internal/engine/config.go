package engine

import (
	"errors"
	"fmt"
	"reflect"
)

// Config is the state of the configuration of 1 environment: the values of
// the options and the parts of the protocol packages. C is the core type. E
// is the configuration type that embeds Config.
type Config[C, E any] struct {
	values map[reflect.Type]any
	// parts is in the order of the options.
	parts []Part[C, E]
	// upstreams is the namespace of the upstreams of the environment.
	upstreams Upstreams
}

func (c *Config[C, E]) config() *Config[C, E] { return c }

// ConfigCarrier is a type that embeds a [Config].
type ConfigCarrier[C, E any] interface {
	config() *Config[C, E]
}

// ConfigOf returns the [Config] that c embeds. c must not be nil.
func ConfigOf[C, E any](c ConfigCarrier[C, E]) *Config[C, E] { return c.config() }

// Part is the part of a protocol package in an environment. See ext.Part.
type Part[C, E any] struct {
	Key      any
	Start    func(s *C) error
	Child    func(parent, child *C)
	EndChild func(child *C)
	Validate func(cfg *E, session reflect.Type) error
}

// AddPart adds the part to the configuration. If the configuration has a part
// with the same key, AddPart keeps that part, so 2 options of 1 package can
// add the same part.
func AddPart[C, E any](c *Config[C, E], p Part[C, E]) error {
	if p.Key == nil {
		return errors.New("dokime: ext.AddPart: the key must not be nil")
	}
	if !reflect.TypeOf(p.Key).Comparable() {
		return fmt.Errorf("dokime: ext.AddPart: the key has the type %T, which is not comparable", p.Key)
	}
	for _, q := range c.parts {
		if q.Key == p.Key {
			return nil
		}
	}
	c.parts = append(c.parts, p)
	return nil
}

// Parts returns the parts of the configuration, in the order of the options.
func Parts[C, E any](c *Config[C, E]) []Part[C, E] { return c.parts }

// ConfigValue returns the value with the key. If the configuration has no
// such value, ConfigValue stores the result of init.
func ConfigValue[C, E any](c *Config[C, E], key reflect.Type, init func() any) any {
	if v, ok := c.values[key]; ok {
		return v
	}
	v := init()
	SetConfigValue(c, key, v)
	return v
}

// LookupConfigValue returns the value with the key.
func LookupConfigValue[C, E any](c *Config[C, E], key reflect.Type) (any, bool) {
	v, ok := c.values[key]
	return v, ok
}

// SetConfigValue sets the value with the key.
func SetConfigValue[C, E any](c *Config[C, E], key reflect.Type, v any) {
	if c.values == nil {
		c.values = map[reflect.Type]any{}
	}
	c.values[key] = v
}

// ConfigValues returns the values of the configuration. The environment reads
// them after the options, so the caller must not change the map.
func ConfigValues[C, E any](c *Config[C, E]) map[reflect.Type]any { return c.values }
