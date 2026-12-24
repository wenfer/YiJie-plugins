package pluginv2

import (
	"testing"
)

func validV2Manifest() Manifest {
	return Manifest{
		ID:              "demo-v2-plugin",
		Name:            "Demo v2 Plugin",
		Version:         "2.0.0",
		ContractVersion: ContractVersion,
		Entrypoint:      "demo-v2-plugin",
		Description:     "Four-slot test manifest",
		Capabilities: []string{
			CapabilityCatalog,
			CapabilityStorage,
			CapabilityResolver,
			CapabilityTransfer,
			CapabilityArtwork,
			CapabilityQRAuth,
		},
		ConfigSchema: []ConfigField{
			{Key: "base_url", Label: "Base URL", Type: "string", Required: true, Default: "https://api.example.com"},
			{Key: "token", Label: "Token", Type: "secret", Required: false},
		},
		Permissions: Permissions{
			NetworkDomains: []string{"api.example.com", "*.cdn.example.net"},
			ReadPaths:      []string{"/media/readonly"},
			WritePaths:     []string{"/media/write"},
			ResourceLimits: &ResourceLimits{
				MaxMemoryMB:  256,
				MaxCPUMilli:  500,
				MaxOpenFiles: 256,
				MaxPids:      64,
			},
		},
		Sandbox: &SandboxMeta{
			RequireOutboundProxy: true,
		},
	}
}

func TestValidateManifestStrictV2(t *testing.T) {
	base := validV2Manifest()
	if err := ValidateManifest(base); err != nil {
		t.Fatalf("expected valid v2 manifest: %v", err)
	}

	// Must reject all legacy v1 and non-2.0 contract versions.
	for _, badVer := range []string{"", "0.9", "1.0", "1.1", "1.2", "2.1", "3.0"} {
		m := base
		m.ContractVersion = badVer
		if err := ValidateManifest(m); err == nil {
			t.Fatalf("expected contract_version %q to be rejected", badVer)
		}
	}

	// Must reject legacy v1 capabilities and unknown capabilities.
	badCapSets := [][]string{
		nil,
		{},
		{"L1.ListDir"},
		{"L1.GetPlayURL"},
		{"L2.Search"},
		{"storage", "unknown"},
		{"storage", "storage"},
		{CapabilityQRAuth}, // auth.qrcode alone without a functional slot
	}
	for i, caps := range badCapSets {
		m := base
		m.Capabilities = caps
		if err := ValidateManifest(m); err == nil {
			t.Fatalf("case %d: expected capabilities %v to be rejected", i, caps)
		}
	}

	// Single functional slot (with or without auth.qrcode) is valid.
	for _, caps := range [][]string{
		{CapabilityCatalog},
		{CapabilityStorage},
		{CapabilityResolver},
		{CapabilityTransfer},
		{CapabilityArtwork},
		{CapabilityStorage, CapabilityQRAuth},
	} {
		m := base
		m.Capabilities = caps
		if err := ValidateManifest(m); err != nil {
			t.Fatalf("expected capabilities %v valid: %v", caps, err)
		}
	}

	// Invalid IDs, entrypoints, config schemas, and permissions.
	invalidManifests := []struct {
		name string
		fn   func(*Manifest)
	}{
		{"invalid_id", func(m *Manifest) { m.ID = "INVALID_ID" }},
		{"empty_name", func(m *Manifest) { m.Name = " " }},
		{"empty_version", func(m *Manifest) { m.Version = "" }},
		{"traversal_entrypoint", func(m *Manifest) { m.Entrypoint = "../evil" }},
		{"abs_entrypoint", func(m *Manifest) { m.Entrypoint = "/usr/bin/evil" }},
		{"duplicate_config_key", func(m *Manifest) {
			m.ConfigSchema = []ConfigField{
				{Key: "k1", Type: "string"},
				{Key: "k1", Type: "secret"},
			}
		}},
		{"missing_config_type", func(m *Manifest) {
			m.ConfigSchema = []ConfigField{{Key: "k1"}}
		}},
		{"domain_with_scheme", func(m *Manifest) {
			m.Permissions.NetworkDomains = []string{"https://api.example.com"}
		}},
		{"domain_bad_wildcard", func(m *Manifest) {
			m.Permissions.NetworkDomains = []string{"foo.*.example.com"}
		}},
		{"relative_read_path", func(m *Manifest) {
			m.Permissions.ReadPaths = []string{"relative/path"}
		}},
		{"traversal_write_path", func(m *Manifest) {
			m.Permissions.WritePaths = []string{"/media/../etc"}
		}},
		{"negative_pids", func(m *Manifest) {
			m.Permissions.ResourceLimits = &ResourceLimits{MaxPids: -1}
		}},
	}
	for _, tc := range invalidManifests {
		t.Run(tc.name, func(t *testing.T) {
			m := validV2Manifest()
			tc.fn(&m)
			if err := ValidateManifest(m); err == nil {
				t.Fatalf("expected validation error for %s", tc.name)
			}
		})
	}
}

