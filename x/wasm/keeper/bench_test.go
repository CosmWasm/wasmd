package keeper

import (
	"os"
	"testing"

	dbm "github.com/cosmos/cosmos-db"
	"github.com/stretchr/testify/require"

	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"

	"github.com/CosmWasm/wasmd/x/wasm/types"
)

// BenchmarkGasNormalization benchmarks secp256k1 verification which is 1000 gas based on cpu time.
//
// Just this function is copied from
// https://github.com/cosmos/cosmos-sdk/blob/90e9370bd80d9a3d41f7203ddb71166865561569/crypto/keys/internal/benchmarking/bench.go#L48-L62
// And thus under the GO license (BSD style)
func BenchmarkGasNormalization(b *testing.B) {
	priv := secp256k1.GenPrivKey()
	pub := priv.PubKey()

	// use a short message, so this time doesn't get dominated by hashing.
	message := []byte("Hello, world!")
	signature, err := priv.Sign(message)
	if err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for b.Loop() {
		pub.VerifySignature(message, signature)
	}
}

// By comparing the timing for queries on pinned vs unpinned, the difference gives us the overhead of
// instantiating an unpinned contract. That value can be used to determine a reasonable gas price
// for the InstantiationCost
func BenchmarkInstantiationOverhead(b *testing.B) {
	specs := map[string]struct {
		pinned bool
		db     func() dbm.DB
	}{
		"unpinned, memory db": {
			db: func() dbm.DB { return dbm.NewMemDB() },
		},
		"pinned, memory db": {
			db:     func() dbm.DB { return dbm.NewMemDB() },
			pinned: true,
		},
	}
	for name, spec := range specs {
		b.Run(name, func(b *testing.B) {
			nodeConfig := types.NodeConfig{MemoryCacheSize: 0}
			ctx, keepers := createTestInput(b, false, AvailableCapabilities, nodeConfig, types.VMConfig{}, spec.db())
			example := InstantiateHackatomExampleContract(b, ctx, keepers)
			if spec.pinned {
				require.NoError(b, keepers.ContractKeeper.PinCode(ctx, example.CodeID))
			}
			b.ResetTimer()
			for b.Loop() {
				_, err := keepers.WasmKeeper.QuerySmart(ctx, example.Contract, []byte(`{"verifier":{}}`))
				require.NoError(b, err)
			}
		})
	}
}

// Calculate the time it takes to compile some wasm code the first time.
// This will help us adjust pricing for UploadCode
func BenchmarkCompilation(b *testing.B) {
	specs := map[string]struct {
		wasmFile string
	}{
		"hackatom": {
			wasmFile: "./testdata/hackatom.wasm",
		},
		"burner": {
			wasmFile: "./testdata/burner.wasm",
		},
		"ibc_reflect": {
			wasmFile: "./testdata/ibc_reflect.wasm",
		},
	}

	for name, spec := range specs {
		b.Run(name, func(b *testing.B) {
			nodeConfig := types.NodeConfig{MemoryCacheSize: 0}
			db := dbm.NewMemDB()
			ctx, keepers := createTestInput(b, false, AvailableCapabilities, nodeConfig, types.VMConfig{}, db)

			// print out code size for comparisons
			code, err := os.ReadFile(spec.wasmFile)
			require.NoError(b, err)
			b.Logf("\b\b\b\b\b\b\b\b\b\b\b\b\b\b\b\b(size: %d)  ", len(code))

			b.ResetTimer()
			for b.Loop() {
				_ = StoreExampleContract(b, ctx, keepers, spec.wasmFile)
			}
		})
	}
}

// BenchmarkImportContract measures the genesis import of contracts with a code history
// into a store that already holds many imported contracts.
func BenchmarkImportContract(b *testing.B) {
	const preImported = 10_000
	ctx, keepers := createTestInput(b, false, AvailableCapabilities, types.DefaultNodeConfig(), types.VMConfig{}, dbm.NewMemDB())
	k := keepers.WasmKeeper
	codeID := StoreHackatomExampleContract(b, ctx, keepers).CodeID
	contractInfo := types.ContractInfoFixture(func(c *types.ContractInfo) { c.CodeID = codeID })
	history := []types.ContractCodeHistoryEntry{
		types.ContractCodeHistoryEntryFixture(func(e *types.ContractCodeHistoryEntry) { e.CodeID = codeID }),
		types.ContractCodeHistoryEntryFixture(func(e *types.ContractCodeHistoryEntry) {
			e.Operation = types.ContractCodeHistoryOperationTypeMigrate
			e.CodeID = codeID
		}),
	}
	var instanceID uint64
	importNext := func() {
		instanceID++
		addr := BuildContractAddressClassic(codeID, instanceID)
		require.NoError(b, k.importContract(ctx, addr, &contractInfo, nil, history))
	}
	for range preImported {
		importNext()
	}
	b.ResetTimer()
	for b.Loop() {
		importNext()
	}
}
