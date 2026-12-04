package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ethereum/go-ethereum/crypto"
)

func TestAccountFollowsInstanceSecret(t *testing.T) {
	dir := t.TempDir()
	key, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := ensureAccount(dir, key); err != nil {
			t.Fatal(err)
		}
	}
	other, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	if err := ensureAccount(dir, other); err == nil {
		t.Fatal("accepted replacement secret")
	}
	files, err := os.ReadDir(filepath.Join(dir, "keystore"))
	if err != nil || len(files) != 1 {
		t.Fatalf("unexpected keystore after restart: %v %v", files, err)
	}
	residual := t.TempDir()
	if err := os.Mkdir(filepath.Join(residual, "geth"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := ensureAccount(residual, key); err == nil {
		t.Fatal("reinitialized account over an existing ledger")
	}
}
