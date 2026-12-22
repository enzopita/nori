package store

import (
	"context"
	"database/sql"
	"errors"
)

// Names of the sealed keys.
const (
	mldsaKeyLabel = "certificate authority key"
	ecdsaKeyLabel = "certificate authority key with ECDSA"
)

// Authority is the certificate authority of the server, which signs in two ways.
type Authority struct{ MLDSA, ECDSA KeyPair }

// KeyPair is a certificate and its private key.
type KeyPair struct{ Certificate, Key []byte }

// Authority returns the certificate authority, or ErrNotFound.
func (s *Store) Authority(ctx context.Context) (Authority, error) {
	var a Authority
	var sealedMLDSAKey, sealedECDSAKey []byte
	err := s.db.QueryRowContext(ctx, `SELECT mldsa_certificate, sealed_mldsa_key, ecdsa_certificate, sealed_ecdsa_key
		FROM certificate_authority`).Scan(&a.MLDSA.Certificate, &sealedMLDSAKey, &a.ECDSA.Certificate, &sealedECDSAKey)
	if errors.Is(err, sql.ErrNoRows) {
		return Authority{}, ErrNotFound
	}
	if err != nil {
		return Authority{}, err
	}
	if a.MLDSA.Key, err = s.sealer.open(mldsaKeyLabel, sealedMLDSAKey); err != nil {
		return Authority{}, err
	}
	if a.ECDSA.Key, err = s.sealer.open(ecdsaKeyLabel, sealedECDSAKey); err != nil {
		return Authority{}, err
	}
	return a, nil
}

// SaveAuthority stores the certificate authority. There is only one, and it is
// never replaced.
func (s *Store) SaveAuthority(ctx context.Context, a Authority) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO certificate_authority
			(id, mldsa_certificate, sealed_mldsa_key, ecdsa_certificate, sealed_ecdsa_key) VALUES (1, ?, ?, ?, ?)`,
		a.MLDSA.Certificate, s.sealer.seal(mldsaKeyLabel, a.MLDSA.Key),
		a.ECDSA.Certificate, s.sealer.seal(ecdsaKeyLabel, a.ECDSA.Key))
	return err
}
