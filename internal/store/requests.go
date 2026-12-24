package store

import (
	"context"
	"crypto/hmac"
	"database/sql"
	"errors"
	"time"
)

// KeyedRequest is a request that has a key, which belongs to the access token that
// makes it.
type KeyedRequest struct {
	Key string
	// Content is what the request asks. It is the same text whenever it asks the same.
	Content []byte
	// Intent stands for what the person or the tool wanted before that became this
	// request. It is empty if they did not say.
	Intent []byte
}

// UsedKey is what the store keeps of a request that had a key, once it changed
// something.
type UsedKey struct {
	Action    string // as the audit log names it
	Target    string // as in the audit log
	Operation string // ID of the one that it started, or empty
	Answer    []byte // what the server answered, as the caller of UseKey gave it
	Document  []byte // JSON of what the operation gives to the app, or nil if it gives nothing or a change found the key
	At        time.Time
}

// RequestKeyLifetime is how long a key is kept. After that, a request with it is a
// new one.
const RequestKeyLifetime = 7 * 24 * time.Hour

var (
	// ErrKeyNotUsed means that an access token used no such key, or that it did so
	// too long ago.
	ErrKeyNotUsed = errors.New("request key not used")
	// ErrKeyReused means that an access token used a key for something else.
	ErrKeyReused = errors.New("request key used for something else")
)

const usedKeyColumns = `request_keys.action, request_keys.target, request_keys.operation_id, request_keys.answer, request_keys.used_at`

// keyInUse is the condition for the key ?2 of the access token ?1 to be kept.
const keyInUse = `request_keys.access_token_id = ?1 AND request_keys.key = ?2 AND request_keys.used_at > unixepoch() - ?3`

func scanUsedKey(row *sql.Row, more ...any) (UsedKey, error) {
	var used UsedKey
	var at int64
	err := row.Scan(append([]any{&used.Action, &used.Target, &used.Operation, &used.Answer, &at}, more...)...)
	if errors.Is(err, sql.ErrNoRows) {
		return UsedKey{}, ErrKeyNotUsed
	}
	if err != nil {
		return UsedKey{}, err
	}
	used.At = time.Unix(at, 0).UTC()
	return used, nil
}

// UsedKey returns what a request with the same key did. It returns ErrKeyNotUsed if
// there was none, and ErrKeyReused if that one asked something else. Another request
// with the key cannot come in between, because the change is open. The document is only
// for the answer, so Store.DocumentOf reads it after the change.
func (c *change) UsedKey(ctx context.Context, request KeyedRequest) (UsedKey, error) {
	var same bool
	used, err := scanUsedKey(c.tx.QueryRowContext(ctx, `SELECT `+usedKeyColumns+`, request_keys.content = ?4 FROM request_keys WHERE `+keyInUse,
		c.by, request.Key, lifetimeInSeconds, c.sealer.digestOf(request.Content)), &same)
	if err != nil {
		return UsedKey{}, err
	}
	if !same {
		return UsedKey{}, ErrKeyReused
	}
	return used, nil
}

const lifetimeInSeconds = int64(RequestKeyLifetime / time.Second)

// RequestKey returns what a request of the same access token with a key did. It
// returns ErrKeyNotUsed if there was none, or if its project is not covered anymore, and
// ErrKeyReused if it had another intent than this one. An intent that is nil fits
// every request.
func (v View) RequestKey(ctx context.Context, key string, intent []byte) (UsedKey, error) {
	var had []byte
	used, err := scanUsedKey(v.db.QueryRowContext(ctx, `SELECT `+usedKeyColumns+`, request_keys.intent
		FROM request_keys LEFT JOIN projects ON projects.id = request_keys.project_id
		WHERE `+keyInUse+` AND (request_keys.project_id IS NULL OR projects.removed_at IS NULL AND `+coveredByToken+`)`,
		v.by, key, lifetimeInSeconds), &had)
	if err != nil {
		return UsedKey{}, err
	}
	if intent != nil && !hmac.Equal(had, v.sealer.digestOf(intent)) {
		return UsedKey{}, ErrKeyReused
	}
	if used.Document, err = documentOf(ctx, v.db, used); err != nil {
		return UsedKey{}, err
	}
	return used, nil
}

// DocumentOf returns the JSON of the document that the operation of a request gives to an
// app, or nil if there is none.
func (s *Store) DocumentOf(ctx context.Context, used UsedKey) ([]byte, error) {
	return documentOf(ctx, s.db, used)
}

func documentOf(ctx context.Context, db querier, used UsedKey) ([]byte, error) {
	var document []byte
	err := db.QueryRowContext(ctx, `SELECT documents.content FROM operations JOIN documents ON documents.id = operations.document_id
		WHERE operations.id = ?`, used.Operation).Scan(&document)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return document, err
}

// UseKey keeps what the change did as what the request with a key did, and what the
// server answers to it. It comes after everything else that the change does.
func (c *change) UseKey(ctx context.Context, request KeyedRequest, answer []byte) error {
	if _, err := c.tx.ExecContext(ctx, `DELETE FROM request_keys WHERE used_at <= unixepoch() - ?`, lifetimeInSeconds); err != nil {
		return err
	}
	_, err := c.tx.ExecContext(ctx, `INSERT INTO request_keys (access_token_id, key, content, intent, project_id, action, target, operation_id, answer, used_at)
		VALUES (?, ?, ?, ?, nullif(?, ''), ?, ?, ?, ?, unixepoch())`,
		c.by, request.Key, c.sealer.digestOf(request.Content), c.sealer.digestOf(request.Intent), c.project,
		c.entry.Action, c.entry.Target, c.entry.Operation, string(answer))
	return err
}
