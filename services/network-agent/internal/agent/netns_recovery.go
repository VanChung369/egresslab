package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strings"
)

const (
	LabStateActive      = "active"          // owner process still running; never touched
	LabStateOrphan      = "orphan"          // marker owner is gone; deleted by -delete only if its links are safe
	LabStateUnmarked    = "unmarked"        // lab-named namespace without a marker; report only
	LabStateStaleMarker = "stale_marker"    // marker whose namespace no longer exists
	LabStateUnreadable  = "unreadable"      // marker exists but cannot be trusted; report only
	LabStateOrphanTable = "orphan_underlay" // no named namespace; never deleted automatically
	LabStateKeptTable   = "underlay_kept"   // its namespace still exists; removing it would unconfine wg0
	LabStateRetiring    = "retiring"        // namespace without its name, or its marker, not proven dead
	LabStateUnproven    = "unproven"        // no recorded identity (legacy or incomplete); report only
	LabStateReplaced    = "replaced"        // the name holds another namespace than the one recorded
)

type LabRecoveryItem struct {
	Kind   string `json:"kind"` // "namespace", "marker" or "underlay_table"
	Name   string `json:"name"`
	State  string `json:"state"`
	Detail string `json:"detail,omitempty"`
}

type recoveryEnv struct {
	listNamespaces func() ([]string, error)
	alive          func(pid int, start string) bool
	listTables     func(ctx context.Context) ([]string, error)
	inspectLinks   func(ctx context.Context, namespace string) ([]byte, error)
}

// LabRecovery's Scan never changes anything; Clean removes only orphans whose owner process is provably
// gone and whose link inventory is safe, plus stale markers. Root underlay tables are never removed.
// Its checks can still race with root processes outside EgressLab.
type LabRecovery struct {
	manager *NetNSLabManager
	env     recoveryEnv

	// unlinked: orphans this recovery adopted for deletion that still retire, by the identity recorded,
	// guarded by manager.mu. Only these are settled here; a retirement of a tracked tunnel or route is
	// its own cleanup's to settle.
	unlinked map[string]netnsIdentity
}

func NewLabRecovery(m *NetNSLabManager) (*LabRecovery, error) {
	if runtime.GOOS != "linux" {
		return nil, ErrLinuxRequired
	}

	if m == nil || m.markers == nil {
		return nil, errors.New("lab recovery needs a namespace manager with ownership markers")
	}

	nftPath, err := findSystemBinary("nft")
	if err != nil {
		return nil, err
	}

	env := recoveryEnv{
		listNamespaces: listLabNamespaces,
		alive:          processAlive,
		listTables: func(ctx context.Context) ([]string, error) {
			commandCtx, cancel := context.WithTimeout(ctx, netNSCommandTimeout)
			defer cancel()

			output, err := exec.CommandContext(commandCtx, nftPath, "-j", "list", "tables").Output()
			if err != nil {
				return nil, fmt.Errorf("nft list tables: %w", err)
			}

			return underlayTablesFromJSON(output)
		},
		// Read-only: the namespace manager's validated iproute2 runner lists the links.
		inspectLinks: func(ctx context.Context, namespace string) ([]byte, error) {
			commandCtx, cancel := context.WithTimeout(ctx, netNSCommandTimeout)
			defer cancel()

			return m.run(commandCtx, "-n", namespace, "-details", "-json", "link", "show")
		},
	}

	return &LabRecovery{manager: m, env: env}, nil
}

func listLabNamespaces() ([]string, error) {
	entries, err := os.ReadDir(netNSRunDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}

	if err != nil {
		return nil, err
	}

	var names []string
	for _, entry := range entries {
		if managedNamespace(entry.Name()) {
			names = append(names, entry.Name())
		}
	}

	return names, nil
}

func underlayTablesFromJSON(data []byte) ([]string, error) {
	var doc struct {
		Nftables []struct {
			Table *struct {
				Family string `json:"family"`
				Name   string `json:"name"`
			} `json:"table"`
		} `json:"nftables"`
	}

	if err := requireUniqueKeys(data); err != nil {
		return nil, fmt.Errorf("parse nft tables: %w", err)
	}

	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("parse nft tables: %w", err)
	}

	// No list at all is no inventory, not an empty one.
	if doc.Nftables == nil {
		return nil, errors.New("parse nft tables: no nftables list")
	}

	var tables []string
	for _, object := range doc.Nftables {
		if object.Table != nil && (object.Table.Family == "" || object.Table.Name == "") {
			return nil, errors.New("parse nft tables: malformed table entry")
		}

		if object.Table == nil || object.Table.Family != "inet" {
			continue
		}

		if _, ours := rootTableID(object.Table.Name); ours {
			tables = append(tables, object.Table.Name)
		}
	}

	return tables, nil
}

// rootTableID returns the hex a VM-namespace table shares with its lab: an underlay or an exit drop table.
func rootTableID(name string) (string, bool) {
	for _, prefix := range []string{underlayTablePrefix, exitDropTablePrefix} {
		if id, ok := strings.CutPrefix(name, prefix); ok && labNamePattern.MatchString(labNamespacePrefix+id) {
			return id, true
		}
	}

	return "", false
}

func (r *LabRecovery) Scan(ctx context.Context) ([]LabRecoveryItem, error) {
	// The inventory never overlaps a managed cleanup removing a link or an underlay table.
	r.manager.mu.Lock()
	defer r.manager.mu.Unlock()

	return r.scanLocked(ctx)
}

