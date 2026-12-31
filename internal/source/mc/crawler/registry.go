package crawler

import (
	"fmt"
	"sort"
	"strings"
	"sync"
)

// Registry keeps every configured source and resolves a URL to the first
// source that claims it.
type Registry struct {
	mu    sync.RWMutex
	byID  map[string]Source
	order []string
}

func NewRegistry() *Registry {
	return &Registry{byID: make(map[string]Source)}
}

func (r *Registry) Register(src Source) error {
	if src == nil {
		return fmt.Errorf("%w: nil source", ErrInvalidArgument)
	}
	d := src.Descriptor()
	d.ID = strings.TrimSpace(d.ID)
	if d.ID == "" {
		return fmt.Errorf("%w: source id is empty", ErrInvalidArgument)
	}
	if !d.Kind.Valid() {
		return fmt.Errorf("%w: source %q has invalid kind %q", ErrInvalidArgument, d.ID, d.Kind)
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.byID[d.ID]; exists {
		return fmt.Errorf("%w: source %q already registered", ErrInvalidArgument, d.ID)
	}
	r.byID[d.ID] = src
	r.order = append(r.order, d.ID)
	sort.Strings(r.order)
	return nil
}

func (r *Registry) MustRegister(src Source) {
	if err := r.Register(src); err != nil {
		panic(err)
	}
}

func (r *Registry) Get(id string) (Source, error) {
	r.mu.RLock()
	src, ok := r.byID[id]
	r.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("%w: source %q", ErrNotFound, id)
	}
	return src, nil
}

func (r *Registry) IDs() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return append([]string(nil), r.order...)
}

func (r *Registry) Sources() []Descriptor {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Descriptor, 0, len(r.order))
	for _, id := range r.order {
		out = append(out, r.byID[id].Descriptor())
	}
	return out
}

// Resolve tries each registered source in deterministic order.
func (r *Registry) Resolve(rawURL string) (Source, Ref, error) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return nil, Ref{}, fmt.Errorf("%w: empty url", ErrInvalidArgument)
	}

	r.mu.RLock()
	sources := make([]Source, 0, len(r.order))
	for _, id := range r.order {
		sources = append(sources, r.byID[id])
	}
	r.mu.RUnlock()

	for _, src := range sources {
		ref, ok := src.ResolveURL(rawURL)
		if !ok {
			continue
		}
		if ref.SourceID == "" {
			ref.SourceID = src.Descriptor().ID
		}
		return src, ref, nil
	}
	return nil, Ref{}, fmt.Errorf("%w: no source accepts %q", ErrNotFound, rawURL)
}
