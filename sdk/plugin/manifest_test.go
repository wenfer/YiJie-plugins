package plugin

import "testing"

func TestValidateManifestAndPermissions(t *testing.T) {
	valid := Manifest{
		ID:              "demo-plugin",
		Name:            "Demo",
		Version:         "1.0.0",
		ContractVersion: "1.0",
		Entrypoint:      "demo-bin",
		Capabilities:    []string{"L1.ListDir", "L1.GetPlayURL"},
		Permissions: Permissions{
			NetworkDomains: []string{"api.example.com", "*.cdn.example.net"},
			ReadDirs:       []string{"/media/readonly"},
			WriteDirs:      []string{"/media/write"},
		},
	}
	if err := ValidateManifest(valid); err != nil {
		t.Fatalf("expected valid manifest: %v", err)
	}

	// Reject 0.9 contract version (FR-33)
	badVer := valid
	badVer.ContractVersion = "0.9"
	if err := ValidateManifest(badVer); err == nil {
		t.Fatalf("expected 0.9 contract rejected")
	}

	// Reject path traversal entrypoint
	badEntry := valid
	badEntry.Entrypoint = "../evil"
	if err := ValidateManifest(badEntry); err == nil {
		t.Fatalf("expected traversal entrypoint rejected")
	}

	// Permission helpers
	if err := CheckNetworkPermission(valid.Permissions, "https://sub.cdn.example.net/file.mp4"); err != nil {
		t.Fatalf("expected wildcard domain allowed: %v", err)
	}
	if err := CheckNetworkPermission(valid.Permissions, "https://evil.org/steal"); err == nil {
		t.Fatalf("expected undeclared domain denied")
	}
	if err := CheckPathPermission(valid.Permissions, "/media/readonly/a.mkv", false); err != nil {
		t.Fatalf("expected read dir allowed: %v", err)
	}
	if err := CheckPathPermission(valid.Permissions, "/etc/passwd", false); err == nil {
		t.Fatalf("expected undeclared path denied")
	}

	// V0.3 L2 contract 1.1 + HasCapability helper (FR-38)
	l2Valid := valid
	l2Valid.ContractVersion = "1.1"
	l2Valid.Capabilities = append(l2Valid.Capabilities, "L2.Search", "L2.AddOffline", "L2.Download", "L2.TaskStatus")
	if err := ValidateManifest(l2Valid); err != nil {
		t.Fatalf("expected 1.1 L2 manifest valid: %v", err)
	}
	if !HasCapability(l2Valid.Capabilities, "l2.search") || HasCapability(valid.Capabilities, "L2.Search") {
		t.Fatalf("unexpected HasCapability evaluation")
	}
	badFuture := valid
	badFuture.ContractVersion = "9.0"
	if err := ValidateManifest(badFuture); err == nil {
		t.Fatalf("expected unsupported future contract rejected")
	}
}
