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

// Fingerprint identifies a certificate authority: the SHA-256 of its certificate.
type Fingerprint [sha256.Size]byte

func fingerprintOf(certificate *x509.Certificate) Fingerprint { return sha256.Sum256(certificate.Raw) }

func (f Fingerprint) String() string { return hex.EncodeToString(f[:]) }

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
		if certificate, key, err = createAuthority(); err == nil {
			err = s.SaveAuthority(ctx, certificate, key)
		}
	}
	if err != nil {
		return nil, err
	}

	a := &Authority{}
	if a.certificate, err = x509.ParseCertificate(certificate); err != nil {
		return nil, err
	}
	a.key, err = x509.ParseECPrivateKey(key)
	return a, err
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

func createAuthority() (certificate, key []byte, err error) {
	template := newTemplate("Nori certificate authority")
	template.IsCA = true
	template.KeyUsage = x509.KeyUsageCertSign
	template.MaxPathLenZero = true

	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	if certificate, err = x509.CreateCertificate(rand.Reader, template, template, private.Public(), private); err != nil {
		return nil, nil, err
	}
	key, err = x509.MarshalECPrivateKey(private)
	return certificate, key, err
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
