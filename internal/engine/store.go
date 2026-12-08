package engine

import "iter"

// StoreSetting is a setting of a store that only 1 option can set.
type StoreSetting string

// The settings of a store.
const (
	SettingName     StoreSetting = "name"
	SettingOpen     StoreSetting = "open function"
	SettingFork     StoreSetting = "fork function"
	SettingDialect  StoreSetting = "dialect"
	SettingRecorder StoreSetting = "statement recorder"
)

// StoreSettings holds the name of the option that set each setting of 1
// store, or "". dokime.StoreConfig embeds it, so package ext reads it with
// [StoreSettingsOf]. The fields and the methods are unexported, so they add
// nothing to the API of dokime.StoreConfig.
type StoreSettings struct {
	name     string
	open     string
	fork     string
	dialect  string
	recorder string
}

func (s *StoreSettings) storeSettings() *StoreSettings { return s }

// field returns the field of the setting.
func (s *StoreSettings) field(setting StoreSetting) *string {
	switch setting {
	case SettingName:
		return &s.name
	case SettingOpen:
		return &s.open
	case SettingFork:
		return &s.fork
	case SettingDialect:
		return &s.dialect
	case SettingRecorder:
		return &s.recorder
	}
	panic("engine: unknown store setting " + string(setting))
}

// StoreSettingsCarrier is a type that embeds [StoreSettings].
type StoreSettingsCarrier interface {
	storeSettings() *StoreSettings
}

// ClaimStoreSetting records that the option sets the setting of c. If an
// option already set the setting, ClaimStoreSetting keeps that option, returns
// its name, and returns false.
func ClaimStoreSetting(c StoreSettingsCarrier, setting StoreSetting, option string) (string, bool) {
	f := c.storeSettings().field(setting)
	if *f != "" {
		return *f, false
	}
	*f = option
	return "", true
}

// StoreSettingsOf returns an iterator over the settings of c that an option
// set, with the name of that option. The order is the order of the fields of
// [StoreSettings].
func StoreSettingsOf(c StoreSettingsCarrier) iter.Seq2[StoreSetting, string] {
	s := *c.storeSettings()
	return func(yield func(StoreSetting, string) bool) {
		for _, e := range [...]struct {
			setting StoreSetting
			option  string
		}{
			{SettingName, s.name},
			{SettingOpen, s.open},
			{SettingFork, s.fork},
			{SettingDialect, s.dialect},
			{SettingRecorder, s.recorder},
		} {
			if e.option != "" && !yield(e.setting, e.option) {
				return
			}
		}
	}
}
