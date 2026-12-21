package trust

import "crypto/rand"

const credentialPrefix = "nori_"

// NewCredential creates a random credential for a server. It starts with the
// fingerprint of the server, so that whoever holds it can recognize the server
// before sending it.
func NewCredential(server Fingerprint) string {
	return credentialPrefix + server.String() + "_" + rand.Text()
}
