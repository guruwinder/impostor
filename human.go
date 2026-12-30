// A person taking one of the five seats, typing at the terminal.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
)

// personLabel is the person's name among the players. Models never see labels.
const personLabel = "You"

// person is the Player at the keyboard. The engine sets what it is asking for
// before each call, and the prompts written for models are ignored.
type person struct {
	Human
	out   io.Writer
	lines chan string // closed when the input ends
}

// Person gives the terminal person no name of their own, so they sit under an
// AI name and the models cannot tell.
func (p *person) Person() *Human { return &p.Human }

func newPerson(in io.Reader, out io.Writer) *person {
	p := &person{out: out, lines: make(chan string)}
	// Reading blocks, so it is done aside to let Ctrl+C end the game.
	go func() {
		scanner := bufio.NewScanner(in)
		for scanner.Scan() {
			p.lines <- scanner.Text()
		}
		close(p.lines)
	}()
	return p
}

func (p *person) Ask(ctx context.Context, _, _ string) (string, Usage, error) {
	var question string
	switch p.Kind {
	case kindClue:
		question = fmt.Sprintf("Your clue (1 to %d words)", maxClueWords)
	case kindTalk:
		question = "What do you say"
	case kindVote:
		question = "Vote for " + strings.Join(p.Choices, ", ")
	case kindGuess:
		question = "Your one guess at the word"
	}
	if p.Refused != "" {
		question = "That does not count: " + p.Refused + "\n" + question
	}
	if _, err := fmt.Fprintf(p.out, "%s> ", question); err != nil {
		return "", Usage{}, fmt.Errorf("%w: asking you: %w", errStop, err)
	}
	select {
	case <-ctx.Done():
		return "", Usage{}, fmt.Errorf("waiting for you: %w", ctx.Err())
	case line, ok := <-p.lines:
		if !ok {
			return "", Usage{}, fmt.Errorf("%w: the input ended", errStop)
		}
		reply, err := json.Marshal(map[string]string{"say": clean(line)})
		if err != nil {
			return "", Usage{}, fmt.Errorf("reading your answer: %w", err)
		}
		return string(reply), Usage{}, nil
	}
}

// seatPerson deals a game where the person replaces one of the models. role is
// impostor, crew, or empty to leave it to chance.
func seatPerson(players map[string]Player, seed uint64, role string, p *person) (*Game, error) {
	rng := rand.New(rand.NewPCG(seed, 1))
	players = maps.Clone(players)
	labels := slices.Sorted(maps.Keys(players))
	delete(players, labels[rng.IntN(len(labels))])
	players[personLabel] = p
	g, err := NewGame(players, seed, nil)
	if err != nil {
		return nil, err
	}
	seat := seatFor(g.Seats, personLabel)
	switch {
	case role == winnerImpostor:
		g.Impostor = seat
	case role == winnerCrew && g.Impostor == seat:
		others := g.others(seat)
		g.Impostor = others[rng.IntN(len(others))]
	}
	return g, nil
}

// playAs plays one game with a person in it, and saves it in dir.
func playAs(ctx context.Context, players map[string]Player, seed uint64, role string, v view, in io.Reader, out io.Writer, dir string) error {
	g, err := seatPerson(players, seed, role, newPerson(in, out))
	if err != nil {
		return err
	}
	v.you = seatFor(g.Seats, personLabel)
	return show(ctx, g, v, out, dir)
}
