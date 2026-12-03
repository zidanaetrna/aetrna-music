package commands

import (
	"fmt"
	"math/rand"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"aetrna-music/internal/music"
)

func TestResolveInOrderKeepsPlaylistOrder(t *testing.T) {
	var got []string
	var mu sync.Mutex
	resolveInOrder(20, 4, &pacer{gap: time.Millisecond},
		func(i int) (music.Song, bool) {
			time.Sleep(time.Duration(rand.Intn(15)) * time.Millisecond) // finish out of order
			return music.Song{Title: fmt.Sprint(i)}, i != 7                // track 7 not found
		},
		func(s music.Song) { mu.Lock(); got = append(got, s.Title); mu.Unlock() },
		func() bool { return false },
	)
	if len(got) != 19 {
		t.Fatalf("got %d songs, want 19 (one failed lookup skipped)", len(got))
	}
	want := 0
	for _, title := range got {
		if want == 7 {
			want++
		}
		if title != fmt.Sprint(want) {
			t.Fatalf("songs out of playlist order: %v", got)
		}
		want++
	}
}

func TestResolveInOrderRunsConcurrentlyButPaced(t *testing.T) {
	var running, maxRunning int32
	var starts []time.Time
	var mu sync.Mutex
	gap := 20 * time.Millisecond
	resolveInOrder(6, 3, &pacer{gap: gap},
		func(i int) (music.Song, bool) {
			mu.Lock()
			starts = append(starts, time.Now())
			mu.Unlock()
			n := atomic.AddInt32(&running, 1)
			for {
				m := atomic.LoadInt32(&maxRunning)
				if n <= m || atomic.CompareAndSwapInt32(&maxRunning, m, n) {
					break
				}
			}
			time.Sleep(60 * time.Millisecond) // a lookup takes longer than the gap
			atomic.AddInt32(&running, -1)
			return music.Song{}, true
		},
		func(music.Song) {},
		func() bool { return false },
	)
	if maxRunning < 2 || maxRunning > 3 {
		t.Errorf("max concurrent lookups = %d, want 2-3 (3 workers)", maxRunning)
	}
	for i := 1; i < len(starts); i++ {
		if d := starts[i].Sub(starts[i-1]); d < gap-5*time.Millisecond {
			t.Errorf("lookups %d and %d started %v apart, want at least %v", i-1, i, d, gap)
		}
	}
}

func TestResolveInOrderStopsWhenCancelled(t *testing.T) {
	var resolved int32
	var cancel atomic.Bool
	var emitted int
	resolveInOrder(50, 3, &pacer{gap: 5 * time.Millisecond},
		func(i int) (music.Song, bool) {
			if atomic.AddInt32(&resolved, 1) == 5 {
				cancel.Store(true) // e.g. /stop while the playlist is loading
			}
			return music.Song{}, true
		},
		func(music.Song) { emitted++ },
		cancel.Load,
	)
	time.Sleep(30 * time.Millisecond) // let workers notice
	if r := atomic.LoadInt32(&resolved); r > 8 {
		t.Errorf("%d lookups ran after cancelling at 5", r)
	}
	if emitted > 5 {
		t.Errorf("%d songs emitted after cancelling at 5", emitted)
	}
}
