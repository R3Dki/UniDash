package unidash

import (
	"net/http"
	"runtime"
	"time"
)

// info is GET /api/info: which UniDash this is and how long it has run, for a remote controller; any logged-in
// user may ask. GET /ready (no login) is the health check.
func (s *Server) info(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"version": version, "go": runtime.Version(), "os": runtime.GOOS, "arch": runtime.GOARCH,
		"started": s.started.Unix(), "uptime": int64(time.Since(s.started).Seconds()), "cluster": s.cluster != nil}
	if s.cluster != nil {
		me := s.cluster.self()
		out["name"], out["roles"] = me.Name, me.Roles
	}
	s.st.view(func(st *State) { out["orgsOn"] = st.OrgsOn })
	writeJSON(w, out)
}

// openAPI serves this API's description, web/openapi.json; openapi_test.go keeps it in step with the routes.
func (s *Server) openAPI(w http.ResponseWriter, r *http.Request) {
	b, err := webFiles.ReadFile("web/openapi.json")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(b)
}
