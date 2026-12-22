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
	"fmt"
	"net"
	"slices"
	"time"

	"github.com/enzopita/nori/internal/store"
)

const (
	validity = 10 * 365 * 24 * time.Hour
	// serverValidity is short because the server gets a new certificate for every
	// connection, and because some systems refuse one that lasts for years.
	serverValidity = 365 * 24 * time.Hour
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

// serverCertificates issues the certificates with which the server proves who it
// is to tools that verify its address, and not only its authority.
type serverCertificates struct {
	authority *Authority
	key       *ecdsa.PrivateKey
	names     []string
	addresses []net.IP
}

// serverCertificates returns what issues the certificates of a server that these
// hosts lead to, besides its own computer.
func (a *Authority) serverCertificates(hosts []string) (*serverCertificates, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	s := &serverCertificates{
		authority: a,
		key:       key,
		names:     []string{"localhost"},
		addresses: []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback},
	}
	for _, host := range hosts {
		if address := net.ParseIP(host); address != nil {
			s.addresses = append(s.addresses, address)
		} else {
			s.names = append(s.names, host)
		}
	}
	return s, nil
}

// issue returns a certificate for the address where a connection arrived,
// followed by the certificate of the authority. The addresses of a computer
// change while the server runs, and only the connection says which one was used.
func (s *serverCertificates) issue(client *tls.ClientHelloInfo) (*tls.Certificate, error) {
	arrived, ok := client.Conn.LocalAddr().(*net.TCPAddr)
	if !ok {
		return nil, fmt.Errorf("%s is not an address that a certificate can have", client.Conn.LocalAddr())
	}
	template := newTemplate("Nori server", serverValidity)
	template.KeyUsage = x509.KeyUsageDigitalSignature
	template.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
	template.DNSNames = s.names
	template.IPAddresses = append(slices.Clone(s.addresses), arrived.IP)
	certificate, err := x509.CreateCertificate(rand.Reader, template, s.authority.certificate, s.key.Public(), s.authority.key)
	if err != nil {
		return nil, err
	}
	return &tls.Certificate{Certificate: [][]byte{certificate, s.authority.certificate.Raw}, PrivateKey: s.key}, nil
}

// createAuthority creates the authority and keeps it in the store.
func createAuthority(ctx context.Context, s *store.Store) (*Authority, error) {
	template := newTemplate("Nori certificate authority", validity)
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

func newTemplate(name string, validity time.Duration) *x509.Certificate {
	now := time.Now()
	return &x509.Certificate{
		Subject:               pkix.Name{CommonName: name},
		NotBefore:             now.Add(-clockSkew),
		NotAfter:              now.Add(validity),
		BasicConstraintsValid: true,
	}
}
