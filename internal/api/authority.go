package api

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
)

// CertificateAuthority is what another tool needs to verify the server.
type CertificateAuthority struct {
	Fingerprint  string `json:"fingerprint" doc:"Fingerprint of the server, which is in every token that it creates"`
	Certificates string `json:"certificates" doc:"Certificates of the authority, in PEM. The first one has ML-DSA, and the fingerprint is its own. The other one is for tools that know only ECDSA"`
}

// registerCertificateAuthority offers the certificate authority to anyone with an
// access token. A caller has to recognize the server by its fingerprint first, as
// nori does, because an impostor would answer with a certificate authority of its
// own.
func (r routes) registerCertificateAuthority() {
	type response struct{ Body CertificateAuthority }
	huma.Register(r.api, huma.Operation{
		OperationID: "get-certificate-authority",
		Method:      http.MethodGet,
		Path:        CertificateAuthorityPath,
		Summary:     "Show the certificate authority of the server, with which other tools can verify it",
	}, func(context.Context, *struct{}) (*response, error) {
		return &response{Body: CertificateAuthority{Fingerprint: r.authority.Fingerprint().String(), Certificates: r.authority.PEM()}}, nil
	})
}
