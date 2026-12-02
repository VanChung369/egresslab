package helperipc

import (
	"fmt"
	"sync/atomic"
	"testing"
)

func BenchmarkProxyCapacityScalable(b *testing.B) {
	for _, slots := range []int{1, 2, 4, 8} {
		b.Run(fmt.Sprintf("%d", slots), func(b *testing.B) {
			var capacity proxyStreamCapacity
			var next atomic.Uint64
			var refused atomic.Uint64

			profiles := make([]string, slots)

			for i := range profiles {
				profiles[i] = fmt.Sprintf("profile_%016x", i+1)
			}

			b.ReportAllocs()
			b.SetParallelism(8)
			b.ResetTimer()

			b.RunParallel(func(pb *testing.PB) {
				index := next.Add(1) - 1
				profile := profiles[index%uint64(slots)]

				for pb.Next() {
					release, ok := capacity.tryAcquire(profile, slots)

					if !ok {
						refused.Add(1)
						continue
					}

					release()
				}
			})

			b.StopTimer()

			snapshot := capacity.snapshot()

			if snapshot.total != 0 || len(snapshot.byProfile) != 0 {
				b.Fatal("capacity leaked")
			}

			b.ReportMetric(100*float64(refused.Load())/float64(b.N), "refused_pct")
		})
	}
}
