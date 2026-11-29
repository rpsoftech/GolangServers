package updater

import "crypto/ed25519"
import "encoding/base64"

// TestingSetPublicKey replaces the trusted release key until the returned
// function is called. It exists for tests of programs that use the updater
// with fixtures signed by a throw-away key. The key is a constant in
// production code and no configuration file or message can reach this
// function.
func TestingSetPublicKey(pub ed25519.PublicKey) (restore func()) {
	old := releasePublicKeyB64
	releasePublicKeyB64 = base64.StdEncoding.EncodeToString(pub)
	return func() { releasePublicKeyB64 = old }
}
