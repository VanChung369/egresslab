package agent

import (
	"context"
	"fmt"
)

// classifyLocked reads a present namespace against what was recorded for it: by this process, or by
// its marker's owner. For an orphan it also returns the marker the namespace was checked against. The
// caller holds manager.mu exclusively.
func (r *LabRecovery) classifyLocked(ctx context.Context, name string) (LabRecoveryItem, *labMarker) {
	item := LabRecoveryItem{Kind: "namespace", Name: name}

	if _, retiring := r.manager.retiring[name]; retiring {
		item.State, item.Detail = LabStateRetiring, "name still present while the recorded namespace retires"
		return item, nil
	}

	if _, owned := r.manager.owned[name]; owned {
		item.State, item.Detail = LabStateActive, "owned by this process"

		if _, known := r.manager.ids[name]; !known {
			item.State, item.Detail = LabStateUnproven, "owned by this process without a recorded identity"
		} else if err := r.manager.requireSameLocked(ctx, name, true); err != nil {
			item.State, item.Detail = LabStateReplaced, err.Error()
		}

		return item, nil
	}

	marker, ok, err := r.manager.markers.read(name)
	switch {
	case err != nil:
		item.State, item.Detail = LabStateUnreadable, err.Error()

	case !ok:
		item.State, item.Detail = LabStateUnmarked, "no ownership marker; inspect and remove manually"

	case r.env.alive(marker.PID, marker.PIDStart):
		item.State, item.Detail = LabStateActive, fmt.Sprintf("owner pid %d is running", marker.PID)

	case marker.Identity == nil:
		item.State, item.Detail = LabStateUnproven, "marker records no identity; inspect and remove manually"

	default:
		if now, err := r.manager.identity.identify(ctx, name, true); err == nil && now.same(*marker.Identity, true) {
			item.State, item.Detail = LabStateOrphan, fmt.Sprintf("owner pid %d is gone", marker.PID)
			return item, &marker
		}

		item.State, item.Detail = LabStateReplaced, "the name holds another namespace than its marker records"
	}

	return item, nil
}

// namelessMarkerLocked classifies a marker whose namespace has no name: stale only once that namespace
// is proven dead. The caller holds manager.mu exclusively.
func (r *LabRecovery) namelessMarkerLocked(ctx context.Context, name string, present []string) LabRecoveryItem {
	item := LabRecoveryItem{Kind: "marker", Name: name, State: LabStateStaleMarker}

	if _, retiring := r.manager.retiring[name]; retiring {
		item.State, item.Detail = LabStateRetiring, "unlinked by this process; not proven dead"
		return item
	}

	marker, ok, err := r.manager.markers.read(name)
	switch {
	case err != nil || !ok:
		item.State, item.Detail = LabStateUnreadable, fmt.Sprint(err)

	case r.env.alive(marker.PID, marker.PIDStart):
		// The owner may be between writing the marker and creating the namespace.
		item.State, item.Detail = LabStateActive, fmt.Sprintf("owner pid %d is running", marker.PID)

	case marker.Identity == nil:
		item.State, item.Detail = LabStateUnproven, "marker records no identity; cleared on reboot"

	default:
		if dead, err := r.manager.deadLocked(ctx, *marker.Identity, present); err != nil || !dead {
			item.State, item.Detail = LabStateRetiring, "lost its name; not proven dead"
			if err != nil {
				item.Detail += ": " + err.Error()
			}
		}
	}

	return item
}

// settleRetired retries the retirements an earlier Clean left pending. One still pending is left for
// the scan to report.
func (r *LabRecovery) settleRetired(ctx context.Context) error {
	r.manager.mu.Lock()
	defer r.manager.mu.Unlock()

	if len(r.unlinked) == 0 {
		return nil
	}
	unlock, err := r.manager.lockNameChanges(ctx)
	if err != nil {
		return err
	}
	defer unlock()

	for name, id := range r.unlinked {
		// Another retirement under the name: settled by someone else, then reused.
		if now, retiring := r.manager.retiring[name]; retiring && !now.same(id, true) {
			delete(r.unlinked, name)
			continue
		}

		if r.manager.settleLocked(ctx, name) == nil {
			delete(r.unlinked, name)
		}
	}
	return nil
}

// requireLabGoneLocked: the lab has no name, is not retiring, and has no marker that may still stand
// for a live namespace. The caller holds manager.mu exclusively.
func (r *LabRecovery) requireLabGoneLocked(ctx context.Context, lab string) error {
	if _, retiring := r.manager.retiring[lab]; retiring {
		return fmt.Errorf("its lab %s may still live (%s)", lab, LabStateRetiring)
	}

	exists, err := r.manager.exists(lab)
	if err != nil {
		return fmt.Errorf("check its lab: %w", err)
	}

	if exists {
		return fmt.Errorf("its lab %s still exists", lab)
	}

	present, err := r.env.listNamespaces()
	if err != nil {
		return fmt.Errorf("list namespaces: %w", err)
	}

	if _, found, err := r.manager.markers.read(lab); err != nil || found {
		if item := r.namelessMarkerLocked(ctx, lab, present); item.State != LabStateStaleMarker {
			return fmt.Errorf("its lab %s may still live (%s)", lab, item.State)
		}
	}

	return nil
}
