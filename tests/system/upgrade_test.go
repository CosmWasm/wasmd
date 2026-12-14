//go:build system_test && linux

package system

import (
	"archive/tar"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
)

func TestChainUpgrade(t *testing.T) {
	// Scenario:
	// start a legacy chain with some state
	// when a chain upgrade proposal is executed
	// then the chain upgrades successfully

	legacyBinary := FetchExecutable(t, "v0.51.0")
	t.Logf("+++ legacy binary: %s\n", legacyBinary)
	currentBranchBinary := sut.ExecBinary
	sut.ExecBinary = legacyBinary
	sut.SetupChain()
	votingPeriod := 5 * time.Second // enough time to vote
	sut.ModifyGenesisJSON(t, SetGovVotingPeriod(t, votingPeriod))

	const (
		upgradeHeight int64 = 22
		upgradeName         = "v0.60"
	)

	sut.StartChain(t, fmt.Sprintf("--halt-height=%d", upgradeHeight))

	cli := NewWasmdCLI(t, sut, verbose)

	// set some state to ensure that migrations work
	verifierAddr := cli.AddKey("verifier")
	beneficiary := randomBech32Addr()
	cli.FundAddress(verifierAddr, "1000stake")

	t.Log("Launch hackatom contract")
	codeID := cli.WasmStore("./testdata/hackatom.wasm.gzip")
	initMsg := fmt.Sprintf(`{"verifier":%q, "beneficiary":%q}`, verifierAddr, beneficiary)
	contractAddr := cli.WasmInstantiate(codeID, initMsg, "--admin="+defaultSrcAddr, "--label=label1", "--from="+defaultSrcAddr, "--amount=1000000stake")

	gotRsp := cli.QuerySmart(contractAddr, `{"verifier":{}}`)
	require.Equal(t, fmt.Sprintf(`{"data":{"verifier":"%s"}}`, verifierAddr), gotRsp)

	// submit upgrade proposal
	proposal := fmt.Sprintf(`
{
 "messages": [
  {
   "@type": "/cosmos.upgrade.v1beta1.MsgSoftwareUpgrade",
   "authority": "wasm10d07y265gmmuvt4z0w9aw880jnsr700js7zslc",
   "plan": {
    "name": %q,
    "height": "%d"
   }
  }
 ],
 "metadata": "ipfs://CID",
 "deposit": "100000000stake",
 "title": "my upgrade",
 "summary": "testing"
}`, upgradeName, upgradeHeight)
	proposalID := cli.SubmitAndVoteGovProposal(proposal)
	t.Logf("current_height: %d\n", sut.currentHeight)
	raw := cli.CustomQuery("q", "gov", "proposal", proposalID)
	t.Log(raw)
	sut.AwaitBlockHeight(t, upgradeHeight-1)
	t.Logf("current_height: %d\n", sut.currentHeight)
	raw = cli.CustomQuery("q", "gov", "proposal", proposalID)
	proposalStatus := gjson.Get(raw, "proposal.status").Int()
	require.Equal(t, int64(3), proposalStatus, raw)

	t.Log("waiting for upgrade info")
	sut.AwaitUpgradeInfo(t)
	sut.StopChain()

	t.Log("Upgrade height was reached. Upgrading chain")
	sut.ExecBinary = currentBranchBinary
	sut.StartChain(t)
	cli = NewWasmdCLI(t, sut, verbose)

	// ensure that state matches expectations
	gotRsp = cli.QuerySmart(contractAddr, `{"verifier":{}}`)
	require.Equal(t, fmt.Sprintf(`{"data":{"verifier":"%s"}}`, verifierAddr), gotRsp)
	// and contract execution works as expected
	RequireTxSuccess(t, cli.WasmExecute(contractAddr, `{"release":{}}`, verifierAddr))
	assert.Equal(t, int64(1_000_000), cli.QueryBalance(beneficiary, "stake"))
}