func TestCapabilityAndPermissionHelpers(t *testing.T) {
	caps := []string{CapabilityStorage, CapabilityTransfer}
	if !HasCapability(caps, "STORAGE") || !HasCapability(caps, CapabilityTransfer) {
		t.Fatalf("expected HasCapability match")
	}
	if HasCapability(caps, CapabilityCatalog) || HasCapability(caps, "") {
		t.Fatalf("unexpected HasCapability match")
	}
	if !IsKnownCapability(CapabilityResolver) || IsKnownCapability("L1.ListDir") {
		t.Fatalf("unexpected IsKnownCapability result")
	}

	perms := Permissions{
		NetworkDomains: []string{"api.example.com", "*.cdn.example.net"},
		ReadPaths:      []string{"/media/readonly"},
		WritePaths:     []string{"/media/write"},
	}
	if err := CheckNetworkPermission(perms, "https://api.example.com/v2/items"); err != nil {
		t.Fatalf("expected exact domain allowed: %v", err)
	}
	if err := CheckNetworkPermission(perms, "https://edge1.cdn.example.net/video.mkv"); err != nil {
		t.Fatalf("expected wildcard subdomain allowed: %v", err)
	}
	if err := CheckNetworkPermission(perms, "https://cdn.example.net/video.mkv"); err == nil {
		t.Fatalf("expected bare apex not to match *.cdn.example.net")
	}
	if err := CheckNetworkPermission(perms, "https://evilcdn.example.net/video.mkv"); err == nil {
		t.Fatalf("expected lookalike domain denied")
	}
	if err := CheckNetworkPermission(perms, "file:///etc/passwd"); err == nil {
		t.Fatalf("expected non-http scheme denied")
	}

	wildPerms := Permissions{NetworkDomains: []string{"*"}}
	if err := CheckNetworkPermission(wildPerms, "http://any.host.invalid/x"); err != nil {
		t.Fatalf("expected wildcard * allowed: %v", err)
	}

	if err := CheckPathPermission(perms, "/media/readonly/sub/a.mkv", false); err != nil {
		t.Fatalf("expected read path allowed: %v", err)
	}
	if err := CheckPathPermission(perms, "/media/readonly/a.mkv", true); err == nil {
		t.Fatalf("expected write to read-only path denied")
	}
	if err := CheckPathPermission(perms, "/media/write/out.mkv", true); err != nil {
		t.Fatalf("expected write path allowed: %v", err)
	}
	if err := CheckPathPermission(perms, "/media/write/../etc/passwd", true); err == nil {
		t.Fatalf("expected traversal path denied")
	}
	if err := CheckPathPermission(perms, "relative/file.mkv", false); err == nil {
		t.Fatalf("expected relative path denied")
	}
}

