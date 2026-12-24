package pluginv2

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"

	"google.golang.org/grpc/encoding"
)

const (
	// ContractVersion is the sole supported contract version for yijie.plugin.v2.
	ContractVersion = "2.0"

	// Orthogonal capability slot constants.
	CapabilityCatalog  = "catalog"
	CapabilityStorage  = "storage"
	CapabilityResolver = "resolver"
	CapabilityTransfer = "transfer"
	CapabilityArtwork  = "artwork"
	CapabilityQRAuth   = "auth.qrcode"
)

var knownCapabilities = map[string]bool{
	CapabilityCatalog:  true,
	CapabilityStorage:  true,
	CapabilityResolver: true,
	CapabilityTransfer: true,
	CapabilityArtwork:  true,
	CapabilityQRAuth:   true,
}

var functionalCapabilities = map[string]bool{
	CapabilityCatalog:  true,
	CapabilityStorage:  true,
	CapabilityResolver: true,
	CapabilityTransfer: true,
	CapabilityArtwork:  true,
}

// IsKnownCapability reports whether capName is a valid yijie.plugin.v2 capability.
func IsKnownCapability(capName string) bool {
	return knownCapabilities[strings.ToLower(strings.TrimSpace(capName))]
}

// HasCapability reports whether capabilities contains target (case-insensitive).
func HasCapability(capabilities []string, target string) bool {
	want := strings.ToLower(strings.TrimSpace(target))
	if want == "" {
		return false
	}
	for _, c := range capabilities {
		if strings.ToLower(strings.TrimSpace(c)) == want {
			return true
		}
	}
	return false
}

// ConfigField describes a single plugin configuration item rendered by the Console UI.
type ConfigField struct {
	Key         string   `json:"key"`
	Label       string   `json:"label"`
	Type        string   `json:"type"` // "string", "secret", "bool", "number", "dir", "remote_dir", "select"
	Required    bool     `json:"required"`
	Default     string   `json:"default,omitempty"`
	Description string   `json:"description,omitempty"`
	Options     []string `json:"options,omitempty"`
	AuthMethod  string   `json:"auth_method,omitempty"` // e.g. "qrcode"
}

// ResourceLimits declares optional OS sandbox ceilings for a plugin process.
type ResourceLimits struct {
	MaxMemoryMB  uint64 `json:"max_memory_mb,omitempty"`
	MaxCPUMilli  uint32 `json:"max_cpu_milli,omitempty"` // 1000 = 1 full CPU core
	MaxOpenFiles uint64 `json:"max_open_files,omitempty"`
	MaxPids      int    `json:"max_pids,omitempty"`
}

// Permissions declares least-privilege network, filesystem, and resource boundaries enforced by the sandbox.
type Permissions struct {
	NetworkDomains []string        `json:"network_domains,omitempty"`
	ReadPaths      []string        `json:"read_paths,omitempty"`
	WritePaths     []string        `json:"write_paths,omitempty"`
	ResourceLimits *ResourceLimits `json:"resource_limits,omitempty"`
}

// SandboxMeta declares plugin expectations for the core Linux 5-layer OS sandbox.
type SandboxMeta struct {
	RequireOutboundProxy bool `json:"require_outbound_proxy,omitempty"`
	AllowDegraded        bool `json:"allow_degraded,omitempty"`
}

// Manifest declares plugin identity, strict v2 contract version, capability slots, config schema, and sandbox permissions.
type Manifest struct {
	ID              string        `json:"id"`
	Name            string        `json:"name"`
	Version         string        `json:"version"`
	ContractVersion string        `json:"contract_version"`
	Entrypoint      string        `json:"entrypoint"`
	Description     string        `json:"description,omitempty"`
	Capabilities    []string      `json:"capabilities"`
	TransferSchemes []string      `json:"transfer_schemes,omitempty"`
	ConfigSchema    []ConfigField `json:"config_schema,omitempty"`
	Permissions     Permissions   `json:"permissions"`
	Sandbox         *SandboxMeta  `json:"sandbox,omitempty"`
}

var (
	idRe             = regexp.MustCompile(`^[a-z0-9][a-z0-9\-_.]{1,62}$`)
	transferSchemeRe = regexp.MustCompile(`^[a-z][a-z0-9+.\-]{0,31}$`)
)