// scanLocked is Scan for a caller holding manager.mu exclusively, so that the inventory and what
// it checks against it see the same topology.
func (r *LabRecovery) scanLocked(ctx context.Context) ([]LabRecoveryItem, error) {
	namespaces, err := r.env.listNamespaces()
	if err != nil {
		return nil, fmt.Errorf("list namespaces: %w", err)
	}

	markerNames, err := r.manager.markers.names()
	if err != nil {
		return nil, fmt.Errorf("list ownership markers: %w", err)
	}

	tables, err := r.env.listTables(ctx)
	if err != nil {
		return nil, err
	}

	var items []LabRecoveryItem

	// held: a namespace that exists, or may still live on behind a marker not proven stale.
	held := map[string]bool{}

	for _, name := range namespaces {
		held[name] = true
		item, _ := r.classifyLocked(ctx, name)
		items = append(items, item)
	}

	for _, name := range markerNames {
		if held[name] {
			continue
		}

		item := r.namelessMarkerLocked(ctx, name, namespaces)
		held[name] = item.State != LabStateStaleMarker
		items = append(items, item)
	}

	// A retirement of this process holds its name even once its marker is gone.
	for name := range r.manager.retiring {
		if !held[name] {
			held[name] = true
			items = append(items, LabRecoveryItem{Kind: "namespace", Name: name, State: LabStateRetiring,
				Detail: "unlinked by this process; not proven dead"})
		}
	}

	for _, table := range tables {
		id, _ := rootTableID(table)
		item := LabRecoveryItem{Kind: "underlay_table", Name: table, State: LabStateOrphanTable}

		// Kept while the lab or its hop namespace may live: either may hold the tunnel the table confines.
		for _, namespace := range []string{labNamespacePrefix + id, hopNamespacePrefix + id} {
			if held[namespace] {
				item.State, item.Detail = LabStateKeptTable, "namespace "+namespace+" may still exist"
			}
		}

		items = append(items, item)
	}

	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Kind != items[j].Kind {
			return items[i].Kind < items[j].Kind
		}
		return items[i].Name < items[j].Name
	})

	return items, nil
}

// Clean refuses an orphan with processes still running inside. Active, unmarked, unreadable and unsafe
// resources are preserved, and root underlay tables are never removed automatically.
func (r *LabRecovery) Clean(ctx context.Context) ([]LabRecoveryItem, error) {
	r.settleRetired(ctx)

	items, err := r.Scan(ctx)
	if err != nil {
		return nil, err
	}

	var errs []error
	var removed []LabRecoveryItem

	// Labs first: an orphan hop namespace is deleted only once its lab is gone.
	for _, hops := range []bool{false, true} {
		for _, item := range items {
			if item.Kind != "namespace" || item.State != LabStateOrphan || hopNamePattern.MatchString(item.Name) != hops {
				continue
			}

			if err := r.deleteOrphanNamespace(ctx, item.Name); err != nil {
				errs = append(errs, err)
				continue
			}

			removed = append(removed, item)
		}
	}

	for _, item := range items {
		if item.Kind != "marker" || item.State != LabStateStaleMarker {
			continue
		}

		if err := r.removeStaleMarker(ctx, item.Name); err != nil {
			errs = append(errs, err)
			continue
		}

		removed = append(removed, item)
	}

	// Underlay tables are kept: a namespace without its /run/netns name lives on while any process or file
	// descriptor holds it, so its encrypted WireGuard socket may not be gone.
	return removed, errors.Join(errs...)
}

func (r *LabRecovery) deleteOrphanNamespace(ctx context.Context, name string) error {
	r.manager.mu.Lock()
	defer r.manager.mu.Unlock()

	// Re-check under the lock: the owner must still be gone and the name hold the recorded namespace.
	item, checked := r.classifyLocked(ctx, name)
	if item.State != LabStateOrphan {
		return fmt.Errorf("%s is no longer an orphan (%s)", name, item.State)
	}

	// The owner is gone, but the namespace may still hold a WireGuard interface or an
	// unexpected device. Refuse unless the kernel's own link listing is safe.
	if err := r.requireRecoverableLinksLocked(ctx, name); err != nil {
		return fmt.Errorf("refuse orphan cleanup for %s: %w", name, err)
	}

	// A hop namespace with only lo may still hold the socket of its lab's exit tunnel.
	if lab, isHop := labOfHop(name); isHop {
		if err := r.requireLabGoneLocked(ctx, lab); err != nil {
			return fmt.Errorf("refuse orphan cleanup for %s: %w", name, err)
		}
	}

	// The checks above ran on the namespace classified; deleteLocked unlinks only that one.
	if marker, _, err := r.manager.markers.read(name); err != nil || !marker.sameRecord(*checked) {
		return fmt.Errorf("refuse orphan cleanup for %s: marker changed", name)
	}

	r.manager.owned[name] = struct{}{}
	r.manager.ids[name] = *checked.Identity

	commandCtx, cancel := context.WithTimeout(ctx, netNSCommandTimeout)
	defer cancel()

	// deleteLocked checks the identity again right before the unlink.
	if err := r.manager.deleteLocked(commandCtx, name); err != nil {
		delete(r.manager.owned, name)
		delete(r.manager.ids, name)

		if id, retiring := r.manager.retiring[name]; retiring {
			if r.unlinked == nil {
				r.unlinked = map[string]netnsIdentity{}
			}

			r.unlinked[name] = id
		}

		return fmt.Errorf("delete orphan %s: %w", name, err)
	}

	return nil
}
