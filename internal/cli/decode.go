package cli

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/safe-research/safenet-arbitration-bot/internal/checks"
	"github.com/safe-research/safenet-arbitration-bot/internal/decode"
	"github.com/safe-research/safenet-arbitration-bot/internal/ethrpc"
	"github.com/safe-research/safenet-arbitration-bot/internal/sourcify"
)

// decodeReport is the JSON output of `arbot decode`.
type decodeReport struct {
	ChainID   uint64        `json:"chainId"`
	SafeBlock uint64        `json:"safeBlock"`
	Calls     []decodedCall `json:"calls"`
}

// decodedCall is the data of a call decoded with the ABI of the contract that
// it is to.
type decodedCall struct {
	// Call is the number of the call in the list of arbot calls, from 1, and Kind
	// and Operation are its kind and operation. They are left out for the data of
	// -data.
	Call      int    `json:"call,omitempty"`
	Kind      string `json:"kind,omitempty"`
	Operation string `json:"operation,omitempty"`
	*decode.Report
}

// decodeCommand decodes the data of the calls that the Safe of a request makes,
// or other data, with the verified ABI of the contract that it is to.
func decodeCommand(ctx context.Context, e *env, args []string) error {
	flags := e.flagSet("decode")
	asJSON := flags.Bool("json", false, "write the decoded calls as JSON")
	requestFile := flags.String("request-file", "", "read the Safe, its chain, and the block from the request in the JSON file at `path`, as written by arbot info -json")
	callFlag := flags.Int("call", 0, "only decode the call with this `number` in the list of arbot calls, from 1")
	addressValue := flags.String("address", "", "with -data, decode the data of a call to the contract at `address` on the Safe's chain instead of the request's calls")
	dataValue := flags.String("data", "", "with -address, the call `data` to decode, as hex, such as call data that an argument of a decoded call holds")
	flags.Usage = func() {
		out := flags.Output()
		fmt.Fprintf(out, "Usage: %s decode [flags] -request-file <path>\n\n", e.progname)
		fmt.Fprintf(out, "Decodes the data of each call that the Safe of a request makes, as arbot calls lists them, with the\n")
		fmt.Fprintf(out, "ABI of the contract that the call is to, as of the request's Safe block, which Sourcify verified, an\n")
		fmt.Fprintf(out, "offchain source (Charter § 3.4), as arbot signatures reports it. If that ABI has no function with the\n")
		fmt.Fprintf(out, "data's selector, such as for an EIP-2535 diamond, whose own ABI has only the functions of its own\n")
		fmt.Fprintf(out, "code, it asks the contract's facetAddress(bytes4) for the facet that the diamond delegates the\n")
		fmt.Fprintf(out, "selector to, and decodes the data with the facet's verified ABI. A contract that isn't a diamond can\n")
		fmt.Fprintf(out, "answer facetAddress(bytes4) with any address, so the facet is what the contract claims.\n\n")
		fmt.Fprintf(out, "The ABI says which function of the contract's code the data calls and what its arguments are, not\n")
		fmt.Fprintf(out, "what the function does with them, which its code decides, nor whether the call succeeds. A delegate\n")
		fmt.Fprintf(out, "call runs the contract's code on the Safe's own storage. The data is decoded strictly, as Solidity's\n")
		fmt.Fprintf(out, "ABI decoder does, so data that the decoder of an older contract accepts may not decode. When data\n")
		fmt.Fprintf(out, "isn't decoded, the reason says why. Arguments that are themselves the data of calls, such as those\n")
		fmt.Fprintf(out, "that a router makes, are bytes; decode them with -address and -data.\n\n")
		fmt.Fprintf(out, "With -call, it only decodes that call. With -address and -data, it decodes the data as that of a call\n")
		fmt.Fprintf(out, "to the contract at the address instead, as of the same block.\n\n")
		flags.PrintDefaults()
	}
	if err := parse(flags, args, 0); err != nil {
		return err
	}
	address, err := addressFlag("address", *addressValue)
	if err != nil {
		return err
	}
	if (address == nil) != (*dataValue == "") {
		return usageError("-address and -data go together")
	}
	if address != nil && isSet(flags, "call") {
		return usageError("-call doesn't apply with -address and -data")
	}
	var data ethrpc.Bytes
	if *dataValue != "" {
		if err := data.UnmarshalText([]byte(*dataValue)); err != nil {
			return usageError(fmt.Sprintf("-data: %v", err))
		}
	}
	if isSet(flags, "call") && *callFlag < 1 {
		return usageError("-call must be at least 1")
	}
	safe, err := openSafe(ctx, e, *requestFile)
	if err != nil {
		return err
	}
	block := ethrpc.BlockNumber(safe.SafeBlock)
	repo := sourcify.NewClient(cmp.Or(e.cfg.Sourcify, sourcify.DefaultURL))

	report := decodeReport{ChainID: safe.ChainID, SafeBlock: safe.SafeBlock, Calls: []decodedCall{}}
	if address != nil {
		decoded, err := decode.Decode(ctx, safe.eth, repo, *address, data, block)
		if err != nil {
			return err
		}
		report.Calls = append(report.Calls, decodedCall{Report: decoded})
	} else {
		request, err := readRequest(*requestFile)
		if err != nil {
			return err
		}
		calls, err := checks.Calls(ctx, ethrpc.NewDialer(e.cfg.RPCs), request)
		if err != nil {
			return err
		}
		if *callFlag > len(calls.Calls) {
			return usageError(fmt.Sprintf("-call %d: the transaction makes %d calls", *callFlag, len(calls.Calls)))
		}
		for i, c := range calls.Calls {
			if *callFlag != 0 && i+1 != *callFlag {
				continue
			}
			decoded, err := decode.Decode(ctx, safe.eth, repo, c.To.Address, c.Data, block)
			if err != nil {
				return err
			}
			report.Calls = append(report.Calls, decodedCall{Call: i + 1, Kind: c.Kind, Operation: c.Operation.String(), Report: decoded})
		}
	}

	if *asJSON {
		return writeJSON(e.stdout, report)
	}
	fmt.Fprintf(e.stdout, "Calls on chain %d, as of block %d\n", report.ChainID, report.SafeBlock)
	for _, c := range report.Calls {
		fmt.Fprintln(e.stdout)
		if c.Call != 0 {
			fmt.Fprintf(e.stdout, "Call %d (%s, %s) to %s\n", c.Call, c.Kind, c.Operation, c.Contract.Address)
		} else {
			fmt.Fprintf(e.stdout, "Data to %s\n", c.Contract.Address)
		}
		selector := "-"
		if len(c.Selector) > 0 {
			selector = c.Selector.String()
		}
		fmt.Fprintf(e.stdout, "  Data      %d bytes, selector %s\n", c.DataSize, selector)
		fmt.Fprintf(e.stdout, "  Contract  %s\n", lookupText(c.Contract))
		if f := c.Facet; f != nil {
			if f.Lookup != nil {
				fmt.Fprintf(e.stdout, "  Facet     %s, %s\n", f.Address, lookupText(f.Lookup))
			} else {
				fmt.Fprintf(e.stdout, "  Facet     none\n")
			}
		}
		if c.Function == nil {
			fmt.Fprintf(e.stdout, "  Not decoded: %s\n", c.Reason)
			continue
		}
		fmt.Fprintf(e.stdout, "  Function  %s, %s\n", c.Function.Signature, c.Function.StateMutability)
		writeArgs(e, c.Function.Args, "    ")
	}
	return nil
}

