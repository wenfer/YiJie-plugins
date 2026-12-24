package main

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/wenfer/YiJie-plugins/sdk/pluginv2"
)

const (
	schemaVersion       = 1
	maxManifestReadSize = 1 << 20

	// CategoryDatasource, CategoryDownloader, and CategoryArtwork classify plugins in registry.json.
	CategoryDatasource = "datasource"
	CategoryDownloader = "downloader"
	CategoryArtwork    = "artwork"
)

type Registry struct {
	SchemaVersion int              `json:"schema_version"`
	GeneratedAt   string           `json:"generated_at"`
	Release       string           `json:"release"`
	Plugins       []RegistryPlugin `json:"plugins"`
}

type RegistryPlugin struct {
	ID              string                   `json:"id"`
	Name            string                   `json:"name"`
	Version         string                   `json:"version"`
	ContractVersion string                   `json:"contract_version"`
	Description     string                   `json:"description,omitempty"`
	Category        string                   `json:"category,omitempty"`
	Capabilities    []string                 `json:"capabilities"`
	TransferSchemes []string                 `json:"transfer_schemes,omitempty"`
	Homepage        string                   `json:"homepage,omitempty"`
	Assets          map[string]RegistryAsset `json:"assets"`
}

type RegistryAsset struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

var archivePlatformRe = regexp.MustCompile(`-([a-z0-9]+)-([a-z0-9_]+)\.tar\.gz$`)

var pluginHomepageDirs = map[string]string{
	"pan115-storage":        "plugins/datasource/pan115",
	"pan123-storage":        "plugins/datasource/pan123",
	"alipan-storage":        "plugins/datasource/alipan",
	"pikpak-storage":        "plugins/datasource/pikpak",
	"guangya-storage":       "plugins/datasource/guangya",
	"halalcloud-storage":    "plugins/datasource/halalcloud",
	"quark-storage":         "plugins/datasource/quark",
	"openlist-bridge":       "plugins/datasource/openlist",
	"qbittorrent-transfer":  "plugins/downloader/qbittorrent",
	"transmission-transfer": "plugins/downloader/transmission",
	"aria2-transfer":        "plugins/downloader/aria2",
	"cd2-transfer":          "plugins/downloader/cd2",
	"covergen-artwork":      "plugins/artwork/covergen",
}

func main() {
	dir := flag.String("dir", "dist", "directory containing packaged *.tar.gz plugin archives")
	release := flag.String("release", "", "release tag/version (required)")
	repo := flag.String("repo", "", "optional GitHub owner/repo (e.g. wenfer/YiJie-plugins)")
	out := flag.String("out", "", "output registry.json path (defaults to <dir>/registry.json)")
	sums := flag.String("sums", "", "optional output SHA256SUMS.txt path")
	flag.Parse()

	if strings.TrimSpace(*release) == "" {
		fmt.Fprintln(os.Stderr, "gen-registry: -release is required")
		os.Exit(2)
	}
	outPath := strings.TrimSpace(*out)
	if outPath == "" {
		outPath = filepath.Join(*dir, "registry.json")
	}

	if err := generate(*dir, strings.TrimSpace(*release), strings.TrimSpace(*repo), outPath, strings.TrimSpace(*sums), time.Now().UTC()); err != nil {
		fmt.Fprintf(os.Stderr, "gen-registry: %v\n", err)
		os.Exit(1)
	}
}

