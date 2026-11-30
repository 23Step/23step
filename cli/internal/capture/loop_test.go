package capture

import (
	"testing"
	"time"
)

func collect(debounce, settle time.Duration, send func(ch chan<- Event)) []string {
	in := make(chan Event, 16)
	got := make(chan string, 16)
	done := make(chan struct{})
	go func() {
		defer close(done)
		Run(in, debounce, settle, func(kind string, ev Event) {
			got <- kind + ":" + ev.KeyCategory
		})
	}()
	send(in)
	close(in)
	<-done
	close(got)
	var out []string
	for s := range got {
		out = append(out, s)
	}
	return out
}

func TestClicksAreNotCoalesced(t *testing.T) {
	got := collect(30*time.Millisecond, 0, func(ch chan<- Event) {
		ch <- Event{Kind: "click", Button: 1, X: 10, Y: 20}
		ch <- Event{Kind: "click", Button: 1, X: 11, Y: 21}
	})
	if len(got) != 2 || got[0] != "click:" || got[1] != "click:" {
		t.Fatalf("got %v", got)
	}
}

func TestKeyBurstAndSettle(t *testing.T) {
	got := collect(80*time.Millisecond, 40*time.Millisecond, func(ch chan<- Event) {
		ch <- Event{Kind: "click", Button: 1}
		time.Sleep(150 * time.Millisecond)
		for i := 0; i < 5; i++ {
			ch <- Event{Kind: "key", KeyCategory: "letter"}
			time.Sleep(5 * time.Millisecond)
		}
		time.Sleep(200 * time.Millisecond)
	})
	want := []string{"click:", "timer:", "key:letter", "timer:"}
	if len(got) != len(want) {
		t.Fatalf("got %v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v want %v", got, want)
		}
	}
}

func TestCloseFlushesPendingKey(t *testing.T) {
	in := make(chan Event, 4)
	got := make(chan string, 4)
	done := make(chan struct{})
	go func() {
		defer close(done)
		Run(in, 500*time.Millisecond, 0, func(kind string, ev Event) {
			got <- kind
		})
	}()
	in <- Event{Kind: "key", KeyCategory: "enter"}
	time.Sleep(20 * time.Millisecond)
	close(in)
	<-done
	close(got)
	var n int
	for range got {
		n++
	}
	if n != 1 {
		t.Fatalf("flushed %d frames", n)
	}
}

func TestFlushDuringSettleEmitsTimerBeforeTheWindow(t *testing.T) {
	in := make(chan Event, 4)
	flush := make(chan chan struct{})
	got := make(chan string, 4)
	done := make(chan struct{})
	go func() {
		defer close(done)
		RunFlush(in, flush, 300*time.Millisecond, 400*time.Millisecond, func(kind string, ev Event) {
			got <- kind
		})
	}()
	in <- Event{Kind: "click", Button: 1, X: 3, Y: 4}
	time.Sleep(30 * time.Millisecond)
	ack := make(chan struct{})
	flush <- ack
	select {
	case <-ack:
	case <-time.After(time.Second):
		t.Fatal("flush did not return")
	}
	time.Sleep(500 * time.Millisecond)
	close(in)
	<-done
	close(got)
	var kinds []string
	for s := range got {
		kinds = append(kinds, s)
	}
	if len(kinds) != 2 || kinds[0] != "click" || kinds[1] != "timer" {
		t.Fatalf("got %v, want click then one timer inside the settle window", kinds)
	}
}

func TestTimerEventFlushesPendingKeyAndCancelsSettle(t *testing.T) {
	got := collect(300*time.Millisecond, 120*time.Millisecond, func(ch chan<- Event) {
		ch <- Event{Kind: "click", Button: 1}
		time.Sleep(20 * time.Millisecond)
		ch <- Event{Kind: "timer", URL: "http://127.0.0.1/a"}
		time.Sleep(180 * time.Millisecond)
		ch <- Event{Kind: "key", KeyCategory: "enter"}
		time.Sleep(20 * time.Millisecond)
		ch <- Event{Kind: "timer", URL: "http://127.0.0.1/b"}
		time.Sleep(180 * time.Millisecond)
	})
	want := []string{"click:", "timer:", "key:enter", "timer:"}
	if len(got) != len(want) {
		t.Fatalf("got %v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v want %v", got, want)
		}
	}
}
