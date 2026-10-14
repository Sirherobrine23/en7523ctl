package webserver

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/config"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/seriald"
)

func TestWebAndMCPRouting(t *testing.T) {
	type routeCheck struct {
		method, path string
		status       int
	}
	for _, tc := range []struct {
		name     string
		web, mcp bool
		path     string
	}{
		{"web-and-mcp", true, true, "/mcp"},
		{"web-and-custom-mcp", true, true, "/agent/mcp"},
		{"web-only", true, false, "/mcp"},
		{"mcp-only", false, true, "/mcp"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := New(config.WebConfig{
				Enabled: tc.web, MCP: config.MCPConfig{Enabled: tc.mcp, Path: tc.path},
			}, &seriald.Hub{})
			if err != nil {
				t.Fatal(err)
			}
			handler := s.handler()
			checks := []routeCheck{{http.MethodGet, "/unknown", http.StatusNotFound}}
			if tc.web {
				checks = append(checks, routeCheck{http.MethodGet, "/", http.StatusOK})
				checks = append(checks, routeCheck{http.MethodHead, "/", http.StatusOK})
				for _, asset := range []string{
					"/css/index.css",
					"/js/index.js",
					"/src/node_modules/@xterm/xterm/css/xterm.css",
					"/src/node_modules/@xterm/xterm/lib/xterm.js",
					"/src/node_modules/@xterm/addon-fit/lib/addon-fit.js",
				} {
					checks = append(checks, routeCheck{http.MethodGet, asset, http.StatusOK})
				}
				checks = append(checks, routeCheck{http.MethodGet, "/api/ports", http.StatusOK})
			}
			if tc.mcp {
				checks = append(checks, routeCheck{http.MethodGet, tc.path, http.StatusMethodNotAllowed})
				checks = append(checks, routeCheck{http.MethodDelete, tc.path, http.StatusMethodNotAllowed})
				checks = append(checks, routeCheck{http.MethodPost, tc.path, http.StatusUnsupportedMediaType})
			}
			for _, check := range checks {
				rr := httptest.NewRecorder()
				handler.ServeHTTP(rr, httptest.NewRequest(check.method, check.path, nil))
				if rr.Code != check.status {
					t.Errorf("%s %s: status=%d want=%d body=%s", check.method, check.path, rr.Code, check.status, rr.Body.String())
				}
			}
		})
	}
}

func TestNewRequiresTokenForNonLoopback(t *testing.T) {
	_, err := New(config.WebConfig{Listen: "0.0.0.0:8080"}, &seriald.Hub{})
	if err == nil {
		t.Fatal("expected non-loopback listener without token to be rejected")
	}
	if _, err := New(config.WebConfig{Listen: "127.0.0.1:8080"}, &seriald.Hub{}); err != nil {
		t.Fatalf("loopback listener should not require a token: %v", err)
	}
	if _, err := New(config.WebConfig{Listen: "0.0.0.0:8080", Token: "secret"}, &seriald.Hub{}); err != nil {
		t.Fatalf("token should allow non-loopback listener: %v", err)
	}
}
