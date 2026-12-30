package main

import (
	"context"
	"slices"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/GetStream/stream-agents-go/stream"
)

// An agent whose connection is lost is put back, and one that is taken off is not.
func TestLostAgentComesBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		var joined []string
		var lines []chan stream.Event
		c := &streamCall{id: "people", sides: []string{"side"}}
		c.join = func(_ context.Context, seat, callID string) (*voiceAgent, <-chan stream.Event, error) {
			mu.Lock()
			defer mu.Unlock()
			joined = append(joined, seat+" on "+callID)
			lines = append(lines, make(chan stream.Event, 1))
			return &voiceAgent{seat: seat, pipeline: stream.Accelerated(stream.Config{})}, lines[len(lines)-1], nil
		}
		var heard []string
		hear := func(_, _, text string) { heard = append(heard, text) }
		if err := c.open(t.Context(), []string{"Ada"}, hear); err != nil {
			t.Fatal(err)
		}
		listening := slices.Index(joined, listener+" on people")
		before := c.agents[listener]
		close(lines[listening])
		synctest.Wait()
		if len(joined) != 3 || joined[2] != listener+" on people" || c.agents[listener] == before {
			t.Fatalf("joined %v", joined)
		}
		lines[2] <- stream.Event{Kind: "heard", Text: "hello"}
		synctest.Wait()
		if !slices.Equal(heard, []string{"hello"}) {
			t.Errorf("after coming back it heard %v", heard)
		}
		c.close(t.Context())
		for i, line := range lines {
			if i != listening {
				close(line)
			}
		}
		synctest.Wait()
		if len(joined) != 3 {
			t.Errorf("joined again after the game: %v", joined)
		}
	})
}
