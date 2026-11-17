package unidash

import "net/http"

// logRoutes registers the log store's endpoints: queries, the Loki-compatible API, pushes,
// API tokens, recording rules and annotations.
func (s *Server) logRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/query", s.getQuery)
	mux.HandleFunc("GET /api/query/labels", s.getQueryLabels)
	mux.HandleFunc("GET /api/query/labels/{name}/values", s.getQueryLabelValues)
	mux.HandleFunc("GET /api/query/context", s.getQueryContext)
	mux.HandleFunc("GET /api/query/volume", s.getQueryVolume)
	mux.HandleFunc("GET /api/query/patterns", s.getQueryPatterns)
	mux.HandleFunc("GET /api/query/fields", s.getQueryFields)
	mux.HandleFunc("GET /api/query/tail", s.getQueryTail)
	mux.HandleFunc("POST /api/query/delete", s.admin(s.postQueryDelete)) // an organization's admins delete its lines only
	s.lokiRoutes(mux)
	s.profileRoutes(mux) // profileapi.go: /api/profiles and Pyroscope's query API
	mux.HandleFunc("POST /loki/api/v1/push", s.pushHandler("loki"))
	mux.HandleFunc("POST /v1/logs", s.pushHandler("otlp"))
	s.signalRoutes(mux) // push.go: spans and profiles
	s.spanRoutes(mux)   // spanapi.go: TraceQL, traces, the service graph, and Tempo's API
	mux.HandleFunc("GET /api/tokens", s.admin(s.listTokens))
	mux.HandleFunc("POST /api/tokens", s.admin(s.createToken))
	mux.HandleFunc("DELETE /api/tokens/{id}", s.admin(s.deleteToken))
	mux.HandleFunc("GET /api/recording", s.admin(s.getRecording))
	mux.HandleFunc("PUT /api/recording", s.admin(s.putRecording))
	mux.HandleFunc("GET /api/annotations", s.getAnnotations)
	mux.HandleFunc("POST /api/annotations", s.postAnnotation)
	mux.HandleFunc("DELETE /api/annotations/{id}", s.deleteAnnotation)
	mux.HandleFunc("GET /api/rules/profiles", s.serverAdmin(func(w http.ResponseWriter, r *http.Request) { writeJSON(w, logProfiles) }))
	mux.HandleFunc("GET /api/logs/objectstore", s.serverAdmin(s.getObjectStore))
	mux.HandleFunc("PUT /api/logs/objectstore", s.serverAdmin(s.putObjectStore))
	mux.HandleFunc("POST /api/logs/objectstore/test", s.serverAdmin(s.testObjectStore))
}
