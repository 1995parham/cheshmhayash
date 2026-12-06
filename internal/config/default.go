package config

// Default returns the baseline configuration that ships with the binary.
// Anything left unset in `settings.toml` or `CHESHMHAYASH__*` env vars
// falls back to these values.
func Default() Settings {
	return Settings{
		Server: Server{
			Host: "0.0.0.0",
			Port: 1378,
		},
		// No NATS clusters by default — the operator must declare at least
		// one in settings.toml or via env vars. Validation in Load() will
		// error out if the final list is empty.
		NATS: nil,
		// The live tap shows message content, so it is opt-in.
		Tap: Tap{
			Enabled:            false,
			MaxRate:            20,
			MaxDurationSeconds: 600,
			MaxTaps:            10,
			Role:               TapRoleAdmin,
		},
		// Auth is opt-in. When Enabled stays false the HTTP API and MCP
		// endpoint behave exactly as before this feature landed.
		Auth: Auth{
			Enabled: false,
			Mode:    AuthModeOIDC,
			OIDC: AuthOIDC{
				Scopes: []string{"openid", "profile", "email"},
			},
			Access: AuthAccess{
				GroupsClaim: "groups",
			},
			Session: AuthSession{
				CookieName: "cheshmhayash_session",
				TTLSeconds: 43200,
				Secure:     false,
			},
		},
		// The overview history is on by default: it is extracted from the
		// refreshes the cache already performs, costs no NATS traffic, and
		// its memory is bounded. Set history.enabled = false to turn it off.
		History: History{
			Enabled:             true,
			WindowSeconds:       900,
			MaxSamplesPerSeries: 720,
			MaxSeriesPerCluster: 1500,
			MaxSeriesTotal:      6000,
		},
	}
}