func generate(dir, release, repo, outPath, sumsPath string, now time.Time) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("read dir %s: %w", dir, err)
	}

	var archiveNames []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if strings.HasSuffix(entry.Name(), ".tar.gz") {
			archiveNames = append(archiveNames, entry.Name())
		}
	}
	sort.Strings(archiveNames)
	if len(archiveNames) == 0 {
		return fmt.Errorf("no *.tar.gz archives found in %s", dir)
	}

	byID := make(map[string]*RegistryPlugin)
	var sumLines []string

	for _, name := range archiveNames {
		platform, ok := parsePlatform(name)
		if !ok {
			return fmt.Errorf("cannot parse <os>/<arch> from archive filename %q", name)
		}

		fullPath := filepath.Join(dir, name)
		manifest, shaHex, size, err := inspectArchive(fullPath)
		if err != nil {
			return fmt.Errorf("inspect %s: %w", name, err)
		}

		sumLines = append(sumLines, fmt.Sprintf("%s  %s", shaHex, name))

		assetURL := name
		if repo != "" {
			cleanRepo := strings.Trim(repo, "/")
			assetURL = fmt.Sprintf("https://github.com/%s/releases/download/%s/%s", cleanRepo, release, name)
		}

		existing, found := byID[manifest.ID]
		if !found {
			byID[manifest.ID] = &RegistryPlugin{
				ID:              manifest.ID,
				Name:            manifest.Name,
				Version:         manifest.Version,
				ContractVersion: manifest.ContractVersion,
				Description:     manifest.Description,
				Category:        deriveCategory(manifest.Capabilities),
				Capabilities:    append([]string(nil), manifest.Capabilities...),
				TransferSchemes: append([]string(nil), manifest.TransferSchemes...),
				Homepage:        buildHomepage(repo, manifest.ID),
				Assets: map[string]RegistryAsset{
					platform: {
						URL:    assetURL,
						SHA256: shaHex,
						Size:   size,
					},
				},
			}
			continue
		}

		if existing.Version != manifest.Version {
			return fmt.Errorf("plugin %q version mismatch across architectures: %q vs %q", manifest.ID, existing.Version, manifest.Version)
		}
		if existing.ContractVersion != manifest.ContractVersion {
			return fmt.Errorf("plugin %q contract_version mismatch across architectures: %q vs %q", manifest.ID, existing.ContractVersion, manifest.ContractVersion)
		}
		if _, dup := existing.Assets[platform]; dup {
			return fmt.Errorf("duplicate asset for plugin %q platform %s", manifest.ID, platform)
		}
		existing.Assets[platform] = RegistryAsset{
			URL:    assetURL,
			SHA256: shaHex,
			Size:   size,
		}
	}

	plugins := make([]RegistryPlugin, 0, len(byID))
	for _, p := range byID {
		plugins = append(plugins, *p)
	}
	sort.Slice(plugins, func(i, j int) bool {
		return plugins[i].ID < plugins[j].ID
	})

	reg := Registry{
		SchemaVersion: schemaVersion,
		GeneratedAt:   now.UTC().Format(time.RFC3339),
		Release:       release,
		Plugins:       plugins,
	}

	raw, err := json.MarshalIndent(reg, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal registry: %w", err)
	}
	raw = append(raw, '\n')

	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return fmt.Errorf("create output dir: %w", err)
	}
	if err := os.WriteFile(outPath, raw, 0o644); err != nil {
		return fmt.Errorf("write %s: %w", outPath, err)
	}

	if sumsPath != "" {
		if err := os.MkdirAll(filepath.Dir(sumsPath), 0o755); err != nil {
			return fmt.Errorf("create sums dir: %w", err)
		}
		content := strings.Join(sumLines, "\n") + "\n"
		if err := os.WriteFile(sumsPath, []byte(content), 0o644); err != nil {
			return fmt.Errorf("write %s: %w", sumsPath, err)
		}
	}

	return nil
}

func parsePlatform(filename string) (string, bool) {
	m := archivePlatformRe.FindStringSubmatch(strings.ToLower(strings.TrimSpace(filename)))
	if len(m) != 3 {
		return "", false
	}
	return m[1] + "/" + m[2], true
}

func deriveCategory(capabilities []string) string {
	if pluginv2.HasCapability(capabilities, pluginv2.CapabilityStorage) ||
		pluginv2.HasCapability(capabilities, pluginv2.CapabilityCatalog) ||
		pluginv2.HasCapability(capabilities, pluginv2.CapabilityResolver) {
		return CategoryDatasource
	}
	if pluginv2.HasCapability(capabilities, pluginv2.CapabilityTransfer) {
		return CategoryDownloader
	}
	if pluginv2.HasCapability(capabilities, pluginv2.CapabilityArtwork) {
		return CategoryArtwork
	}
	return ""
}

func buildHomepage(repo, pluginID string) string {
	cleanRepo := strings.Trim(repo, "/")
	if cleanRepo == "" {
		return ""
	}
	base := "https://github.com/" + cleanRepo
	if relDir, ok := pluginHomepageDirs[pluginID]; ok {
		return base + "/tree/main/" + relDir
	}
	return base
}

func inspectArchive(archivePath string) (pluginv2.Manifest, string, int64, error) {
	f, err := os.Open(archivePath)
	if err != nil {
		return pluginv2.Manifest{}, "", 0, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return pluginv2.Manifest{}, "", 0, err
	}

	h := sha256.New()
	tr := io.TeeReader(f, h)

	gz, err := gzip.NewReader(tr)
	if err != nil {
		return pluginv2.Manifest{}, "", 0, fmt.Errorf("open gzip: %w", err)
	}
	defer gz.Close()

	tarReader := tar.NewReader(gz)
	var (
		manifest pluginv2.Manifest
		found    bool
	)
	for {
		hdr, err := tarReader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return pluginv2.Manifest{}, "", 0, fmt.Errorf("read tar entry: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		clean := path.Clean(strings.TrimPrefix(hdr.Name, "./"))
		if clean != "manifest.json" {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(tarReader, maxManifestReadSize+1))
		if err != nil {
			return pluginv2.Manifest{}, "", 0, fmt.Errorf("read manifest.json: %w", err)
		}
		if len(data) > maxManifestReadSize {
			return pluginv2.Manifest{}, "", 0, errors.New("manifest.json exceeds size limit")
		}
		if err := json.Unmarshal(data, &manifest); err != nil {
			return pluginv2.Manifest{}, "", 0, fmt.Errorf("decode manifest.json: %w", err)
		}
		if err := pluginv2.ValidateManifest(manifest); err != nil {
			return pluginv2.Manifest{}, "", 0, fmt.Errorf("validate manifest: %w", err)
		}
		found = true
	}

	if !found {
		return pluginv2.Manifest{}, "", 0, errors.New("archive missing manifest.json")
	}

	// Ensure remaining archive bytes are hashed.
	if _, err := io.Copy(io.Discard, tr); err != nil {
		return pluginv2.Manifest{}, "", 0, fmt.Errorf("drain archive: %w", err)
	}

	return manifest, hex.EncodeToString(h.Sum(nil)), info.Size(), nil
}
