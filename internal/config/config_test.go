package config

import (
	"slices"
	"testing"
)

func TestTelegramURLRequiresHTTPSOutsideLoopback(t *testing.T) {
	for url, want := range map[string]bool{
		"https://example.com":          true,
		"http://127.0.0.1:9999/bot":    true,
		"http://[::1]:9999/bot":        true,
		"http://localhost:9999":        true,
		"http://example.com":           false,
		"http://localhost.example.com": false,
		"http://127.0.0.1@example.com": false,
	} {
		if got := validTelegramURL(url); got != want {
			t.Errorf("validTelegramURL(%q) = %t, want %t", url, got, want)
		}
	}
}

func TestLoadMCPClientIDs(t *testing.T) {
	for name, value := range map[string]string{
		"PUBLIC_URL": "https://mail.example", "OIDC_ISSUER": "https://auth.example",
		"OIDC_CLIENT_ID": "app", "OIDC_CLIENT_SECRET": "secret", "OWNER_SUBJECT": "owner",
		"IMAP_ADDR": "bridge:1143", "SMTP_ADDR": "bridge:1025",
		"BRIDGE_USERNAME": "user", "BRIDGE_PASSWORD": "password",
		"TELEGRAM_CHAT_ID": "1", "TELEGRAM_BOT_TOKEN": "token",
		"MCP_CLIENT_ID": "claude,codex, chatgpt",
	} {
		t.Setenv(name, value)
	}

	cfg, err := Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if want := []string{"claude", "codex", "chatgpt"}; !slices.Equal(cfg.MCPClientIDs, want) {
		t.Errorf("MCPClientIDs = %q, want %q", cfg.MCPClientIDs, want)
	}
}
