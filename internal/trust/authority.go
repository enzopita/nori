// Package trust owns the certificate authority, which is how people and
// machines recognize their server.
package trust

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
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
// identified by the certificate of its authority with ML-DSA, and a machine by
// its own.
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

// Authority is the certificate authority of one server. It signs in two ways
// (ADR 0009).
type Authority struct {
	mldsa issuer // the only one that Nori trusts, because a quantum computer cannot fake it
	ecdsa issuer // for other tools, because many do not know ML-DSA
}

// issuer is a certificate that signs others, and its private key.
type issuer struct {
	certificate *x509.Certificate
	key         crypto.Signer
}

// OpenAuthority returns the authority kept in the store, creating it on the
// first start.
func OpenAuthority(ctx context.Context, s *store.Store) (*Authority, error) {
	stored, err := s.Authority(ctx)
	if errors.Is(err, store.ErrNotFound) {
		return createAuthority(ctx, s)
	}
	if err != nil {
		return nil, err
	}
	return parseAuthority(stored)
}

// createAuthority creates the authority and keeps it in the store.
func createAuthority(ctx context.Context, s *store.Store) (*Authority, error) {
	mldsaKey, ecdsaKey, err := newKeys()
	if err != nil {
		return nil, err
	}
	var created store.Authority
	if created.MLDSA, err = newIssuer("Nori certificate authority", mldsaKey); err != nil {
		return nil, err
	}
	// Tools look for the authority by its name, so the two have different ones.
	if created.ECDSA, err = newIssuer("Nori certificate authority (ECDSA)", ecdsaKey); err != nil {
		return nil, err
	}
	if err := s.SaveAuthority(ctx, created); err != nil {
		return nil, err
	}
	return parseAuthority(created)
}

// newKeys creates a private key of each kind.
func newKeys() (mldsaKey, ecdsaKey crypto.Signer, err error) {
	if mldsaKey, err = mldsa.GenerateKey(mldsa.MLDSA65()); err != nil {
		return nil, nil, err
	}
	if ecdsaKey, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader); err != nil {
		return nil, nil, err
	}
	return mldsaKey, ecdsaKey, nil
}

// newIssuer creates the certificate with which a key signs others.
func newIssuer(name string, key crypto.Signer) (store.KeyPair, error) {
	template := newTemplate(name, validity)
	template.IsCA = true
	template.KeyUsage = x509.KeyUsageCertSign
	template.MaxPathLenZero = true
	certificate, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		return store.KeyPair{}, err
	}
	encoded, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return store.KeyPair{}, err
	}
	return store.KeyPair{Certificate: certificate, Key: encoded}, nil
}

func parseAuthority(stored store.Authority) (*Authority, error) {
	mldsaIssuer, err := parseIssuer(stored.MLDSA)
	if err != nil {
		return nil, err
	}
	ecdsaIssuer, err := parseIssuer(stored.ECDSA)
	if err != nil {
		return nil, err
	}
	return &Authority{mldsa: mldsaIssuer, ecdsa: ecdsaIssuer}, nil
}

func parseIssuer(stored store.KeyPair) (issuer, error) {
	certificate, err := x509.ParseCertificate(stored.Certificate)
	if err != nil {
		return issuer{}, err
	}
	key, err := parseKey(stored.Key)
	if err != nil {
		return issuer{}, err
	}
	return issuer{certificate, key}, nil
}

func parseKey(encoded []byte) (crypto.Signer, error) {
	key, err := x509.ParsePKCS8PrivateKey(encoded)
	if err != nil {
		return nil, err
	}
	signer, ok := key.(crypto.Signer)
	if !ok {
		return nil, fmt.Errorf("a key of type %T cannot sign", key)
	}
	return signer, nil
}

// Fingerprint identifies this authority.
func (a *Authority) Fingerprint() Fingerprint { return fingerprintOf(a.mldsa.certificate) }

// PEM returns the certificates of the authority as other tools take them. The
// first one is the one with ML-DSA.
func (a *Authority) PEM() string {
	var text []byte
	for _, issuer := range []issuer{a.mldsa, a.ecdsa} {
		text = append(text, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: issuer.certificate.Raw})...)
	}
	return string(text)
}

// issue signs a certificate for a public key.
func (i issuer) issue(template *x509.Certificate, public crypto.PublicKey) ([]byte, error) {
	return x509.CreateCertificate(rand.Reader, template, i.certificate, public, i.key)
}

// serverCertificates issues the certificates with which the server proves who it
// is to tools that verify its address, and not only its authority.
type serverCertificates struct {
	authority          *Authority
	mldsaKey, ecdsaKey crypto.Signer
	names              []string
	addresses          []net.IP
}

// serverCertificates returns what issues the certificates of a server that these
// hosts lead to, besides its own computer.
func (a *Authority) serverCertificates(hosts []string) (*serverCertificates, error) {
	mldsaKey, ecdsaKey, err := newKeys()
	if err != nil {
		return nil, err
	}
	s := &serverCertificates{
		authority: a,
		mldsaKey:  mldsaKey,
		ecdsaKey:  ecdsaKey,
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
	authority, key := s.authority.ecdsa, s.ecdsaKey
	if slices.Contains(client.SignatureSchemes, tls.MLDSA65) {
		authority, key = s.authority.mldsa, s.mldsaKey
	}
	certificate, err := authority.issue(template, key.Public())
	if err != nil {
		return nil, err
	}
	return &tls.Certificate{Certificate: [][]byte{certificate, authority.certificate.Raw}, PrivateKey: key}, nil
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
