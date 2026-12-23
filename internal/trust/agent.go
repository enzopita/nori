package trust

import (
	"context"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"slices"
)

// AgentProtocol is what an agent asks for when it connects, so that one port
// serves both the API and the agents. Only a connection that asks for it needs
// the certificate of a machine.
const AgentProtocol = "nori-agent"

// ErrNotCertificateRequest means that some bytes are not a request for a
// certificate, that whoever made them does not have the private key, or that the
// key is of another kind.
var ErrNotCertificateRequest = errors.New("this is not a valid request for the certificate of an ML-DSA-65 key")

// AgentKey is how an agent proves which machine it is on. The private key is
// created on that machine and never leaves it.
type AgentKey struct {
	Private     []byte
	Certificate []byte // empty until the server issues it
}

// NewAgentKey creates a private key, and the request for its certificate, which
// is what a server needs to issue it.
func NewAgentKey() (key AgentKey, request []byte, err error) {
	private, err := mldsa.GenerateKey(mldsa.MLDSA65())
	if err != nil {
		return AgentKey{}, nil, err
	}
	request, err = x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, private)
	if err != nil {
		return AgentKey{}, nil, err
	}
	encoded, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		return AgentKey{}, nil, err
	}
	return AgentKey{Private: encoded}, request, nil
}

// AgentCertificate issues the certificate of the agent that made a request. It
// proves nothing but which machine the agent is on, so it cannot be used to
// pose as the server. It returns ErrNotCertificateRequest if the request is not
// valid.
func (a *Authority) AgentCertificate(request []byte) (certificate []byte, _ Fingerprint, err error) {
	parsed, err := x509.ParseCertificateRequest(request)
	if err != nil {
		return nil, Fingerprint{}, ErrNotCertificateRequest
	}
	if parsed.SignatureAlgorithm != x509.MLDSA65 {
		return nil, Fingerprint{}, ErrNotCertificateRequest
	}
	if err := parsed.CheckSignature(); err != nil {
		return nil, Fingerprint{}, ErrNotCertificateRequest
	}
	// Only the public key of the request counts: the rest is for the server to
	// decide.
	template := newTemplate("Nori agent", validity)
	template.KeyUsage = x509.KeyUsageDigitalSignature
	template.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
	certificate, err = a.mldsa.issue(template, parsed.PublicKey)
	if err != nil {
		return nil, Fingerprint{}, err
	}
	return certificate, fingerprintOfRaw(certificate), nil
}

// ServerConfig is how the server proves who it is, and how it recognizes the
// agents that it gave a certificate to. The hosts are the names and addresses
// that lead to the server, and that it cannot find out on its own.
func (a *Authority) ServerConfig(hosts []string) (*tls.Config, error) {
	certificates, err := a.serverCertificates(hosts)
	if err != nil {
		return nil, err
	}
	authority := x509.NewCertPool()
	authority.AddCert(a.mldsa.certificate)
	forAgents := &tls.Config{
		GetCertificate: certificates.issue,
		MinVersion:     tls.VersionTLS13,
		NextProtos:     []string{AgentProtocol},
		ClientAuth:     tls.RequireAndVerifyClientCert,
		ClientCAs:      authority,
	}
	return &tls.Config{
		GetCertificate: certificates.issue,
		MinVersion:     tls.VersionTLS13,
		GetConfigForClient: func(client *tls.ClientHelloInfo) (*tls.Config, error) {
			if slices.Contains(client.SupportedProtos, AgentProtocol) {
				return forAgents, nil
			}
			return nil, nil //nolint:nilnil // crypto/tls then uses the config around this one
		},
	}, nil
}

// AgentOf returns the fingerprint of the certificate that an agent proved to
// have when it connected.
func AgentOf(conn *tls.Conn) (Fingerprint, error) {
	certificates := conn.ConnectionState().PeerCertificates
	if len(certificates) == 0 {
		return Fingerprint{}, errors.New("the connection has no certificate of an agent")
	}
	return fingerprintOf(certificates[0]), nil
}

// Refused reports whether the server refused an agent while it was connecting,
// because it did not prove which machine it is on. An agent that gave up, or
// that lost the network, was not refused.
func Refused(ctx context.Context, conn *tls.Conn) bool {
	state := conn.ConnectionState()
	if state.HandshakeComplete || state.NegotiatedProtocol != AgentProtocol {
		return false
	}
	// This returns again how it ended, unless ctx is done.
	err := conn.HandshakeContext(context.WithoutCancel(ctx))
	_, failed := errors.AsType[net.Error](err)
	return !failed && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF)
}

// Fingerprint identifies the certificate of the key.
func (k AgentKey) Fingerprint() Fingerprint { return fingerprintOfRaw(k.Certificate) }

// TLS returns the key in the form that a connection takes.
func (k AgentKey) TLS() (tls.Certificate, error) {
	private, err := parseKey(k.Private)
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.Certificate{Certificate: [][]byte{k.Certificate}, PrivateKey: private}, nil
}

// DialAsAgent connects an agent to its server, as Dial does. The server refuses
// a certificate that it does not accept only after this returns.
func DialAsAgent(ctx context.Context, address string, server Fingerprint, agent tls.Certificate) (net.Conn, error) {
	config := clientConfig(server)
	config.NextProtos = []string{AgentProtocol}
	config.Certificates = []tls.Certificate{agent}
	return dial(ctx, address, config)
}
