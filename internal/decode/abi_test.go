package decode

import (
	"encoding/hex"
	"encoding/json"
	"math/big"
	"strings"
	"testing"

	"github.com/safe-research/safenet-arbitration-bot/internal/ethrpc"
	"github.com/safe-research/safenet-arbitration-bot/internal/solabi"
)

// words returns the concatenation of hex words, each padded on the left to 32
// bytes, or taken as they are if they are 32 bytes long.
func words(t *testing.T, ws ...string) []byte {
	t.Helper()
	var data []byte
	for _, w := range ws {
		b, err := hex.DecodeString(w)
		if err != nil {
			t.Fatal(err)
		}
		data = append(data, make([]byte, 32-len(b))...)
		data = append(data, b...)
	}
	return data
}

// params parses the inputs of an ABI entry.
func params(t *testing.T, inputs string) []solabi.ABIParam {
	t.Helper()
	var p []solabi.ABIParam
	if err := json.Unmarshal([]byte(inputs), &p); err != nil {
		t.Fatal(err)
	}
	return p
}

// jsonOf returns the JSON encoding of v.
func jsonOf(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestDecodeArgsDynamicTuples(t *testing.T) {
	// forwardERC20Fees(address token, (address recipient, uint256 amount)[] fees)
	// with two fees.
	p := params(t, `[
		{"name": "token", "type": "address"},
		{"name": "fees", "type": "tuple[]", "components": [{"name": "recipient", "type": "address"}, {"name": "amount", "type": "uint256"}]}
	]`)
	data := words(t,
		"a0b86991c6218b36c1d19d4a2e9eb0ce3606eb48", "40",
		"02", "c06ebbefd94032b85424d51906e2a335efae264b", "055730", "a34617a9579ab4f85772c4940f2fcf90555e5e56", "09eb10",
	)
	args, err := DecodeArgs(p, data)
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"name":"token","type":"address","value":"0xa0b86991c6218b36c1d19d4a2e9eb0ce3606eb48"},` +
		`{"name":"fees","type":"(address,uint256)[]","value":[` +
		`[{"name":"recipient","type":"address","value":"0xc06ebbefd94032b85424d51906e2a335efae264b"},{"name":"amount","type":"uint256","value":350000}],` +
		`[{"name":"recipient","type":"address","value":"0xa34617a9579ab4f85772c4940f2fcf90555e5e56"},{"name":"amount","type":"uint256","value":650000}]]}]`
	if got := jsonOf(t, args); got != want {
		t.Errorf("DecodeArgs:\ngot  %s\nwant %s", got, want)
	}
}

func TestDecodeArgsElementary(t *testing.T) {
	// (int8 a, bytes4 b, bool c, uint16[2] d, string e, bytes f, (uint8,bool) g),
	// where d and g are static, so they are in the head.
	p := params(t, `[
		{"name": "a", "type": "int8"}, {"name": "b", "type": "bytes4"}, {"name": "c", "type": "bool"},
		{"name": "d", "type": "uint16[2]"}, {"name": "e", "type": "string"}, {"name": "f", "type": "bytes"},
		{"name": "g", "type": "tuple", "components": [{"name": "x", "type": "uint8"}, {"name": "y", "type": "bool"}]}
	]`)
	minusTwo := strings.Repeat("ff", 31) + "fe"
	data := words(t, minusTwo, "cafe0001"+strings.Repeat("00", 28), "01", "07", "0109", "0120", "0160", "05", "00",
		"02", "6869"+strings.Repeat("00", 30), "01", "ab"+strings.Repeat("00", 31))
	args, err := DecodeArgs(p, data)
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"name":"a","type":"int8","value":-2},{"name":"b","type":"bytes4","value":"0xcafe0001"},{"name":"c","type":"bool","value":true},` +
		`{"name":"d","type":"uint16[2]","value":[7,265]},{"name":"e","type":"string","value":"hi"},{"name":"f","type":"bytes","value":"0xab"},` +
		`{"name":"g","type":"(uint8,bool)","value":[{"name":"x","type":"uint8","value":5},{"name":"y","type":"bool","value":false}]}]`
	if got := jsonOf(t, args); got != want {
		t.Errorf("DecodeArgs:\ngot  %s\nwant %s", got, want)
	}
	if v, ok := args[0].Value.(*big.Int); !ok || v.Int64() != -2 {
		t.Errorf("int8 value: got %v, want -2", args[0].Value)
	}
	if _, ok := args[0].Value.(*big.Int); !ok {
		t.Errorf("int8 value: got %T, want *big.Int", args[0].Value)
	}
	if _, ok := args[1].Value.(ethrpc.Bytes); !ok {
		t.Errorf("bytes4 value: got %T, want ethrpc.Bytes", args[1].Value)
	}
}

func TestDecodeArgsInvalid(t *testing.T) {
	huge := strings.Repeat("ff", 32)
	for _, test := range []struct {
		name, inputs string
		data         []byte
		err          string
	}{
		{"dirty address", `[{"type": "address"}]`, words(t, "01"+strings.Repeat("00", 31)), "isn't an address"},
		{"bool", `[{"type": "bool"}]`, words(t, "02"), "isn't a bool"},
		{"uint8 out of range", `[{"type": "uint8"}]`, words(t, "0100"), "isn't a uint8"},
		{"int8 out of range", `[{"type": "int8"}]`, words(t, "80"), "isn't an int8"},
		{"dirty bytes4", `[{"type": "bytes4"}]`, words(t, "cafe000100"+strings.Repeat("00", 26)+"01"), "isn't a bytes4"},
		{"short", `[{"type": "uint256"}, {"type": "uint256"}]`, words(t, "01"), "at offset 32 exceeds data of 32 bytes"},
		{"offset past the end", `[{"type": "bytes"}]`, words(t, "40"), "offset 64 exceeds"},
		{"long bytes", `[{"type": "bytes"}]`, words(t, "20", huge), "too large"},
		{"long array", `[{"type": "uint256[]"}]`, words(t, "20", "ffff"), "exceeds data"},
		{"static array past the end", `[{"type": "uint256[3]"}]`, words(t, "01", "02"), "exceeds data"},
		{"invalid type", `[{"type": "uint7"}]`, words(t, "01"), `invalid type "uint7"`},
	} {
		if _, err := DecodeArgs(params(t, test.inputs), test.data); err == nil || !strings.Contains(err.Error(), test.err) {
			t.Errorf("%s: got error %v, want one containing %q", test.name, err, test.err)
		}
	}
}

func TestDecodeArgsElementsBounded(t *testing.T) {
	// Arrays of empty tuples take no bytes each, but still count against the data's
	// size, so a short input can't make the decoder allocate without bound.
	p := params(t, `[{"type": "tuple[1000000][1000000]", "components": []}]`)
	if _, err := DecodeArgs(p, nil); err == nil || !strings.Contains(err.Error(), "more elements") {
		t.Errorf("DecodeArgs of empty tuples: got %v, want an error about too many elements", err)
	}
}
