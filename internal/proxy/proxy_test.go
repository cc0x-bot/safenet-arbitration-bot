package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/safe-research/safenet-arbitration-bot/internal/ethrpc"
	"github.com/safe-research/safenet-arbitration-bot/internal/keccak256"
)

const block = 100

var (
	account  = ethrpc.Address{0: 0xac, 19: 1}
	impl     = ethrpc.Address{0: 0x1a, 19: 1}
	beacon   = ethrpc.Address{0: 0xbe, 19: 1}
	admin    = ethrpc.Address{0: 0xad, 19: 1}
	implCode = ethrpc.Bytes{0x60, 0x80, 0x60, 0x40}
)

// word returns a 32-byte value that holds address.
func word(a ethrpc.Address) ethrpc.Hash {
	var h ethrpc.Hash
	copy(h[12:], a[:])
	return h
}

// fakeNode serves storage, code, and the results of implementation() of
// accounts, at block only.
type fakeNode struct {
	storage map[ethrpc.Address]map[ethrpc.Hash]ethrpc.Hash
	code    map[ethrpc.Address]ethrpc.Bytes
	// beacon is what implementation() returns, or callErr if it is set.
	beacon  ethrpc.Bytes
	callErr error
}

var errBlock = errors.New("wrong block")

func (n *fakeNode) GetCode(ctx context.Context, address ethrpc.Address, b ethrpc.BlockNumber) (ethrpc.Bytes, error) {
	if b != block {
		return nil, errBlock
	}
	return n.code[address], nil
}

func (n *fakeNode) GetStorageAt(ctx context.Context, address ethrpc.Address, slot ethrpc.Hash, b ethrpc.BlockNumber) (ethrpc.Hash, error) {
	if b != block {
		return ethrpc.Hash{}, errBlock
	}
	return n.storage[address][slot], nil
}

func (n *fakeNode) Call(ctx context.Context, call ethrpc.CallRequest, b ethrpc.BlockNumber) (ethrpc.Bytes, error) {
	if b != block || call.To != beacon || !slices.Equal(call.Data, implementationSelector) {
		return nil, errBlock
	}
	return n.beacon, n.callErr
}

func TestSlots(t *testing.T) {
	// The slots that ERC-1967 lists.
	for _, s := range []struct {
		got  ethrpc.Hash
		want string
	}{
		{ImplementationSlot, "0x360894a13ba1a3210667c828492db98dca3e2076cc3735a920a3ca505d382bbc"},
		{BeaconSlot, "0xa3f0ad74e5423aebfd80d3ef4346578335a9a72aeaee59ff6cb3582b35133d50"},
		{AdminSlot, "0xb53127684a568b3173ae13b9f8a6016e243e63b6e8ee1178d6a717850b5d6103"},
	} {
		if s.got.String() != s.want {
			t.Errorf("slot = %s, want %s", s.got, s.want)
		}
	}
}

func TestRead(t *testing.T) {
	hash, size := ethrpc.Hash(keccak256.Hash(implCode)), len(implCode)
	known := Implementation{Address: &impl, CodeHash: &hash, CodeSize: &size}
	minimal := func(prefix, suffix []byte) ethrpc.Bytes {
		return slices.Concat(prefix, impl[:], suffix)
	}
	implWord := word(impl)
	revert := &ethrpc.Error{Code: 3, Message: "execution reverted"}

	for _, test := range []struct {
		name    string
		storage map[ethrpc.Hash]ethrpc.Hash
		code    ethrpc.Bytes
		beacon  ethrpc.Bytes
		callErr error
		want    *Proxy
		wantErr bool
	}{
		{name: "not a proxy", code: ethrpc.Bytes{0x00}},
		{name: "no code"},
		{
			name:    "erc1967",
			storage: map[ethrpc.Hash]ethrpc.Hash{ImplementationSlot: word(impl), AdminSlot: word(admin)},
			want: &Proxy{
				Slots: Slots{Implementation: word(impl), Admin: word(admin)}, Admin: &admin,
				Implementations: []Implementation{with(known, ERC1967, nil)},
			},
		},
		{
			name:    "beacon",
			storage: map[ethrpc.Hash]ethrpc.Hash{BeaconSlot: word(beacon)},
			beacon:  implWord[:],
			want: &Proxy{
				Slots:           Slots{Beacon: word(beacon)},
				Implementations: []Implementation{with(known, ERC1967Beacon, &beacon)},
			},
		},
		{
			name:    "beacon reverts",
			storage: map[ethrpc.Hash]ethrpc.Hash{BeaconSlot: word(beacon)},
			callErr: revert,
			want: &Proxy{
				Slots: Slots{Beacon: word(beacon)},
				Implementations: []Implementation{
					{Kind: ERC1967Beacon, Beacon: &beacon, Error: "implementation() reverted or halted"},
				},
			},
		},
		{
			name:    "beacon returns no address",
			storage: map[ethrpc.Hash]ethrpc.Hash{BeaconSlot: word(beacon)},
			beacon:  ethrpc.Bytes{1},
			want: &Proxy{
				Slots: Slots{Beacon: word(beacon)},
				Implementations: []Implementation{
					{Kind: ERC1967Beacon, Beacon: &beacon, Error: "implementation() returned 1 bytes, not an address"},
				},
			},
		},
		{
			name:    "node fails",
			storage: map[ethrpc.Hash]ethrpc.Hash{BeaconSlot: word(beacon)},
			callErr: &ethrpc.Error{Code: -32000, Message: "missing trie node"},
			wantErr: true,
		},
		{
			// A slot that holds more than an address names no implementation, but its value
			// is reported.
			name:    "slot that isn't an address",
			storage: map[ethrpc.Hash]ethrpc.Hash{ImplementationSlot: {0: 1}},
			want:    &Proxy{Slots: Slots{Implementation: ethrpc.Hash{0: 1}}, Implementations: []Implementation{}},
		},
		{
			name: "eip1167",
			code: minimal(codeForms[0].prefix, codeForms[0].suffix),
			want: &Proxy{Implementations: []Implementation{with(known, EIP1167, nil)}},
		},
		{
			name: "erc7511",
			code: minimal(codeForms[1].prefix, codeForms[1].suffix),
			want: &Proxy{Implementations: []Implementation{with(known, ERC7511, nil)}},
		},
		{
			name: "eip7702",
			code: minimal([]byte{0xef, 0x01, 0x00}, nil),
			want: &Proxy{Implementations: []Implementation{with(known, EIP7702, nil)}},
		},
		{
			// Code that starts like a minimal proxy but goes on is no minimal proxy.
			name: "longer code",
			code: append(minimal([]byte{0xef, 0x01, 0x00}, nil), 0x00),
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			node := &fakeNode{
				storage: map[ethrpc.Address]map[ethrpc.Hash]ethrpc.Hash{account: test.storage},
				code:    map[ethrpc.Address]ethrpc.Bytes{account: test.code, impl: implCode},
				beacon:  test.beacon,
				callErr: test.callErr,
			}
			got, err := Read(t.Context(), node, account, test.code, block)
			if (err != nil) != test.wantErr {
				t.Fatalf("Read: %v, want error %t", err, test.wantErr)
			}
			g, _ := json.Marshal(got)
			w, _ := json.Marshal(test.want)
			if string(g) != string(w) {
				t.Errorf("Read:\ngot  %s\nwant %s", g, w)
			}
		})
	}
}

// with returns impl with its kind and beacon set.
func with(impl Implementation, kind string, beacon *ethrpc.Address) Implementation {
	impl.Kind, impl.Beacon = kind, beacon
	return impl
}
