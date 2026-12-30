package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type playerFunc func(ctx context.Context, prompt string) (string, error)

func (f playerFunc) Person() *Human { return nil }

func (f playerFunc) Ask(ctx context.Context, _, prompt string) (string, Usage, error) {
	text, err := f(ctx, prompt)
	return text, Usage{}, err
}

// table seats five players who each vote for the first name offered. The first
// clue asked of each is refused once, and every text carries escape codes.
func table() map[string]Player {
	players := map[string]Player{}
	for _, l := range labels {
		refused := false
		players[l] = playerFunc(func(_ context.Context, prompt string) (string, error) {
			say := `\u001b[31mround\u009b and tasty`
			switch kindOf(prompt) {
			case kindClue:
				if !refused {
					refused = true
					return "", errors.New("cut short \x1b[2J")
				}
			case kindVote:
				_, choices, _ := strings.Cut(prompt, "Vote for one of: ")
				say, _, _ = strings.Cut(choices, ",")
			}
			return `{"plan": "secret-note\u001b]0;x\u0007", "say": "` + say + `"}`, nil
		})
	}
	return players
}

// watched plays a game and returns what was printed and where it was saved.
func watched(t *testing.T, seed uint64, v view) (string, string) {
	t.Helper()
	dir := t.TempDir()
	var out bytes.Buffer
	if err := watch(t.Context(), table(), seed, false, v, &out, dir); err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(dir, "*"))
	if err != nil || len(files) != 1 {
		t.Fatalf("saved %v, %v", files, err)
	}
	printed, _, _ := strings.Cut(out.String(), "\nSaved to ")
	return printed, files[0]
}

func TestNothingGivesTheImpostorAwayEarly(t *testing.T) {
	caught, escaped := false, false
	for seed := range uint64(30) {
		printed, _ := watched(t, seed, view{})
		reveal := strings.Index(printed, "The impostor was")
		if guess := strings.Index(printed, "is out, and was the IMPOSTOR"); guess >= 0 && guess < reveal {
			// A caught impostor is revealed by the line announcing the guess.
			reveal = strings.LastIndex(printed[:guess], "\n")
			caught = true
		} else {
			escaped = true
		}
		before := printed[:reveal]
		for _, leak := range []string{"IMPOSTOR", "The impostor was", "secret-note", "refused"} {
			if strings.Contains(before, leak) {
				t.Fatalf("seed %d shows %q before the reveal:\n%s", seed, leak, before)
			}
		}
		if !strings.Contains(printed[reveal:], "note: secret-note") {
			t.Fatalf("seed %d has no replay with notes:\n%s", seed, printed)
		}
	}
	if !caught || !escaped {
		t.Fatalf("caught %v escaped %v: both ways to the reveal must be tried", caught, escaped)
	}
}

func TestNotesFlags(t *testing.T) {
	if printed, _ := watched(t, 1, view{noNotes: true}); strings.Contains(printed, "secret-note") {
		t.Errorf("--no-notes shows notes:\n%s", printed)
	}
	printed, _ := watched(t, 1, view{spoilers: true})
	before, _, _ := strings.Cut(printed, "The impostor was")
	if !strings.Contains(before, "secret-note") || !strings.Contains(before, "IMPOSTOR") || strings.Contains(printed, "Replay with") {
		t.Errorf("--spoilers:\n%s", printed)
	}
}

func TestReplayShowsTheSameGame(t *testing.T) {
	for _, v := range []view{{}, {spoilers: true}} {
		printed, file := watched(t, 2, v)
		var out bytes.Buffer
		if err := replay(file, v, &out); err != nil {
			t.Fatal(err)
		}
		// Votes are printed as they arrive, so only their order may differ.
		lines := func(text string) []string {
			return slices.Sorted(slices.Values(strings.Split(strings.TrimSuffix(text, "\n"), "\n")))
		}
		if !slices.Equal(lines(printed), lines(out.String())) {
			t.Errorf("watched:\n%s\nreplayed:\n%s", printed, out.String())
		}
	}
}

func TestEscapeCodes(t *testing.T) {
	plainText, file := watched(t, 3, view{spoilers: true})
	if strings.ContainsAny(plainText, "\x1b\x07\u009b\r") || !strings.Contains(plainText, "[31mround and tasty") {
		t.Errorf("piped output has control characters:\n%q", plainText)
	}
	var out bytes.Buffer
	if err := replay(file, view{colour: true, spoilers: true}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "\x1b[2m") || strings.Contains(out.String(), "\x1b[31m") {
		t.Errorf("colour output:\n%q", out.String())
	}
}

func TestInterruptSavesNothing(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	players := map[string]Player{}
	for _, l := range labels {
		players[l] = playerFunc(func(ctx context.Context, _ string) (string, error) {
			cancel()
			<-ctx.Done()
			return "", ctx.Err()
		})
	}
	dir := t.TempDir()
	var out bytes.Buffer
	started := time.Now()
	err := watch(ctx, players, 1, false, view{terminal: true}, &out, dir)
	if !errors.Is(err, context.Canceled) || time.Since(started) > 2*time.Second {
		t.Fatalf("err %v after %v", err, time.Since(started))
	}
	if !strings.Contains(out.String(), "thinking: ") || !strings.HasSuffix(out.String(), " \r") {
		t.Errorf("the thinking line was not shown and cleared: %q", out.String())
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Errorf("saved %v, %v", files, err)
	}
}

func TestLoadRefusesOtherFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.json")
	if err := os.WriteFile(path, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := load(path); err == nil {
		t.Error("an empty object was taken for a game")
	}
}
