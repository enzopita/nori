package store

import (
	"context"
	"database/sql"
	"errors"
)

const authorityKeyLabel = "certificate authority key"

// Authority returns the certificate authority and its private key, or
// ErrNotFound.
func (s *Store) Authority(ctx context.Context) (certificate, key []byte, err error) {
	var sealed []byte
	err = s.db.QueryRowContext(ctx, `SELECT certificate, sealed_key FROM certificate_authority`).
		Scan(&certificate, &sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, ErrNotFound
	}
	if err != nil {
		return nil, nil, err
	}
	key, err = s.sealer.open(authorityKeyLabel, sealed)
	if err != nil {
		return nil, nil, err
	}
	return certificate, key, nil
}

// SaveAuthority stores the certificate authority. There is only one, and it is
// never replaced.
func (s *Store) SaveAuthority(ctx context.Context, certificate, key []byte) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO certificate_authority (id, certificate, sealed_key) VALUES (1, ?, ?)`,
		certificate, s.sealer.seal(authorityKeyLabel, key))
	return err
}
