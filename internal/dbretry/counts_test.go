package dbretry

import (
	"errors"
	"slices"
	"sync"
	"testing"
)

func TestStoreCounts(t *testing.T) {
	const keys = 2*CountRows + 10
	var mu sync.Mutex
	buffer := map[int]int64{}
	var order []int
	for i := range keys {
		buffer[i] = 2
		order = append(order, i)
	}
	stored := map[int]int64{}
	var sizes []int
	refused := errors.New("refused")
	broken := true
	write := func(rows map[int]int64) error {
		sizes = append(sizes, len(rows))
		mu.Lock()
		if len(buffer) != keys-len(stored)-len(rows) {
			t.Errorf("%d counts wait during write %d", len(buffer), len(sizes))
		}
		if broken && len(sizes) == 2 { // someone counts meanwhile, also under a key of this write
			buffer[CountRows]++
			buffer[0]++
		}
		mu.Unlock()
		if broken && len(sizes) == 2 {
			return refused
		}
		for k, n := range rows {
			stored[k] += n
		}
		return nil
	}
	if err := StoreCounts(&mu, &buffer, order, write); !errors.Is(err, refused) {
		t.Fatalf("error = %v", err)
	}
	if len(stored) != CountRows || stored[0] != 2 || len(buffer) != keys-CountRows+1 || buffer[CountRows] != 3 || buffer[0] != 1 || buffer[keys-1] != 2 {
		t.Fatalf("%d stored, %d wait", len(stored), len(buffer))
	}
	broken, sizes = false, nil
	write = func(rows map[int]int64) error {
		sizes = append(sizes, len(rows))
		for k, n := range rows {
			stored[k] += n
		}
		return nil
	}
	if err := StoreCounts(&mu, &buffer, order, write); err != nil {
		t.Fatal(err)
	}
	if want := []int{1, CountRows, 10}; !slices.Equal(sizes, want) || len(buffer) != 0 {
		t.Errorf("writes of %v, want %v; %d wait", sizes, want, len(buffer))
	}
	var sum int64
	for _, n := range stored {
		sum += n
	}
	if sum != 2*keys+2 {
		t.Errorf("sum = %d, want %d", sum, 2*keys+2)
	}
	if err := StoreCounts(&mu, &buffer, order, write); err != nil || len(sizes) != 3 {
		t.Errorf("nothing is left, and there were %d writes, %v", len(sizes), err)
	}
}
