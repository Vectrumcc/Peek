package store

import (
	"path/filepath"
	"testing"
)

func TestMigrationsIdempotent(t *testing.T) {
	p := filepath.Join(t.TempDir(), "t.db")
	db, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	db.SQL.Close()
	db, err = Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer db.SQL.Close()
	files, _ := migrationsFS.ReadDir("migrations")
	var n int
	if err := db.SQL.QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&n); err != nil || n != len(files) {
		t.Fatalf("n=%d want %d err=%v", n, len(files), err)
	}
}

func TestForeignKeysOn(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.SQL.Close()
	var on int
	if err := db.SQL.QueryRow(`PRAGMA foreign_keys`).Scan(&on); err != nil || on != 1 {
		t.Fatalf("foreign_keys=%d err=%v", on, err)
	}
	_, err = db.SQL.Exec(`INSERT INTO sessions(token_hash,user_id,expires_at) VALUES('h','nouser',1)`)
	if err == nil {
		t.Fatal("expected FK violation")
	}
}

func TestNewID(t *testing.T) {
	a, b := NewID(), NewID()
	if len(a) != 32 || a == b {
		t.Fatal(a, b)
	}
}
