package daemon

import "testing"

func TestGCPercentFor(t *testing.T) {
	for _, c := range []struct {
		base      int
		allocated uint64
		want      int
	}{
		{50, 0, 20},
		{50, idleAlloc, 20},
		{50, idleAlloc + 1, 50}, // working: as OpenSave started
		{100, 0, 40},
		{1, 0, 1},   // never off
		{-1, 0, -1}, // off stays off
	} {
		if got := gcPercentFor(c.base, c.allocated); got != c.want {
			t.Errorf("gcPercentFor(%d, %d) = %d, want %d", c.base, c.allocated, got, c.want)
		}
	}
}
