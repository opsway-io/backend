// Package products tells Hub where each product service runs and how to
// authenticate to it. Product metadata itself lives in hubsdk.Products.
package products

import (
	"crypto/subtle"
	"strings"

	"github.com/opsway-io/backend/pkg/hubsdk"
)

// Endpoint is how Hub reaches a product API inside the cluster.
type Endpoint struct {
	URL string
	// InternalKey is the product's own OPSWAY_HUB_INTERNAL_KEY. Each product
	// has a distinct key so one leaked key does not open every product.
	InternalKey string
}

// Registry holds the configured endpoint of each product.
type Registry struct {
	endpoints map[string]Endpoint
}

// NewRegistry builds a registry from endpoints keyed by product slug or
// legacy alias. Products without a URL are treated as not deployed. An empty
// InternalKey falls back to sharedKey, the legacy single key, so existing
// deployments keep working until per-product keys are rolled out.
func NewRegistry(endpoints map[string]Endpoint, sharedKey string) *Registry {
	r := &Registry{endpoints: make(map[string]Endpoint, len(endpoints))}
	for slug, ep := range endpoints {
		ep.URL = strings.TrimRight(strings.TrimSpace(ep.URL), "/")
		if ep.URL == "" {
			continue
		}
		ep.InternalKey = strings.TrimSpace(ep.InternalKey)
		if ep.InternalKey == "" {
			ep.InternalKey = strings.TrimSpace(sharedKey)
		}
		r.endpoints[hubsdk.CanonicalSlug(slug)] = ep
	}
	return r
}

// Endpoint returns the endpoint of a deployed product.
func (r *Registry) Endpoint(slug string) (Endpoint, bool) {
	if r == nil {
		return Endpoint{}, false
	}
	ep, ok := r.endpoints[hubsdk.CanonicalSlug(slug)]
	return ep, ok
}

// URL returns the base URL of a deployed product, or "".
func (r *Registry) URL(slug string) string {
	ep, _ := r.Endpoint(slug)
	return ep.URL
}

// Deployed lists the catalog products that have an endpoint, in catalog order.
func (r *Registry) Deployed() []hubsdk.Product {
	var out []hubsdk.Product
	for _, p := range hubsdk.Products {
		if _, ok := r.Endpoint(p.Slug); ok {
			out = append(out, p)
		}
	}
	return out
}

// IsInternalKey reports whether token is the internal key of any deployed
// product, or extra (the legacy shared key) when set.
func (r *Registry) IsInternalKey(token, extra string) bool {
	token = strings.TrimSpace(token)
	if token == "" {
		return false
	}
	match := false
	check := func(key string) {
		if key != "" && subtle.ConstantTimeCompare([]byte(token), []byte(key)) == 1 {
			match = true
		}
	}
	check(strings.TrimSpace(extra))
	if r != nil {
		for _, ep := range r.endpoints {
			check(ep.InternalKey)
		}
	}
	return match
}