// lookupText describes a contract as Sourcify looked it up.
func lookupText(l *sourcify.Lookup) string {
	switch l.Status {
	case sourcify.NoCode:
		return "no code"
	case sourcify.Unverified:
		return fmt.Sprintf("not verified by %s, observed %s", l.Source.URL, l.Source.ObservedAt.Format(time.RFC3339))
	}
	s := l.Source
	return fmt.Sprintf("%q, %s, verified %s, from %s, observed %s",
		s.Contract, s.RuntimeMatch, s.VerifiedAt.Format(time.RFC3339), s.URL, s.ObservedAt.Format(time.RFC3339))
}

// writeArgs writes decoded arguments, one a line, with the fields of tuples and
// the elements of arrays indented below them.
func writeArgs(e *env, args []decode.Arg, indent string) {
	for _, a := range args {
		writeValue(e, cmp.Or(a.Name, "-")+" ("+a.Type+")", a.Value, indent)
	}
}

// writeValue writes a labeled value.
func writeValue(e *env, label string, value any, indent string) {
	switch v := value.(type) {
	case []decode.Arg:
		fmt.Fprintf(e.stdout, "%s%s\n", indent, label)
		writeArgs(e, v, indent+"  ")
	case []any:
		fmt.Fprintf(e.stdout, "%s%s, %d elements\n", indent, label, len(v))
		for i, x := range v {
			writeValue(e, fmt.Sprintf("[%d]", i), x, indent+"  ")
		}
	default:
		fmt.Fprintf(e.stdout, "%s%s  %s\n", indent, label, strings.TrimSpace(formatValue(value)))
	}
}
