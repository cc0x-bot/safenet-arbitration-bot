// Package decode decodes the data of a call to a contract with the contract's
// ABI that Sourcify verified, or for an EIP-2535 diamond, with that of the
// facet that the diamond names for the call's selector.
//
// Sourcify is an offchain source (Charter § 3.4): it verified that the ABI was
// compiled with the contract's code, so the ABI says which function of the code
// a selector runs and how its arguments are laid out, but not what the function
// does with them, which its code decides.
package decode

import (
	"bytes"
	"context"
	"fmt"

	"github.com/safe-research/safenet-arbitration-bot/internal/ethrpc"
	"github.com/safe-research/safenet-arbitration-bot/internal/solabi"
	"github.com/safe-research/safenet-arbitration-bot/internal/sourcify"
)

// facetAddress is the selector of EIP-2535's facetAddress(bytes4), which a
// diamond answers with the facet that it delegates the calls with a selector
// to, or the zero address if it has none.
var facetAddress = solabi.Selector("facetAddress(bytes4)")

// Report is a call's data decoded with the ABI of the contract that it is to.
type Report struct {
	// Contract is the account that the call is to, as Sourcify looked it up.
	Contract *sourcify.Lookup `json:"contract"`
	// Selector is the first 4 bytes of the data, or nil if it is shorter.
	Selector ethrpc.Bytes `json:"selector"`
	DataSize int          `json:"dataSize"`
	// Facet is the facet that the contract's facetAddress(bytes4) names for the
	// selector, if it was asked, which it is for a contract whose verified ABI has
	// no function with the selector, and nil otherwise.
	Facet *Facet `json:"facet"`
	// Function is the data decoded as the function of the contract's ABI, or of its
	// facet's, that has the selector, or nil if none does. Reason then says why.
	Function *Function `json:"function"`
	Reason   string    `json:"reason,omitempty"`
}

// Facet is the facet that a diamond names for a selector.
type Facet struct {
	// Address is the facet's address, which is the zero address if the diamond has
	// no facet for the selector.
	Address ethrpc.Address `json:"address"`
	// Lookup is the facet as Sourcify looked it up, or nil for the zero address.
	Lookup *sourcify.Lookup `json:"lookup"`
}

// Function is decoded call data.
type Function struct {
	// Name is the function's name, Signature its canonical signature, whose
	// selector the data starts with, and StateMutability its state mutability, as
	// the ABI declares them.
	Name            string `json:"name"`
	Signature       string `json:"signature"`
	StateMutability string `json:"stateMutability"`
	Args            []Arg  `json:"args"`
}

// Decode decodes data, the data of a call to address on the chain of eth as of
// block, with the ABI of the contract at address that repo verified, or if the
// ABI has no function with the data's selector, with that of the facet that the
// contract's facetAddress(bytes4) names for it, as an EIP-2535 diamond answers.
// A diamond's own ABI has only the functions of its own code, and its fallback
// function delegates the others to their facets. A contract that isn't a
// diamond can answer facetAddress(bytes4) with any address, so the facet is
// what the contract claims, and only decodes data whose selector its own
// verified ABI has.
//
// It fails if a request isn't answered, or the code that repo verified isn't
// the code at block, and reports why the data isn't decoded otherwise.
func Decode(ctx context.Context, eth *ethrpc.Client, repo sourcify.Repository, address ethrpc.Address, data []byte, block ethrpc.BlockNumber) (*Report, error) {
	lookup, abi, err := fetch(ctx, eth, repo, address, block)
	if err != nil {
		return nil, err
	}
	report := &Report{Contract: lookup, DataSize: len(data)}
	if len(data) >= 4 {
		report.Selector = ethrpc.Bytes(data[:4])
	}
	switch {
	case lookup.Status == sourcify.NoCode:
		report.Reason = "the account has no code at the block, so a call to it runs none"
		return report, nil
	case len(data) < 4:
		report.Reason = "the data is shorter than a selector, so a contract compiled from Solidity runs its receive or fallback function"
		return report, nil
	}
	if report.Function, err = decodeWith(abi, data); err != nil {
		report.Reason = fmt.Sprintf("the data doesn't decode with the contract's verified ABI: %v", err)
		return report, nil
	}
	if report.Function != nil {
		return report, nil
	}

	facet, err := facetOf(ctx, eth, address, [4]byte(data[:4]), block)
	if err != nil {
		return nil, err
	}
	why := "Sourcify hasn't verified the contract"
	if lookup.Status == sourcify.Verified {
		why = "the contract's verified ABI has no function with the selector, so a contract compiled from Solidity runs its fallback function"
	}
	if facet == nil {
		report.Reason = why + ", and it doesn't answer facetAddress(bytes4) as an EIP-2535 diamond does"
		return report, nil
	}
	report.Facet = &Facet{Address: *facet}
	if *facet == (ethrpc.Address{}) {
		report.Reason = why + ", and its facetAddress(bytes4) names no facet for the selector"
		return report, nil
	}
	facetLookup, facetABI, err := fetch(ctx, eth, repo, *facet, block)
	if err != nil {
		return nil, err
	}
	report.Facet.Lookup = facetLookup
	if report.Function, err = decodeWith(facetABI, data); err != nil {
		report.Reason = fmt.Sprintf("the data doesn't decode with the facet's verified ABI: %v", err)
		return report, nil
	}
	if report.Function == nil {
		switch facetLookup.Status {
		case sourcify.NoCode:
			report.Reason = "the facet that the contract names has no code at the block"
		case sourcify.Unverified:
			report.Reason = "Sourcify hasn't verified the facet that the contract names"
		default:
			report.Reason = "the verified ABI of the facet that the contract names has no function with the selector"
		}
	}
	return report, nil
}

