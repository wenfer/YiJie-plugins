package dlutil

import (
	"bytes"
	"crypto/sha1"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// PathMapping maps a downloader-internal save path prefix to a host path prefix.
type PathMapping struct {
	RemotePrefix string
	LocalPrefix  string
}

// MediaFile represents one file entry reported by a downloader backend.
type MediaFile struct {
	Name       string
	RemotePath string
	Size       int64
}

// NormalizeBaseURL validates an http/https downloader endpoint URL and optionally appends defaultSuffix
// when the configured URL has an empty or root path.
func NormalizeBaseURL(raw, defaultSuffix string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("invalid base_url %q: must be http or https URL", raw)
	}
	suffix := strings.TrimSpace(defaultSuffix)
	if suffix != "" {
		if !strings.HasPrefix(suffix, "/") {
			suffix = "/" + suffix
		}
		if u.Path == "" || u.Path == "/" {
			u.Path = suffix
		}
	}
	return strings.TrimRight(u.String(), "/"), nil
}

// ParsePathMappings parses "remote=local" lines sorted from longest to shortest remote prefix.
func ParsePathMappings(raw string) []PathMapping {
	var out []PathMapping
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		idx := strings.Index(line, "=")
		if idx <= 0 {
			continue
		}
		remote := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(line[:idx]), "\\", "/"), "/")
		local := strings.TrimRight(filepath.Clean(strings.TrimSpace(line[idx+1:])), "/")
		if remote == "" || local == "" {
			continue
		}
		out = append(out, PathMapping{RemotePrefix: remote, LocalPrefix: local})
	}
	sort.Slice(out, func(i, j int) bool {
		return len(out[i].RemotePrefix) > len(out[j].RemotePrefix)
	})
	return out
}

// JoinRemoteSavePath joins a downloader save directory and relative artifact path using forward slashes.
func JoinRemoteSavePath(savePath, relName string) string {
	sp := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(savePath), "\\", "/"), "/")
	rn := strings.TrimLeft(strings.ReplaceAll(strings.TrimSpace(relName), "\\", "/"), "/")
	if sp == "" {
		return "/" + rn
	}
	if rn == "" {
		return sp
	}
	return sp + "/" + rn
}

// ApplyPathMappings rewrites remotePath using the longest matching PathMapping prefix.
func ApplyPathMappings(remotePath string, mappings []PathMapping) string {
	norm := strings.ReplaceAll(strings.TrimSpace(remotePath), "\\", "/")
	for _, m := range mappings {
		if norm == m.RemotePrefix {
			return m.LocalPrefix
		}
		if strings.HasPrefix(norm, m.RemotePrefix+"/") {
			suffix := strings.TrimPrefix(norm, m.RemotePrefix)
			return filepath.Clean(m.LocalPrefix + filepath.FromSlash(suffix))
		}
	}
	return filepath.Clean(filepath.FromSlash(norm))
}

// IsPlayableVideoExt reports whether name carries a standard playable video extension.
func IsPlayableVideoExt(name string) bool {
	switch strings.ToLower(path.Ext(strings.TrimSpace(name))) {
	case ".mkv", ".mp4", ".avi", ".mov", ".m4v", ".ts", ".m2ts", ".webm", ".flv", ".wmv", ".mpg", ".mpeg", ".rmvb", ".iso":
		return true
	default:
		return false
	}
}

// IsLikelySampleOrExtra filters sample clips, trailers, bonus featurettes, and creditless OP/ED files.
func IsLikelySampleOrExtra(relPath string) bool {
	lower := strings.ToLower(strings.ReplaceAll(relPath, "\\", "/"))
	base := path.Base(lower)
	dir := path.Dir(lower)
	for _, seg := range strings.Split(dir, "/") {
		switch seg {
		case "sample", "samples", "extras", "extra", "bonus", "featurettes", "trailers", "trailer":
			return true
		}
	}
	for _, token := range []string{"-sample.", ".sample.", "_sample.", "-trailer.", ".trailer."} {
		if strings.Contains(base, token) {
			return true
		}
	}
	return strings.HasPrefix(base, "sample.") ||
		strings.HasPrefix(base, "sample-") ||
		strings.HasPrefix(base, "sample_") ||
		strings.HasPrefix(base, "ncop") ||
		strings.HasPrefix(base, "nced")
}

