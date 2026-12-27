package atlas

import (
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/words"
)

// Vendor is who provides an account, a model or a resource: one the engine
// knows, or the word an installed module's connection goes by (internal/module).
// To a person or an agent the set is closed, and a provider the engine does not
// know is [VendorOther] with a name, which is display text and decides nothing.
type Vendor string

// The vendors the engine knows.
const (
	VendorAWS          Vendor = "aws"
	VendorApple        Vendor = "apple"
	VendorAnthropic    Vendor = "anthropic"
	VendorAtlassian    Vendor = "atlassian"
	VendorCloudflare   Vendor = "cloudflare"
	VendorDatadog      Vendor = "datadog"
	VendorDigitalOcean Vendor = "digitalocean"
	VendorExpo         Vendor = "expo"
	VendorGitHub       Vendor = "github"
	VendorGitLab       Vendor = "gitlab"
	VendorGitlet       Vendor = "gitlet"
	VendorGoogle       Vendor = "google"
	VendorGoogleCloud  Vendor = "google_cloud"
	VendorMeta         Vendor = "meta"
	VendorOpenAI       Vendor = "openai"
	VendorScaleway     Vendor = "scaleway"
	VendorSlack        Vendor = "slack"
	VendorXAI          Vendor = "xai"
	VendorOther        Vendor = "other"
)

// Vendors is every vendor the engine knows, [VendorOther] last.
var Vendors = []Vendor{
	VendorAWS, VendorAnthropic, VendorApple, VendorAtlassian, VendorCloudflare,
	VendorDatadog, VendorDigitalOcean, VendorExpo, VendorGitHub,
	VendorGitLab, VendorGitlet, VendorGoogle, VendorGoogleCloud, VendorMeta,
	VendorOpenAI, VendorScaleway, VendorSlack, VendorXAI, VendorOther,
}

// maxVendor bounds a vendor's word, as a module's name is bounded.
const maxVendor = 40

// Known reports whether v is one of the engine's own.
func (v Vendor) Known() bool { return slices.Contains(Vendors, v) }

// Valid reports whether v is a vendor's word.
//
// BY ITS FORM AND NEVER BY WHAT IS INSTALLED: every node replays the atlas's log,
// and one that had not read a module's package would else drop what the others
// keep.
func (v Vendor) Valid() bool {
	s := string(v)
	if s == "" || len(s) > maxVendor || s[0] < 'a' || s[0] > 'z' || strings.HasSuffix(s, "_") || strings.Contains(s, "__") {
		return false
	}
	return !strings.ContainsFunc(s, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_'
	})
}

// reservedVendors are the words no connection's account goes by: what somebody
// else's vendor is called, and the namespaces the engine mints keys under.
var reservedVendors = []string{
	string(VendorOther), GitletPrefix, EnginePrefix, ModelLLMPrefix, ToolServerPrefix, HostSSHPrefix, HostAddrPrefix,
	BrokerServerPrefix, ObjectsS3Prefix,
}

// Connectable reports whether a module's connection may be an account of v's.
func (v Vendor) Connectable() bool { return v.Valid() && !slices.Contains(reservedVendors, string(v)) }

// ReservedVendors is every word that is not [Vendor.Connectable], as a sentence
// lists them.
func ReservedVendors() string { return words.And(reservedVendors) }

// Capability is something a vendor account does for the company. "Which CDN,
// which monitoring, where does the code live" is answered by capabilities,
// never by a kind per product.
type Capability string

// The capabilities a vendor account can carry.
const (
	CapabilityChat          Capability = "chat"
	CapabilityTracker       Capability = "tracker"
	CapabilityKnowledge     Capability = "knowledge"
	CapabilityCodeHosting   Capability = "code_hosting"
	CapabilityCI            Capability = "ci"
	CapabilityMonitoring    Capability = "monitoring"
	CapabilityAlerting      Capability = "alerting"
	CapabilityDNS           Capability = "dns"
	CapabilityCDN           Capability = "cdn"
	CapabilityCompute       Capability = "compute"
	CapabilityObjectStorage Capability = "object_storage"
	CapabilityDatabase      Capability = "database"
	CapabilityEmail         Capability = "email"
	CapabilityModelAPI      Capability = "model_api"
	CapabilityAppDelivery   Capability = "app_delivery"
	CapabilityIdentity      Capability = "identity"
	CapabilityAnalytics     Capability = "analytics"
	CapabilityMonetization  Capability = "monetization"
	CapabilityAdvertising   Capability = "advertising"
)

// Capabilities is every capability.
var Capabilities = []Capability{
	CapabilityChat, CapabilityTracker, CapabilityKnowledge, CapabilityCodeHosting,
	CapabilityCI, CapabilityMonitoring, CapabilityAlerting, CapabilityDNS, CapabilityCDN,
	CapabilityCompute, CapabilityObjectStorage, CapabilityDatabase, CapabilityEmail,
	CapabilityModelAPI, CapabilityAppDelivery, CapabilityIdentity, CapabilityAnalytics, CapabilityMonetization,
	CapabilityAdvertising,
}

// Valid reports whether c is a member of the closed set.
func (c Capability) Valid() bool { return slices.Contains(Capabilities, c) }
