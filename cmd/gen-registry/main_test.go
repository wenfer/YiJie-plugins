package main

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wenfer/YiJie-plugins/sdk/pluginv2"
)

func buildTestPluginArchive(t *testing.T, dir, filename string, manifest pluginv2.Manifest) (string, int64) {
	t.Helper()
	fullPath := filepath.Join(dir, filename)
	f, err := os.Create(fullPath)
	if err != nil {
		t.Fatalf("create archive %s: %v", filename, err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)

	rawManifest, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	if err := tw.WriteHeader(&tar.Header{
		Name: "manifest.json",
		Mode: 0o644,
		Size: int64(len(rawManifest)),
	}); err != nil {
		t.Fatalf("write manifest header: %v", err)
	}
	if _, err := tw.Write(rawManifest); err != nil {
		t.Fatalf("write manifest body: %v", err)
	}

	binPayload := []byte("#!/bin/sh\necho ok\n")
	if err := tw.WriteHeader(&tar.Header{
		Name: manifest.Entrypoint,
		Mode: 0o755,
		Size: int64(len(binPayload)),
	}); err != nil {
		t.Fatalf("write entrypoint header: %v", err)
	}
	if _, err := tw.Write(binPayload); err != nil {
		t.Fatalf("write entrypoint body: %v", err)
	}

	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("close gzip: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close file: %v", err)
	}

	rawArchive, err := os.ReadFile(fullPath)
	if err != nil {
		t.Fatalf("read archive: %v", err)
	}
	sum := sha256.Sum256(rawArchive)
	return hex.EncodeToString(sum[:]), int64(len(rawArchive))
}

func TestGenerateRegistryAndSums(t *testing.T) {
	dir := t.TempDir()

	panManifest := pluginv2.Manifest{
		ID:              "pan115-storage",
		Name:            "115 网盘",
		Version:         "26.50.2",
		ContractVersion: pluginv2.ContractVersion,
		Entrypoint:      "pan115-plugin",
		Description:     "提供 115 网盘服务",
		Capabilities:    []string{pluginv2.CapabilityStorage, pluginv2.CapabilityTransfer, pluginv2.CapabilityQRAuth},
		TransferSchemes: []string{"magnet", "ed2k"},
	}
	ariaManifest := pluginv2.Manifest{
		ID:              "aria2-transfer",
		Name:            "Aria2",
		Version:         "26.50.2",
		ContractVersion: pluginv2.ContractVersion,
		Entrypoint:      "aria2-plugin",
		Description:     "Aria2 下载器",
		Capabilities:    []string{pluginv2.CapabilityTransfer},
		TransferSchemes: []string{"magnet"},
	}
	coverManifest := pluginv2.Manifest{
		ID:              "covergen-artwork",
		Name:            "媒体库封面生成",
		Version:         "26.50.2",
		ContractVersion: pluginv2.ContractVersion,
		Entrypoint:      "covergen-plugin",
		Description:     "媒体库封面生成",
		Capabilities:    []string{pluginv2.CapabilityArtwork},
	}

	amdSHA, amdSize := buildTestPluginArchive(t, dir, "yijie-pan115-storage-26.50.2-linux-amd64.tar.gz", panManifest)
	armSHA, armSize := buildTestPluginArchive(t, dir, "yijie-pan115-storage-26.50.2-linux-arm64.tar.gz", panManifest)
	ariaSHA, ariaSize := buildTestPluginArchive(t, dir, "yijie-aria2-transfer-26.50.2-linux-amd64.tar.gz", ariaManifest)
	coverSHA, coverSize := buildTestPluginArchive(t, dir, "yijie-covergen-artwork-26.50.2-linux-amd64.tar.gz", coverManifest)

	outPath := filepath.Join(dir, "registry.json")
	sumsPath := filepath.Join(dir, "SHA256SUMS.txt")
	fixedNow := time.Date(2026, 12, 11, 6, 30, 0, 0, time.UTC)

	if err := generate(dir, "26.50.2", "wenfer/YiJie-plugins", outPath, sumsPath, fixedNow); err != nil {
		t.Fatalf("generate failed: %v", err)
	}

	rawReg, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read registry.json: %v", err)
	}
	var reg Registry
	if err := json.Unmarshal(rawReg, &reg); err != nil {
		t.Fatalf("unmarshal registry.json: %v", err)
	}

	if reg.SchemaVersion != 1 || reg.Release != "26.50.2" || reg.GeneratedAt != "2026-12-11T06:30:00Z" {
		t.Fatalf("unexpected header: %+v", reg)
	}
	if len(reg.Plugins) != 3 {
		t.Fatalf("expected 3 plugins, got %d", len(reg.Plugins))
	}
	// Sorted by ID ascending: aria2-transfer, covergen-artwork, pan115-storage.
	if reg.Plugins[0].ID != "aria2-transfer" || reg.Plugins[1].ID != "covergen-artwork" || reg.Plugins[2].ID != "pan115-storage" {
		t.Fatalf("unexpected plugin order: %+v, %+v, %+v", reg.Plugins[0].ID, reg.Plugins[1].ID, reg.Plugins[2].ID)
	}

	aria := reg.Plugins[0]
	if aria.Category != CategoryDownloader {
		t.Fatalf("unexpected aria category: %s", aria.Category)
	}
	if aria.Homepage != "https://github.com/wenfer/YiJie-plugins/tree/main/plugins/downloader/aria2" {
		t.Fatalf("unexpected aria homepage: %s", aria.Homepage)
	}
	if a := aria.Assets["linux/amd64"]; a.SHA256 != ariaSHA || a.Size != ariaSize || a.URL != "https://github.com/wenfer/YiJie-plugins/releases/download/26.50.2/yijie-aria2-transfer-26.50.2-linux-amd64.tar.gz" {
		t.Fatalf("unexpected aria asset: %+v", a)
	}

	cover := reg.Plugins[1]
	if cover.Category != CategoryArtwork {
		t.Fatalf("unexpected covergen category: %s", cover.Category)
	}
	if cover.Homepage != "https://github.com/wenfer/YiJie-plugins/tree/main/plugins/artwork/covergen" {
		t.Fatalf("unexpected covergen homepage: %s", cover.Homepage)
	}
	if a := cover.Assets["linux/amd64"]; a.SHA256 != coverSHA || a.Size != coverSize {
		t.Fatalf("unexpected covergen asset: %+v", a)
	}

	pan := reg.Plugins[2]
	if pan.Category != CategoryDatasource {
		t.Fatalf("unexpected pan category: %s", pan.Category)
	}
	if pan.Homepage != "https://github.com/wenfer/YiJie-plugins/tree/main/plugins/datasource/pan115" {
		t.Fatalf("unexpected pan homepage: %s", pan.Homepage)
	}
	if a := pan.Assets["linux/amd64"]; a.SHA256 != amdSHA || a.Size != amdSize {
		t.Fatalf("unexpected pan amd64 asset: %+v", a)
	}
	if a := pan.Assets["linux/arm64"]; a.SHA256 != armSHA || a.Size != armSize {
		t.Fatalf("unexpected pan arm64 asset: %+v", a)
	}

	rawSums, err := os.ReadFile(sumsPath)
	if err != nil {
		t.Fatalf("read SHA256SUMS.txt: %v", err)
	}
	sumsStr := string(rawSums)
	for _, want := range []string{
		ariaSHA + "  yijie-aria2-transfer-26.50.2-linux-amd64.tar.gz",
		amdSHA + "  yijie-pan115-storage-26.50.2-linux-amd64.tar.gz",
		armSHA + "  yijie-pan115-storage-26.50.2-linux-arm64.tar.gz",
	} {
		if !strings.Contains(sumsStr, want) {
			t.Fatalf("SHA256SUMS.txt missing %q:\n%s", want, sumsStr)
		}
	}
}

