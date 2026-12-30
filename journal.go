// The journal of a voice game: everything the AI players were asked and said, to
// find out later why they did what they did.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// journal writes one JSON object a line, as things happen. A nil one writes nothing.
type journal struct {
	mu  sync.Mutex
	out io.WriteCloser
}

// entry is one question to a model, or one event of the game.
type entry struct {
	At      time.Time `json:"at"`
	What    string    `json:"what"`
	Seat    string    `json:"seat,omitempty"`
	Model   string    `json:"model,omitempty"` // the one that answered
	Seconds float64   `json:"seconds,omitempty"`
	Reply   string    `json:"reply,omitempty"`
	Error   string    `json:"error,omitempty"`
	Turn    *Turn     `json:"turn,omitempty"`
	// Rules and Prompt are all the model was told.
	Rules  string `json:"rules,omitempty"`
	Prompt string `json:"prompt,omitempty"`
}

func newJournal(dir string, seed uint64) (*journal, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("starting the journal: %w", err)
	}
	name := fmt.Sprintf("%s-seed%d.jsonl", time.Now().Format("20060102-150405"), seed)
	file, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, fmt.Errorf("starting the journal: %w", err)
	}
	return &journal{out: file}, nil
}

func (j *journal) write(e entry) {
	if j == nil {
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.out == nil {
		return // a question nobody waited for was answered after the game
	}
	e.At = time.Now()
	if err := json.NewEncoder(j.out).Encode(e); err != nil {
		log.Printf("writing the journal: %v", err)
	}
}

func (j *journal) close() {
	if j == nil {
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.out.Close(); err != nil {
		log.Printf("closing the journal: %v", err)
	}
	j.out = nil
}

// journaled is a player whose questions and answers are written down.
type journaled struct {
	Player
	to   *journal
	what string
	seat string
}

func (p *journaled) Ask(ctx context.Context, instructions, prompt string) (string, Usage, error) {
	started := time.Now()
	text, usage, err := p.Player.Ask(ctx, instructions, prompt)
	e := entry{What: p.what, Seat: p.seat, Model: usage.Model, Seconds: time.Since(started).Seconds(), Reply: text, Rules: instructions, Prompt: prompt}
	if err != nil {
		e.Error = err.Error()
	}
	p.to.write(e)
	return text, usage, err
}

// record has everything asked of the models in this game written down.
func (g *Game) record(j *journal) {
	if j == nil {
		return
	}
	j.write(entry{What: "dealt", Reply: fmt.Sprintf("word %q (%s), impostor %s, seats %v", g.Word, g.Category, g.Impostor, g.Seats)})
	for seat, label := range g.Seats {
		if g.person(seat) == nil {
			g.players[label] = &journaled{Player: g.players[label], to: j, what: "asked", seat: seat}
		}
	}
	if g.Stranger != nil {
		g.Stranger = &journaled{Player: g.Stranger, to: j, what: "is the clue too obvious"}
	}
	for i, expert := range g.Experts {
		g.Experts[i] = &journaled{Player: expert, to: j, what: "notes on the clues"}
	}
}
