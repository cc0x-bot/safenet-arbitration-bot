package cli

import (
	"cmp"
	"context"
	"fmt"
	"math/big"
	"regexp"
	"strconv"
	"strings"

	"github.com/safe-research/safenet-arbitration-bot/internal/decode"
	"github.com/safe-research/safenet-arbitration-bot/internal/ethrpc"
	"github.com/safe-research/safenet-arbitration-bot/internal/solabi"
	"github.com/safe-research/safenet-arbitration-bot/internal/sourcify"
)

// callReport is the JSON output of `arbot call`.
type callReport struct {
	ChainID   uint64 `json:"chainId"`
	SafeBlock uint64 `json:"safeBlock"`
	// Block is the block that the call runs on the state of.
	Block uint64 `json:"block"`
	// ProposalBlock is the last block before the proposal's time on the chain that
	// -chain names, and is left out without it.
	ProposalBlock *uint64        `json:"proposalBlock,omitempty"`
	Address       ethrpc.Address `json:"address"`
	// ABI is the contract whose verified ABI has the function, which is the
	// contract at Address unless -abi is set.
	ABI      *sourcify.Lookup `json:"abi"`
	Function decode.Function  `json:"function"`
	// Status is "success" for a call that returned, and "reverted" for one that
	// reverted or halted.
	Status     string       `json:"status"`
	ReturnData ethrpc.Bytes `json:"returnData"`
	// Returns are the values that the call returned, decoded with the function's
	// outputs, or nil if it reverted.
	Returns []decode.Arg `json:"returns"`
}