func TestTransferSchemesValidationAndMatching(t *testing.T) {
	m := validV2Manifest()
	m.Capabilities = []string{CapabilityTransfer}
	m.TransferSchemes = []string{"magnet", "torrent+base64", "https"}
	if err := ValidateManifest(m); err != nil {
		t.Fatalf("expected valid transfer_schemes manifest, got %v", err)
	}

	dupM := m
	dupM.TransferSchemes = []string{"magnet", "MAGNET"}
	if err := ValidateManifest(dupM); err == nil {
		t.Fatalf("expected duplicate transfer_schemes rejected")
	}

	badM := m
	badM.TransferSchemes = []string{"bad scheme"}
	if err := ValidateManifest(badM); err == nil {
		t.Fatalf("expected invalid transfer_schemes entry rejected")
	}

	cases := []struct {
		token string
		want  string
	}{
		{"magnet:?xt=urn:btih:abc", "magnet"},
		{"torrent+base64:AAAA", "torrent+base64"},
		{"HTTPS://example.com/file.mkv", "https"},
		{"ed2k://|file|a.mkv|1|2|/", "ed2k"},
		{"tok_opaque_123", ""},
		{"", ""},
	}
	for _, tc := range cases {
		if got := ExtractResourceTokenScheme(tc.token); got != tc.want {
			t.Fatalf("ExtractResourceTokenScheme(%q) = %q, want %q", tc.token, got, tc.want)
		}
	}

	if !SupportsTransferScheme(nil, "torrent+base64") {
		t.Fatalf("empty declared schemes should act as wildcard")
	}
	if !SupportsTransferScheme([]string{"magnet", "torrent+base64"}, "torrent+base64") {
		t.Fatalf("expected exact scheme match")
	}
	if SupportsTransferScheme([]string{"magnet", "ed2k"}, "torrent+base64") {
		t.Fatalf("expected unsupported scheme rejected")
	}
	if !SupportsTransferScheme([]string{"*"}, "thunder") {
		t.Fatalf("expected wildcard scheme match")
	}
}

func TestNormalizePlaybackMode(t *testing.T) {
	cases := []struct {
		raw             string
		allowTranscoded bool
		defaultMode     string
		want            string
	}{
		{"", true, DeliveryModeRedirect, DeliveryModeRedirect},
		{"  ", false, DeliveryModeProxy, DeliveryModeProxy},
		{PlaybackModeLabelRedirect, true, DeliveryModeProxy, DeliveryModeRedirect},
		{"直链播放", true, DeliveryModeProxy, DeliveryModeRedirect},
		{"直连", false, DeliveryModeProxy, DeliveryModeRedirect},
		{"REDIRECT", true, DeliveryModeProxy, DeliveryModeRedirect},
		{PlaybackModeLabelProxy, true, DeliveryModeRedirect, DeliveryModeProxy},
		{"服务端代理", false, DeliveryModeRedirect, DeliveryModeProxy},
		{"代理", false, DeliveryModeRedirect, DeliveryModeProxy},
		{" Proxy ", false, DeliveryModeRedirect, DeliveryModeProxy},
		{PlaybackModeLabelTranscoded, true, DeliveryModeRedirect, StreamKindTranscoded},
		{"云端转码流", true, DeliveryModeRedirect, StreamKindTranscoded},
		{"TRANSCODED", true, DeliveryModeRedirect, StreamKindTranscoded},
		{PlaybackModeLabelTranscoded, false, DeliveryModeRedirect, DeliveryModeRedirect},
		{"transcoded", false, DeliveryModeProxy, DeliveryModeProxy},
		{"unknown", true, DeliveryModeProxy, DeliveryModeProxy},
	}
	for _, tc := range cases {
		if got := NormalizePlaybackMode(tc.raw, tc.allowTranscoded, tc.defaultMode); got != tc.want {
			t.Errorf("NormalizePlaybackMode(%q, %v, %q) = %q, want %q", tc.raw, tc.allowTranscoded, tc.defaultMode, got, tc.want)
		}
	}
}
