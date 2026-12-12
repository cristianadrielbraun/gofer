package models

// Groups of settings on System → Configuration.
const (
	ConfigGroupServer          = "server"
	ConfigGroupNetwork         = "network"
	ConfigGroupCapacity        = "capacity"
	ConfigGroupFeatures        = "features"
	ConfigGroupProviders       = "providers"
	ConfigGroupTroubleshooting = "troubleshooting"
)

// ConfigGroups are the groups, in the order the page shows them.
var ConfigGroups = []string{ConfigGroupServer, ConfigGroupNetwork, ConfigGroupCapacity, ConfigGroupFeatures, ConfigGroupProviders, ConfigGroupTroubleshooting}

// Words a setting's value can be, instead of a literal value. The page
// says them in the reader's language.
const (
	ConfigValueSet        = "set"
	ConfigValueNotSet     = "not_set"
	ConfigValueOn         = "on"
	ConfigValueOff        = "off"
	ConfigValueAnyNetwork = "any_network"
	ConfigValueBuiltIn    = "built_in"
	ConfigValueGenerated  = "generated"
	ConfigValueNone       = "none"
	ConfigValueUnused     = "unused"
)

// ConfigSetting is one environment variable as System → Configuration shows
// it: the value in effect when Gofer started, and whether the environment
// set it or it is Gofer's default.
type ConfigSetting struct {
	Name  string
	Group string
	// Value is the value in effect, or empty when Word says it instead.
	// A secret's value is never kept: Word is set or not_set.
	Value string
	Word  string
	// FromEnvironment says the environment set it; otherwise the value is
	// Gofer's default, or worked out from other settings.
	FromEnvironment bool
}
