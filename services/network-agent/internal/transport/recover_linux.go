//go:build linux

package transport

import "context"

// recoverSlot ends whoever held p's slot before: processes tagged for another owner whose record is
// lost, then the record's owner under that owner. The caller has decided the previous holder goes. A
// pending record whose writer still runs leaves the whole slot untouched: that writer may be starting.
func (p *managedProcess) recoverSlot(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.child != nil {
		return ErrSlotOccupied
	}
	stored, found, err := p.store.load(p.owner())
	switch {
	case err != nil:
		return err
	case found && stored.pending() && !stored.gone():
		return ErrRecordLive
	}
	tagged, err := p.scan.find(slotPrefix(p.owner()))
	closeSlotProcesses(tagged)
	if err != nil {
		return err
	}
	for _, process := range tagged {
		if !found || process.tag != slotTag(stored.record().Owner) {
			if err := p.scan.terminate(ctx, process.tag, p.grace); err != nil {
				return err
			}
		}
	}
	if found {
		previous := &managedProcess{binding: Binding{owner: stored.record().Owner}, store: p.store,
			grace: p.grace, scan: p.scan, adopted: true}
		if err := previous.Stop(ctx); err != nil {
			return err
		}
	}
	if !p.slotEmpty() {
		return ErrTransportRetirementUnconfirmed
	}
	return nil
}

// slotEmpty holds for a slot with neither a record nor a tagged process.
func (p *managedProcess) slotEmpty() bool {
	_, found, err := p.store.load(p.owner())
	tagged, scanErr := p.scan.find(slotPrefix(p.owner()))
	closeSlotProcesses(tagged)
	return err == nil && !found && scanErr == nil && len(tagged) == 0
}
