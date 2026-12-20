package store

import (
	"os"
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

func TestMigration005SeedsPrices(t *testing.T) {
	p := filepath.Join(t.TempDir(), "t.db")
	db, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer db.SQL.Close()
	// Re-run 005 against a DB that has ai_models rows: recreate the v1 tables
	// (006 dropped them), undo 005, seed, redo.
	for _, q := range []string{
		`CREATE TABLE ai_providers(id TEXT PRIMARY KEY, name TEXT, kind TEXT, created_at INTEGER)`,
		`CREATE TABLE ai_models(id TEXT PRIMARY KEY, provider_id TEXT, model TEXT, alias TEXT NOT NULL DEFAULT '', input_price REAL NOT NULL DEFAULT 0, output_price REAL NOT NULL DEFAULT 0)`,
		`DROP INDEX idx_usage_execution`, `ALTER TABLE usage DROP COLUMN provider`,
		`ALTER TABLE usage DROP COLUMN cache_read_tokens`, `ALTER TABLE usage DROP COLUMN cache_creation_tokens`,
		`ALTER TABLE usage DROP COLUMN request_id`, `ALTER TABLE usage DROP COLUMN execution_id`, `DROP TABLE ai_prices`, `DROP TABLE secrets`,
		`INSERT INTO ai_providers(id,name,kind,created_at) VALUES('p1','P','openai',1)`,
		`INSERT INTO ai_models(id,provider_id,model,alias,input_price,output_price) VALUES('m1','p1','gpt-up','gpt-alias',1.5,2.5)`,
		`INSERT INTO ai_models(id,provider_id,model,alias,input_price,output_price) VALUES('m2','p1','plain','',3,4)`,
		`INSERT INTO ai_models(id,provider_id,model,alias,input_price,output_price) VALUES('m3','p1','plain','',9,9)`,
	} {
		if _, err := db.SQL.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	body, err := migrationsFS.ReadFile("migrations/005_cliproxy.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL.Exec(string(body)); err != nil {
		t.Fatal(err)
	}
	var in, out float64
	if err := db.SQL.QueryRow(`SELECT input_price, output_price FROM ai_prices WHERE model='gpt-alias'`).Scan(&in, &out); err != nil || in != 1.5 || out != 2.5 {
		t.Fatalf("alias row: %v %v %v", in, out, err)
	}
	if err := db.SQL.QueryRow(`SELECT input_price, output_price FROM ai_prices WHERE model='plain'`).Scan(&in, &out); err != nil || in != 3 || out != 4 {
		t.Fatalf("first row must win: %v %v %v", in, out, err)
	}
	// execution_id uniqueness is partial; request_id may repeat (fallbacks).
	ins := func(id string, rid, eid any) error {
		_, err := db.SQL.Exec(`INSERT INTO usage(id,ts,request_id,execution_id) VALUES(?,1,?,?)`, id, rid, eid)
		return err
	}
	if ins("u1", nil, nil) != nil || ins("u2", nil, nil) != nil || ins("u3", "r", "e1") != nil {
		t.Fatal("insert failed")
	}
	if ins("u4", "r", "e2") != nil {
		t.Fatal("same request_id with different execution_id must insert")
	}
	if ins("u5", "r2", "e1") == nil {
		t.Fatal("duplicate execution_id accepted")
	}
}

func TestMigration006DropsV1AITables(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.SQL.Close()
	for _, tbl := range []string{"ai_models", "ai_providers"} {
		var n int
		if err := db.SQL.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name=?`, tbl).Scan(&n); err != nil || n != 0 {
			t.Fatalf("%s still exists (%d, %v)", tbl, n, err)
		}
	}
	if _, err := db.SQL.Exec(`SELECT 1 FROM ai_prices LIMIT 1`); err != nil {
		t.Fatal(err)
	}
}

func TestOpenPathWithSpecialChars(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "my data?x=1#frag %41")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "aihead.db")
	db, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	db.SQL.Close()
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("db not created at the literal path: %v", err)
	}
	if ents, _ := os.ReadDir(filepath.Dir(dir)); len(ents) != 1 {
		t.Fatalf("stray files next to data dir: %v", ents)
	}
	db, err = Open(p)
	if err != nil {
		t.Fatal(err)
	}
	db.SQL.Close()
}
