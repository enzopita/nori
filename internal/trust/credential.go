package trust

import (
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

const credentialPrefix = "nori_"

var (
	// ErrNotCredential means that a text is not a credential made by Nori.
	ErrNotCredential = errors.New("this is not a Nori token")
	// ErrUntrustedServer means that a server is not the one that created the
	// credential, or cannot prove it.
	ErrUntrustedServer = errors.New("this is not the server that created the token, so nothing was sent to it")
)

// NewCredential creates a random credential for a server. It starts with the
// fingerprint of the server, so that whoever holds it can recognize the server
// before sending it.
func NewCredential(server Fingerprint) string {
	return credentialPrefix + server.String() + "_" + rand.Text()
}

// ParseCredential returns the fingerprint of the server that created a
// credential, or ErrNotCredential.
func ParseCredential(credential string) (server Fingerprint, err error) {
	rest, hasPrefix := strings.CutPrefix(credential, credentialPrefix)
	fingerprint, secret, hasSecret := strings.Cut(rest, "_")
	decoded, err := hex.DecodeString(fingerprint)
	if !hasPrefix || !hasSecret || secret == "" || err != nil || len(decoded) != len(server) {
		return server, ErrNotCredential
	}
	return Fingerprint(decoded), nil
}

// ClientConfig returns a TLS configuration that only completes a connection
// with the server that has this fingerprint, whatever its address is.
func ClientConfig(server Fingerprint) *tls.Config {
	return &tls.Config{
		MinVersion: tls.VersionTLS13,
		// The usual verification accepts any public authority and depends on the
		// address. VerifyConnection replaces it and accepts one authority only.
		InsecureSkipVerify: true, //nolint:gosec // G402: see above
		VerifyConnection: func(state tls.ConnectionState) error {
			return verify(server, state.PeerCertificates)
		},
	}
}

// verify checks that the first certificate was issued by the authority with the
// fingerprint. Presenting the certificate of that authority proves nothing,
// because anyone can obtain it.
func verify(server Fingerprint, presented []*x509.Certificate) error {
	for _, certificate := range presented {
		if fingerprintOf(certificate) != server {
			continue
		}
		authority := x509.NewCertPool()
		authority.AddCert(certificate)
		if _, err := presented[0].Verify(x509.VerifyOptions{Roots: authority}); err != nil {
			return fmt.Errorf("%w: %w", ErrUntrustedServer, err)
		}
		return nil
	}
	return ErrUntrustedServer
}
