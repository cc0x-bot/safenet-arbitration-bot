package cli

import (
	"bytes"
	"context"
	"fmt"
	"math/big"

	"github.com/safe-research/safenet-arbitration-bot/internal/checks"
	"github.com/safe-research/safenet-arbitration-bot/internal/erc20"
	"github.com/safe-research/safenet-arbitration-bot/internal/ethrpc"
)

// accountReport is the JSON output of `arbot account`.
type accountReport struct {
	ChainID   uint64 `json:"chainId"`
	SafeBlock uint64 `json:"safeBlock"`
	// Block is the block that the account is read as of, the Safe block unless
	// -block or -chain is set.
	Block uint64 `json:"block"`
	// ProposalBlock is the last block before the proposal's time on the chain that
	// -chain names, and is left out without it. ChainID is then that chain's ID,
	// and SafeBlock is still the request's Safe block, on the Safe's chain.
	ProposalBlock *uint64        `json:"proposalBlock,omitempty"`
	Safe          ethrpc.Address `json:"safe"`
	checks.Account
	// Implementation is the contract that the account delegates every call to if
	// its code is an EIP-1167 minimal proxy, and is left out otherwise.
	Implementation *ethrpc.Address `json:"implementation,omitempty"`
	// Balance is the account's balance of the native currency, in wei.
	Balance *big.Int `json:"balance"`
	// Nonce is the account's nonce: the number of transactions that it sent, or of
	// contracts that it created if it is a contract.
	Nonce uint64 `json:"nonce"`
	// ERC20 is what the account returns as an ERC-20 token, with the Safe's balance
	// of it, or nil if it doesn't answer as one.
	ERC20 *tokenReport `json:"erc20"`
}

// tokenReport is an ERC-20 token in the output of `arbot account`.
type tokenReport struct {
	Name   string `json:"name"`
	Symbol string `json:"symbol"`
	// Decimals is nil if the token doesn't return its decimals.
	Decimals *uint8 `json:"decimals"`
	// TotalSupply is the total supply that the token returns, in its smallest unit,
	// or nil if it doesn't return one.
	TotalSupply *big.Int `json:"totalSupply"`
	// SafeBalance is the Safe's balance of the token, in its smallest unit.
	SafeBalance *big.Int `json:"safeBalance"`
	// Spender and SafeAllowance are the -spender address and the Safe's allowance
	// of the token to it, in its smallest unit, which are left out without
	// -spender, or if the token doesn't return an allowance.
	Spender       *ethrpc.Address `json:"spender,omitempty"`
	SafeAllowance *big.Int        `json:"safeAllowance,omitempty"`
}

