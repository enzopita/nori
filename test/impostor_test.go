package test

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"fmt"
	"math/big"
	"net"
	"sync"
	"testing"
	"time"
)

// impostor is a server that is not the one a person signed in to. It keeps
// whatever clients send to it.
type impostor struct {
	listener net.Listener
	received output
	heardAll chan struct{} // closed once it stopped, and heard every client out
}

func newMLDSAKey(t *testing.T) *mldsa.PrivateKey {
	t.Helper()
	key, err := mldsa.GenerateKey(mldsa.MLDSA65())
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func newECDSAKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// forgedCertificate returns a certificate that looks like the one of a server,
// for a key. It can come with certificates that belong to someone else.
func forgedCertificate(t *testing.T, key crypto.Signer, stolen ...[]byte) tls.Certificate {
	t.Helper()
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
	i := &impostor{listener: listener, heardAll: make(chan struct{})}
	t.Cleanup(func() { listener.Close(); <-i.heardAll }) // nothing of it outlives the test
	go func() {
		defer close(i.heardAll)
		var clients sync.WaitGroup
		defer clients.Wait()
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			clients.Go(func() {
				defer conn.Close()
				if err := conn.SetDeadline(time.Now().Add(patience)); err != nil {
					t.Errorf("the impostor cannot give up on a client that stays silent: %v", err)
					return
				}
				request := make([]byte, 4096)
				n, _ := conn.Read(request) //nolint:errcheck // it fails when the client refuses the impostor, and then n is 0
				fmt.Fprintf(&i.received, "%s", request[:n])
			})
		}
	}()
	return i
}

// publicCertificates returns what any visitor can learn about a server.
func publicCertificates(t *testing.T, address string) [][]byte {
	t.Helper()
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: patience}, "tcp", address, &tls.Config{InsecureSkipVerify: true})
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

// checkReceivedNothing stops the impostor, and checks what its clients sent
// until then. A client that has ended had its connection accepted, because it
// could not learn who the impostor is before that.
func (i *impostor) checkReceivedNothing(t *testing.T) {
	t.Helper()
	i.listener.Close()
	<-i.heardAll
	if received := i.received.String(); received != "" {
		t.Errorf("the impostor received %q", received)
	}
}
