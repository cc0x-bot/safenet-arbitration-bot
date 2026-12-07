package cli

import (
	"cmp"
	"context"
	"fmt"
	"text/tabwriter"

	"github.com/safe-research/safenet-arbitration-bot/internal/ethrpc"
	"github.com/safe-research/safenet-arbitration-bot/internal/signatures"
	"github.com/safe-research/safenet-arbitration-bot/internal/sourcify"
)

// signaturesReport is the JSON output of `arbot signatures`.
type signaturesReport struct {
	ChainID   uint64 `json:"chainId"`
	SafeBlock uint64 `json:"safeBlock"`
	// Block and ProposalBlock are the last block before the proposal's time on the
	// chain that -chain names, which the contract is read as of, and are left out
	// without it. ChainID is then that chain's ID.
	Block         *uint64 `json:"block,omitempty"`
	ProposalBlock *uint64 `json:"proposalBlock,omitempty"`
	*signatures.Report
}

// signaturesCommand lists the functions of a contract on the Safe's chain of a
// request.
func signaturesCommand(ctx context.Context, e *env, args []string) error {
	flags := e.flagSet("signatures")
	asJSON := flags.Bool("json", false, "write the functions as JSON")
	requestFile := flags.String("request-file", "", "read the Safe's chain and block from the request in the JSON file at `path`, as written by arbot info -json")
	chainFlag := flags.Uint64("chain", 0, "look up the contract on the chain with this `ID` instead of the Safe's chain, as of the last block before the proposal's time on it")
	flags.Usage = func() {
		out := flags.Output()
		fmt.Fprintf(out, "Usage: %s signatures [flags] -request-file <path> <address>\n\n", e.progname)
		fmt.Fprintf(out, "Lists the functions of the contract at an address on the Safe's chain of a request, with their\n")
		fmt.Fprintf(out, "signatures, selectors, and state mutability, and whether it has a fallback or receive function, from\n")
		fmt.Fprintf(out, "the contract's ABI that Sourcify verified, an offchain source (Charter § 3.4). It reports the URL that\n")
		fmt.Fprintf(out, "it fetched the ABI from and when, how well Sourcify's compilation matched the code, and the contract\n")
		fmt.Fprintf(out, "and compiler. It fails unless the code that Sourcify verified is the account's code as of the\n")
		fmt.Fprintf(out, "request's Safe block. The status is \"verified\", \"unverified\" for a contract that Sourcify hasn't\n")
		fmt.Fprintf(out, "verified, whose functions are unknown, or \"no-code\" for an account without code at the block, which\n")
		fmt.Fprintf(out, "has no functions.\n\n")
		fmt.Fprintf(out, "In a contract compiled from Solidity, a call whose data starts with no function's selector runs the\n")
		fmt.Fprintf(out, "fallback function, and a call with no data runs the receive function, or else the fallback function.\n")
		fmt.Fprintf(out, "Without the function that it runs, the call reverts. A proxy's ABI has only the proxy's own\n")
		fmt.Fprintf(out, "functions, and its fallback function delegates the other calls to its implementation, such as a\n")
		fmt.Fprintf(out, "Safe's singleton, which arbot safe shows, or the implementation of an EIP-1167 minimal proxy, which\n")
		fmt.Fprintf(out, "arbot account shows.\n\n")
		fmt.Fprintf(out, "With -chain, it looks up the contract at the address on another chain instead, as of the last block\n")
		fmt.Fprintf(out, "on that chain before the proposal's time.\n\n")
		fmt.Fprintf(out, "Flags must come before the address.\n\n")
		flags.PrintDefaults()
	}
	if err := parse(flags, args, 1); err != nil {
		return err
	}
	address, err := ethrpc.ParseAddress(flags.Arg(0))
	if err != nil {
		return usageError(fmt.Sprintf("address %q: %v", flags.Arg(0), err))
	}
	safe, err := openSafe(ctx, e, *requestFile)
	if err != nil {
		return err
	}

	eth, last, other, err := safe.onChain(ctx, e, *chainFlag)
	if err != nil {
		return err
	}
	code, err := eth.GetCode(ctx, address, ethrpc.BlockNumber(last))
	if err != nil {
		return err
	}
	repo := sourcify.NewClient(cmp.Or(e.cfg.Sourcify, sourcify.DefaultURL))
	report, err := signatures.Lookup(ctx, repo, eth.ChainID(), address, code)
	if err != nil {
		return err
	}

	if *asJSON {
		out := signaturesReport{ChainID: eth.ChainID(), SafeBlock: safe.SafeBlock, Report: report}
		if other {
			out.Block, out.ProposalBlock = &last, &last
		}
		return writeJSON(e.stdout, out)
	}
	writeLookup(e, eth.ChainID(), last, report.Lookup)
	if report.Status != sourcify.Verified {
		return nil
	}
	fmt.Fprintf(e.stdout, "  Fallback  %s\n", specialText(report.Fallback))
	fmt.Fprintf(e.stdout, "  Receive   %s\n\n", specialText(report.Receive))

	if len(report.Functions) == 0 {
		fmt.Fprintf(e.stdout, "No functions\n")
		return nil
	}
	w := tabwriter.NewWriter(e.stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "SELECTOR\tSIGNATURE\tSTATE MUTABILITY")
	for _, f := range report.Functions {
		fmt.Fprintf(w, "%s\t%s\t%s\n", f.Selector, f.Signature, f.StateMutability)
	}
	return w.Flush()
}

// specialText describes a fallback or receive function, or its absence.
func specialText(s *signatures.Special) string {
	if s == nil {
		return "none"
	}
	return s.StateMutability
}
