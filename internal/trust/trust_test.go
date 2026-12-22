package trust_test

import (
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"math/big"
	"net"
	"testing"
	"time"

	"github.com/enzopita/nori/internal/store"
	"github.com/enzopita/nori/internal/trust"
)

// identity is a server, with what an attacker with a quantum computer has of it:
// the private key of the authority with ECDSA, which the public one reveals.
type identity struct {
	authority *trust.Authority
	stored    store.Authority
	stolenKey *ecdsa.PrivateKey
}

func newIdentity(t *testing.T) identity {
	t.Helper()
	s, err := store.Open(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	authority, err := trust.OpenAuthority(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := s.Authority(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := x509.ParsePKCS8PrivateKey(stored.ECDSA.Key)
	if err != nil {
		t.Fatal(err)
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok {
		t.Fatalf("the key is a %T", parsed)
	}
	return identity{authority, stored, key}
}

// forge returns a certificate for a new key, signed with the stolen key.
func (i identity) forge(t *testing.T, usage x509.ExtKeyUsage) tls.Certificate {
	t.Helper()
	authority, err := x509.ParseCertificate(i.stored.ECDSA.Certificate)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		ExtKeyUsage:  []x509.ExtKeyUsage{usage},
	}
	certificate, err := x509.CreateCertificate(rand.Reader, template, authority, i.stolenKey.Public(), i.stolenKey)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{certificate}, PrivateKey: i.stolenKey}
}

// serve answers one connection with a config, and returns its address and how
// the handshake ended.
func serve(t *testing.T, config *tls.Config) (address string, ended <-chan error) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	result := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			result <- err
			return
		}
		defer conn.Close()
		result <- tls.Server(conn, config).HandshakeContext(t.Context())
	}()
	return listener.Addr().String(), result
}

// onlyECDSA is how a server proves who it is to a client that knows only ECDSA.
func (i identity) onlyECDSA(t *testing.T) *tls.Config {
	t.Helper()
	config, err := i.authority.ServerConfig(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &tls.Config{
		NextProtos: []string{trust.AgentProtocol},
		GetCertificate: func(client *tls.ClientHelloInfo) (*tls.Certificate, error) {
			older := *client
			older.SignatureSchemes = []tls.SignatureScheme{tls.ECDSAWithP256AndSHA256}
			return config.GetCertificate(&older)
		},
	}
}

// agentCertificate returns the certificate of a machine that joined.
func (i identity) agentCertificate(t *testing.T) tls.Certificate {
	t.Helper()
	key, request, err := trust.NewAgentKey()
	if err != nil {
		t.Fatal(err)
	}
	if key.Certificate, _, err = i.authority.AgentCertificate(request); err != nil {
		t.Fatal(err)
	}
	certificate, err := key.TLS()
	if err != nil {
		t.Fatal(err)
	}
	return certificate
}

func TestServerThatOnlyProvesTheAuthorityWithECDSAIsRefused(t *testing.T) {
	t.Parallel()
	i := newIdentity(t)
	agent := i.agentCertificate(t)
	forged := i.forge(t, x509.ExtKeyUsageServerAuth)
	forged.Certificate = append(forged.Certificate, i.stored.ECDSA.Certificate, i.stored.MLDSA.Certificate)

	for name, config := range map[string]*tls.Config{
		"although it is the right one": i.onlyECDSA(t),
		"although it also presents the authority with ML-DSA": {
			NextProtos: []string{trust.AgentProtocol}, Certificates: []tls.Certificate{forged},
		},
	} {
		for who, dial := range map[string]func(address string) (net.Conn, error){
			"by nori": func(address string) (net.Conn, error) {
				return trust.Dial(t.Context(), address, i.authority.Fingerprint())
			},
			"by an agent": func(address string) (net.Conn, error) {
				return trust.DialAsAgent(t.Context(), address, i.authority.Fingerprint(), agent)
			},
		} {
			t.Run(who+" "+name, func(t *testing.T) {
				t.Parallel()
				address, _ := serve(t, config)
				conn, err := dial(address)
				if err == nil {
					conn.Close()
				}
				if !errors.Is(err, trust.ErrUntrustedServer) {
					t.Errorf("the connection ended with %v, want %v", err, trust.ErrUntrustedServer)
				}
			})
		}
	}
}

func TestServerAcceptsOnlyAgentsThatItsAuthorityWithMLDSASigned(t *testing.T) {
	t.Parallel()
	i := newIdentity(t)
	config, err := i.authority.ServerConfig(nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, test := range map[string]struct {
		certificate tls.Certificate
		accepted    bool
	}{
		"with ML-DSA": {i.agentCertificate(t), true},
		"with ECDSA":  {i.forge(t, x509.ExtKeyUsageClientAuth), false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			address, ended := serve(t, config)
			conn, err := tls.Dial("tcp", address, &tls.Config{
				InsecureSkipVerify: true,
				NextProtos:         []string{trust.AgentProtocol},
				// Go would not send a certificate that the server says it does not accept.
				GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return &test.certificate, nil },
			})
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if err := <-ended; (err == nil) != test.accepted {
				t.Errorf("the handshake of the server ended with %v", err)
			}
		})
	}
}
