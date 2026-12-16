package main

import (
	"bytes"
	"context"
	"math/big"
	"strconv"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus/ethash"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/rpc"
)

func TestFrozenStateAndAncestors(t *testing.T) {
	address := common.HexToAddress("0x1234")
	slot, value := common.HexToHash("0x1"), common.HexToHash("0x42")
	code := []byte{0x60, 0x42, 0x00}
	genesis := &core.Genesis{Config: params.TestChainConfig, Alloc: types.GenesisAlloc{address: {Balance: big.NewInt(123), Code: code, Storage: map[common.Hash]common.Hash{slot: value}}}}
	db, chain, _ := core.GenerateChainWithGenesis(genesis, ethash.NewFaker(), 256, nil)
	for _, b := range chain {
		rawdb.WriteBlock(db, b)
		rawdb.WriteCanonicalHash(db, b.Hash(), b.NumberU64())
	}
	head := chain[len(chain)-1]
	m := historyManifest{BlockHash: head.Hash(), BlockNumber: strconv.FormatUint(head.NumberU64(), 10), StateRoot: head.Root(), ChainID: genesis.Config.ChainID.String(), MaxBytes: 1 << 20}
	api, err := newHistoryAPI(db, m)
	if err != nil {
		t.Fatal(err)
	}
	defer api.close()
	root := t.TempDir()
	if err := verifyHistory(context.Background(), root, m, api); err != nil {
		t.Fatal(err)
	}
	block := rpc.BlockNumberOrHashWithHash(head.Hash(), true)
	balance, err := api.GetBalance(address, block)
	if err != nil || balance.ToInt().Cmp(big.NewInt(123)) != 0 {
		t.Fatalf("balance %v: %v", balance, err)
	}
	data, err := api.GetCode(address, block)
	if err != nil || !bytes.Equal(data, code) {
		t.Fatalf("code %x: %v", data, err)
	}
	stored, err := api.GetStorageAt(address, slot.Hex(), block)
	if err != nil || !bytes.Equal(stored, value[:]) {
		t.Fatalf("storage %x: %v", stored, err)
	}
	first, err := api.GetBlockByNumber(rpc.EarliestBlockNumber, false)
	if err != nil || first["hash"] != rawdb.ReadCanonicalHash(db, 0) {
		t.Fatalf("genesis %v: %v", first, err)
	}
	if _, err := api.GetBalance(address, rpc.BlockNumberOrHashWithNumber(0)); err == nil {
		t.Fatal("accepted non-frozen state")
	}
	rawdb.DeleteCode(db, crypto.Keccak256Hash(code))
	if err := verifyHistory(context.Background(), root, m, api); err == nil {
		t.Fatal("accepted missing contract code")
	}
	rawdb.DeleteBody(db, chain[0].Hash(), 1)
	if _, err := newHistoryAPI(db, m); err == nil {
		t.Fatal("accepted missing ancestor")
	}
}

func TestFrozenReceipts(t *testing.T) {
	key, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	sender := crypto.PubkeyToAddress(key.PublicKey)
	config := params.TestChainConfig
	genesis := &core.Genesis{Config: config, Alloc: types.GenesisAlloc{sender: {Balance: big.NewInt(1e18)}}}
	signer := types.LatestSigner(config)
	db, chain, receipts := core.GenerateChainWithGenesis(genesis, ethash.NewFaker(), 2, func(i int, b *core.BlockGen) {
		b.AddTx(types.MustSignNewTx(key, signer, &types.LegacyTx{Nonce: uint64(i), To: &common.Address{1}, Value: big.NewInt(1), Gas: 21000, GasPrice: big.NewInt(2e9)}))
	})
	for i, b := range chain {
		rawdb.WriteBlock(db, b)
		rawdb.WriteCanonicalHash(db, b.Hash(), b.NumberU64())
		rawdb.WriteTxLookupEntriesByBlock(db, b)
		rawdb.WriteReceipts(db, b.Hash(), b.NumberU64(), receipts[i])
	}
	frozen := chain[0]
	api, err := newHistoryAPI(db, historyManifest{BlockHash: frozen.Hash(), BlockNumber: "1", StateRoot: frozen.Root(), ChainID: config.ChainID.String()})
	if err != nil {
		t.Fatal(err)
	}
	defer api.close()
	hash := frozen.Transactions()[0].Hash()
	receipt, err := api.GetTransactionReceipt(hash)
	if err != nil || receipt["transactionHash"] != hash || receipt["blockHash"] != frozen.Hash() {
		t.Fatalf("receipt %v: %v", receipt, err)
	}
	for _, unknown := range []common.Hash{{}, chain[1].Transactions()[0].Hash()} {
		if got, err := api.GetTransactionReceipt(unknown); err != nil || got != nil {
			t.Fatalf("unexpected receipt %v: %v", got, err)
		}
	}
	receipts[0][0].CumulativeGasUsed++
	rawdb.WriteReceipts(db, frozen.Hash(), 1, receipts[0])
	if _, err := api.GetTransactionReceipt(hash); err == nil {
		t.Fatal("accepted altered receipt")
	}
}
