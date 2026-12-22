// Package trust owns the certificate authority, which is how people and
// machines recognize their server.
package trust

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"errors"
	"net"
	"time"

	"github.com/enzopita/nori/internal/store"
)

const (
	validity = 10 * 365 * 24 * time.Hour
	// clockSkew lets a computer whose clock is behind accept a new certificate.
	clockSkew = 24 * time.Hour
)

// Fingerprint identifies a certificate: the SHA-256 of it. A server is
// identified by the certificate of its authority, and a machine by its own.
type Fingerprint [sha256.Size]byte

func fingerprintOf(certificate *x509.Certificate) Fingerprint {
	return fingerprintOfRaw(certificate.Raw)
}

func fingerprintOfRaw(certificate []byte) Fingerprint { return sha256.Sum256(certificate) }

func (f Fingerprint) String() string { return hex.EncodeToString(f[:]) }

// MarshalText writes the fingerprint as String does.
func (f Fingerprint) MarshalText() ([]byte, error) { return hex.AppendEncode(nil, f[:]), nil }

// UnmarshalText reads what MarshalText writes.
func (f *Fingerprint) UnmarshalText(text []byte) error {
	if hex.DecodedLen(len(text)) != len(f) {
		return errors.New("this is not a fingerprint")
	}
	_, err := hex.Decode(f[:], text)
	return err
}

// Authority is the certificate authority of one server.
type Authority struct {
	certificate *x509.Certificate
	key         *ecdsa.PrivateKey
}

// OpenAuthority returns the authority kept in the store, creating it on the
// first start.
func OpenAuthority(ctx context.Context, s *store.Store) (*Authority, error) {
	certificate, key, err := s.Authority(ctx)
	if errors.Is(err, store.ErrNotFound) {
		return createAuthority(ctx, s)
	}
	if err != nil {
		return nil, err
	}
	return parseAuthority(certificate, key)
}

func parseAuthority(certificate, key []byte) (*Authority, error) {
	parsedCertificate, err := x509.ParseCertificate(certificate)
	if err != nil {
		return nil, err
	}
	parsedKey, err := x509.ParseECPrivateKey(key)
	if err != nil {
		return nil, err
	}
	return &Authority{certificate: parsedCertificate, key: parsedKey}, nil
}

// Fingerprint identifies this authority.
func (a *Authority) Fingerprint() Fingerprint { return fingerprintOf(a.certificate) }

// ServerCertificate issues a certificate for the server, followed by the
// certificate of the authority.
func (a *Authority) ServerCertificate() (tls.Certificate, error) {
	template := newTemplate("Nori server")
	template.KeyUsage = x509.KeyUsageDigitalSignature
	template.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
	template.DNSNames = []string{"localhost"}
	template.IPAddresses = []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	der, err := x509.CreateCertificate(rand.Reader, template, a.certificate, key.Public(), a.key)
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.Certificate{Certificate: [][]byte{der, a.certificate.Raw}, PrivateKey: key}, nil
}

// createAuthority creates the authority and keeps it in the store.
func createAuthority(ctx context.Context, s *store.Store) (*Authority, error) {
	template := newTemplate("Nori certificate authority")
	template.IsCA = true
	template.KeyUsage = x509.KeyUsageCertSign
	template.MaxPathLenZero = true

	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	certificate, err := x509.CreateCertificate(rand.Reader, template, template, private.Public(), private)
	if err != nil {
		return nil, err
	}
	key, err := x509.MarshalECPrivateKey(private)
	if err != nil {
		return nil, err
	}
	if err := s.SaveAuthority(ctx, certificate, key); err != nil {
		return nil, err
	}
	return parseAuthority(certificate, key)
}

func newTemplate(name string) *x509.Certificate {
	now := time.Now()
	return &x509.Certificate{
		Subject:               pkix.Name{CommonName: name},
		NotBefore:             now.Add(-clockSkew),
		NotAfter:              now.Add(validity),
		BasicConstraintsValid: true,
	}
}
