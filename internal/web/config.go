// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import "net/http"

// handleConfig serves /config: the resolved configuration (Config.Settings),
// in every mode.
func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, s.ConfigPage(s.cfg.Settings))
}

func secretBadgeClass(v string) string {
	if v == "set" {
		return "ok"
	}
	return "muted"
}
