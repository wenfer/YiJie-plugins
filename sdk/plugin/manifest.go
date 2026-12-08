package plugin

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

const CurrentContractVersion = "1.0"

// SupportedContracts defines contract version compatibility table (FR-33 / FR-38 / RK-V4-03).
// 1.0 = V0.1 L1 baseline; 1.1 = V0.3 L1+L2; 1.2 = V0.3 RC sandbox-aware contract.
var SupportedContracts = map[string]bool{
	"1.0": true,
	"1.1": true,
	"1.2": true,
}

// HasCapability returns true if capabilities contains the named L1 or L2 capability.
func HasCapability(capabilities []string, target string) bool {
	for _, c := range capabilities {
		if strings.EqualFold(strings.TrimSpace(c), strings.TrimSpace(target)) {
			return true
		}
	}
	return false
}

type ConfigField struct {
	Key         string   `json:"key"`
	Label       string   `json:"label"`
	Type        string   `json:"type"` // "string", "secret", "bool", "number", "dir", "remote_dir", "select"
	Required    bool     `json:"required"`
	Default     string   `json:"default,omitempty"`
	Description string   `json:"description,omitempty"`
	Options     []string `json:"options,omitempty"`     // optional choices for "select" fields
	AuthMethod  string   `json:"auth_method,omitempty"` // optional helper such as "qrcode"
}

type Permissions struct {
	NetworkDomains []string `json:"network_domains,omitempty"`
	ReadDirs       []string `json:"read_dirs,omitempty"`
	WriteDirs      []string `json:"write_dirs,omitempty"`
}

// SandboxMeta declares sandbox expectations for V0.3 RC (DEC-12 / RK-V4-03).
type SandboxMeta struct {
	RequireOutboundProxy bool `json:"require_outbound_proxy,omitempty"`
	AllowDegraded        bool `json:"allow_degraded,omitempty"`
}

// Manifest declares plugin identity, contract version, capabilities, config schema, and permissions (FR-33).
type Manifest struct {
	ID              string        `json:"id"`
	Name            string        `json:"name"`
	Version         string        `json:"version"`
	ContractVersion string        `json:"contract_version"`
	Entrypoint      string        `json:"entrypoint"`
	Description     string        `json:"description,omitempty"`
	Capabilities    []string      `json:"capabilities"`
	ConfigSchema    []ConfigField `json:"config_schema,omitempty"`
	Permissions     Permissions   `json:"permissions"`
	Sandbox         *SandboxMeta  `json:"sandbox,omitempty"`
}

var idRe = regexp.MustCompile(`^[a-z0-9][a-z0-9\-_.]{1,62}$`)

// ValidateManifest validates required fields, ID format, and contract version compatibility (FR-33).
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
	if !SupportedContracts[strings.TrimSpace(m.ContractVersion)] {
		return fmt.Errorf("unsupported contract_version %q (core requires %s)", m.ContractVersion, CurrentContractVersion)
	}
	if strings.TrimSpace(m.Entrypoint) == "" || strings.Contains(m.Entrypoint, "..") || filepath.IsAbs(m.Entrypoint) {
		return fmt.Errorf("invalid entrypoint %q", m.Entrypoint)
	}
	if len(m.Capabilities) == 0 {
		return errors.New("manifest must declare at least one capability (e.g. L1.ListDir, L1.GetPlayURL)")
	}
	return nil
}

// CheckNetworkPermission enforces manifest network domain allowlist in the SDK runtime helper (FR-33 / SEC-03).
func CheckNetworkPermission(perms Permissions, targetURL string) error {
	u, err := url.Parse(targetURL)
	if err != nil {
		return fmt.Errorf("invalid url: %w", err)
	}
	host := strings.ToLower(u.Hostname())
	for _, allowed := range perms.NetworkDomains {
		a := strings.ToLower(strings.TrimSpace(allowed))
		if a == "" {
			continue
		}
		if a == "*" || a == host || (strings.HasPrefix(a, "*.") && strings.HasSuffix(host, a[1:])) {
			return nil
		}
	}
	return fmt.Errorf("network access to %q denied by manifest permissions", host)
}

// CheckPathPermission enforces manifest read/write directory allowlist in the SDK runtime helper.
func CheckPathPermission(perms Permissions, targetPath string, write bool) error {
	clean := filepath.Clean(targetPath)
	dirs := perms.ReadDirs
	if write {
		dirs = perms.WriteDirs
	}
	for _, d := range dirs {
		cd := filepath.Clean(d)
		rel, err := filepath.Rel(cd, clean)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, "../") {
			return nil
		}
	}
	return fmt.Errorf("filesystem access to %q (write=%v) denied by manifest permissions", clean, write)
}

// jsonCodec registers an official gRPC JSON codec so plugins work over HTTP/2 gRPC cleanly.
type jsonCodec struct{}

func (jsonCodec) Name() string               { return "json" }
func (jsonCodec) Marshal(v any) ([]byte, error) { return json.Marshal(v) }
func (jsonCodec) Unmarshal(data []byte, v any) error {
	return json.Unmarshal(data, v)
}

func init() {
	encoding.RegisterCodec(jsonCodec{})
}
