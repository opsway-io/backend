package monitors

import (
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
)

func FuzzOpenAPISpecParsing(f *testing.F) {
	f.Add([]byte(`{"openapi":"3.0.0","info":{"title":"Test","version":"1.0"},"paths":{"/health":{"get":{"responses":{"200":{"description":"ok"}}}}}}`))
	f.Add([]byte(`{"openapi":"3.0.0","components":{"securitySchemes":{"oauth":{"type":"oauth2","flows":{"clientCredentials":{"tokenUrl":"https://auth.example.com/token"}}}}}}`))
	f.Add([]byte(`not json or yaml {{{`))
	f.Add([]byte(``))

	f.Fuzz(func(t *testing.T, data []byte) {
		loader := openapi3.NewLoader()
		loader.IsExternalRefsAllowed = false

		doc, err := loader.LoadFromData(data)
		if err != nil || doc == nil {
			return
		}

		// Exercise security scheme detection without panicking
		if doc.Components != nil && doc.Components.SecuritySchemes != nil {
			for _, schemeRef := range doc.Components.SecuritySchemes {
				if schemeRef != nil && schemeRef.Value != nil {
					_ = schemeRef.Value.Type
					_ = schemeRef.Value.Scheme
				}
			}
		}

		// Exercise path traversal without panicking
		if doc.Paths != nil {
			for p := range doc.Paths.Map() {
				_ = doc.Paths.Find(p)
			}
		}
	})
}
