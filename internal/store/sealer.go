package store

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

const (
	keyName = "nori.key"
	keySize = 32
)

// sealer encrypts the secrets in the database with a key kept in a separate
// file, so that a leaked copy of the database does not reveal them (ADR 0006).
type sealer struct {
	aead   cipher.AEAD
	digest []byte // key for digests
}

func openSealer(dir, database string) (sealer, error) {
	key, err := openKey(filepath.Join(dir, keyName), database)
	if err != nil {
		return sealer{}, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return sealer{}, err
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return sealer{}, err
	}
	digest, err := hkdf.Key(sha256.New, key, nil, "digests", sha256.Size)
	if err != nil {
		return sealer{}, err
	}
	return sealer{aead, digest}, nil
}

// openKey returns the key in the file at path, creating it for a database that
// does not exist yet. If a start ended before it wrote the whole key, there is no
// database either, so the next one writes the key again.
func openKey(path, database string) ([]byte, error) {
	// This comes before the key is read: another start creates the database only
	// once its key is whole.
	_, err := os.Stat(database)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	hasData := err == nil
	key, err := os.ReadFile(path)
	missing := errors.Is(err, fs.ErrNotExist)
	switch {
	case err != nil && !missing:
		return nil, err
	case len(key) == keySize:
		return key, nil
	case !hasData:
		return createKey(path)
	case missing:
		return nil, fmt.Errorf("%s exists but its key %s is missing: restore the key to use this data", database, path)
	default:
		return nil, damagedKeyError(path, key)
	}
}

func damagedKeyError(path string, key []byte) error {
	return fmt.Errorf("%s is damaged: its size is %d instead of %d bytes", path, len(key), keySize)
}

// createKey returns a new key, which it writes in the file at path, or the one
// that another start wrote there at this moment.
func createKey(path string) ([]byte, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	key, err := writeKey(file)
	if err := errors.Join(err, file.Close()); err != nil {
		return nil, err
	}
	return key, nil
}

// writeKey does what createKey says, in a file that stays locked until it is
// closed. The lock tells a key that another start is still writing from one that
// nobody will finish.
func writeKey(file *os.File) ([]byte, error) {
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX); err != nil {
		return nil, fmt.Errorf("lock %s: %w", file.Name(), err)
	}
	key, err := io.ReadAll(file)
	if err != nil {
		return nil, err
	}
	if len(key) == keySize {
		return key, nil
	}
	if len(key) > keySize {
		return nil, damagedKeyError(file.Name(), key)
	}
	key = make([]byte, keySize)
	rand.Read(key)
	if _, err := file.WriteAt(key, 0); err != nil {
		return nil, err
	}
	if err := file.Sync(); err != nil {
		return nil, err
	}
	return key, nil
}

// seal encrypts a secret. The label names what the secret is, so that one
// sealed value cannot be passed off as another.
func (s sealer) seal(label string, secret []byte) []byte {
	return s.aead.Seal(nil, nil, secret, []byte(label)) //nolint:gosec // G407: this AEAD creates its own nonce
}

// ErrUnreadable means that the key of the server does not open a secret, because one of
// the two is damaged, or of another server.
var ErrUnreadable = errors.New(keyName + " does not belong to this data")

func (s sealer) open(label string, sealed []byte) ([]byte, error) {
	secret, err := s.aead.Open(nil, nil, sealed, []byte(label))
	if err != nil {
		return nil, fmt.Errorf("decrypt the %s: %w", label, ErrUnreadable)
	}
	return secret, nil
}

// plainSize returns the size of what has a size once it is sealed.
func (s sealer) plainSize(sealed int) int { return sealed - s.aead.Overhead() }

// digestOf returns what tells whether two texts are the same. Without the key, it
// does not let anyone find out a text by trying the likely ones.
func (s sealer) digestOf(text []byte) []byte {
	mac := hmac.New(sha256.New, s.digest)
	mac.Write(text)
	return mac.Sum(nil)
}