// accountCommand shows an account on the Safe's chain of a request, as of its
// proposal.
func accountCommand(ctx context.Context, e *env, args []string) error {
	flags := e.flagSet("account")
	asJSON := flags.Bool("json", false, "write the account as JSON")
	requestFile := flags.String("request-file", "", "read the Safe, its chain, and the block from the request in the JSON file at `path`, as written by arbot info -json")
	blockFlag := flags.Uint64("block", 0, "read the account as of block `N`, which can't be after the request's Safe block (default: the Safe block)")
	chainFlag := flags.Uint64("chain", 0, "read the account on the chain with this `ID` instead of the Safe's chain, as of the last block before the proposal's time on it")
	spenderFlag := flags.String("spender", "", "for an ERC-20 token, also show the Safe's allowance of it to this `address`")
	flags.Usage = func() {
		out := flags.Output()
		fmt.Fprintf(out, "Usage: %s account [flags] -request-file <path> <address>\n\n", e.progname)
		fmt.Fprintf(out, "Shows the account at address on the Safe's chain of a request, as of the request's Safe block, or\n")
		fmt.Fprintf(out, "the earlier block -block, without the transaction's own effects or anything later: its code hash and\n")
		fmt.Fprintf(out, "size, as arbot calls shows the accounts that a Safe calls, with whether it is the Safe itself and the\n")
		fmt.Fprintf(out, "contract of a § 2.1 Safe version that it is, if any, its balance of the native currency in wei, and\n")
		fmt.Fprintf(out, "its nonce.\n\n")
		fmt.Fprintf(out, "If the account answers balanceOf(address), and decimals() or else allowance(address,address), which\n")
		fmt.Fprintf(out, "an ERC-721 token doesn't have, as an ERC-20 token does, it also shows the name, symbol, decimals, and\n")
		fmt.Fprintf(out, "total supply that it returns, and the Safe's balance of it in its smallest unit, and with -spender,\n")
		fmt.Fprintf(out, "the Safe's allowance of it to the spender. Any contract can return any name and symbol, so they say\n")
		fmt.Fprintf(out, "what the contract claims to be, not what it is. The name and symbol are empty if it doesn't return\n")
		fmt.Fprintf(out, "strings for them, the decimals are \"-\" if its decimals() reverts, halts, or returns no data, and the\n")
		fmt.Fprintf(out, "total supply if it doesn't return one. A contract whose calls revert or halt, such as on an invalid\n")
		fmt.Fprintf(out, "opcode, or that answers decimals() with a number above 255 or data that isn't a number, isn't a token.\n\n")
		fmt.Fprintf(out, "If the account's code is an EIP-1167 minimal proxy, it shows the implementation that the proxy\n")
		fmt.Fprintf(out, "delegates every call to, which arbot signatures can look up, since a minimal proxy's own code is\n")
		fmt.Fprintf(out, "rarely verified.\n\n")
		fmt.Fprintf(out, "With -chain, it reads the account at the address on another chain, such as a module of the Safe's\n")
		fmt.Fprintf(out, "address on a chain that the transaction bridges to, as of the last block on that chain before the\n")
		fmt.Fprintf(out, "proposal's time, or the earlier -block on it. The Safe whose token balance it shows is then the\n")
		fmt.Fprintf(out, "Safe's address on that chain, which can be a different account, or none.\n\n")
		flags.PrintDefaults()
	}
	if err := parse(flags, args, 1); err != nil {
		return err
	}
	address, err := ethrpc.ParseAddress(flags.Arg(0))
	if err != nil {
		return usageError(fmt.Sprintf("address %q: %v", flags.Arg(0), err))
	}
	spender, err := addressFlag("spender", *spenderFlag)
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
	report := accountReport{ChainID: safe.ChainID, SafeBlock: safe.SafeBlock, Block: last, Safe: safe.Safe}
	if other {
		report.ChainID, report.ProposalBlock = *chainFlag, &last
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

	if report.Account, err = checks.NewCallReader(eth, safe.Safe, block).Account(ctx, address); err != nil {
		return fmt.Errorf("reading the code of %s at block %d: %w", address, block, err)
	}
	if report.Balance, err = eth.GetBalance(ctx, address, block); err != nil {
		return fmt.Errorf("reading the balance of %s at block %d: %w", address, block, err)
	}
	if report.Nonce, err = eth.GetTransactionCount(ctx, address, block); err != nil {
		return fmt.Errorf("reading the nonce of %s at block %d: %w", address, block, err)
	}
	if report.CodeSize == len(minimalProxyPrefix)+20+len(minimalProxySuffix) {
		code, err := eth.GetCode(ctx, address, block)
		if err != nil {
			return fmt.Errorf("reading the code of %s at block %d: %w", address, block, err)
		}
		report.Implementation = minimalProxy(code)
	}
	if report.CodeSize > 0 {
		token, err := erc20.Read(ctx, eth, address, safe.Safe, block)
		if err != nil {
			return err
		}
		if token != nil {
			report.ERC20 = &tokenReport{
				Name: token.Name, Symbol: token.Symbol, Decimals: token.Decimals, TotalSupply: token.TotalSupply, SafeBalance: token.Balance,
			}
			if spender != nil {
				allowance, err := erc20.Allowance(ctx, eth, address, safe.Safe, *spender, block)
				if err != nil {
					return err
				}
				if allowance != nil {
					report.ERC20.Spender, report.ERC20.SafeAllowance = spender, allowance
				}
			}
		}
	}

	if *asJSON {
		return writeJSON(e.stdout, report)
	}
	fmt.Fprintf(e.stdout, "Account %s on chain %d, as of block %d\n", report.Address, report.ChainID, report.Block)
	if report.CodeSize == 0 {
		fmt.Fprintf(e.stdout, "  Code      none\n")
	} else {
		fmt.Fprintf(e.stdout, "  Code      %d bytes, hash %s\n", report.CodeSize, report.CodeHash)
	}
	if report.Self {
		fmt.Fprintf(e.stdout, "  Safe      the Safe itself\n")
	}
	if report.Contract != nil {
		fmt.Fprintf(e.stdout, "  Contract  %s\n", report.Contract)
	}
	if report.Implementation != nil {
		fmt.Fprintf(e.stdout, "  Proxy     EIP-1167 minimal proxy of %s\n", report.Implementation)
	}
	fmt.Fprintf(e.stdout, "  Balance   %s wei\n", report.Balance)
	fmt.Fprintf(e.stdout, "  Nonce     %d\n", report.Nonce)
	if t := report.ERC20; t != nil {
		fmt.Fprintf(e.stdout, "\nERC-20 token\n")
		fmt.Fprintf(e.stdout, "  Name          %q\n", t.Name)
		fmt.Fprintf(e.stdout, "  Symbol        %q\n", t.Symbol)
		if t.Decimals != nil {
			fmt.Fprintf(e.stdout, "  Decimals      %d\n", *t.Decimals)
		} else {
			fmt.Fprintf(e.stdout, "  Decimals      -\n")
		}
		if t.TotalSupply != nil {
			fmt.Fprintf(e.stdout, "  Total supply  %s\n", t.TotalSupply)
		} else {
			fmt.Fprintf(e.stdout, "  Total supply  -\n")
		}
		fmt.Fprintf(e.stdout, "  Safe balance  %s\n", t.SafeBalance)
		if t.Spender != nil {
			fmt.Fprintf(e.stdout, "  Safe allowance to %s  %s\n", t.Spender, t.SafeAllowance)
		}
	}
	return nil
}

// minimalProxyPrefix and minimalProxySuffix are the code of an EIP-1167 minimal
// proxy before and after the address of its implementation.
var (
	minimalProxyPrefix = []byte{0x36, 0x3d, 0x3d, 0x37, 0x3d, 0x3d, 0x3d, 0x36, 0x3d, 0x73}
	minimalProxySuffix = []byte{0x5a, 0xf4, 0x3d, 0x82, 0x80, 0x3e, 0x90, 0x3d, 0x91, 0x60, 0x2b, 0x57, 0xfd, 0x5b, 0xf3}
)

// minimalProxy returns the implementation of an EIP-1167 minimal proxy whose
// code is code, or nil if code isn't one.
func minimalProxy(code []byte) *ethrpc.Address {
	n := len(minimalProxyPrefix)
	if len(code) != n+20+len(minimalProxySuffix) || !bytes.Equal(code[:n], minimalProxyPrefix) || !bytes.Equal(code[n+20:], minimalProxySuffix) {
		return nil
	}
	implementation := ethrpc.Address(code[n : n+20])
	return &implementation
}
