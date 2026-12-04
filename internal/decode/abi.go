package decode

import (
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"strconv"
	"strings"

	"github.com/safe-research/safenet-arbitration-bot/internal/ethrpc"
	"github.com/safe-research/safenet-arbitration-bot/internal/solabi"
)

// Arg is a decoded argument of a function, or a field of a decoded tuple.
type Arg struct {
	// Name is the parameter's name in the ABI, which is empty if it has none.
	Name string `json:"name"`
	// Type is the parameter's canonical type, such as "uint256" or
	// "(address,uint256)[]".
	Type string `json:"type"`
	// Value is an ethrpc.Address for an address, a bool, a *big.Int for an integer
	// or a fixed-point number's integer representation, ethrpc.Bytes for bytes, a
	// fixed-size bytes value, or a function, a string, an []Arg for a tuple, and an
	// []any of the elements' values for an array.
	Value any `json:"value"`
}

// maxDepth is how deeply the types of a parameter can nest, which bounds the
// decoder's recursion on an ABI that a contract's verifier supplied.
const maxDepth = 32

// typePattern splits a type into its base type, its size, and its array
// suffixes.
var typePattern = regexp.MustCompile(`^([a-z]+)([0-9x]*)((?:\[[0-9]*\])*)$`)

// abiType is a parsed parameter type.
type abiType struct {
	// base and size are the elementary type, such as "uint" and "256", or "tuple"
	// and "" for a tuple, whose fields are components.
	base, size string
	components []abiType
	names      []string
	// arrays are the array suffixes, innermost first, with -1 for a dynamic array.
	arrays []int
	// canonical is the canonical type.
	canonical string
}

// parseType parses a parameter of an ABI. It fails for a type that isn't valid
// Solidity.
func parseType(p solabi.ABIParam, depth int) (abiType, error) {
	if depth > maxDepth {
		return abiType{}, errors.New("types nest too deeply")
	}
	canonical, err := p.CanonicalType()
	if err != nil {
		return abiType{}, err
	}
	m := typePattern.FindStringSubmatch(p.Type)
	t := abiType{base: m[1], size: m[2], canonical: canonical}
	for _, suffix := range regexp.MustCompile(`\[([0-9]*)\]`).FindAllStringSubmatch(m[3], -1) {
		n := -1
		if suffix[1] != "" {
			if n, err = strconv.Atoi(suffix[1]); err != nil {
				return abiType{}, fmt.Errorf("invalid type %q", p.Type)
			}
		}
		t.arrays = append(t.arrays, n)
	}
	if t.base == "tuple" {
		for _, c := range p.Components {
			ct, err := parseType(c, depth+1)
			if err != nil {
				return abiType{}, err
			}
			t.components = append(t.components, ct)
			t.names = append(t.names, c.Name)
		}
	}
	return t, nil
}

// element returns the type of the elements of an array type.
func (t abiType) element() abiType {
	e := t
	e.arrays = t.arrays[:len(t.arrays)-1]
	e.canonical = t.canonical[:strings.LastIndexByte(t.canonical, '[')]
	return e
}

// dynamic reports whether values of the type are encoded after the head, at an
// offset.
func (t abiType) dynamic() bool {
	if len(t.arrays) > 0 {
		return t.arrays[len(t.arrays)-1] < 0 || t.element().dynamic()
	}
	switch t.base {
	case "bytes":
		return t.size == ""
	case "string":
		return true
	case "tuple":
		for _, c := range t.components {
			if c.dynamic() {
				return true
			}
		}
	}
	return false
}

// headSize returns the size of a static type's encoding, which is in the head.
func (t abiType) headSize() uint64 {
	if t.dynamic() {
		return 32
	}
	if len(t.arrays) > 0 {
		return uint64(t.arrays[len(t.arrays)-1]) * t.element().headSize()
	}
	if t.base == "tuple" {
		var n uint64
		for _, c := range t.components {
			n += c.headSize()
		}
		return n
	}
	return 32
}

// decoder decodes ABI-encoded values strictly, as the ABI decoder of Solidity
// 0.8 does: it rejects values out of the range of their type, such as an
// address with bits set above its 20 bytes, and offsets or lengths past the end
// of the data. elements counts the array elements decoded, which can't exceed
// the size of the data, so that a small input can't make it allocate without
// bound.
type decoder struct {
	data     []byte
	elements uint64
}

// DecodeArgs decodes data, the arguments of a call after its selector, as the
// tuple of params.
func DecodeArgs(params []solabi.ABIParam, data []byte) ([]Arg, error) {
	types := make([]abiType, len(params))
	names := make([]string, len(params))
	for i, p := range params {
		t, err := parseType(p, 0)
		if err != nil {
			return nil, err
		}
		types[i], names[i] = t, p.Name
	}
	d := &decoder{data: data}
	return d.tuple(types, names, 0, uint64(len(data)))
}

// word returns the word at offset, which must end at or before end.
func (d *decoder) word(offset, end uint64) ([]byte, error) {
	if offset > end || end-offset < 32 {
		return nil, fmt.Errorf("no word at offset %d of %d bytes", offset, end)
	}
	return d.data[offset : offset+32], nil
}

