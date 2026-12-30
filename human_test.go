package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"
)

// robots are five models that all vote for the first name offered and whose
// notes name every seat. seen collects everything they were shown.
func robots(seen *[]string) map[string]Player {
	players := map[string]Player{}
	shown := make(chan []string, 1) // votes run at once
	shown <- nil
	for _, l := range labels {
		players[l] = &recorder{func(instructions, prompt string) string {
			all := <-shown
			all = append(all, instructions, prompt)
			*seen = all
			shown <- all
			say := "round and tasty"
			if kindOf(prompt) == kindVote {
				_, choices, _ := strings.Cut(prompt, "Vote for one of: ")
				say, _, _ = strings.Cut(choices, ",")
			}
			return `{"plan": "watch Ada, Bruno, Cleo, Dev and Esme", "say": "` + say + `"}`
		}}
	}
	return players
}

type recorder struct {
	reply func(instructions, prompt string) string
}

func (r *recorder) Ask(_ context.Context, instructions, prompt string) (string, Usage, error) {
	return r.reply(instructions, prompt), Usage{}, nil
}

func (r *recorder) Person() *Human { return nil }

// script answers every request of a game: two clues, two talks, a vote and, if
// caught, a guess. Ada or Bruno is always somebody else.
const script = "soft\nwarm\nhm\nno idea\nAda\nBruno\nsushi\nsushi\n"

// joined plays a game as a person typing input, and returns the screen and the
// saved game.
func joined(t *testing.T, players map[string]Player, seed uint64, role, input string) (string, *Result) {
	t.Helper()
	dir := t.TempDir()
	var out bytes.Buffer
	if err := playAs(t.Context(), players, seed, role, view{}, strings.NewReader(input), &out, dir); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	files, err := filepath.Glob(filepath.Join(dir, "*"))
	if err != nil || len(files) != 1 {
		t.Fatalf("saved %v, %v", files, err)
	}
	r, err := load(files[0])
	if err != nil {
		t.Fatal(err)
	}
	return out.String(), r
}

func TestPersonPlaysBothRoles(t *testing.T) {
	for _, role := range []string{winnerCrew, winnerImpostor} {
		for seed := range uint64(10) {
			var seen []string
			printed, r := joined(t, robots(&seen), seed, role, script)
			if len(r.Seats) != len(seatNames) || seatFor(r.Seats, personLabel) == "" || !r.Valid {
				t.Fatalf("seats %v valid %v", r.Seats, r.Valid)
			}
			if (r.Impostor == personLabel) != (role == winnerImpostor) {
				t.Fatalf("asked to be %s, impostor is %s", role, r.Impostor)
			}
			_, after, over := strings.Cut(printed, "The impostor was")
			if !over || !strings.Contains(after, "note: watch") || !strings.Contains(after, "planned about you ===\n") {
				t.Fatalf("no reveal:\n%s", printed)
			}
			if won := (r.Winner == winnerImpostor) == (role == winnerImpostor); strings.Contains(printed, "YOU WIN") != won || strings.Contains(printed, "YOU LOSE") == won {
				t.Fatalf("winner %s, playing as %s:\n%s", r.Winner, role, printed)
			}
			// The impostor is told the word only once it is over.
			before, _, _ := strings.Cut(printed, "\nOut: ")
			if role == winnerImpostor && strings.Contains(before, r.Word) {
				t.Fatalf("the impostor saw %q:\n%s", r.Word, before)
			}
			if strings.Contains(before, "note:") || strings.Contains(before, "watch Ada") {
				t.Fatalf("notes before the end:\n%s", before)
			}
			// The models are not told that a person is playing.
			for _, text := range seen {
				if low := strings.ToLower(text); strings.Contains(low, "human") || strings.Contains(low, "person") || strings.Contains(text, "(You") {
					t.Fatalf("a model was told about the person: %s", text)
				}
			}
		}
	}
}

func TestPersonVotesBeforeSeeingVotes(t *testing.T) {
	var seen []string
	printed, _ := joined(t, robots(&seen), 1, winnerCrew, script)
	_, ballots, _ := strings.Cut(printed, "--- vote ---\n")
	if before, _, asked := strings.Cut(ballots, "> "); !asked || strings.Contains(before, "votes for") {
		t.Errorf("a vote was shown first:\n%s", ballots)
	}
}

func TestPersonIsAskedAgain(t *testing.T) {
	var seen []string
	g, err := seatPerson(robots(&seen), 4, winnerCrew, newPerson(strings.NewReader(""), io.Discard))
	if err != nil {
		t.Fatal(err)
	}
	// More refusals than a model is allowed.
	bad := "one two three four\nmy " + g.Word + "\n\none two three four\n"
	printed, r := joined(t, robots(&seen), 4, winnerCrew, bad+script)
	for _, reason := range []string{"a clue is 1 to 3 words", "you said the secret word", "says nothing"} {
		if !strings.Contains(printed, "That does not count: ") || !strings.Contains(printed, reason) {
			t.Errorf("no %q:\n%s", reason, printed)
		}
	}
	for _, turn := range r.Turns {
		if turn.Player == personLabel {
			if len(turn.Errors) != 4 || turn.Say != "soft" || turn.Silent {
				t.Errorf("first clue: %+v", turn)
			}
			break
		}
	}
}

func TestInputEndingStopsTheGame(t *testing.T) {
	var seen []string
	dir := t.TempDir()
	err := playAs(t.Context(), robots(&seen), 1, "", view{}, strings.NewReader("soft\n"), io.Discard, dir)
	if !errors.Is(err, errStop) {
		t.Fatalf("err %v", err)
	}
	if files, _ := filepath.Glob(filepath.Join(dir, "*")); len(files) != 0 {
		t.Errorf("saved %v", files)
	}
}

func TestInterruptWhileTyping(t *testing.T) {
	in, typing := io.Pipe()
	defer func() { _ = typing.Close() }()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	p := newPerson(in, io.Discard)
	if _, _, err := p.Ask(ctx, "", ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
}
