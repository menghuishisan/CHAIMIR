package main

import (
	"crypto/ecdsa"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/ethereum/go-ethereum/accounts/keystore"
	"github.com/ethereum/go-ethereum/crypto"
)

func ensureAccount(datadir string, key *ecdsa.PrivateKey) error {
	if err := os.MkdirAll(datadir, 0700); err != nil {
		return err
	}
	info, err := os.Lstat(datadir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("invalid Geth data directory")
	}
	entries, err := os.ReadDir(datadir)
	if err != nil {
		return err
	}
	fresh := len(entries) == 0 || len(entries) == 1 && entries[0].Name() == "keystore" && entries[0].IsDir()
	dir := filepath.Join(datadir, "keystore")
	if info, err := os.Lstat(dir); err == nil && !info.IsDir() {
		return errors.New("invalid Geth keystore directory")
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	ks := keystore.NewKeyStore(dir, keystore.StandardScryptN, keystore.StandardScryptP)
	if ks.HasAddress(crypto.PubkeyToAddress(key.PublicKey)) {
		return nil
	}
	if !fresh {
		return errors.New("Geth keystore does not match the instance deployer")
	}
	files, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if len(files) != 0 {
		return errors.New("incomplete Geth keystore")
	}
	_, err = ks.ImportECDSA(key, "")
	return err
}

func main() {
	if len(os.Args) != 2 || os.Args[1] == "" {
		fmt.Fprintln(os.Stderr, "usage: chaimir-geth-account <datadir>|--address")
		os.Exit(2)
	}
	secret := os.Getenv("CHAIMIR_EVM_DEPLOYER_PRIVATE_KEY")
	if len(secret) >= 2 && strings.EqualFold(secret[:2], "0x") {
		secret = secret[2:]
	}
	key, err := crypto.HexToECDSA(secret)
	if err != nil {
		fmt.Fprintln(os.Stderr, "invalid or missing Geth deployer private key")
		os.Exit(1)
	}
	if os.Args[1] != "--address" {
		if err := ensureAccount(os.Args[1], key); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	fmt.Println(crypto.PubkeyToAddress(key.PublicKey).Hex())
}
