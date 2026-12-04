package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/safe-research/safenet-arbitration-bot/internal/ethrpc"
	"github.com/safe-research/safenet-arbitration-bot/internal/solabi"
)

func TestDecodeAddressData(t *testing.T) {
	diamond, facet := ethrpc.Address{0: 0xd1, 19: 1}, ethrpc.Address{0: 0xfa, 19: 1}
	facetWord := solabi.Address(facet)
	node := &stateNode{blocks: map[uint64]map[ethrpc.Address]stateAccount{stateSafeBlock: {
		diamond: {code: ethrpc.Bytes{0xd1}, calls: map[string]ethrpc.Bytes{"cdffacc6": facetWord[:]}}, // facetAddress(bytes4)
		facet:   {code: ethrpc.Bytes{0xfa}},
	}}}
	// Sourcify verified the diamond, whose ABI has only its fallback function, and
	// the facet, which has transfer.
	contracts := map[ethrpc.Address]string{
		diamond: `{"match": "exact_match", "runtimeMatch": "exact_match", "verifiedAt": "2026-01-02T03:04:05Z",
			"compilation": {"fullyQualifiedName": "src/Diamond.sol:Diamond", "compilerVersion": "0.8.17"},
			"runtimeBytecode": {"onchainBytecode": "0xd1"}, "abi": [{"type": "fallback", "stateMutability": "payable"}]}`,
		facet: `{"match": "exact_match", "runtimeMatch": "exact_match", "verifiedAt": "2026-01-02T03:04:05Z",
			"compilation": {"fullyQualifiedName": "src/Facet.sol:Facet", "compilerVersion": "0.8.17"},
			"runtimeBytecode": {"onchainBytecode": "0xfa"},
			"abi": [{"type": "function", "name": "transfer", "stateMutability": "nonpayable",
				"inputs": [{"name": "to", "type": "address"}, {"name": "amount", "type": "uint256"}]}]}`,
	}
	sourcify := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		address, err := ethrpc.ParseAddress(filepath.Base(r.URL.Path))
		if body, ok := contracts[address]; err == nil && ok {
			fmt.Fprint(w, body)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(sourcify.Close)
	_, request := stateFiles(t, node.serve(t))
	config := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(config, fmt.Appendf(nil, `{"rpcs": {"1": %q}, "sourcify": %q}`, node.serve(t), sourcify.URL), 0o644); err != nil {
		t.Fatal(err)
	}
	data := solabi.Call(solabi.Selector("transfer(address,uint256)"), stateEOA, uint64(7)).String()
	run := func(args ...string) (int, string, string) {
		t.Helper()
		return runArbot(t, append([]string{"-config", config, "decode", "-request-file", request}, args...)...)
	}

	code, stdout, stderr := run("-json", "-address", diamond.String(), "-data", data)
	if code != 0 {
		t.Fatalf("decode -json: got status %d, stderr %q", code, stderr)
	}
	var got struct {
		ChainID   uint64 `json:"chainId"`
		SafeBlock uint64 `json:"safeBlock"`
		Calls     []struct {
			Call     *int                    `json:"call"`
			Contract struct{ Status string } `json:"contract"`
			Facet    struct {
				Address ethrpc.Address `json:"address"`
			} `json:"facet"`
			Function struct {
				Signature string          `json:"signature"`
				Args      json.RawMessage `json:"args"`
			} `json:"function"`
		} `json:"calls"`
	}
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("decoding %q: %v", stdout, err)
	}
	wantArgs := `[{"name":"to","type":"address","value":"` + strings.ToLower(stateEOA.String()) + `"},{"name":"amount","type":"uint256","value":7}]`
	if got.ChainID != 1 || got.SafeBlock != stateSafeBlock || len(got.Calls) != 1 || got.Calls[0].Call != nil ||
		got.Calls[0].Contract.Status != "verified" || got.Calls[0].Facet.Address != facet ||
		got.Calls[0].Function.Signature != "transfer(address,uint256)" || compactJSON(got.Calls[0].Function.Args) != wantArgs {
		t.Errorf("decode -json -address -data: got %s", stdout)
	}

	code, stdout, stderr = run("-address", diamond.String(), "-data", data)
	if code != 0 {
		t.Fatalf("decode: got status %d, stderr %q", code, stderr)
	}
	matchLines(t, "decode", []byte(stdout),
		`^Data to `+diamond.String()+`$`,
		`^  Facet     `+facet.String()+`, "src/Facet.sol:Facet", exact_match, `,
		`^  Function  transfer\(address,uint256\), nonpayable$`,
		`^    to \(address\)  `+stateEOA.String()+`$`,
		`^    amount \(uint256\)  7$`)

	for _, test := range []struct {
		args   []string
		stderr string
	}{
		{[]string{"-address", diamond.String()}, "-address and -data go together"},
		{[]string{"-data", data}, "-address and -data go together"},
		{[]string{"-address", diamond.String(), "-data", data, "-call", "1"}, "-call doesn't apply"},
		{[]string{"-address", diamond.String(), "-data", "0xzz"}, "-data"},
		{[]string{"-call", "0"}, "-call must be at least 1"},
	} {
		code, stdout, stderr := run(test.args...)
		if code != 2 || stdout != "" || !strings.Contains(stderr, test.stderr) {
			t.Errorf("decode %v: got status %d, stdout %q, stderr %q; want 2 and %q", test.args, code, stdout, stderr, test.stderr)
		}
	}
}
