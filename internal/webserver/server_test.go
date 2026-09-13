package webserver

import (
	"testing"

	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/config"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/seriald"
)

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
