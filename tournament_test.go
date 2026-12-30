package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestTournamentIsBalanced(t *testing.T) {
	dir := t.TempDir()
	l := limits{games: 25, parallel: 3, maxMicros: 1e9}
	var out bytes.Buffer
	if err := runTournament(t.Context(), schedule(labels, l.games, 7), l, playSetup(agreeable(), false), &out, dir); err != nil {
		t.Fatal(err)
	}
	games, unreadable, err := loadGames(dir)
	if err != nil || unreadable != 0 || len(games) != 25 {
		t.Fatalf("loaded %d games, %d unreadable, %v", len(games), unreadable, err)
	}
	impostor, pairs, perWord := map[string]int{}, map[string]int{}, map[string]int{}
	for _, g := range games {
		impostor[g.Impostor]++
		pairs[g.Word+"/"+g.Impostor]++
		perWord[g.Word]++
	}
	for _, label := range labels {
		if impostor[label] != 5 {
			t.Errorf("%s was the impostor %d times", label, impostor[label])
		}
	}
	if len(perWord) != 5 || len(pairs) != 25 {
		t.Errorf("words %v, %d word and impostor pairs", perWord, len(pairs))
	}
}

// agreeable players accept anything and are safe to share between games.
func agreeable() map[string]Player {
	players := map[string]Player{}
	for _, l := range labels {
		players[l] = playerFunc(func(_ context.Context, prompt string) (string, error) {
			say := "round and tasty"
			if kindOf(prompt) == kindVote {
				_, choices, _ := strings.Cut(prompt, "Vote for one of: ")
				say, _, _ = strings.Cut(choices, ",")
			}
			return `{"say": "` + say + `"}`, nil
		})
	}
	return players
}

// finished is a game where A to E sit in seat order and vote as given.
func finished(impostor, out, winner string, votes ...string) *Result {
	r := &Result{Word: "pizza", Impostor: impostor, Out: out, Winner: winner, Valid: true, Seats: map[string]string{}}
	for i, seat := range seatNames {
		r.Seats[seat] = labels[i]
	}
	for i, target := range votes {
		r.Turns = append(r.Turns, Turn{
			Kind: kindVote, Seat: seatNames[i], Player: labels[i], Say: seatFor(r.Seats, target),
			Seconds: float64(i + 1), Usage: []Usage{{CostMicros: 1000}},
		})
	}
	return r
}

func TestLeaderboardNumbers(t *testing.T) {
	// A is the impostor, gets two votes and survives. Then B is caught by all.
	first := finished("A", "C", winnerImpostor, "C", "C", "A", "C", "A")
	first.Turns[1].Errors = []string{"a clue is 1 to 3 words"}
	first.Turns = append(first.Turns, Turn{Kind: kindOut}) // a tie
	second := finished("B", "B", winnerCrew, "B", "A", "B", "B", "B")
	invalid := finished("C", "A", winnerImpostor, "B", "A", "A", "A", "A")
	invalid.Valid = false
	person := finished("D", "A", winnerImpostor, "B", "A", "A", "A", "A")
	person.Seats["Esme"] = personLabel

	dir := t.TempDir()
	for _, r := range []*Result{first, second, invalid, person} {
		if _, err := save(dir, r); err != nil {
			t.Fatal(err)
		}
	}
	games, _, err := loadGames(dir)
	if err != nil || len(games) != 4 {
		t.Fatalf("loaded %d games, %v", len(games), err)
	}

	want := map[string]standing{
		"A": {name: "A", games: 2, impostor: 1, survived: 2, impostorWins: 1, against: 2, crewVotes: 4, votes: 1, correctVotes: 1, innocentVotes: 1, turns: 2, seconds: 2, costMicros: 2000},
		"B": {name: "B", games: 2, impostor: 1, against: 4, crewVotes: 4, votes: 1, innocentVotes: 0, turns: 2, failedTurns: 1, seconds: 4, costMicros: 2000},
		"C": {name: "C", games: 2, votes: 2, correctVotes: 2, innocentVotes: 3, turns: 2, seconds: 6, costMicros: 2000},
		"D": {name: "D", games: 2, votes: 2, correctVotes: 1, turns: 2, seconds: 8, costMicros: 2000},
		"E": {name: "E", games: 2, votes: 2, correctVotes: 2, turns: 2, seconds: 10, costMicros: 2000},
	}
	got := tallyStandings([]*Result{first, second})
	if len(got) != len(want) || got[0].name != "A" {
		t.Fatalf("standings %+v", got)
	}
	for _, s := range got {
		if s != want[s.name] {
			t.Errorf("got %+v, want %+v", s, want[s.name])
		}
	}

	var out bytes.Buffer
	if err := leaderboard(dir, &out); err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{
		"Games counted: 2. Left out: 1 invalid, 1 with a person playing.",
		"Average game, over 2 games: 5s and $0.01.",
		"| A | 2 | 2 in 1 games | 100% (1 of 1 games) | 50% (2 of 4 votes) | 100% (1 of 1 votes in 1 games) | 1 in 1 games |",
		"- A won as the impostor despite votes against it: 2",
		"- C was voted out while innocent, votes against it: 3",
	} {
		if !strings.Contains(out.String(), line) {
			t.Errorf("missing %q in:\n%s", line, out.String())
		}
	}
	saved, err := os.ReadFile(filepath.Join(dir, "leaderboard.md"))
	if err != nil || !strings.HasSuffix(out.String(), string(saved)) {
		t.Errorf("saved leaderboard differs, %v", err)
	}
}

