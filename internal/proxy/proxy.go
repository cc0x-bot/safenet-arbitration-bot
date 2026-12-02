// Package proxy finds the implementations that an account delegates its calls
// to, from the standard places that proxies keep them in: the storage slots of
// ERC-1967, the code of EIP-1167 and ERC-7511 minimal proxies, and the
// delegation designator of an EIP-7702 account.
package proxy

import (
	"bytes"
	"context"
	"fmt"

	"github.com/safe-research/safenet-arbitration-bot/internal/ethrpc"
	"github.com/safe-research/safenet-arbitration-bot/internal/keccak256"
)

// The kinds of implementation.
const (
	// ERC1967 is the address in the ERC-1967 implementation slot.
	ERC1967 = "erc1967"
	// ERC1967Beacon is the address that the beacon in the ERC-1967 beacon slot
	// returns from implementation().
	ERC1967Beacon = "erc1967-beacon"
	// EIP1167 is the address that an EIP-1167 minimal proxy's code embeds.
	EIP1167 = "eip1167"
	// ERC7511 is the address that an ERC-7511 minimal proxy's code, which uses
	// PUSH0, embeds.
	ERC7511 = "erc7511"
	// EIP7702 is the address that an EIP-7702 account's delegation designator
	// names.
	EIP7702 = "eip7702"
)

// The ERC-1967 storage slots: the Keccak-256 hash of a name, minus 1.
var (
	ImplementationSlot = erc1967Slot("eip1967.proxy.implementation")
	BeaconSlot         = erc1967Slot("eip1967.proxy.beacon")
	AdminSlot          = erc1967Slot("eip1967.proxy.admin")
)

// implementationSelector is the selector of a beacon's implementation().
var implementationSelector = ethrpc.Bytes{0x5c, 0x60, 0xda, 0x1b}

// codeForms are the forms of code that embed the address of an implementation:
// the code before the address, and after it.
var codeForms = []struct {
	kind           string
	prefix, suffix []byte
}{
	{
		EIP1167,
		[]byte{0x36, 0x3d, 0x3d, 0x37, 0x3d, 0x3d, 0x3d, 0x36, 0x3d, 0x73},
		[]byte{0x5a, 0xf4, 0x3d, 0x82, 0x80, 0x3e, 0x90, 0x3d, 0x91, 0x60, 0x2b, 0x57, 0xfd, 0x5b, 0xf3},
	},
	{
		ERC7511,
		[]byte{0x36, 0x5f, 0x5f, 0x37, 0x5f, 0x5f, 0x36, 0x5f, 0x73},
		[]byte{0x5a, 0xf4, 0x3d, 0x5f, 0x5f, 0x3e, 0x5f, 0x3d, 0x91, 0x60, 0x2a, 0x57, 0xfd, 0x5b, 0xf3},
	},
	{EIP7702, []byte{0xef, 0x01, 0x00}, nil},
}

// erc1967Slot returns the ERC-1967 slot for name.
func erc1967Slot(name string) ethrpc.Hash {
	slot := keccak256.Hash([]byte(name))
	for i := len(slot) - 1; i >= 0; i-- {
		slot[i]--
		if slot[i] != 0xff {
			break
		}
	}
	return ethrpc.Hash(slot)
}

// Node reads a chain's state. *ethrpc.Client implements it.
type Node interface {
	GetCode(ctx context.Context, address ethrpc.Address, block ethrpc.BlockNumber) (ethrpc.Bytes, error)
	GetStorageAt(ctx context.Context, address ethrpc.Address, slot ethrpc.Hash, block ethrpc.BlockNumber) (ethrpc.Hash, error)
	Call(ctx context.Context, call ethrpc.CallRequest, block ethrpc.BlockNumber) (ethrpc.Bytes, error)
}

// Proxy is what an account's code and storage say about the implementations
// that it delegates its calls to, as of a block. Whether its code actually
// delegates to them is up to the code: a contract can keep an address in an
// ERC-1967 slot and never use it, and a proxy of another kind, such as a Safe
// proxy, keeps its implementation elsewhere.
type Proxy struct {
	// Slots are the values of the ERC-1967 slots, whatever they hold.
	Slots Slots `json:"slots"`
	// Admin is the address in the ERC-1967 admin slot, or nil if the slot doesn't
	// hold a non-zero address.
	Admin *ethrpc.Address `json:"admin"`
	// Implementations are the implementations that the account's code and ERC-1967
	// slots name, in the order of the kinds above.
	Implementations []Implementation `json:"implementations"`
}

// Slots are the values of the ERC-1967 slots.
type Slots struct {
	Implementation ethrpc.Hash `json:"implementation"`
	Beacon         ethrpc.Hash `json:"beacon"`
	Admin          ethrpc.Hash `json:"admin"`
}

