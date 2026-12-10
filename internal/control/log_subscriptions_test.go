package control

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestLogReadersShareFilteredWindow(t *testing.T) {
	for _, readers := range []int{1, 10, 50} {
		t.Run(fmt.Sprint(readers), func(t *testing.T) {
			var s logSubscriptions
			var calls atomic.Int32
			fetch := func() (object, error) { return object{"version": calls.Add(1)}, nil }
			windows := make([]*liveLogWindow, readers)
			leaves := make([]func(), readers)
			for i := range readers {
				windows[i], leaves[i] = s.subscribe("service/A?server=B")
			}
			base := time.Now()
			for tick := range 2 {
				var wg sync.WaitGroup
				for _, w := range windows {
					wg.Go(func() {
						data, e := w.read(base.Add(time.Duration(tick)*time.Second), time.Second, fetch)
						if e != nil || data != fmt.Sprintf("{\"version\":%d}", tick+1) {
							t.Error(data, e)
						}
					})
				}
				wg.Wait()
			}
			other, leave := s.subscribe("service/A?server=C")
			if _, e := other.read(base, time.Second, fetch); e != nil {
				t.Fatal(e)
			}
			leave()
			if calls.Load() != 3 {
				t.Fatal("duplicate reads or shared data across filters", calls.Load())
			}
			for _, leave := range leaves {
				leave()
			}
			if len(s.windows) != 0 {
				t.Fatal("window retained after disconnect")
			}
		})
	}
}