func TestChainUpgradeV080(t *testing.T) {
	// Scenario:
	// start a v0.70 chain with funds in the x/protocolpool community pool
	// when the v0.80 chain upgrade proposal is executed
	// then the chain upgrades successfully
	// and the x/protocolpool funds are in the x/distribution community pool

	legacyBinary := BuildExecutable(t, "v0.70.6")
	t.Logf("+++ legacy binary: %s\n", legacyBinary)
	currentBranchBinary := sut.ExecBinary
	sut.ExecBinary = legacyBinary
	sut.SetupChain()
	votingPeriod := 5 * time.Second // enough time to vote
	sut.ModifyGenesisJSON(t, SetGovVotingPeriod(t, votingPeriod))

	const (
		upgradeHeight int64 = 22
		upgradeName         = "v0.80"
		poolFunds     int64 = 1_000_000
	)
	poolAddr := sdk.AccAddress(authtypes.NewModuleAddress("protocolpool")).String()
	escrowAddr := sdk.AccAddress(authtypes.NewModuleAddress("protocolpool_escrow")).String()

	// no --halt-height: on v0.70 it stops the node before x/upgrade writes the upgrade
	// info at that height. x/upgrade halts the chain at the upgrade height itself.
	sut.StartChain(t)

	cli := NewWasmdCLI(t, sut, verbose)

	// set some state to ensure that migrations work
	verifierAddr := cli.AddKey("verifier")
	beneficiary := randomBech32Addr()
	cli.FundAddress(verifierAddr, "1000stake")

	t.Log("Launch hackatom contract")
	codeID := cli.WasmStore("./testdata/hackatom.wasm.gzip")
	initMsg := fmt.Sprintf(`{"verifier":%q, "beneficiary":%q}`, verifierAddr, beneficiary)
	contractAddr := cli.WasmInstantiate(codeID, initMsg, "--admin="+defaultSrcAddr, "--label=label1", "--from="+defaultSrcAddr, "--amount=1000000stake")

	t.Log("Fund the x/protocolpool community pool")
	rsp := cli.CustomCommand("tx", "protocolpool", "fund-community-pool", fmt.Sprintf("%dstake", poolFunds), "--from="+defaultSrcAddr)
	RequireTxSuccess(t, rsp)
	require.GreaterOrEqual(t, cli.QueryBalance(poolAddr, "stake"), poolFunds)

	// submit upgrade proposal
	proposal := fmt.Sprintf(`
{
 "messages": [
  {
   "@type": "/cosmos.upgrade.v1beta1.MsgSoftwareUpgrade",
   "authority": "wasm10d07y265gmmuvt4z0w9aw880jnsr700js7zslc",
   "plan": {
    "name": %q,
    "height": "%d"
   }
  }
 ],
 "metadata": "ipfs://CID",
 "deposit": "100000000stake",
 "title": "my upgrade",
 "summary": "testing"
}`, upgradeName, upgradeHeight)
	proposalID := cli.SubmitAndVoteGovProposal(proposal)
	sut.AwaitBlockHeight(t, upgradeHeight-1)
	raw := cli.CustomQuery("q", "gov", "proposal", proposalID)
	require.Equal(t, "PROPOSAL_STATUS_PASSED", gjson.Get(raw, "proposal.status").String(), raw)

	t.Log("waiting for upgrade info")
	sut.AwaitUpgradeInfo(t)
	sut.StopChain()

	t.Log("Upgrade height was reached. Upgrading chain")
	sut.ExecBinary = currentBranchBinary
	sut.StartChain(t)
	cli = NewWasmdCLI(t, sut, verbose)

	// the x/protocolpool funds of the last block before the upgrade
	lastLegacyHeight := strconv.FormatInt(upgradeHeight-1, 10)
	movedFunds := queryBalanceAt(t, cli, poolAddr, lastLegacyHeight) + queryBalanceAt(t, cli, escrowAddr, lastLegacyHeight)
	require.GreaterOrEqual(t, movedFunds, poolFunds)

	// are in the x/distribution community pool after the upgrade
	assert.Zero(t, cli.QueryBalance(poolAddr, "stake"))
	assert.Zero(t, cli.QueryBalance(escrowAddr, "stake"))
	raw = cli.CustomQuery("q", "distribution", "community-pool", "--height", strconv.FormatInt(upgradeHeight, 10))
	var poolCoins []string
	for _, c := range gjson.Get(raw, "pool").Array() {
		poolCoins = append(poolCoins, c.String())
	}
	communityPool, err := sdk.ParseDecCoins(strings.Join(poolCoins, ","))
	require.NoError(t, err, raw)
	assert.GreaterOrEqual(t, communityPool.AmountOf("stake").TruncateInt64(), movedFunds, raw)

	// ensure that state matches expectations
	gotRsp := cli.QuerySmart(contractAddr, `{"verifier":{}}`)
	require.Equal(t, fmt.Sprintf(`{"data":{"verifier":"%s"}}`, verifierAddr), gotRsp)
	// and contract execution works as expected
	RequireTxSuccess(t, cli.WasmExecute(contractAddr, `{"release":{}}`, verifierAddr))
	assert.Equal(t, int64(1_000_000), cli.QueryBalance(beneficiary, "stake"))
}

