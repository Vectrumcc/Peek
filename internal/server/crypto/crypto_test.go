package crypto

import (
	"bytes"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func testBox(t *testing.T) Box {
	t.Helper()
	k, err := LoadOrCreateKey(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	return Box{Key: k}
}

func TestSealOpenRoundTrip(t *testing.T) {
	b := testBox(t)
	s, err := b.Seal([]byte("hello"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := b.Open(s)
	if err != nil || string(got) != "hello" {
		t.Fatalf("got %q err %v", got, err)
	}
	type v struct{ A string }
	js, err := b.SealJSON(v{A: "x"})
	if err != nil {
		t.Fatal(err)
	}
	var out v
	if err := b.OpenJSON(js, &out); err != nil || out.A != "x" {
		t.Fatalf("got %+v err %v", out, err)
	}
}

func TestOpenTampered(t *testing.T) {
	b := testBox(t)
	s, _ := b.Seal([]byte("secret"))
	raw, _ := base64.StdEncoding.DecodeString(s)
	raw[len(raw)-1] ^= 1
	if _, err := b.Open(base64.StdEncoding.EncodeToString(raw)); err == nil {
		t.Fatal("expected error for tampered ciphertext")
	}
}

func TestLoadOrCreateKeyPersists(t *testing.T) {
	dir := t.TempDir()
	k1, err := LoadOrCreateKey(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	k2, err := LoadOrCreateKey(dir, "")
	if err != nil || !bytes.Equal(k1, k2) || len(k1) != 32 {
		t.Fatalf("key not persisted: %v", err)
	}
	st, err := os.Stat(filepath.Join(dir, "secret.key"))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("bad key file: %v %v", st, err)
	}
}

func TestEnvKeyWins(t *testing.T) {
	dir := t.TempDir()
	if _, err := LoadOrCreateKey(dir, ""); err != nil {
		t.Fatal(err)
	}
	hex := strings.Repeat("ab", 32)
	k, err := LoadOrCreateKey(dir, hex)
	if err != nil || len(k) != 32 || k[0] != 0xab {
		t.Fatalf("env key ignored: %v", err)
	}
	if _, err := LoadOrCreateKey(dir, "abcd"); err == nil {
		t.Fatal("expected error for bad env key")
	}
}

func TestTokenPrefixAndHash(t *testing.T) {
	tok := NewToken("peek_dev_")
	if !strings.HasPrefix(tok, "peek_dev_") {
		t.Fatal(tok)
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(tok, "peek_dev_"))
	if err != nil || len(raw) != 32 {
		t.Fatalf("token body: %v len %d", err, len(raw))
	}
	if tok == NewToken("peek_dev_") {
		t.Fatal("tokens must be random")
	}
	h := HashToken(tok)
	if len(h) != 64 || h != HashToken(tok) || h == HashToken(tok+"x") {
		t.Fatal("bad hash")
	}
}

func TestSecretKeyConcurrentCreate(t *testing.T) {
	dir := t.TempDir()
	const n = 20
	keys := make([][]byte, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			keys[i], errs[i] = LoadOrCreateKey(dir, "")
		}()
	}
	close(start)
	wg.Wait()
	for i := range n {
		if errs[i] != nil {
			t.Fatalf("start %d: %v", i, errs[i])
		}
		if !bytes.Equal(keys[i], keys[0]) {
			t.Fatalf("start %d got a different key", i)
		}
	}
	onDisk, err := LoadOrCreateKey(dir, "")
	if err != nil || !bytes.Equal(onDisk, keys[0]) {
		t.Fatalf("key on disk differs: %v", err)
	}
	if fi, err := os.Stat(filepath.Join(dir, "secret.key")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("secret.key: %v %v", fi, err)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 1 {
		t.Fatalf("leftover files in data dir: %v", ents)
	}
}