// ValidateManifest strictly validates a yijie.plugin.v2 manifest.
func ValidateManifest(m Manifest) error {
	if !idRe.MatchString(m.ID) {
		return fmt.Errorf("invalid plugin id %q: must match ^[a-z0-9][a-z0-9\\-_.]{1,62}$", m.ID)
	}
	if strings.TrimSpace(m.Name) == "" {
		return errors.New("manifest missing name")
	}
	if strings.TrimSpace(m.Version) == "" {
		return errors.New("manifest missing version")
	}
	if strings.TrimSpace(m.ContractVersion) != ContractVersion {
		return fmt.Errorf("unsupported contract_version %q (yijie.plugin.v2 requires %q)", m.ContractVersion, ContractVersion)
	}
	entry := strings.TrimSpace(m.Entrypoint)
	if entry == "" || strings.Contains(entry, "..") || strings.Contains(entry, "\\") || filepath.IsAbs(entry) || strings.HasPrefix(entry, "/") {
		return fmt.Errorf("invalid entrypoint %q", m.Entrypoint)
	}
	if len(m.Capabilities) == 0 {
		return errors.New("manifest must declare at least one capability slot (catalog, storage, resolver, transfer, artwork)")
	}

	seenCaps := make(map[string]bool, len(m.Capabilities))
	hasFunctionalSlot := false
	for _, rawCap := range m.Capabilities {
		c := strings.ToLower(strings.TrimSpace(rawCap))
		if !knownCapabilities[c] {
			return fmt.Errorf("unknown or unsupported capability %q (allowed: catalog, storage, resolver, transfer, artwork, auth.qrcode)", rawCap)
		}
		if seenCaps[c] {
			return fmt.Errorf("duplicate capability %q in manifest", rawCap)
		}
		seenCaps[c] = true
		if functionalCapabilities[c] {
			hasFunctionalSlot = true
		}
	}
	if !hasFunctionalSlot {
		return errors.New("manifest must declare at least one functional slot (catalog, storage, resolver, transfer, artwork)")
	}

	seenSchemes := make(map[string]bool, len(m.TransferSchemes))
	for _, rawScheme := range m.TransferSchemes {
		s := strings.ToLower(strings.TrimSpace(rawScheme))
		if s == "" {
			return errors.New("transfer_schemes contains empty entry")
		}
		if s != "*" && !transferSchemeRe.MatchString(s) {
			return fmt.Errorf("invalid transfer_schemes entry %q", rawScheme)
		}
		if seenSchemes[s] {
			return fmt.Errorf("duplicate transfer_schemes entry %q", rawScheme)
		}
		seenSchemes[s] = true
	}

	seenKeys := make(map[string]bool, len(m.ConfigSchema))
	for _, f := range m.ConfigSchema {
		k := strings.TrimSpace(f.Key)
		if k == "" {
			return errors.New("config_schema field missing key")
		}
		if seenKeys[k] {
			return fmt.Errorf("duplicate config_schema key %q", k)
		}
		seenKeys[k] = true
		if strings.TrimSpace(f.Type) == "" {
			return fmt.Errorf("config_schema field %q missing type", k)
		}
	}

	if err := validatePermissions(m.Permissions); err != nil {
		return err
	}
	return nil
}

// ExtractResourceTokenScheme parses the normalized lowercase protocol prefix from a ResourceToken
// (e.g. "magnet:?..." -> "magnet", "torrent+base64:..." -> "torrent+base64", "https://..." -> "https").
func ExtractResourceTokenScheme(token string) string {
	trimmed := strings.TrimSpace(token)
	idx := strings.IndexByte(trimmed, ':')
	if idx <= 0 {
		return ""
	}
	scheme := strings.ToLower(strings.TrimSpace(trimmed[:idx]))
	if !transferSchemeRe.MatchString(scheme) {
		return ""
	}
	return scheme
}

// SupportsTransferScheme checks whether a plugin declaring transferSchemes supports the given scheme.
// Empty declared slices and empty schemes are treated as wildcard matches for backward compatibility.
func SupportsTransferScheme(transferSchemes []string, scheme string) bool {
	if len(transferSchemes) == 0 {
		return true
	}
	s := strings.ToLower(strings.TrimSpace(scheme))
	if s == "" {
		return true
	}
	for _, raw := range transferSchemes {
		cand := strings.ToLower(strings.TrimSpace(raw))
		if cand == "*" || cand == s {
			return true
		}
	}
	return false
}

// NormalizePlaybackMode normalizes a ConfigSchema or PreferredMode value (including Chinese labels
// and legacy English identifiers) to the canonical DeliveryMode / StreamKind protocol constant.
func NormalizePlaybackMode(raw string, allowTranscoded bool, defaultMode string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case DeliveryModeRedirect, PlaybackModeLabelRedirect, "直链播放", "直连":
		return DeliveryModeRedirect
	case DeliveryModeProxy, PlaybackModeLabelProxy, "服务端代理", "代理":
		return DeliveryModeProxy
	case StreamKindTranscoded, PlaybackModeLabelTranscoded, "云端转码流":
		if allowTranscoded {
			return StreamKindTranscoded
		}
		return defaultMode
	default:
		return defaultMode
	}
}