// queryBalanceAt returns the stake balance of the address at the given height
func queryBalanceAt(t *testing.T, cli *WasmdCli, addr, height string) int64 {
	t.Helper()
	raw := cli.CustomQuery("q", "bank", "balance", addr, "stake", "--height", height)
	require.Contains(t, raw, "amount", raw)
	return gjson.Get(raw, "balance.amount").Int()
}

const cacheDir = "binaries"

// BuildExecutable builds the wasmd binary of a released version from its Go module source.
// Use it for versions that have no binary attached to their GitHub release.
func BuildExecutable(t *testing.T, version string) string {
	t.Helper()
	cacheFolder := filepath.Join(WorkDir, cacheDir)
	require.NoError(t, os.MkdirAll(cacheFolder, 0o777))
	cacheFile := filepath.Join(cacheFolder, fmt.Sprintf("%s_%s", execBinaryName, version))
	if _, err := os.Stat(cacheFile); err == nil {
		return cacheFile
	}
	t.Logf("+++ version not in cache, building from source")

	// the module source has the go.mod and go.sum of the release, replace directives included
	download := exec.Command("go", "mod", "download", "-json", "github.com/CosmWasm/wasmd@"+version)
	download.Dir = t.TempDir() // outside of any module
	download.Env = append(os.Environ(), "GOFLAGS=", "GOWORK=off")
	out, err := download.Output()
	require.NoError(t, err, string(out))
	srcDir := gjson.GetBytes(out, "Dir").String()
	require.NotEmpty(t, srcDir, string(out))

	// same version flags as the Makefile: the app name sets the node home dir names
	ldflags := "-X github.com/cosmos/cosmos-sdk/version.Name=wasm " +
		"-X github.com/cosmos/cosmos-sdk/version.AppName=wasmd " +
		"-X github.com/cosmos/cosmos-sdk/version.Version=" + version
	build := exec.Command("go", "build", "-mod=readonly", "-tags=netgo", "-ldflags="+ldflags, "-o", cacheFile, "./cmd/wasmd")
	build.Dir = srcDir
	build.Env = append(os.Environ(), "GOFLAGS=", "GOWORK=off")
	out, err = build.CombinedOutput()
	require.NoError(t, err, string(out))
	return cacheFile
}

// FetchExecutable to download and extract tar.gz for linux
func FetchExecutable(t *testing.T, version string) string {
	// use local cache
	cacheFolder := filepath.Join(WorkDir, cacheDir)
	err := os.MkdirAll(cacheFolder, 0o777)
	if err != nil && !os.IsExist(err) {
		panic(err)
	}

	cacheFile := filepath.Join(cacheFolder, fmt.Sprintf("%s_%s", execBinaryName, version))
	if _, err := os.Stat(cacheFile); err == nil {
		return cacheFile
	}
	t.Logf("+++ version not in cache, downloading from github")

	// then download from GH releases: only works with Linux currently as we are not publishing OSX binaries
	const releaseUrl = "https://github.com/CosmWasm/wasmd/releases/download/%s/wasmd-%s-linux-amd64.tar.gz"
	destDir := t.TempDir()
	rsp, err := http.Get(fmt.Sprintf(releaseUrl, version, version))
	require.NoError(t, err)
	defer rsp.Body.Close()
	gzr, err := gzip.NewReader(rsp.Body)
	require.NoError(t, err)
	defer gzr.Close()
	tr := tar.NewReader(gzr)

	var workFileName string
	for {
		header, err := tr.Next()
		switch {
		case err == io.EOF:
			require.NotEmpty(t, workFileName)
			require.NoError(t, os.Rename(workFileName, cacheFile))
			return cacheFile
		case err != nil:
			require.NoError(t, err)
		case header == nil:
			continue
		}
		workFileName = filepath.Join(destDir, header.Name)
		switch header.Typeflag {
		case tar.TypeDir:
			t.Fatalf("unexpected type")
		case tar.TypeReg:
			f, err := os.OpenFile(workFileName, os.O_CREATE|os.O_RDWR, os.FileMode(0o755))
			require.NoError(t, err)
			_, err = io.Copy(f, tr)
			require.NoError(t, err)
			_ = f.Close()
		}
	}
}
