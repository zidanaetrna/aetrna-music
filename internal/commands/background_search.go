package commands

import (
	"sync"
	"time"

	"aetrna-music/internal/music"
)

const (
	// backgroundSearchWorkers is how many playlist lookups run at once per playlist.
	backgroundSearchWorkers = 3
	// backgroundSearchGap is the minimum time between two background lookups
	// starting, across every guild, so loading playlists never bursts
	// requests at YouTube. Interactive /play searches don't wait on it.
	backgroundSearchGap = 1200 * time.Millisecond
)

// pacer hands out start times at least gap apart to every caller.
type pacer struct {
	mu   sync.Mutex
	next time.Time
	gap  time.Duration
}

// wait blocks until the caller's turn.
func (p *pacer) wait() {
	p.mu.Lock()
	now := time.Now()
	if p.next.Before(now) {
		p.next = now
	}
	delay := p.next.Sub(now)
	p.next = p.next.Add(p.gap)
	p.mu.Unlock()
	time.Sleep(delay)
}

var backgroundPacer = &pacer{gap: backgroundSearchGap}

// ResolveInOrder looks up n items in the background with a few workers, paced
// by the shared backgroundPacer, and calls emit for each one that resolved in
// the original order (a result that finishes early waits for the ones before
// it). Once cancelled returns true no new lookups start and nothing more is
// emitted. It blocks until done; run it in a goroutine.
func ResolveInOrder(n int, resolve func(i int) (music.Song, bool), emit func(music.Song), cancelled func() bool) {
	resolveInOrder(n, backgroundSearchWorkers, backgroundPacer, resolve, emit, cancelled)
}

func resolveInOrder(n, workers int, p *pacer, resolve func(i int) (music.Song, bool), emit func(music.Song), cancelled func() bool) {
	type result struct {
		song music.Song
		ok   bool
	}
	results := make([]chan result, n)
	for i := range results {
		results[i] = make(chan result, 1)
	}
	jobs := make(chan int)
	go func() {
		defer close(jobs)
		for i := 0; i < n; i++ {
			jobs <- i
		}
	}()

	for w := 0; w < workers; w++ {
		go func() {
			for i := range jobs {
				if cancelled() {
					results[i] <- result{}
					continue
				}
				p.wait()
				if cancelled() {
					results[i] <- result{}
					continue
				}
				song, ok := resolve(i)
				results[i] <- result{song, ok}
			}
		}()
	}

	// Each result channel is buffered and written exactly once, so returning
	// early never blocks the workers; they skip the remaining jobs quickly.
	for i := 0; i < n; i++ {
		r := <-results[i]
		if cancelled() {
			return
		}
		if r.ok {
			emit(r.song)
		}
	}
}
