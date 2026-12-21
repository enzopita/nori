package store

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

const (
	keyName = "nori.key"
	keySize = 32
)

// sealer encrypts the secrets in the database with a key kept in a separate
// file, so that a leaked copy of the database does not reveal them (ADR 0006).
type sealer struct{ aead cipher.AEAD }

func openSealer(dir, database string) (sealer, error) {
	path := filepath.Join(dir, keyName)
	key, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		// Only data that does not exist yet can take a new key.
		_, err = os.Stat(database)
		if err == nil {
			return sealer{}, fmt.Errorf("%s exists but its key %s is missing: restore the key to use this data", database, path)
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return sealer{}, err
		}
		key, err = createKey(path)
	}
	if err != nil {
		return sealer{}, err
	}
	if len(key) != keySize {
		return sealer{}, fmt.Errorf("%s is damaged: it has %d bytes instead of %d", path, len(key), keySize)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return sealer{}, err
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return sealer{}, err
	}
	return sealer{aead}, nil
}

func createKey(path string) ([]byte, error) {
	key := make([]byte, keySize)
	rand.Read(key)
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	_, err = file.Write(key)
	if err := errors.Join(err, file.Sync(), file.Close()); err != nil {
		// Half a key would make every later start fail, with nothing to restore.
		return nil, errors.Join(err, os.Remove(path))
	}
	return key, nil
}

// seal encrypts a secret. The label names what the secret is, so that one
// sealed value cannot be passed off as another.
func (s sealer) seal(label string, secret []byte) []byte {
	return s.aead.Seal(nil, nil, secret, []byte(label)) //nolint:gosec // G407: this AEAD creates its own nonce
}

func (s sealer) open(label string, sealed []byte) ([]byte, error) {
	secret, err := s.aead.Open(nil, nil, sealed, []byte(label))
	if err != nil {
		return nil, fmt.Errorf("decrypt the %s: %s does not belong to this data", label, keyName)
	}
	return secret, nil
}
