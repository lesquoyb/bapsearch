package api

import (
	"context"
	"errors"
	"mime"
	"net/http"
	"time"

	"github.com/lesquoyb/bapsearch/internal/runs"
	"github.com/lesquoyb/bapsearch/internal/store"
)

type mcpTokenStore interface {
	MCPTokenIssuedAt(context.Context, string) (time.Time, error)
	CreateMCPToken(context.Context, string) (string, time.Time, error)
	RevokeMCPToken(context.Context, string) error
}

type mcpTokenStatus struct {
	Available bool       `json:"available"`
	IssuedAt  *time.Time `json:"issued_at,omitempty"`
	Token     string     `json:"token,omitempty"`
}

// EnableMCPTokens lets authenticated web users manage their personal token.
func (s *Server) EnableMCPTokens(st mcpTokenStore) {
	const route = "/api/account/mcp-token"
	s.mux.HandleFunc("GET "+route, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		user := runs.User(r.Context())
		status := mcpTokenStatus{Available: user != ""}
		if user != "" {
			issued, err := st.MCPTokenIssuedAt(r.Context(), user)
			if err != nil {
				s.logger.Error("mcp_token_status_failed", "error", err)
				writeJSONError(w, http.StatusInternalServerError, "could not read MCP token status")
				return
			}
			if !issued.IsZero() {
				status.IssuedAt = &issued
			}
		}
		writeJSON(w, http.StatusOK, status)
	})

	protection := http.NewCrossOriginProtection()
	s.mux.HandleFunc("POST "+route, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		user := runs.User(r.Context())
		if user == "" || protection.Check(r) != nil {
			writeJSONError(w, http.StatusForbidden, "authenticated same-origin request required")
			return
		}
		mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || mediaType != "application/json" {
			writeJSONError(w, http.StatusUnsupportedMediaType, "application/json required")
			return
		}
		token, issued, err := st.CreateMCPToken(r.Context(), user)
		switch {
		case errors.Is(err, store.ErrMCPTokenExists):
			writeJSONError(w, http.StatusConflict, "revoke the current MCP token before creating another")
		case err != nil:
			s.logger.Error("mcp_token_create_failed", "error", err)
			writeJSONError(w, http.StatusInternalServerError, "could not create MCP token")
		default:
			writeJSON(w, http.StatusCreated, mcpTokenStatus{Available: true, IssuedAt: &issued, Token: token})
		}
	})
	s.mux.HandleFunc("DELETE "+route, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		user := runs.User(r.Context())
		if user == "" || protection.Check(r) != nil {
			writeJSONError(w, http.StatusForbidden, "authenticated same-origin request required")
			return
		}
		if err := st.RevokeMCPToken(r.Context(), user); err != nil {
			s.logger.Error("mcp_token_revoke_failed", "error", err)
			writeJSONError(w, http.StatusInternalServerError, "could not revoke MCP token")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}
