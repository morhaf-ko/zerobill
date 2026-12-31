package controller

import (
	"testing"
	"time"

	"github.com/morhaf-ko/zerobill/internal/dispatch"
)

// A poll that hangs keeps its owner's last answer only this long.
func TestStaleDemandStopsAskingForGuests(t *testing.T) {
	began := time.Now()
	views := map[int64]view{1: {dispatch.Demand{}, began}, 2: {dispatch.Demand{}, began.Add(time.Second)}}
	for after, owners := range map[time.Duration]int{0: 2, fresh - time.Nanosecond: 2, fresh: 1, fresh + time.Second: 0} {
		if got := current(views, began.Add(after)); len(got) != owners {
			t.Errorf("after %s: %d owners, want %d", after, len(got), owners)
		}
	}
}