// FilterVideoFiles keeps playable non-sample videos, prefers >=10MB files when a larger video exists,
// and sorts deterministically by Name.
func FilterVideoFiles(files []MediaFile) []MediaFile {
	var candidates []MediaFile
	hasLarge := false
	for _, f := range files {
		if !IsPlayableVideoExt(f.Name) {
			continue
		}
		if IsLikelySampleOrExtra(f.Name) {
			continue
		}
		candidates = append(candidates, f)
		if f.Size >= 10*1024*1024 {
			hasLarge = true
		}
	}
	if hasLarge && len(candidates) > 1 {
		var mainOnly []MediaFile
		for _, f := range candidates {
			if f.Size >= 10*1024*1024 {
				mainOnly = append(mainOnly, f)
			}
		}
		if len(mainOnly) > 0 {
			candidates = mainOnly
		}
	}
	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].Name < candidates[j].Name
	})
	return candidates
}

// ExtractMagnetBTIH extracts a normalized lowercase 40-char hex SHA-1 infohash from a magnet URI.
func ExtractMagnetBTIH(magnetURI string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(magnetURI))
	if err != nil || !strings.EqualFold(u.Scheme, "magnet") {
		return "", false
	}
	for _, xt := range u.Query()["xt"] {
		lower := strings.ToLower(strings.TrimSpace(xt))
		if !strings.HasPrefix(lower, "urn:btih:") {
			continue
		}
		rawHash := strings.TrimPrefix(lower, "urn:btih:")
		if len(rawHash) == 40 {
			if _, err := hex.DecodeString(rawHash); err == nil {
				return rawHash, true
			}
		}
		if len(rawHash) == 32 {
			dec, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ToUpper(rawHash))
			if err == nil && len(dec) == 20 {
				return hex.EncodeToString(dec), true
			}
		}
	}
	return "", false
}

// ComputeTorrentInfoHash computes the lowercase SHA-1 hex infohash of a bencoded .torrent file.
func ComputeTorrentInfoHash(data []byte) (string, error) {
	if len(data) == 0 || data[0] != 'd' {
		return "", errors.New("invalid torrent bencode root")
	}
	pos := 1
	for pos < len(data) && data[pos] != 'e' {
		keyBytes, nextPos, err := parseBencodeString(data, pos)
		if err != nil {
			return "", err
		}
		valStart := nextPos
		valEnd, err := skipBencodeValue(data, valStart)
		if err != nil {
			return "", err
		}
		if string(keyBytes) == "info" {
			sum := sha1.Sum(data[valStart:valEnd])
			return hex.EncodeToString(sum[:]), nil
		}
		pos = valEnd
	}
	return "", errors.New("info dictionary not found in torrent")
}

func parseBencodeString(data []byte, pos int) ([]byte, int, error) {
	colon := bytes.IndexByte(data[pos:], ':')
	if colon <= 0 {
		return nil, pos, errors.New("invalid bencode string length")
	}
	n, err := strconv.Atoi(string(data[pos : pos+colon]))
	if err != nil || n < 0 {
		return nil, pos, errors.New("invalid bencode string integer length")
	}
	start := pos + colon + 1
	end := start + n
	if end > len(data) {
		return nil, pos, errors.New("truncated bencode string")
	}
	return data[start:end], end, nil
}

func skipBencodeValue(data []byte, pos int) (int, error) {
	if pos >= len(data) {
		return pos, errors.New("unexpected end of bencode stream")
	}
	switch data[pos] {
	case 'i':
		end := bytes.IndexByte(data[pos+1:], 'e')
		if end < 0 {
			return pos, errors.New("unterminated bencode integer")
		}
		return pos + 1 + end + 1, nil
	case 'l':
		cur := pos + 1
		for cur < len(data) && data[cur] != 'e' {
			var err error
			cur, err = skipBencodeValue(data, cur)
			if err != nil {
				return cur, err
			}
		}
		if cur >= len(data) || data[cur] != 'e' {
			return cur, errors.New("unterminated bencode list")
		}
		return cur + 1, nil
	case 'd':
		cur := pos + 1
		for cur < len(data) && data[cur] != 'e' {
			_, nextKey, err := parseBencodeString(data, cur)
			if err != nil {
				return cur, err
			}
			cur, err = skipBencodeValue(data, nextKey)
			if err != nil {
				return cur, err
			}
		}
		if cur >= len(data) || data[cur] != 'e' {
			return cur, errors.New("unterminated bencode dict")
		}
		return cur + 1, nil
	default:
		if data[pos] < '0' || data[pos] > '9' {
			return pos, fmt.Errorf("unexpected bencode token %q", data[pos])
		}
		_, next, err := parseBencodeString(data, pos)
		return next, err
	}
}