func validatePermissions(p Permissions) error {
	for _, rawDomain := range p.NetworkDomains {
		d := strings.ToLower(strings.TrimSpace(rawDomain))
		if d == "" {
			return errors.New("permissions.network_domains contains empty entry")
		}
		if strings.ContainsAny(d, " \t\r\n/") || strings.Contains(d, "://") {
			return fmt.Errorf("invalid network domain %q: must be host or *.domain", rawDomain)
		}
		if d != "*" {
			if strings.HasPrefix(d, "*.") {
				suffix := strings.TrimPrefix(d, "*.")
				if suffix == "" || strings.Contains(suffix, "*") || strings.HasPrefix(suffix, ".") || strings.HasSuffix(suffix, ".") {
					return fmt.Errorf("invalid wildcard network domain %q", rawDomain)
				}
			} else if strings.Contains(d, "*") {
				return fmt.Errorf("invalid wildcard network domain %q", rawDomain)
			}
		}
	}
	for _, rp := range p.ReadPaths {
		if err := validatePermissionPath("read_paths", rp); err != nil {
			return err
		}
	}
	for _, wp := range p.WritePaths {
		if err := validatePermissionPath("write_paths", wp); err != nil {
			return err
		}
	}
	if p.ResourceLimits != nil {
		if p.ResourceLimits.MaxPids < 0 {
			return fmt.Errorf("invalid permissions.resource_limits.max_pids %d: must be >= 0", p.ResourceLimits.MaxPids)
		}
	}
	return nil
}

func validatePermissionPath(field, rawPath string) error {
	p := strings.TrimSpace(rawPath)
	if p == "" {
		return fmt.Errorf("permissions.%s contains empty path", field)
	}
	if !strings.HasPrefix(p, "/") {
		return fmt.Errorf("permissions.%s entry %q must be an absolute path", field, rawPath)
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return fmt.Errorf("permissions.%s entry %q must not contain '..'", field, rawPath)
		}
	}
	return nil
}

// CheckNetworkPermission enforces manifest network_domains allowlist in SDK helpers.
func CheckNetworkPermission(perms Permissions, targetURL string) error {
	u, err := url.Parse(strings.TrimSpace(targetURL))
	if err != nil {
		return fmt.Errorf("invalid url: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("network access to scheme %q denied", u.Scheme)
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" {
		return errors.New("invalid url: missing host")
	}
	for _, allowed := range perms.NetworkDomains {
		a := strings.ToLower(strings.TrimSpace(allowed))
		if a == "" {
			continue
		}
		if a == "*" || a == host {
			return nil
		}
		if strings.HasPrefix(a, "*.") {
			suffix := a[1:] // ".example.com"
			if len(host) > len(suffix) && strings.HasSuffix(host, suffix) {
				return nil
			}
		}
	}
	return fmt.Errorf("network access to %q denied by manifest permissions", host)
}

// CheckPathPermission enforces manifest read_paths / write_paths allowlist in SDK helpers.
func CheckPathPermission(perms Permissions, targetPath string, write bool) error {
	if !strings.HasPrefix(strings.TrimSpace(targetPath), "/") {
		return fmt.Errorf("filesystem access to non-absolute path %q denied", targetPath)
	}
	clean := filepath.Clean(targetPath)
	dirs := perms.ReadPaths
	if write {
		dirs = perms.WritePaths
	}
	for _, d := range dirs {
		cd := filepath.Clean(strings.TrimSpace(d))
		if cd == "" || !strings.HasPrefix(cd, "/") {
			continue
		}
		rel, err := filepath.Rel(cd, clean)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, "../") {
			return nil
		}
	}
	return fmt.Errorf("filesystem access to %q (write=%v) denied by manifest permissions", clean, write)
}

// jsonCodec registers the gRPC JSON codec so plugins communicate cleanly over HTTP/2 gRPC on UDS.
type jsonCodec struct{}

func (jsonCodec) Name() string                  { return "json" }
func (jsonCodec) Marshal(v any) ([]byte, error) { return json.Marshal(v) }
func (jsonCodec) Unmarshal(data []byte, v any) error {
	return json.Unmarshal(data, v)
}

func init() {
	encoding.RegisterCodec(jsonCodec{})
}
