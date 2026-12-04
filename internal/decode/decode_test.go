package decode

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/safe-research/safenet-arbitration-bot/internal/ethrpc"
	"github.com/safe-research/safenet-arbitration-bot/internal/solabi"
	"github.com/safe-research/safenet-arbitration-bot/internal/sourcify"
)

var (
	diamond  = ethrpc.Address{0: 0xd1, 19: 1}
	facet    = ethrpc.Address{0: 0xfa, 19: 1}
	plain    = ethrpc.Address{0: 0xc0, 19: 1}
	noFacets = ethrpc.Address{0: 0xd1, 19: 2}
	eoa      = ethrpc.Address{0: 0xe0, 19: 1}

	transferSelector = solabi.Selector("transfer(address,uint256)")
	unknownSelector  = [4]byte{0x17, 0x91, 0x7a, 0x4e}
)

// node is a fake node whose accounts have code, and whose diamonds answer
// facetAddress(bytes4) with their facet for each selector, or the zero address,
// while other contracts revert. failing fails every eth_call with HTTP status
// 500.
type node struct {
	codes   map[ethrpc.Address]ethrpc.Bytes
	facets  map[ethrpc.Address]map[[4]byte]ethrpc.Address
	failing bool
}

func (n *node) client(t *testing.T) *ethrpc.Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     uint64            `json:"id"`
			Method string            `json:"method"`
			Params []json.RawMessage `json:"params"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		res := map[string]any{"jsonrpc": "2.0", "id": req.ID}
		switch req.Method {
		case "eth_chainId":
			res["result"] = "0x1"
		case "eth_getCode":
			var address ethrpc.Address
			json.Unmarshal(req.Params[0], &address)
			res["result"] = append(ethrpc.Bytes{}, n.codes[address]...)
		case "eth_call":
			if n.failing {
				http.Error(w, "overloaded", http.StatusInternalServerError)
				return
			}
			var call ethrpc.CallRequest
			json.Unmarshal(req.Params[0], &call)
			facets, ok := n.facets[call.To]
			if !ok || len(call.Data) != 36 || [4]byte(call.Data[:4]) != facetAddress {
				res["error"] = map[string]any{"code": 3, "message": "execution reverted"}
				break
			}
			word := solabi.Address(facets[[4]byte(call.Data[4:8])])
			res["result"] = ethrpc.Bytes(word[:])
		}
		json.NewEncoder(w).Encode(res)
	}))
	t.Cleanup(server.Close)
	client, err := ethrpc.NewClient(t.Context(), 1, server.URL)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

// repo is a fake Sourcify that verified the contracts it has.
type repo map[ethrpc.Address]*sourcify.Contract

func (r repo) URL(chainID uint64, address ethrpc.Address, fields ...sourcify.Field) (string, error) {
	return "https://sourcify.test/" + address.String(), nil
}

func (r repo) Contract(ctx context.Context, chainID uint64, address ethrpc.Address, fields ...sourcify.Field) (*sourcify.Contract, error) {
	if c, ok := r[address]; ok {
		return c, nil
	}
	return nil, sourcify.ErrNotFound
}

// verified returns a contract with code and the ABI entries in JSON.
func verified(t *testing.T, code ethrpc.Bytes, name, abi string) *sourcify.Contract {
	t.Helper()
	var entries []solabi.ABIEntry
	if err := json.Unmarshal([]byte(abi), &entries); err != nil {
		t.Fatal(err)
	}
	return &sourcify.Contract{Match: "exact_match", RuntimeMatch: "exact_match", Name: name, Compiler: "0.8.17", ABI: entries, RuntimeCode: code}
}

const transferABI = `[{"type": "function", "name": "transfer", "stateMutability": "nonpayable",
	"inputs": [{"name": "to", "type": "address"}, {"name": "amount", "type": "uint256"}]}]`

func setup(t *testing.T) (*node, repo) {
	t.Helper()
	n := &node{
		codes: map[ethrpc.Address]ethrpc.Bytes{diamond: {0xd1}, facet: {0xfa}, plain: {0xc0}, noFacets: {0xd2}},
		facets: map[ethrpc.Address]map[[4]byte]ethrpc.Address{
			diamond:  {transferSelector: facet},
			noFacets: {},
		},
	}
	r := repo{
		diamond: verified(t, ethrpc.Bytes{0xd1}, "src/Diamond.sol:Diamond", `[{"type": "fallback", "stateMutability": "payable"}]`),
		facet:   verified(t, ethrpc.Bytes{0xfa}, "src/Facet.sol:Facet", transferABI),
		plain:   verified(t, ethrpc.Bytes{0xc0}, "src/Token.sol:Token", transferABI),
	}
	return n, r
}

func TestDecode(t *testing.T) {
	n, r := setup(t)
	eth := n.client(t)
	transfer := solabi.Call(transferSelector, eoa, uint64(7))
	for _, test := range []struct {
		name     string
		address  ethrpc.Address
		data     []byte
		facet    *ethrpc.Address
		function string
		reason   string
	}{
		{"own ABI", plain, transfer, nil, "transfer(address,uint256)", ""},
		{"facet", diamond, transfer, &facet, "transfer(address,uint256)", ""},
		{"no facet", noFacets, transfer, &ethrpc.Address{}, "", "Sourcify hasn't verified the contract, and its facetAddress(bytes4) names no facet"},
		{"not a diamond", plain, append(unknownSelector[:], 0, 0), nil, "", "has no function with the selector, so a contract compiled from Solidity runs its fallback function, and it doesn't answer facetAddress(bytes4)"},
		{"facet without the function", diamond, unknownSelector[:], &ethrpc.Address{}, "", "names no facet"},
		{"no code", eoa, transfer, nil, "", "has no code"},
		{"short data", plain, []byte{0xa9, 0x05}, nil, "", "shorter than a selector"},
		{"bad arguments", plain, append(transferSelector[:], 1), nil, "", "doesn't decode with the contract's verified ABI: transfer(address,uint256): value 0 (address)"},
	} {
		report, err := Decode(t.Context(), eth, r, test.address, test.data, 100)
		if err != nil {
			t.Errorf("%s: %v", test.name, err)
			continue
		}
		if (report.Facet == nil) != (test.facet == nil) || report.Facet != nil && report.Facet.Address != *test.facet {
			t.Errorf("%s: got facet %+v, want %v", test.name, report.Facet, test.facet)
		}
		var function string
		if report.Function != nil {
			function = report.Function.Signature
		}
		if function != test.function || !strings.Contains(report.Reason, test.reason) || (test.reason == "") != (report.Reason == "") {
			t.Errorf("%s: got function %q and reason %q, want %q and %q", test.name, function, report.Reason, test.function, test.reason)
		}
	}

	// The facet's lookup and the decoded arguments are reported.
	report, err := Decode(t.Context(), eth, r, diamond, transfer, 100)
	if err != nil {
		t.Fatal(err)
	}
	if report.Contract.Status != sourcify.Verified || report.Facet.Lookup == nil || report.Facet.Lookup.Source.Contract != "src/Facet.sol:Facet" ||
		report.DataSize != 68 || report.Selector.String() != "0xa9059cbb" {
		t.Errorf("Decode of a diamond's call: got %+v, facet %+v", report, report.Facet)
	}
	want := `[{"name":"to","type":"address","value":"0xe000000000000000000000000000000000000001"},{"name":"amount","type":"uint256","value":7}]`
	if got := jsonOf(t, report.Function.Args); got != want {
		t.Errorf("Decode of a diamond's call: got args %s, want %s", got, want)
	}
}

func TestDecodeFacetUnverified(t *testing.T) {
	n, r := setup(t)
	delete(r, facet)
	report, err := Decode(t.Context(), n.client(t), r, diamond, solabi.Call(transferSelector, eoa, uint64(7)), 100)
	if err != nil {
		t.Fatal(err)
	}
	if report.Function != nil || report.Facet == nil || report.Facet.Lookup.Status != sourcify.Unverified || !strings.Contains(report.Reason, "hasn't verified the facet") {
		t.Errorf("Decode with an unverified facet: got %+v, facet %+v", report, report.Facet)
	}
}

func TestDecodeTransient(t *testing.T) {
	// A node that fails to answer facetAddress(bytes4) says nothing about the
	// contract, so Decode fails rather than report that it isn't a diamond.
	n, r := setup(t)
	n.failing = true
	if _, err := Decode(t.Context(), n.client(t), r, diamond, solabi.Call(transferSelector, eoa, uint64(7)), 100); err == nil || !ethrpc.Transient(err) {
		t.Errorf("Decode with a failing node: got error %v, want a transient one", err)
	}
}