// fetch returns the account at address as Sourcify looked it up as of block,
// and its verified ABI, which is nil if it has none.
func fetch(ctx context.Context, eth *ethrpc.Client, repo sourcify.Repository, address ethrpc.Address, block ethrpc.BlockNumber) (*sourcify.Lookup, []solabi.ABIEntry, error) {
	code, err := eth.GetCode(ctx, address, block)
	if err != nil {
		return nil, nil, fmt.Errorf("reading the code of %s at block %d: %w", address, block, err)
	}
	lookup, contract, err := sourcify.Fetch(ctx, repo, eth.ChainID(), address, code, sourcify.ABI)
	if err != nil {
		return nil, nil, err
	}
	if contract == nil {
		return lookup, nil, nil
	}
	return lookup, contract.ABI, nil
}

// decodeWith decodes data as the function of abi whose selector it starts with,
// or returns nil if abi has none. It fails if the data doesn't decode as the
// function's arguments, or if abi has two functions with the selector, or one
// with an invalid signature.
func decodeWith(abi []solabi.ABIEntry, data []byte) (*Function, error) {
	var found *solabi.ABIEntry
	var signature string
	for i, entry := range abi {
		if entry.Type != "function" {
			continue
		}
		s, err := entry.Signature()
		if err != nil {
			return nil, err
		}
		if selector := solabi.Selector(s); !bytes.Equal(selector[:], data[:4]) {
			continue
		}
		if found != nil {
			return nil, fmt.Errorf("functions %s and %s have the same selector", signature, s)
		}
		found, signature = &abi[i], s
	}
	if found == nil {
		return nil, nil
	}
	args, err := DecodeArgs(found.Inputs, data[4:])
	if err != nil {
		return nil, fmt.Errorf("%s: %w", signature, err)
	}
	return &Function{Name: found.Name, Signature: signature, StateMutability: found.Mutability(), Args: args}, nil
}

// facetOf returns the facet that the contract at address names for selector
// with facetAddress(bytes4) as of block, or nil if the call reverts, halts, or
// returns something other than an address.
func facetOf(ctx context.Context, eth *ethrpc.Client, address ethrpc.Address, selector [4]byte, block ethrpc.BlockNumber) (*ethrpc.Address, error) {
	var word solabi.Word
	copy(word[:], selector[:])
	result, err := eth.Call(ctx, ethrpc.CallRequest{To: address, Data: solabi.Call(facetAddress, word)}, block)
	if ethrpc.Reverted(err) || ethrpc.Halted(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("calling facetAddress(bytes4) on %s at block %d: %w", address, block, err)
	}
	if len(result) != 32 || !zero(result[:12]) {
		return nil, nil
	}
	facet := ethrpc.Address(result[12:])
	return &facet, nil
}
