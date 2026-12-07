package cli

import (
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/safe-research/safenet-arbitration-bot/internal/ethrpc"
	"github.com/safe-research/safenet-arbitration-bot/internal/solabi"
)

func TestCall(t *testing.T) {
	// A Delay module that is a minimal proxy of an implementation that Sourcify
	// verified, and which itself isn't verified.
	implementation := ethrpc.Address{0: 0xd5, 19: 1}
	module := ethrpc.Address{0: 0x9b, 19: 1}
	enabled := ethrpc.Address{0: 0x88, 19: 1}
	sentinel := ethrpc.Address{19: 1}
	cooldown := solabi.Uint64(1209600)
	modules := solabi.Encode([]ethrpc.Address{enabled}, sentinel)
	node := &stateNode{blocks: map[uint64]map[ethrpc.Address]stateAccount{stateSafeBlock: {
		implementation: {code: ethrpc.Bytes{0xd5}},
		module: {code: ethrpc.Bytes{0xc1}, calls: map[string]ethrpc.Bytes{
			"dcafac09": cooldown[:], // txCooldown()
			"cc2f8452": modules,     // getModulesPaginated(address,uint256)
		}},
	}}}
	abi := `[{"type": "function", "name": "txCooldown", "stateMutability": "view", "inputs": [], "outputs": [{"name": "", "type": "uint256"}]},
		{"type": "function", "name": "getModulesPaginated", "stateMutability": "view",
			"inputs": [{"name": "start", "type": "address"}, {"name": "pageSize", "type": "uint256"}],
			"outputs": [{"name": "array", "type": "address[]"}, {"name": "next", "type": "address"}]},
		{"type": "function", "name": "owner", "stateMutability": "view", "inputs": [], "outputs": [{"name": "", "type": "address"}]},
		{"type": "function", "name": "setTxCooldown", "stateMutability": "nonpayable", "inputs": [{"name": "cooldown", "type": "uint256"}], "outputs": []}]`
	sourcify := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if address, err := ethrpc.ParseAddress(filepath.Base(r.URL.Path)); err == nil && address == implementation {
			fmt.Fprintf(w, `{"match": "exact_match", "runtimeMatch": "exact_match", "verifiedAt": "2024-08-08T14:37:12Z",
				"compilation": {"fullyQualifiedName": "contracts/Delay.sol:Delay", "compilerVersion": "0.8.0"},
				"runtimeBytecode": {"onchainBytecode": "0xd5"}, "abi": %s}`, abi)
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
	run := func(args ...string) (int, string, string) {
		t.Helper()
		return runArbot(t, append([]string{"-config", config, "call", "-request-file", request}, args...)...)
	}
	type output struct {
		ChainID  uint64                           `json:"chainId"`
		Block    uint64                           `json:"block"`
		ABI      struct{ Address ethrpc.Address } `json:"abi"`
		Function struct {
			Signature string          `json:"signature"`
			Args      json.RawMessage `json:"args"`
		} `json:"function"`
		Status  string          `json:"status"`
		Returns json.RawMessage `json:"returns"`
	}
	decodeOutput := func(args ...string) output {
		t.Helper()
		code, stdout, stderr := run(append([]string{"-json"}, args...)...)
		if code != 0 {
			t.Fatalf("call %v: got status %d, stderr %q", args, code, stderr)
		}
		var got output
		if err := json.Unmarshal([]byte(stdout), &got); err != nil {
			t.Fatalf("decoding %q: %v", stdout, err)
		}
		return got
	}

	got := decodeOutput("-abi", implementation.String(), module.String(), "txCooldown")
	if got.ChainID != 1 || got.Block != stateSafeBlock || got.ABI.Address != implementation || got.Function.Signature != "txCooldown()" ||
		got.Status != "success" || compactJSON(got.Returns) != `[{"name":"","type":"uint256","value":1209600}]` {
		t.Errorf("call txCooldown: got %+v", got)
	}

	got = decodeOutput("-abi", implementation.String(), module.String(), "getModulesPaginated(address,uint256)", sentinel.String(), "0x32")
	wantArgs := `[{"name":"start","type":"address","value":"` + strings.ToLower(sentinel.String()) + `"},{"name":"pageSize","type":"uint256","value":50}]`
	wantReturns := `[{"name":"array","type":"address[]","value":["` + strings.ToLower(enabled.String()) + `"]},{"name":"next","type":"address","value":"` + strings.ToLower(sentinel.String()) + `"}]`
	if got.Status != "success" || compactJSON(got.Function.Args) != wantArgs || compactJSON(got.Returns) != wantReturns {
		t.Errorf("call getModulesPaginated: got args %s and returns %s, want %s and %s", got.Function.Args, got.Returns, wantArgs, wantReturns)
	}

	// The module answers no owner(), so the call reverts.
	if got = decodeOutput("-abi", implementation.String(), module.String(), "owner"); got.Status != "reverted" || string(got.Returns) != "null" {
		t.Errorf("call owner: got %+v, want a reverted call", got)
	}

	code, stdout, stderr := run("-abi", implementation.String(), module.String(), "txCooldown")
	if code != 0 {
		t.Fatalf("call: got status %d, stderr %q", code, stderr)
	}
	matchLines(t, "call", []byte(stdout),
		`^Call to `+module.String()+` on chain 1, as of block `+fmt.Sprint(stateSafeBlock)+`$`,
		`^  ABI       `+implementation.String()+` "contracts/Delay.sol:Delay", exact_match, .*$`,
		`^  Function  txCooldown\(\), view$`,
		`^  Returned$`,
		`^    - \(uint256\)  1209600$`,
	)

	for _, test := range []struct {
		args   []string
		code   int
		stderr string
	}{
		{[]string{module.String(), "txCooldown"}, 1, "has no verified ABI (unverified)"},
		{[]string{"-abi", implementation.String(), module.String(), "setTxCooldown", "1"}, 1, "not a view or pure function"},
		{[]string{"-abi", implementation.String(), module.String(), "nope"}, 2, `no function "nope"`},
		{[]string{"-abi", implementation.String(), module.String(), "txCooldown", "1"}, 2, "takes 0 arguments, not 1"},
		{[]string{"-abi", implementation.String(), module.String(), "getModulesPaginated", "0x01", "50"}, 2, "argument 1 (address)"},
		{[]string{module.String()}, 2, "an address and a function are required"},
	} {
		if code, _, stderr := run(test.args...); code != test.code || !strings.Contains(stderr, test.stderr) {
			t.Errorf("call %v: got status %d, stderr %q, want %d and %q", test.args, code, stderr, test.code, test.stderr)
		}
	}
}

func TestParseArg(t *testing.T) {
	word := func(x *big.Int) solabi.Word {
		var w solabi.Word
		x.FillBytes(w[:])
		return w
	}
	minusOne := word(new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 256), big.NewInt(1)))
	for _, test := range []struct {
		typ, value string
		want       any
		err        string
	}{
		{"uint8", "255", word(big.NewInt(255)), ""},
		{"uint8", "256", nil, "out of the range"},
		{"uint256", "-1", nil, "out of the range"},
		{"int8", "-1", minusOne, ""},
		{"int8", "-129", nil, "out of the range"},
		{"bool", "true", true, ""},
		{"bytes4", "0xcafe0001", solabi.Word{0xca, 0xfe, 0x00, 0x01}, ""},
		{"bytes4", "0xcafe", nil, "not 4"},
		{"bytes", "0xab", ethrpc.Bytes{0xab}, ""},
		{"string", "hi", "hi", ""},
		{"address[]", "0x", nil, "aren't supported"},
		{"uint256", "x", nil, "isn't an integer"},
	} {
		got, err := parseArg(test.typ, test.value)
		if test.err != "" {
			if err == nil || !strings.Contains(err.Error(), test.err) {
				t.Errorf("parseArg(%s, %q): got error %v, want one containing %q", test.typ, test.value, err, test.err)
			}
			continue
		}
		if err != nil || fmt.Sprint(got) != fmt.Sprint(test.want) {
			t.Errorf("parseArg(%s, %q): got %v, %v, want %v", test.typ, test.value, got, err, test.want)
		}
	}
}
