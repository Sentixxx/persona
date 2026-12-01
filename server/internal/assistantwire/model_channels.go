package assistantwire

import (
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	// PluginsModelChannels asks extmgr for declared live model channels and their current described specs.
	PluginsModelChannels = "plugins.model_channels"
	// MethodModelsExtensionChannelsChanged notifies assistant that an extension backing model channels changed state.
	MethodModelsExtensionChannelsChanged = "models.extension_channels_changed"
)

// ModelsExtensionChannelsChangedMethod notifies assistant of an extension lifecycle or live channel change.
var ModelsExtensionChannelsChangedMethod = buswire.Method[ModelsExtensionChannelsChangedParams, buswire.None]{
	Name: MethodModelsExtensionChannelsChanged,
}

// ExtensionChannelAvailability summarizes whether an extension model channel contribution could supply a valid spec.
type ExtensionChannelAvailability string

const (
	ExtensionChannelAvailable     ExtensionChannelAvailability = "available"
	ExtensionChannelUnchanged     ExtensionChannelAvailability = "unchanged"
	ExtensionChannelUnconfigured  ExtensionChannelAvailability = "unconfigured"
	ExtensionChannelDisabled      ExtensionChannelAvailability = "disabled"
	ExtensionChannelStopped       ExtensionChannelAvailability = "stopped"
	ExtensionChannelCrashed       ExtensionChannelAvailability = "crashed"
	ExtensionChannelUpgradeFailed ExtensionChannelAvailability = "upgrade_failed"
	ExtensionChannelRPCTimeout    ExtensionChannelAvailability = "rpc_timeout"
	ExtensionChannelInvalidSpec   ExtensionChannelAvailability = "invalid_spec"
	ExtensionChannelRemoved       ExtensionChannelAvailability = "removed"
)

// ExtensionChannelLifecycleEvent names why extmgr asked assistant to re-sync live model channels.
type ExtensionChannelLifecycleEvent string

const (
	ExtensionChannelEventInstalled      ExtensionChannelLifecycleEvent = "installed"
	ExtensionChannelEventUpgraded       ExtensionChannelLifecycleEvent = "upgraded"
	ExtensionChannelEventRolledBack     ExtensionChannelLifecycleEvent = "rolled_back"
	ExtensionChannelEventEnabled        ExtensionChannelLifecycleEvent = "enabled"
	ExtensionChannelEventDisabled       ExtensionChannelLifecycleEvent = "disabled"
	ExtensionChannelEventRemoved        ExtensionChannelLifecycleEvent = "removed"
	ExtensionChannelEventSettings       ExtensionChannelLifecycleEvent = "settings_changed"
	ExtensionChannelEventProcessRunning ExtensionChannelLifecycleEvent = "process_running"
	ExtensionChannelEventProcessStopped ExtensionChannelLifecycleEvent = "process_stopped"
	ExtensionChannelEventProcessCrashed ExtensionChannelLifecycleEvent = "process_crashed"
	ExtensionChannelEventUpgradeFailed  ExtensionChannelLifecycleEvent = "upgrade_failed"
	ExtensionChannelEventChanged        ExtensionChannelLifecycleEvent = "changed"
)

// PluginsModelChannelsParams scopes a plugins.model_channels query.
type PluginsModelChannelsParams struct {
	Extension    wireids.ExtensionID         `json:"extension,omitempty"`
	Contribution proto.ChannelContributionID `json:"contribution,omitempty"`
	Channel      string                      `json:"channel,omitempty"`
	KnownETags   map[string]string           `json:"known_etags,omitempty"`
	IncludeSpecs bool                        `json:"include_specs,omitempty"`
}

// PluginsModelChannelsResult returns the matching extension model channel descriptors.
type PluginsModelChannelsResult struct {
	Channels []ExtensionModelChannelDescriptor `json:"channels"`
}

