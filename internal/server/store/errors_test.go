package store

import (
	"errors"
	"fmt"
	"testing"
)

func TestIsUnique(t *testing.T) {
	db, err := Open(t.TempDir() + "/t.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.SQL.Close()
	db.SQL.Exec(`CREATE TABLE u(a TEXT UNIQUE, b TEXT NOT NULL, c TEXT PRIMARY KEY)`)
	if _, err := db.SQL.Exec(`INSERT INTO u VALUES('x','y','1')`); err != nil {
		t.Fatal(err)
	}
	_, dup := db.SQL.Exec(`INSERT INTO u VALUES('x','y','2')`)
	if !IsUnique(dup) || !IsUnique(fmt.Errorf("wrapped: %w", dup)) {
		t.Fatalf("unique violation not detected: %v", dup)
	}
	_, pk := db.SQL.Exec(`INSERT INTO u VALUES('z','y','1')`)
	if !IsUnique(pk) {
		t.Fatalf("primary key violation not detected: %v", pk)
	}
	_, notNull := db.SQL.Exec(`INSERT INTO u VALUES('w',NULL,'3')`)
	if notNull == nil || IsUnique(notNull) {
		t.Fatalf("NOT NULL violation misclassified: %v", notNull)
	}
	if IsUnique(nil) || IsUnique(errors.New("UNIQUE constraint failed")) {
		t.Fatal("non-sqlite errors must not match")
	}
}
