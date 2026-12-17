package actual

import (
	"log/slog"
	"net/http"
)

type config struct {
	password           string
	token              string
	encryptionPassword string
	dataDir            string
	httpClient         *http.Client
	extraHeaders       map[string]string
	logger             *slog.Logger
	skipMigrations     bool
}

// Option configures a Client created with New.
type Option func(*config)

// WithPassword sets the Actual server password used to obtain a session token on login.
func WithPassword(password string) Option {
	return func(c *config) {
		c.password = password
	}
}

// WithToken sets an existing X-ACTUAL-TOKEN instead of logging in with a password.
func WithToken(token string) Option {
	return func(c *config) {
		c.token = token
	}
}

// WithEncryptionPassword sets the end-to-end encryption password for encrypted budgets.
func WithEncryptionPassword(password string) Option {
	return func(c *config) {
		c.encryptionPassword = password
	}
}

// WithDataDir sets a persistent local directory for caching db.sqlite and metadata.json.
// If omitted, a temporary directory is created on Open and removed on Close.
func WithDataDir(dir string) Option {
	return func(c *config) {
		c.dataDir = dir
	}
}

// WithHTTPClient provides a custom *http.Client (for custom timeouts, TLS configs, or proxies).
func WithHTTPClient(hc *http.Client) Option {
	return func(c *config) {
		c.httpClient = hc
	}
}

// WithExtraHeaders attaches additional HTTP headers to every request to the Actual server.
func WithExtraHeaders(headers map[string]string) Option {
	return func(c *config) {
		c.extraHeaders = headers
	}
}

// WithLogger sets a custom *slog.Logger. Defaults to slog.DiscardHandler.
func WithLogger(logger *slog.Logger) Option {
	return func(c *config) {
		c.logger = logger
	}
}

// WithSkipMigrations disables running remote server SQL/JS migrations on Open.
func WithSkipMigrations(skip bool) Option {
	return func(c *config) {
		c.skipMigrations = skip
	}
}
