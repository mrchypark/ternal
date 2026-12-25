//go:build !headless

package api

import (
	"github.com/go-chi/chi/v5"
	"github.com/mrchypark/ternal/internal/web"
)

const uiCompiledIn = true

func (s *Server) mountUI(r chi.Router) {
	if !s.uiEnabled {
		return
	}
	portal := web.New(s.store)
	r.Handle("/assets/*", web.Assets())
	r.Get("/", portal.Index)
}
