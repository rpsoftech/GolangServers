package hub

import (
	"os"
	"strings"

	"golang.org/x/crypto/acme"
)

// EnvACMEDirectory points the built-in ACME client at another directory URL
// than Let's Encrypt production, for example the Let's Encrypt staging
// directory or a local Pebble test server. The CA that signs the directory's
// own TLS certificate is trusted through the usual SSL_CERT_FILE variable.
const EnvACMEDirectory = "PMGO_ACME_DIRECTORY"

// acmeClient returns the ACME client override or nil for the autocert default.
func acmeClient() *acme.Client {
	u := strings.TrimSpace(os.Getenv(EnvACMEDirectory))
	if u == "" {
		return nil
	}
	return &acme.Client{DirectoryURL: u}
}