// uint64At returns the word at offset as an offset or length, which must fit in
// 64 bits.
func (d *decoder) uint64At(offset, end uint64) (uint64, error) {
	w, err := d.word(offset, end)
	if err != nil {
		return 0, err
	}
	n := new(big.Int).SetBytes(w)
	if !n.IsUint64() {
		return 0, fmt.Errorf("offset or length %s at offset %d is too large", n, offset)
	}
	return n.Uint64(), nil
}

// tuple decodes the values of types, whose encoding starts at start and ends at
// or before end, the end of the data that offsets in it can point into.
func (d *decoder) tuple(types []abiType, names []string, start, end uint64) ([]Arg, error) {
	args := make([]Arg, len(types))
	pos := start
	for i, t := range types {
		value, err := d.at(t, start, pos, end)
		if err != nil {
			return nil, fmt.Errorf("value %d (%s): %w", i, t.canonical, err)
		}
		args[i] = Arg{Name: names[i], Type: t.canonical, Value: value}
		pos += t.headSize()
	}
	return args, nil
}

// at decodes the value of type t whose head is at pos in the tuple that starts
// at start.
func (d *decoder) at(t abiType, start, pos, end uint64) (any, error) {
	if !t.dynamic() {
		if size := t.headSize(); pos > end || end-pos < size {
			return nil, fmt.Errorf("value of %d bytes at offset %d exceeds data of %d bytes", size, pos, end)
		}
		return d.value(t, pos, end)
	}
	offset, err := d.uint64At(pos, end)
	if err != nil {
		return nil, err
	}
	if offset > end-start {
		return nil, fmt.Errorf("offset %d exceeds data of %d bytes", offset, end-start)
	}
	return d.value(t, start+offset, end)
}

// value decodes the encoding of a value of type t that starts at pos.
func (d *decoder) value(t abiType, pos, end uint64) (any, error) {
	if len(t.arrays) > 0 {
		n := t.arrays[len(t.arrays)-1]
		if n < 0 {
			length, err := d.uint64At(pos, end)
			if err != nil {
				return nil, err
			}
			pos += 32
			if length > end-pos {
				return nil, fmt.Errorf("array of %d elements exceeds data of %d bytes", length, end)
			}
			n = int(length)
		}
		if d.elements += uint64(n); d.elements > uint64(len(d.data)) {
			return nil, errors.New("arrays have more elements than the data has bytes")
		}
		elem := t.element()
		types := make([]abiType, n)
		for i := range types {
			types[i] = elem
		}
		values, err := d.tuple(types, make([]string, n), pos, end)
		if err != nil {
			return nil, err
		}
		elements := make([]any, n)
		for i, v := range values {
			elements[i] = v.Value
		}
		return elements, nil
	}
	if t.base == "tuple" {
		return d.tuple(t.components, t.names, pos, end)
	}
	if t.base == "string" || t.base == "bytes" && t.size == "" {
		length, err := d.uint64At(pos, end)
		if err != nil {
			return nil, err
		}
		pos += 32
		if length > end-pos {
			return nil, fmt.Errorf("value of %d bytes exceeds data of %d bytes", length, end)
		}
		b := d.data[pos : pos+length]
		if t.base == "string" {
			return string(b), nil
		}
		return ethrpc.Bytes(append([]byte{}, b...)), nil
	}
	w, err := d.word(pos, end)
	if err != nil {
		return nil, err
	}
	return elementary(t, w)
}

// elementary decodes the word w as a value of the static elementary type t.
func elementary(t abiType, w []byte) (any, error) {
	switch t.base {
	case "address":
		if !zero(w[:12]) {
			return nil, fmt.Errorf("0x%x isn't an address", w)
		}
		return ethrpc.Address(w[12:]), nil
	case "bool":
		if !zero(w[:31]) || w[31] > 1 {
			return nil, fmt.Errorf("0x%x isn't a bool", w)
		}
		return w[31] == 1, nil
	case "bytes", "function":
		n := 24
		if t.base == "bytes" {
			n, _ = strconv.Atoi(t.size)
		}
		if !zero(w[n:]) {
			return nil, fmt.Errorf("0x%x isn't a %s", w, t.canonical)
		}
		return ethrpc.Bytes(append([]byte{}, w[:n]...)), nil
	}
	// The other types are integers, or fixed-point numbers, whose integer
	// representation has the bits before the "x" of their size.
	bits, _ := strconv.Atoi(regexp.MustCompile(`^[0-9]+`).FindString(t.size))
	x := new(big.Int).SetBytes(w)
	if t.base == "int" || t.base == "fixed" {
		if w[0]&0x80 != 0 {
			x.Sub(x, new(big.Int).Lsh(big.NewInt(1), 256))
		}
		limit := new(big.Int).Lsh(big.NewInt(1), uint(bits-1))
		if x.Cmp(limit) >= 0 || x.Cmp(new(big.Int).Neg(limit)) < 0 {
			return nil, fmt.Errorf("0x%x isn't an %s", w, t.canonical)
		}
		return x, nil
	}
	if x.BitLen() > bits {
		return nil, fmt.Errorf("0x%x isn't a %s", w, t.canonical)
	}
	return x, nil
}

func zero(b []byte) bool {
	for _, x := range b {
		if x != 0 {
			return false
		}
	}
	return true
}
