package unidash

// stateChanged reacts to rows of the shared state that another instance saved (pgstate.go), as this instance's own
// handlers do after saving theirs. It reads the state as it is now, so changes may come twice or out of order.
// Login, audit and backup settings, users, groups and tokens are read where they're used, and need nothing here.
func (s *Server) stateChanged(changes []stateChange) {
	seen := map[stateChange]bool{}
	for _, c := range changes {
		if seen[c] {
			continue
		}
		seen[c] = true
		switch c.Kind {
		case "dashboards":
			s.hub.reload(c.Key)
		case "instances":
			var inst *Instance
			s.st.view(func(st *State) { inst = st.Instances[c.Key] })
			if inst == nil {
				s.sourceGone(c.Key)
			} else {
				s.startRunner(c.Key, inst)
			}
		case "agents":
			s.agentMoved(c.Key) // orgs.go
			s.agentChanged(c.Key)
			var gone bool
			if s.st.view(func(st *State) { gone = st.Agents[c.Key] == nil }); gone {
				s.dropRecords(c.Key + "/") // records.go: deleted by a provisioning file, or on another instance
			}
		case "installed": // a module installed from a catalog on another instance (catalog.go)
			s.wakeCatalogs()
		case "slos": // their alert rules, in their scheduler sources (slo.go)
			s.slosChanged()
		case "orgs": // an organization's own history settings (history.go)
			s.hub.noHistory.Store(s.noHistory())
		case "settings":
			switch c.Key {
			case "rules":
				var r Rules
				s.st.view(func(st *State) { r = st.Rules })
				s.applyRules(r)
			case "history", "orgsOn":
				s.hub.noHistory.Store(s.noHistory())
			case "orgModules": // orgs.go
				s.orgSourcesAgain()
			case "objectStore":
				if ls := s.hub.logs.Load(); ls != nil {
					s.applyObjectStore(ls)
				}
			case "cluster":
				go s.applyHistoryStorage() // cluster_history.go
			}
		}
	}
}

// agentChanged sends a connected agent its settings as saved now, or disconnects it if it was deleted.
func (s *Server) agentChanged(name string) {
	s.mu.Lock()
	c := s.agents[name]
	s.mu.Unlock()
	if c == nil {
		return
	}
	var cfg map[string]*AgentModule
	gone := false
	s.st.view(func(st *State) {
		a := st.Agents[name]
		if gone = a == nil; gone {
			return
		}
		cfg = a.Config
		c.sendConfig(cfg) // under the store's lock, so the agent gets changes in the order they're saved
		c.sendSetup(a)
	})
	if gone {
		c.kick()
		return
	}
	for id, f := range c.feeds {
		f.mu.Lock()
		was := f.off
		f.mu.Unlock()
		if off := disabled(cfg, id); off != was {
			s.showTurnedOff(f, off)
		}
	}
}
