package dbretry

import (
	"slices"
	"sync"
)

// CountRows is how many counts one Add should write. More of them could take longer than
// periodicLimit on a slow database, and then every try would begin again.
const CountRows = 5_000

// StoreCounts writes the counts of these keys, in this order, with one write for CountRows
// of them. mu guards buffer. A count leaves the buffer when its write begins and comes back,
// added to what was counted meanwhile, if that fails. So after an error the buffer has what is
// not stored, and nothing else. While a write runs, the buffer can get that many more keys
// than its owner allows.
func StoreCounts[K comparable](mu sync.Locker, buffer *map[K]int64, keys []K, write func(map[K]int64) error) error {
	for some := range slices.Chunk(keys, CountRows) {
		taken := make(map[K]int64, len(some))
		mu.Lock()
		for _, k := range some {
			if n, ok := (*buffer)[k]; ok {
				taken[k] = n
				delete(*buffer, k)
			}
		}
		if len(*buffer) == 0 {
			*buffer = map[K]int64{} // a map keeps the memory of what was deleted
		}
		mu.Unlock()
		if len(taken) == 0 {
			continue
		}
		if err := write(taken); err != nil {
			mu.Lock()
			for k, n := range taken {
				(*buffer)[k] += n
			}
			mu.Unlock()
			return err
		}
	}
	return nil
}
