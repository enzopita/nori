package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"github.com/enzopita/nori/internal/app"
)

// A document can have many megabytes, and never changes. So it is in a table of its own,
// and what changes about an operation or a revision writes and reads none of it. The
// functions here whose names say so give a document in outline: without what can be large,
// which is enough to decide about an app, and never enough for its machine. A transaction
// reads a whole document only if it needs one, because all the other writes wait for it.

// outlineOf returns a document without what can be large.
func outlineOf(document app.Document) app.Document {
	document.Files, document.Variables, document.Entrypoint, document.Command = nil, nil, nil, nil
	return document
}

// addDocument keeps a document, and returns its ID.
func addDocument(ctx context.Context, tx *sql.Tx, document app.Document) (int64, error) {
	content, err := json.Marshal(document)
	if err != nil {
		return 0, err
	}
	outline, err := json.Marshal(outlineOf(document))
	if err != nil {
		return 0, err
	}
	added, err := tx.ExecContext(ctx, `INSERT INTO documents (outline, content) VALUES (?, ?)`, string(outline), string(content))
	if err != nil {
		return 0, err
	}
	return added.LastInsertId()
}

// wholeDocuments returns the documents with these IDs, by their IDs. It reads each one
// once, and ignores the ID 0, which is of none.
func wholeDocuments(ctx context.Context, db querier, ids ...int64) (map[int64]app.Document, error) {
	found := map[int64]app.Document{}
	for _, id := range ids {
		if _, isRead := found[id]; id == 0 || isRead {
			continue
		}
		var content []byte
		if err := db.QueryRowContext(ctx, `SELECT content FROM documents WHERE id = ?`, id).Scan(&content); err != nil {
			return nil, fmt.Errorf("read the document %d: %w", id, err)
		}
		var document app.Document
		if err := json.Unmarshal(content, &document); err != nil {
			return nil, fmt.Errorf("the document %d is damaged: %w", id, err)
		}
		found[id] = document
	}
	return found, nil
}

// readWhole gives operations and their parts, which have their documents in outline, the
// whole ones.
func readWhole(ctx context.Context, db querier, operations []Operation) error {
	var all []*Operation
	var ids []int64
	for i := range operations {
		all = append(all, &operations[i])
		for j := range operations[i].Parts {
			all = append(all, &operations[i].Parts[j])
		}
	}
	for _, o := range all {
		ids = append(ids, o.document, o.App.document)
	}
	documents, err := wholeDocuments(ctx, db, ids...)
	if err != nil {
		return err
	}
	for _, o := range all {
		if whole, has := documents[o.document]; has {
			o.Document = &whole
		}
		o.App.Document = documents[o.App.document]
	}
	return nil
}