func TestTournamentLimits(t *testing.T) {
	var mu sync.Mutex
	running, most, started := 0, 0, 0
	play := func(_ context.Context, s setup, spend func(int64)) (*Result, error) {
		mu.Lock()
		running++
		started++
		most = max(most, running)
		mu.Unlock()
		time.Sleep(5 * time.Millisecond)
		spend(100)
		mu.Lock()
		running--
		mu.Unlock()
		return finished(s.impostor, "", winnerImpostor), nil
	}
	run := func(l limits) string {
		t.Helper()
		running, most, started = 0, 0, 0
		var out bytes.Buffer
		if err := runTournament(t.Context(), schedule(labels, l.games, 1), l, play, &out, t.TempDir()); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}

	run(limits{games: 10, parallel: 3, maxMicros: 1e9})
	if most != 3 || started != 10 {
		t.Errorf("%d at once, %d started", most, started)
	}
	out := run(limits{games: 10, parallel: 1, maxMicros: 250})
	if most != 1 || started != 3 || !strings.Contains(out, "7 games were not started") {
		t.Errorf("%d at once, %d started:\n%s", most, started, out)
	}
}

func TestInvalidGamesAreReplayed(t *testing.T) {
	var seen []setup
	play := func(_ context.Context, s setup, _ func(int64)) (*Result, error) {
		seen = append(seen, s)
		r := finished(s.impostor, "", winnerImpostor, "A")
		r.Valid = false
		return r, nil
	}
	dir := t.TempDir()
	setups := schedule(labels, 5, 1)[:1]
	if err := runTournament(t.Context(), setups, limits{parallel: 1, maxMicros: 1}, play, &bytes.Buffer{}, dir); err != nil {
		t.Fatal(err)
	}
	games, _, err := loadGames(dir)
	if err != nil || len(games) != 3 || len(seen) != 3 || seen[2] != setups[0] {
		t.Fatalf("saved %d, played %v, %v", len(games), seen, err)
	}

	calls := 0
	fail := func(context.Context, setup, func(int64)) (*Result, error) { calls++; return nil, errStop }
	err = runTournament(t.Context(), schedule(labels, 5, 1), limits{parallel: 1, maxMicros: 1}, fail, &bytes.Buffer{}, dir)
	if !errors.Is(err, errStop) || calls != 1 {
		t.Fatalf("%d calls, %v", calls, err)
	}
}

func TestTournamentArguments(t *testing.T) {
	good := limits{games: 5, parallel: 3, maxMicros: 1}
	if err := good.check(len(models)); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []limits{{7, 3, 1}, {0, 3, 1}, {5*len(words) + 5, 3, 1}, {5, 0, 1}, {5, 3, 0}} {
		if bad.check(len(models)) == nil {
			t.Errorf("%+v was accepted", bad)
		}
	}
}

// The browser's game, played by the models alone.
func TestPartyWithoutPeople(t *testing.T) {
	players := map[string]Player{}
	for label := range aiTargets {
		players[label] = playerFunc(func(_ context.Context, prompt string) (string, error) {
			say := "hm, no idea"
			if _, choices, vote := strings.Cut(prompt, "Vote for one of: "); vote {
				say, _, _ = strings.Cut(choices, ",")
			}
			return `{"say": "` + say + `"}`, nil
		})
	}
	l := limits{games: len(aiTargets), parallel: 4, maxMicros: 1e9}
	root := t.TempDir()
	var out bytes.Buffer
	if err := tournament(t.Context(), players, l, 7, true, &out, root); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(out.String(), "| 8 | "); n != len(aiTargets) {
		t.Errorf("not one row for each model:\n%s", out.String())
	}
	games, _, err := loadGames(filepath.Join(root, partyDir))
	if err != nil || len(games) != l.games {
		t.Fatalf("%d games, %v", len(games), err)
	}
	for _, g := range games {
		if len(g.Seats) != len(aiNames) || !g.Valid {
			t.Errorf("seats %v, valid %v", g.Seats, g.Valid)
		}
		if err := replay(g.path, view{}, &out); err != nil {
			t.Error(err)
		}
	}
	if !strings.Contains(out.String(), "is out, and was innocent.") {
		t.Error("the replay does not say who went out")
	}
	if others, _, err := loadGames(root); err != nil || len(others) != 0 {
		t.Errorf("mixed with games of other rules: %d, %v", len(others), err)
	}
}
