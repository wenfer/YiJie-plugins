package style

import (
	"fmt"
	"image"
	"image/color"
	"sort"
	"strings"
	"sync"

	"github.com/wenfer/YiJie-plugins/sdk/pluginv2"
	"golang.org/x/image/font/opentype"
)

// RenderInput carries all parameters needed by a Style preset to draw a cover.
type RenderInput struct {
	Title        string
	Subtitle     string
	Badge        string
	Posters      []image.Image
	Width        int
	Height       int
	AccentColor  *color.NRGBA
	TitleFont    *opentype.Font
	SubtitleFont *opentype.Font
	Options      map[string]string
}

// RenderResult returns the rendered RGBA cover image along with the resolved style and accent color.
type RenderResult struct {
	Image     *image.NRGBA
	AccentHex string
	StyleID   string
}

// Style encapsulates a self-contained media library cover preset.
type Style interface {
	Meta() pluginv2.CoverStyle
	Render(in RenderInput) (*RenderResult, error)
}

// Registry stores named Style presets in deterministic insertion order.
type Registry struct {
	mu     sync.RWMutex
	order  []string
	styles map[string]Style
}

// NewRegistry creates an empty Style registry.
func NewRegistry() *Registry {
	return &Registry{
		styles: make(map[string]Style),
	}
}

// Register adds or replaces a style preset in the registry.
func (r *Registry) Register(s Style) error {
	if s == nil {
		return fmt.Errorf("style must not be nil")
	}
	id := strings.ToLower(strings.TrimSpace(s.Meta().ID))
	if id == "" {
		return fmt.Errorf("style id must not be empty")
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.styles[id]; !exists {
		r.order = append(r.order, id)
	}
	r.styles[id] = s
	return nil
}

// Get looks up a style preset by ID (case-insensitive).
func (r *Registry) Get(id string) (Style, bool) {
	key := strings.ToLower(strings.TrimSpace(id))
	r.mu.RLock()
	defer r.mu.RUnlock()
	s, ok := r.styles[key]
	return s, ok
}

// List returns metadata for all registered styles in registration order.
func (r *Registry) List() []pluginv2.CoverStyle {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]pluginv2.CoverStyle, 0, len(r.order))
	for _, id := range r.order {
		out = append(out, r.styles[id].Meta())
	}
	return out
}

// IDs returns all registered style IDs in registration order.
func (r *Registry) IDs() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, len(r.order))
	copy(out, r.order)
	return out
}

// SortedIDs returns registered style IDs sorted alphabetically.
func (r *Registry) SortedIDs() []string {
	ids := r.IDs()
	sort.Strings(ids)
	return ids
}

var (
	defaultRegistryOnce sync.Once
	defaultRegistryInst *Registry
)

// DefaultRegistry returns the built-in registry pre-populated with all encapsulated cover styles.
func DefaultRegistry() *Registry {
	defaultRegistryOnce.Do(func() {
		reg := NewRegistry()
		registerBuiltinStyles(reg)
		defaultRegistryInst = reg
	})
	return defaultRegistryInst
}