func TestGenerateRelativeURLsAndVersionMismatch(t *testing.T) {
	dir := t.TempDir()
	m1 := pluginv2.Manifest{
		ID:              "openlist-bridge",
		Name:            "OpenList",
		Version:         "26.50.2",
		ContractVersion: pluginv2.ContractVersion,
		Entrypoint:      "openlist-plugin",
		Capabilities:    []string{pluginv2.CapabilityStorage},
	}
	buildTestPluginArchive(t, dir, "yijie-openlist-bridge-26.50.2-linux-amd64.tar.gz", m1)

	outPath := filepath.Join(dir, "registry.json")
	if err := generate(dir, "26.50.2", "", outPath, "", time.Now().UTC()); err != nil {
		t.Fatalf("generate relative failed: %v", err)
	}
	rawReg, _ := os.ReadFile(outPath)
	var reg Registry
	_ = json.Unmarshal(rawReg, &reg)
	if reg.Plugins[0].Category != CategoryDatasource {
		t.Fatalf("expected datasource category, got %s", reg.Plugins[0].Category)
	}
	if reg.Plugins[0].Assets["linux/amd64"].URL != "yijie-openlist-bridge-26.50.2-linux-amd64.tar.gz" {
		t.Fatalf("expected relative URL, got %s", reg.Plugins[0].Assets["linux/amd64"].URL)
	}
	if reg.Plugins[0].Homepage != "" {
		t.Fatalf("expected empty homepage without repo, got %s", reg.Plugins[0].Homepage)
	}

	m2 := m1
	m2.Version = "26.50.3"
	buildTestPluginArchive(t, dir, "yijie-openlist-bridge-26.50.3-linux-arm64.tar.gz", m2)
	if err := generate(dir, "26.50.2", "", outPath, "", time.Now().UTC()); err == nil || !strings.Contains(err.Error(), "version mismatch") {
		t.Fatalf("expected version mismatch error, got %v", err)
	}
}
