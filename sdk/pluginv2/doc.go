// Package pluginv2 implements the yijie.plugin.v2 Go SDK for YiJie plugins.
//
// Plugins communicate with the YiJie host over a Unix domain socket using JSON-encoded
// gRPC services. Every plugin implements CorePlugin (Configure, Health) and optionally
// implements one or more orthogonal capability interfaces matching Manifest.Capabilities:
//
//   - CatalogPlugin   (CapabilityCatalog = "catalog"): search, detail, feeds
//   - StoragePlugin   (CapabilityStorage = "storage"): directory listing, change feed, stream resolution
//   - ResolverPlugin  (CapabilityResolver = "resolver"): release/candidate lookup
//   - TransferPlugin  (CapabilityTransfer = "transfer"): torrent/cloud transfer & local artifact reporting
//   - ArtworkPlugin   (CapabilityArtwork = "artwork"): stylized media library cover generation
//   - QRAuthPlugin    (CapabilityQRAuth = "auth.qrcode"): QR login session & poll
//
// Outbound HTTP requests must use HTTPClient or HTTPClientWithPermissions so traffic traverses
// the sandbox UDS outbound allowlist proxy (YIJIE_OUTBOUND_PROXY_SOCK) when executed under the host.
package pluginv2
