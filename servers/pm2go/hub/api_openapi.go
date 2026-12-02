package hub

import (
	_ "embed"
	"net/http"
)

// openAPISpec is the description of the hub API, the source of truth for
// clients and for the generated Postman collection. TestOpenAPIMatchesRoutes
// keeps it equal to the registered routes (docs/knowledge-base/pm2go-api.md).
//
//go:embed openapi.yaml
var openAPISpec []byte

func (a *API) openAPIRoutes(mux *http.ServeMux, viewer func(http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("GET /api/openapi.yaml", viewer(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/yaml; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = w.Write(openAPISpec)
	}))
}
