package unidash

import (
	"net/http"
	"slices"
	"strings"
)

// deleteMovedSetting is a module taking away one of its own settings whose list moved into its records ("moved" in
// module.json), once it has copied it there: DELETE /api/feeds/{src}/{name}/settings/{key}, with its own key, for its
// own feed (self/<module>). The source, or the agent's copy of the module, carries on as it is: it isn't started
// again, and starts without the setting next time. Nobody else may, and no other setting goes this way.
func (s *Server) deleteMovedSetting(w http.ResponseWriter, r *http.Request) {
	id, key := r.PathValue("src")+"/"+r.PathValue("name"), r.PathValue("key")
	if f := s.selfFeed(r, r.PathValue("name")); r.PathValue("src") == "self" && f != "" {
		id = f
	}
	if _, write, module := s.recordsAccess(r, id, RecordTable{}); !module || !write {
		http.Error(w, "only the module itself takes away its moved settings", http.StatusForbidden)
		return
	}
	mod := s.moduleOf(id)
	m := s.manifest(mod)
	if m == nil || !slices.ContainsFunc(m.Settings, func(x Setting) bool { return x.Key == key && x.Moved != "" }) {
		http.Error(w, "that isn't a setting of the module that moved into its records", http.StatusNotFound)
		return
	}
	src, name, _ := strings.Cut(id, "/")
	s.st.update(func(st *State) error {
		if src == "server" {
			if in := st.Instances[name]; in != nil && in.Module == mod {
				delete(in.Settings, key)
			}
		} else if a := st.Agents[src]; a != nil && a.Config[mod] != nil {
			delete(a.Config[mod].Settings, key)
		}
		return nil
	})
	w.WriteHeader(http.StatusNoContent)
}
