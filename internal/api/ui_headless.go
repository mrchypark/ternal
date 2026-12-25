//go:build headless

package api

import "github.com/go-chi/chi/v5"

const uiCompiledIn = false

func (s *Server) mountUI(_ chi.Router) {}
