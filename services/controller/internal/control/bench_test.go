package control

import (
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
)

// A served CONNECT looks its hold up in the journal.
func BenchmarkReservationLookup(b *testing.B) {
	for _, holds := range []int{16, 256, maxHistoricalReservations} {
		b.Run(fmt.Sprint(holds), func(b *testing.B) {
			dir, authority, _ := newTestAuthority(b)

			data, _, last, _ := historicalJournal(b, authority, holds)
			if err := os.WriteFile(filepath.Join(dir, reservationJournalFile), data, 0o600); err != nil {
				b.Fatal(err)
			}

			for b.Loop() {
				if _, err := authority.Lookup(last.ID); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// The controller's share of a served CONNECT, short of the helper processes: the trust record, the
// hold and a signed capability.
func BenchmarkProxyStreamAuthorization(b *testing.B) {
	f := newReleaseTestFixture(b)
	destination := netip.MustParseAddrPort("93.184.216.34:443")

	if _, err := UpdateRuntimeState(f.dir, func(s *RuntimeState) error { return s.Trust(f.admission.runtime) }); err != nil {
		b.Fatal(err)
	}

	for b.Loop() {
		if _, err := LoadRuntimeState(f.dir); err != nil {
			b.Fatal(err)
		}

		if _, err := f.authority.MintProxyStream(f.admission.hold.ID, destination, f.signer, f.admission.runtime,
			f.admission.helper, f.now); err != nil {
			b.Fatal(err)
		}
	}
}