// ExtensionModelChannelDescriptor describes one extension's model_channels contribution and its current live spec.
type ExtensionModelChannelDescriptor struct {
	Extension          wireids.ExtensionID          `json:"extension_id"`
	Version            string                       `json:"version,omitempty"`
	Contribution       proto.ChannelContributionID  `json:"contribution_id"`
	Name               string                       `json:"name"`
	Description        string                       `json:"description,omitempty"`
	DefaultChannelName string                       `json:"default_channel_name,omitempty"`
	Dynamic            bool                         `json:"dynamic,omitempty"`
	Protocols          []proto.WireProtocol         `json:"protocols,omitempty"`
	SupportsDirectAPI  bool                         `json:"supports_direct_api,omitempty"`
	Credential         *wire.ModelChannelCredential `json:"credential,omitempty"`
	ConfigKeys         []string                     `json:"config_keys,omitempty"`
	AdoptLaunchers     []string                     `json:"adopt_launchers,omitempty"`
	Availability       ExtensionChannelAvailability `json:"availability"`
	Detail             string                       `json:"detail,omitempty"`
	Spec               *ExtensionChannelSpec        `json:"spec,omitempty"`
}

// ExtensionChannelDefaultAlias is one default launcher alias suggested by an extension for a channel slot.
type ExtensionChannelDefaultAlias struct {
	Runtime       string   `json:"runtime,omitempty"`
	API           string   `json:"api,omitempty"`
	Name          string   `json:"name"`
	Model         string   `json:"model,omitempty"`
	Effort        string   `json:"effort,omitempty"`
	SmallModel    string   `json:"small_model,omitempty"`
	CompactWindow int      `json:"compact_window,omitempty"`
	Args          []string `json:"args,omitempty"`
}

// ExtensionChannelSpec is the normalized, secret-free channel specification produced by an extension.
type ExtensionChannelSpec struct {
	ETag           string                         `json:"etag,omitempty"`
	DisplayName    string                         `json:"display_name,omitempty"`
	BaseURL        string                         `json:"base_url"`
	Auth           string                         `json:"auth,omitempty"`
	Endpoints      []proto.ChannelEndpoint        `json:"endpoints"`
	ModelPolicy    *proto.ModelPolicy             `json:"model_policy,omitempty"`
	Models         []proto.ChannelModel           `json:"models,omitempty"`
	Quota          *proto.ChannelQuota            `json:"quota,omitempty"`
	DefaultAliases []ExtensionChannelDefaultAlias `json:"default_aliases,omitempty"`
}

// ModelsExtensionChannelsChangedParams is sent by extmgr to assistant when an extension's live channels may have changed.
type ModelsExtensionChannelsChangedParams struct {
	Extension    wireids.ExtensionID            `json:"extension_id"`
	Contribution proto.ChannelContributionID    `json:"contribution_id,omitempty"`
	Event        ExtensionChannelLifecycleEvent `json:"event"`
	Reason       string                         `json:"reason,omitempty"`
}

// AdoptExtensionChannelRequest activates or adopts an extension-backed live model channel, optionally folding existing
// managed launchers (including legacy kind=null launchers via replace_slots) and inheriting their sealed credentials.
type AdoptExtensionChannelRequest struct {
	ExtensionID      wireids.ExtensionID                 `json:"extension_id"`
	ContributionID   proto.ChannelContributionID         `json:"contribution_id"`
	Revision         *int64                              `json:"revision,omitempty"`
	APIKey           string                              `json:"api_key,omitempty"`
	APIKeyReference  string                              `json:"api_key_reference,omitempty"`
	Headers          string                              `json:"headers,omitempty"`
	Share            string                              `json:"share,omitempty"`
	ScopeMachines    []string                            `json:"scope_machines,omitempty"`
	Delivery         string                              `json:"delivery,omitempty"`
	Proxy            string                              `json:"proxy,omitempty"`
	NoProxy          string                              `json:"no_proxy,omitempty"`
	ReplaceLaunchers []string                            `json:"replace_launchers,omitempty"`
	ReplaceSlots     map[string]proto.ChannelReplaceSlot `json:"replace_slots,omitempty"`
}
