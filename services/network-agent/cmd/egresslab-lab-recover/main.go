// Command egresslab-lab-recover reports lab namespaces, ownership markers and host-side underlay
// tables left behind by a crashed or killed lab session. It only reports by default; -json prints
// the same inventory as JSON. -delete removes orphan namespaces whose owner is provably gone and
// whose links are safe (only lo and the lab veth ends), plus stale markers, and fails while any
// resource remains. Underlay tables are never removed automatically.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/agent"
)

func main() {
	remove := flag.Bool("delete", false,
		"remove verified orphan namespaces and stale markers; preserve underlay tables")
	requireEmpty := flag.Bool("require-empty", false, "refuse if managed lab resources remain")
	jsonOutput := flag.Bool("json", false, "print the inventory as JSON; read-only")
	flag.Parse()

	if flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "usage: sudo egresslab-lab-recover [-delete | [-require-empty] [-json]]")
		os.Exit(2)
	}
	if err := checkModes(*remove, *requireEmpty, *jsonOutput); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}

	if err := runWithOutput(*remove, *requireEmpty, *jsonOutput); err != nil {
		log.Fatal(err)
	}
}

func checkModes(remove, requireEmpty, jsonOutput bool) error {
	switch {
	case remove && requireEmpty:
		return errors.New("-delete and -require-empty are mutually exclusive")
	case remove && jsonOutput:
		return errors.New("-json is read-only and cannot be combined with -delete")
	}

	return nil
}

func runWithOutput(remove, requireEmpty, jsonOutput bool) error {
	if err := checkModes(remove, requireEmpty, jsonOutput); err != nil {
		return err
	}

	manager, err := agent.NewNetNSLabManager()
	if err != nil {
		return err
	}

	recovery, err := agent.NewLabRecovery(manager)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	if jsonOutput {
		return scanJSON(ctx, recovery, requireEmpty, os.Stdout)
	}

	return scanWithPolicy(ctx, recovery, remove, requireEmpty)
}

type labRecovery interface {
	Scan(context.Context) ([]agent.LabRecoveryItem, error)
	Clean(context.Context) ([]agent.LabRecoveryItem, error)
}

func scanWithPolicy(ctx context.Context, recovery labRecovery, remove, requireEmpty bool) error {
	items, err := recovery.Scan(ctx)
	if err != nil {
		return err
	}

	if requireEmpty && len(items) != 0 {
		return fmt.Errorf("runtime maintenance refused: %d managed resources remain", len(items))
	}

	if len(items) == 0 {
		fmt.Println("No EgressLab lab resources found.")
		return nil
	}

	printItems(items)

	if !remove {
		fmt.Println("\nNothing was changed.")
		fmt.Println("Re-run with -delete to remove proven orphan namespaces and stale markers.")
		fmt.Println("WireGuard interfaces, unknown links, unreadable resources and root underlay tables are preserved.")
		printUnderlayHint(items)

		return nil
	}

	removed, cleanErr := recovery.Clean(ctx)

	fmt.Println("\nRemoved:")
	if len(removed) == 0 {
		fmt.Println("  nothing")
	} else {
		printItems(removed)
	}

	if cleanErr != nil {
		fmt.Println("\nNot removed (kept on purpose):")
		for _, line := range strings.Split(cleanErr.Error(), "\n") {
			fmt.Println("  " + line)
		}
	}

	// Show the real state after cleanup, including the underlay tables kept on purpose.
	remaining, scanErr := recovery.Scan(ctx)
	if scanErr != nil {
		return errors.Join(cleanErr, fmt.Errorf("scan resources after cleanup: %w", scanErr))
	}

	fmt.Println("\nRemaining resources:")
	if len(remaining) == 0 {
		fmt.Println("  none")
	} else {
		printItems(remaining)
	}

	printUnderlayHint(remaining)

	// What was removed stays removed; anything left, even kept on purpose, is not a recovery.
	if len(remaining) != 0 {
		return errors.Join(cleanErr, fmt.Errorf("recovery incomplete: %d managed resources remain", len(remaining)))
	}

	return cleanErr
}

// Recovery never removes underlay tables: no scan here proves the tunnel a table confines gone.
func printUnderlayHint(items []agent.LabRecoveryItem) {
	if !slices.ContainsFunc(items, func(item agent.LabRecoveryItem) bool {
		return item.Kind == "underlay_table" && item.State == agent.LabStateOrphanTable
	}) {
		return
	}

	fmt.Println("\nKeep these underlay tables. A namespace without its name lives on while any process or file")
	fmt.Println("descriptor holds it, and so does the WireGuard socket its table confines; nothing listed here")
	fmt.Println("proves that socket gone. Restarting the Linux kernel removes namespaces, markers and tables")
	fmt.Println("together (on WSL: wsl --shutdown, which stops every distribution).")
}

func printItems(items []agent.LabRecoveryItem) {
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "KIND\tNAME\tSTATE\tDETAIL")

	for _, item := range items {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", item.Kind, item.Name, item.State, item.Detail)
	}

	_ = w.Flush()
}
