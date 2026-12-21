package test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"testing"
	"time"
)

// impostor is a server that is not the one a person signed in to. It keeps
// whatever clients send to it.
type impostor struct {
	listener net.Listener
	received output
}

// forgedCertificate returns a certificate that looks like the one of a server.
// It can come with certificates that belong to someone else.
func forgedCertificate(t *testing.T, stolen ...[]byte) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "Nori server"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1)},
	}
	own, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: append([][]byte{own}, stolen...), PrivateKey: key}
}

func startImpostor(t *testing.T, address string, certificate tls.Certificate) *impostor {
	t.Helper()
	listener, err := tls.Listen("tcp", address, &tls.Config{Certificates: []tls.Certificate{certificate}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	i := &impostor{listener: listener}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				request := make([]byte, 4096)
				n, _ := conn.Read(request)
				i.received.Write(request[:n])
			}()
		}
	}()
	return i
}

// publicCertificates returns what any visitor can learn about a server.
func publicCertificates(t *testing.T, address string) [][]byte {
	t.Helper()
	conn, err := tls.Dial("tcp", address, &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var certificates [][]byte
	for _, certificate := range conn.ConnectionState().PeerCertificates {
		certificates = append(certificates, certificate.Raw)
	}
	return certificates
}

func (i *impostor) checkReceivedNothing(t *testing.T) {
	t.Helper()
	if received := i.received.String(); received != "" {
		t.Errorf("the impostor received %q", received)
	}
}
