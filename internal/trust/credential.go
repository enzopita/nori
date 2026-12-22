package trust

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
)

var credentialPattern = regexp.MustCompile(`^nori_([0-9a-f]{64})_[A-Z2-7]+$`)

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
	return "nori_" + server.String() + "_" + rand.Text()
}

// ParseCredential returns the fingerprint of the server that created a
// credential, or ErrNotCredential.
func ParseCredential(credential string) (Fingerprint, error) {
	match := credentialPattern.FindStringSubmatch(credential)
	if match == nil {
		return Fingerprint{}, ErrNotCredential
	}
	var server Fingerprint
	if _, err := hex.Decode(server[:], []byte(match[1])); err != nil {
		return Fingerprint{}, err
	}
	return server, nil
}

// Dial connects to the server at address, as host:port. It fails with
// ErrUntrustedServer, before sending anything, unless the server proves to be
// the one with this fingerprint, whatever its address is.
func Dial(ctx context.Context, address string, server Fingerprint) (net.Conn, error) {
	return dial(ctx, address, clientConfig(server))
}

func dial(ctx context.Context, address string, config *tls.Config) (net.Conn, error) {
	conn, err := new(net.Dialer).DialContext(ctx, "tcp", address)
	if err != nil {
		return nil, err
	}
	secure := tls.Client(conn, config)
	if err := secure.HandshakeContext(ctx); err != nil {
		if !lostConnection(ctx, err) && !errors.Is(err, ErrUntrustedServer) {
			err = fmt.Errorf("%w: %w", ErrUntrustedServer, err)
		}
		return nil, errors.Join(err, conn.Close())
	}
	return secure, nil
}

// lostConnection reports whether a handshake failed because the connection
// failed or ended, which says nothing about who the server is.
func lostConnection(ctx context.Context, err error) bool {
	_, isNetwork := errors.AsType[net.Error](err)
	return isNetwork || ctx.Err() != nil || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

func clientConfig(server Fingerprint) *tls.Config {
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