// callCommand calls a view function of a contract on the Safe's chain of a
// request, or on another chain, as of the proposal.
func callCommand(ctx context.Context, e *env, args []string) error {
	flags := e.flagSet("call")
	asJSON := flags.Bool("json", false, "write the call and its result as JSON")
	requestFile := flags.String("request-file", "", "read the Safe's chain and block from the request in the JSON file at `path`, as written by arbot info -json")
	blockFlag := flags.Uint64("block", 0, "call as of block `N`, which can't be after the request's Safe block, or with -chain, the last block before the proposal on that chain (default: that block)")
	chainFlag := flags.Uint64("chain", 0, "call the contract on the chain with this `ID` instead of the Safe's chain, as of the last block before the proposal's time on it")
	abiValue := flags.String("abi", "", "take the function from the verified ABI of the contract at `address` on the same chain instead, such as the implementation of a proxy, which arbot account shows for an EIP-1167 minimal proxy")
	flags.Usage = func() {
		out := flags.Output()
		fmt.Fprintf(out, "Usage: %s call [flags] -request-file <path> <address> <function> [argument ...]\n\n", e.progname)
		fmt.Fprintf(out, "Calls a view or pure function of the contract at address with eth_call, as of the request's Safe\n")
		fmt.Fprintf(out, "block, or the earlier -block, and prints what it returns, decoded with the function's outputs. The\n")
		fmt.Fprintf(out, "function is a name, or a signature such as getModulesPaginated(address,uint256), of a function of\n")
		fmt.Fprintf(out, "the contract's ABI that Sourcify verified, an offchain source (Charter § 3.4), as arbot signatures\n")
		fmt.Fprintf(out, "reports it, or with -abi, of the verified ABI of another contract, such as a proxy's implementation.\n")
		fmt.Fprintf(out, "The call runs the code at address either way, with the state as of the block, and changes nothing.\n\n")
		fmt.Fprintf(out, "The arguments are the function's, in order: an address, a bool (true or false), an integer in\n")
		fmt.Fprintf(out, "decimal or 0x hex, bytes or a fixed-size bytes value in 0x hex, or a string. Functions with arrays\n")
		fmt.Fprintf(out, "or tuples as arguments aren't supported. The values are what the contract's code returns, which say\n")
		fmt.Fprintf(out, "what its state is as the code reads it.\n\n")
		fmt.Fprintf(out, "With -chain, it calls the contract at the address on another chain, as of the last block on that\n")
		fmt.Fprintf(out, "chain before the proposal's time, or the earlier -block on it, such as a module of the Safe's address\n")
		fmt.Fprintf(out, "on a chain that the transaction bridges to.\n\n")
		fmt.Fprintf(out, "Flags must come before the address.\n\n")
		flags.PrintDefaults()
	}
	if err := parse(flags, args, -1); err != nil {
		return err
	}
	if flags.NArg() < 2 {
		return usageError("an address and a function are required")
	}
	address, err := ethrpc.ParseAddress(flags.Arg(0))
	if err != nil {
		return usageError(fmt.Sprintf("address %q: %v", flags.Arg(0), err))
	}
	abiAddress, err := addressFlag("abi", *abiValue)
	if err != nil {
		return err
	}
	safe, err := openSafe(ctx, e, *requestFile)
	if err != nil {
		return err
	}
	eth, last, other, err := safe.onChain(ctx, e, *chainFlag)
	if err != nil {
		return err
	}
	report := callReport{ChainID: eth.ChainID(), SafeBlock: safe.SafeBlock, Block: last, Address: address}
	if other {
		report.ProposalBlock = &last
	}
	if *blockFlag > last {
		if other {
			return usageError(fmt.Sprintf("-block %d is after block %d, the last before the proposal on chain %d", *blockFlag, last, report.ChainID))
		}
		return usageError(fmt.Sprintf("-block %d is after the request's Safe block %d", *blockFlag, safe.SafeBlock))
	}
	if isSet(flags, "block") {
		report.Block = *blockFlag
	}
	block := ethrpc.BlockNumber(report.Block)

	source := cmp.Or(abiAddress, &address)
	code, err := eth.GetCode(ctx, *source, block)
	if err != nil {
		return fmt.Errorf("reading the code of %s at block %d: %w", *source, block, err)
	}
	repo := sourcify.NewClient(cmp.Or(e.cfg.Sourcify, sourcify.DefaultURL))
	lookup, contract, err := sourcify.Fetch(ctx, repo, eth.ChainID(), *source, code, sourcify.ABI)
	if err != nil {
		return err
	}
	report.ABI = lookup
	if contract == nil {
		return fmt.Errorf("the contract at %s has no verified ABI (%s)", *source, lookup.Status)
	}
	entry, signature, err := findFunction(contract.ABI, flags.Arg(1))
	if err != nil {
		return err
	}
	if m := entry.Mutability(); m != "view" && m != "pure" {
		return fmt.Errorf("%s is %s, not a view or pure function", signature, m)
	}
	report.Function = decode.Function{Name: entry.Name, Signature: signature, StateMutability: entry.Mutability(), Args: []decode.Arg{}}
	values := flags.Args()[2:]
	if len(values) != len(entry.Inputs) {
		return usageError(fmt.Sprintf("%s takes %d arguments, not %d", signature, len(entry.Inputs), len(values)))
	}
	encoded := make([]any, len(values))
	for i, p := range entry.Inputs {
		typ, err := p.CanonicalType()
		if err != nil {
			return err
		}
		if encoded[i], err = parseArg(typ, values[i]); err != nil {
			return usageError(fmt.Sprintf("argument %d (%s): %v", i+1, typ, err))
		}
	}
	data := solabi.Call(solabi.Selector(signature), encoded...)
	if report.Function.Args, err = decode.DecodeArgs(entry.Inputs, data[4:]); err != nil {
		return err
	}

	result, err := eth.Call(ctx, ethrpc.CallRequest{To: address, Data: data}, block)
	switch {
	case ethrpc.Reverted(err) || ethrpc.Halted(err):
		report.Status, report.ReturnData = "reverted", ethrpc.Bytes{}
	case err != nil:
		return fmt.Errorf("calling %s on %s at block %d: %w", signature, address, block, err)
	default:
		report.Status, report.ReturnData = "success", result
		if report.Returns, err = decode.DecodeArgs(entry.Outputs, result); err != nil {
			return fmt.Errorf("decoding what %s returned: %w", signature, err)
		}
	}

	if *asJSON {
		return writeJSON(e.stdout, report)
	}
	fmt.Fprintf(e.stdout, "Call to %s on chain %d, as of block %d\n", report.Address, report.ChainID, report.Block)
	fmt.Fprintf(e.stdout, "  ABI       %s %s\n", lookup.Address, lookupText(lookup))
	fmt.Fprintf(e.stdout, "  Function  %s, %s\n", signature, report.Function.StateMutability)
	writeArgs(e, report.Function.Args, "    ")
	if report.Status != "success" {
		fmt.Fprintf(e.stdout, "  Reverted\n")
		return nil
	}
	fmt.Fprintf(e.stdout, "  Returned\n")
	writeArgs(e, report.Returns, "    ")
	return nil
}

