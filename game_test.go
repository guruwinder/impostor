package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
)

var labels = []string{"A", "B", "C", "D", "E"}

type call struct{ instructions, prompt string }

// fake answers with whatever reply returns and records what it was shown. A seat
// is never asked twice at once, so seen needs no lock.
type fake struct {
	seen  []call
	reply func(kind string) (string, error)
}

func (f *fake) Ask(_ context.Context, instructions, prompt string) (string, Usage, error) {
	f.seen = append(f.seen, call{instructions, prompt})
	text, err := f.reply(kindOf(prompt))
	return text, Usage{CostMicros: 1}, err
}

// kindOf finds the request in a prompt; a refusal note may follow it.
func kindOf(prompt string) string {
	for kind, ask := range asks {
		start, _, _ := strings.Cut(ask, "{")
		if strings.Contains(prompt, "\n\n"+start) {
			return kind
		}
	}
	return ""
}

func (f *fake) Person() *Human { return nil }

func answer(plan, say string) (string, error) {
	return fmt.Sprintf("```json\n{\"plan\": %q, \"say\": %q}\n```", plan, say), nil
}

// newFakes builds a pizza game where A is the impostor and everyone behaves.
// votes maps a player to the player it votes for.
func newFakes(t *testing.T, votes map[string]string, guess string) (*Game, map[string]*fake) {
	t.Helper()
	fakes := map[string]*fake{}
	players := map[string]Player{}
	for _, l := range labels {
		fakes[l] = &fake{}
		players[l] = fakes[l]
	}
	g, err := NewGame(players, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	g.Category, g.Word, g.Impostor = "food", "pizza", seatOf(g, "A")
	for l, f := range fakes {
		f.reply = func(kind string) (string, error) {
			say := "round and tasty"
			switch kind {
			case kindVote:
				say = seatOf(g, votes[l])
			case kindGuess:
				say = guess
			}
			return answer("secret-"+l, say)
		}
	}
	return g, fakes
}

func seatOf(g *Game, label string) string {
	for seat, l := range g.Seats {
		if l == label {
			return seat
		}
	}
	return ""
}

func play(t *testing.T, g *Game) *Result {
	t.Helper()
	r, err := g.Play(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestOutcomes(t *testing.T) {
	catchA := map[string]string{"A": "B", "B": "A", "C": "A", "D": "A", "E": "A"}
	catchC := map[string]string{"A": "C", "B": "C", "C": "A", "D": "C", "E": "C"}
	tie := map[string]string{"A": "B", "B": "A", "C": "A", "D": "B", "E": "C"}
	for _, tc := range []struct {
		name        string
		votes       map[string]string
		guess       string
		out, winner string
	}{
		{"crew wins", catchA, "sushi", "A", winnerCrew},
		{"impostor survives", catchC, "sushi", "C", winnerImpostor},
		{"impostor guesses", catchA, "Pizzas!", "A", winnerImpostor},
		{"tie", tie, "sushi", "", winnerImpostor},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, _ := newFakes(t, tc.votes, tc.guess)
			r := play(t, g)
			if r.Out != tc.out || r.Winner != tc.winner || !r.Valid {
				t.Fatalf("out %q winner %q valid %v", r.Out, r.Winner, r.Valid)
			}
			want := len(labels) * (clueRounds + talkRounds + 1)
			if tc.out == "A" {
				want++
			}
			if len(r.Turns) != want {
				t.Fatalf("%d turns, want %d", len(r.Turns), want)
			}
		})
	}
}

func TestSecretsStayPrivate(t *testing.T) {
	g, fakes := newFakes(t, map[string]string{"A": "B", "B": "A", "C": "A", "D": "A", "E": "A"}, "sushi")
	// The impostor says the word in the first talk round; until then it must not see it.
	behave, talked := fakes["A"].reply, false
	fakes["A"].reply = func(kind string) (string, error) {
		if kind == kindTalk && !talked {
			talked = true
			return answer("secret-A", "is it pizza")
		}
		return behave(kind)
	}
	play(t, g)

	said := false
	for _, c := range fakes["A"].seen {
		said = said || strings.Contains(c.prompt, "is it pizza")
		if strings.Contains(c.instructions, "pizza") || (!said && strings.Contains(c.prompt, "pizza")) {
			t.Fatalf("the impostor saw the word: %s", c.prompt)
		}
	}
	if !said {
		t.Fatal("the word was never said aloud")
	}
	for l, f := range fakes {
		if l != "A" && !strings.Contains(f.seen[0].instructions, "pizza") {
			t.Fatalf("crew %s was not told the word", l)
		}
		if !strings.Contains(f.seen[len(f.seen)-1].prompt, "secret-"+l) {
			t.Fatalf("%s does not see its own notes", l)
		}
		for _, c := range f.seen {
			for _, other := range labels {
				if other != l && strings.Contains(c.instructions+c.prompt, "secret-"+other) {
					t.Fatalf("%s saw the note of %s", l, other)
				}
			}
		}
	}
}

func TestRefusedTurnIsRetried(t *testing.T) {
	for _, tc := range []struct {
		name, kind, bad, reason string
		err                     error
	}{
		{name: "no JSON", kind: kindClue, bad: "cheesy", reason: "no JSON"},
		{name: "broken JSON", kind: kindClue, bad: `{"say": `, reason: "no valid JSON"},
		{name: "empty speech", kind: kindTalk, bad: `{"say": "  "}`, reason: "says nothing"},
		{name: "long clue", kind: kindClue, bad: `{"say": "one two three four"}`, reason: "1 to 3 words"},
		{name: "secret word", kind: kindTalk, bad: `{"say": "I love PIZZA-night"}`, reason: "secret word"},
		{name: "vote for self", kind: kindVote, bad: "self", reason: "one other player"},
		{name: "vote for nobody", kind: kindVote, bad: `{"say": "Zed"}`, reason: "one other player"},
		{name: "player error", kind: kindClue, err: errors.New("cut short"), reason: "cut short"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, fakes := newFakes(t, map[string]string{"A": "C", "B": "C", "C": "A", "D": "C", "E": "C"}, "sushi")
			if tc.bad == "self" {
				tc.bad = fmt.Sprintf(`{"say": %q}`, seatOf(g, "B"))
			}
			behave, failed := fakes["B"].reply, false
			fakes["B"].reply = func(kind string) (string, error) {
				if kind == tc.kind && !failed {
					failed = true
					return tc.bad, tc.err
				}
				return behave(kind)
			}
			r := play(t, g)
			var refused []Turn
			for _, turn := range r.Turns {
				if len(turn.Errors) > 0 {
					refused = append(refused, turn)
				}
			}
			if len(refused) != 1 || len(refused[0].Errors) != 1 || !strings.Contains(refused[0].Errors[0], tc.reason) {
				t.Fatalf("refused turns: %+v", refused)
			}
			if refused[0].Silent || len(refused[0].Usage) != 2 || !r.Valid {
				t.Fatalf("the retry was not counted: %+v", refused[0])
			}
			if !slices.ContainsFunc(fakes["B"].seen, func(c call) bool {
				return strings.Contains(c.prompt, "refused: ") && strings.Contains(c.prompt, tc.reason)
			}) {
				t.Fatal("the reason was not sent back")
			}
		})
	}
}