// Implementation is an implementation that an account delegates its calls to.
type Implementation struct {
	Kind string `json:"kind"`
	// Address is the implementation, or nil if a beacon doesn't return one, for the
	// reason in Error.
	Address *ethrpc.Address `json:"address"`
	// Beacon is the beacon of an ERC1967Beacon implementation.
	Beacon *ethrpc.Address `json:"beacon,omitempty"`
	// CodeHash and CodeSize are those of the implementation's code, if Address is
	// set.
	CodeHash *ethrpc.Hash `json:"codeHash,omitempty"`
	CodeSize *int         `json:"codeSize,omitempty"`
	// Error is why a beacon's implementation is unknown.
	Error string `json:"error,omitempty"`
}

// Read reads the implementations of the account at address, whose code is code,
// as of block. It returns nil if none of the ERC-1967 slots is set and the code
// embeds no implementation.
func Read(ctx context.Context, node Node, address ethrpc.Address, code []byte, block ethrpc.BlockNumber) (*Proxy, error) {
	p := &Proxy{Implementations: []Implementation{}}
	for _, s := range []struct {
		slot  ethrpc.Hash
		value *ethrpc.Hash
	}{
		{ImplementationSlot, &p.Slots.Implementation},
		{BeaconSlot, &p.Slots.Beacon},
		{AdminSlot, &p.Slots.Admin},
	} {
		value, err := node.GetStorageAt(ctx, address, s.slot, block)
		if err != nil {
			return nil, fmt.Errorf("reading the storage of %s at block %d: %w", address, block, err)
		}
		*s.value = value
	}
	p.Admin = slotAddress(p.Slots.Admin)

	var found []Implementation
	if a := slotAddress(p.Slots.Implementation); a != nil {
		found = append(found, Implementation{Kind: ERC1967, Address: a})
	}
	if beacon := slotAddress(p.Slots.Beacon); beacon != nil {
		impl, err := beaconImplementation(ctx, node, *beacon, block)
		if err != nil {
			return nil, err
		}
		found = append(found, impl)
	}
	for _, form := range codeForms {
		if a, ok := embedded(code, form.prefix, form.suffix); ok {
			found = append(found, Implementation{Kind: form.kind, Address: &a})
		}
	}
	if p.Slots == (Slots{}) && len(found) == 0 {
		return nil, nil
	}

	for _, impl := range found {
		if impl.Address != nil {
			code, err := node.GetCode(ctx, *impl.Address, block)
			if err != nil {
				return nil, fmt.Errorf("reading the code of %s at block %d: %w", *impl.Address, block, err)
			}
			hash, size := ethrpc.Hash(keccak256.Hash(code)), len(code)
			impl.CodeHash, impl.CodeSize = &hash, &size
		}
		p.Implementations = append(p.Implementations, impl)
	}
	return p, nil
}

// beaconImplementation calls implementation() on beacon. A call that reverts or
// halts, or returns no address, leaves the implementation unknown, with the
// reason, but a request that the node fails to answer is an error.
func beaconImplementation(ctx context.Context, node Node, beacon ethrpc.Address, block ethrpc.BlockNumber) (Implementation, error) {
	impl := Implementation{Kind: ERC1967Beacon, Beacon: &beacon}
	result, err := node.Call(ctx, ethrpc.CallRequest{To: beacon, Data: implementationSelector}, block)
	switch {
	case ethrpc.Reverted(err) || ethrpc.Halted(err):
		impl.Error = "implementation() reverted or halted"
		return impl, nil
	case err != nil:
		return impl, fmt.Errorf("calling implementation() on beacon %s at block %d: %w", beacon, block, err)
	}
	var value ethrpc.Hash
	if len(result) != len(value) {
		impl.Error = fmt.Sprintf("implementation() returned %d bytes, not an address", len(result))
		return impl, nil
	}
	copy(value[:], result)
	if impl.Address = slotAddress(value); impl.Address == nil {
		impl.Error = "implementation() returned no address"
	}
	return impl, nil
}

// slotAddress returns the address that a 32-byte value holds, or nil if it is
// zero or has bits set above an address.
func slotAddress(value ethrpc.Hash) *ethrpc.Address {
	if value == (ethrpc.Hash{}) || !bytes.Equal(value[:12], make([]byte, 12)) {
		return nil
	}
	a := ethrpc.Address(value[12:])
	return &a
}

// embedded returns the address in code if code is prefix, an address, and
// suffix.
func embedded(code, prefix, suffix []byte) (ethrpc.Address, bool) {
	var a ethrpc.Address
	if len(code) != len(prefix)+len(a)+len(suffix) || !bytes.HasPrefix(code, prefix) || !bytes.HasSuffix(code, suffix) {
		return a, false
	}
	copy(a[:], code[len(prefix):])
	return a, true
}