// findFunction returns the function of abi with the name or signature fn, and
// its signature. A name must name one function only.
func findFunction(abi []solabi.ABIEntry, fn string) (*solabi.ABIEntry, string, error) {
	var found *solabi.ABIEntry
	var signature string
	for i, entry := range abi {
		if entry.Type != "function" {
			continue
		}
		s, err := entry.Signature()
		if err != nil {
			return nil, "", err
		}
		if s != fn && entry.Name != fn {
			continue
		}
		if found != nil {
			return nil, "", usageError(fmt.Sprintf("%q names both %s and %s; give the signature", fn, signature, s))
		}
		found, signature = &abi[i], s
	}
	if found == nil {
		return nil, "", usageError(fmt.Sprintf("the verified ABI has no function %q", fn))
	}
	return found, signature, nil
}

// elementaryType matches the elementary types that parseArg encodes.
var elementaryType = regexp.MustCompile(`^(address|bool|string|bytes|u?int[0-9]*|bytes[0-9]+)$`)

// parseArg parses an argument of the elementary type typ into a value that
// solabi.Encode encodes as it.
func parseArg(typ, value string) (any, error) {
	if !elementaryType.MatchString(typ) {
		return nil, fmt.Errorf("arguments of type %s aren't supported", typ)
	}
	switch {
	case typ == "address":
		return ethrpc.ParseAddress(value)
	case typ == "bool":
		return strconv.ParseBool(value)
	case typ == "string":
		return value, nil
	case strings.HasPrefix(typ, "bytes"):
		var b ethrpc.Bytes
		if err := b.UnmarshalText([]byte(value)); err != nil {
			return nil, err
		}
		if typ == "bytes" {
			return b, nil
		}
		n, _ := strconv.Atoi(typ[len("bytes"):])
		if len(b) != n {
			return nil, fmt.Errorf("%s is %d bytes long, not %d", value, len(b), n)
		}
		var w solabi.Word
		copy(w[:], b)
		return w, nil
	}
	x, ok := new(big.Int).SetString(value, 0)
	if !ok {
		return nil, fmt.Errorf("%q isn't an integer", value)
	}
	signed := strings.HasPrefix(typ, "int")
	bits, _ := strconv.Atoi(strings.TrimLeft(typ, "uint"))
	if bits == 0 {
		bits = 256
	}
	if signed {
		limit := new(big.Int).Lsh(big.NewInt(1), uint(bits-1))
		if x.Cmp(limit) >= 0 || x.Cmp(new(big.Int).Neg(limit)) < 0 {
			return nil, fmt.Errorf("%s is out of the range of %s", value, typ)
		}
		if x.Sign() < 0 {
			x.Add(x, new(big.Int).Lsh(big.NewInt(1), 256))
		}
	} else if x.Sign() < 0 || x.BitLen() > bits {
		return nil, fmt.Errorf("%s is out of the range of %s", value, typ)
	}
	var w solabi.Word
	x.FillBytes(w[:])
	return w, nil
}