func TestSilentPlayerMakesGameInvalid(t *testing.T) {
	g, fakes := newFakes(t, map[string]string{"A": "B", "C": "B", "D": "B", "E": "B"}, "sushi")
	fakes["B"].reply = func(string) (string, error) { return "", errors.New("down") }
	r := play(t, g)
	if r.Valid || r.Out != "B" || r.Winner != winnerImpostor {
		t.Fatalf("valid %v out %q winner %q", r.Valid, r.Out, r.Winner)
	}
	for _, turn := range r.Turns {
		if turn.Player != "B" {
			continue
		}
		spoke := turn.Kind != kindVote
		if !turn.Silent || len(turn.Errors) != attempts || (turn.Say == silence) != spoke {
			t.Fatalf("%+v", turn)
		}
	}
}

func TestSameSeedSameGame(t *testing.T) {
	deal := func(seed uint64) string {
		players := map[string]Player{}
		for _, l := range labels {
			players[l] = &fake{}
		}
		g, err := NewGame(players, seed, nil)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprint(g.Seats, g.Order, g.Impostor, g.Word)
	}
	deals := map[string]bool{}
	for seed := range uint64(20) {
		if deal(seed) != deal(seed) {
			t.Fatalf("seed %d dealt two games", seed)
		}
		deals[deal(seed)] = true
	}
	if len(deals) < 2 {
		t.Fatal("the seed changes nothing")
	}
}

func TestEvents(t *testing.T) {
	g, _ := newFakes(t, map[string]string{"A": "B", "B": "A", "C": "A", "D": "A", "E": "A"}, "sushi")
	counts := map[EventType]int{}
	var over *Result
	g.notify = func(e Event) {
		counts[e.Type]++
		over = e.Result
	}
	r := play(t, g)
	want := map[EventType]int{TurnStarted: len(r.Turns), TurnFinished: len(r.Turns), GameOver: 1}
	if !maps.Equal(counts, want) || over != r {
		t.Fatalf("events %v, want %v", counts, want)
	}
}

func TestCancelStopsTheGame(t *testing.T) {
	g, fakes := newFakes(t, nil, "")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := g.Play(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
	for _, f := range fakes {
		if len(f.seen) != 0 {
			t.Fatal("a player was asked after cancel")
		}
	}
}
