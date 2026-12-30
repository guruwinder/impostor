// Many games in a row, and the leaderboard built from saved ones.
package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	replays = 2 // of an invalid game
	// usualCostMicros is a rough guess, for when nothing is saved yet.
	usualCostMicros = 250_000
)

type limits struct {
	games     int
	parallel  int
	maxMicros int64
}

func (l limits) check(models int) error {
	switch {
	case l.games < 1 || l.games%models != 0:
		return fmt.Errorf("--games must be a multiple of %d, so every model is the impostor equally often", models)
	case l.games > models*len(words):
		return fmt.Errorf("--games can be at most %d: each set of %d needs a new word", models*len(words), models)
	case l.parallel < 1:
		return errors.New("--parallel must be at least 1")
	case l.maxMicros <= 0:
		return errors.New("--max-cost must be more than 0")
	}
	return nil
}

// setup is what a tournament fixes about one game.
type setup struct {
	seed     uint64 // deals the seats and order
	secret   secret
	impostor string // player
}

// schedule gives each set of games one new word, with every player the impostor once.
func schedule(labels []string, games int, seed uint64) []setup {
	order := rand.New(rand.NewPCG(seed, 2)).Perm(len(words))
	setups := make([]setup, games)
	for i := range setups {
		setups[i] = setup{seed: seed + uint64(i), secret: words[order[i/len(labels)]], impostor: labels[i%len(labels)]}
	}
	return setups
}

// playFunc plays one game, reporting what each turn cost as it goes.
type playFunc func(ctx context.Context, s setup, spend func(micros int64)) (*Result, error)

func playSetup(players map[string]Player, party bool) playFunc {
	return func(ctx context.Context, s setup, spend func(int64)) (*Result, error) {
		g, err := NewGame(players, s.seed, func(e Event) {
			if e.Type == TurnFinished {
				spend(cost(e.Turn))
			}
			if e.Type == GameOver {
				spend(sum(e.Result.Discarded))
			}
		})
		if err != nil {
			return nil, err
		}
		g.Category, g.Word, g.Impostor = s.secret.category, s.secret.word, seatFor(g.Seats, s.impostor)
		if party {
			g.partyRules(players)
			g.Speak = inSilence
		}
		return g.Play(ctx)
	}
}

// runTournament plays the setups, l.parallel at a time, and saves every game in
// dir. No game starts once the cost limit is reached.
func runTournament(ctx context.Context, setups []setup, l limits, play playFunc, out io.Writer, dir string) error {
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)

	var mu sync.Mutex // guards spent, out and skipped
	var spent int64
	skipped := 0
	say := func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		// As in watch, a lost terminal must not end games that are paid for.
		_, _ = fmt.Fprintf(out, format+"\n", args...)
	}
	spend := func(micros int64) {
		mu.Lock()
		defer mu.Unlock()
		spent += micros
	}
	over := func() bool {
		mu.Lock()
		defer mu.Unlock()
		return spent >= l.maxMicros
	}

	game := func(number int, s setup) {
		for try := 0; try <= replays; try++ {
			if ctx.Err() != nil || (try > 0 && over()) {
				return
			}
			r, err := play(ctx, s, spend)
			if err == nil {
				_, err = save(dir, r)
			}
			if err != nil {
				stop(err) // the other games would fail the same way
				return
			}
			verdict := r.Winner + " won"
			if !r.Valid {
				verdict = "invalid, a turn went unanswered"
			}
			say("game %d of %d: the word was %q, %s was the impostor: %s ($%.2f, %.0fs)",
				number, len(setups), r.Word, r.Impostor, verdict, dollars(gameCost(r)), gameSeconds(r))
			if r.Valid {
				return
			}
		}
	}

	started := time.Now()
	free := make(chan struct{}, l.parallel)
	var wg sync.WaitGroup
	for i, s := range setups {
		free <- struct{}{}
		if ctx.Err() != nil || over() {
			skipped = len(setups) - i
			break
		}
		wg.Go(func() {
			defer func() { <-free }()
			game(i+1, s)
		})
	}
	wg.Wait()

	if skipped > 0 && ctx.Err() == nil {
		say("The cost limit of $%.2f was reached: %d games were not started, so the sets are not all complete.",
			dollars(l.maxMicros), skipped)
	}
	say("Spent $%.2f in %.0fs. Games are in %s", dollars(spent), time.Since(started).Seconds(), dir)
	if ctx.Err() != nil {
		return fmt.Errorf("tournament stopped: %w", context.Cause(ctx))
	}
	return nil
}

// tournament prints an estimate, plays the games and prints their leaderboard.
func tournament(ctx context.Context, players map[string]Player, l limits, seed uint64, party bool, out io.Writer, root string) error {
	if party {
		root = filepath.Join(root, partyDir) // the rules differ, so the numbers do not compare
	}
	estimate, from := int64(usualCostMicros), "a rough guess"
	saved, _, err := loadGames(root)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	var total, n int64
	for _, g := range saved {
		if g.Valid && !hasPerson(g.Result) && gameCost(g.Result) > 0 {
			total, n = total+gameCost(g.Result), n+1
		}
	}
	if n > 0 {
		estimate, from = total/n, fmt.Sprintf("the average of %d saved games", n)
	}
	if _, err := fmt.Fprintf(out, "%d games, %d at a time. Estimated cost $%.2f, from %s. No game starts after $%.2f; games already running may go slightly over.\n",
		l.games, l.parallel, dollars(estimate*int64(l.games)), from, dollars(l.maxMicros)); err != nil {
		return fmt.Errorf("printing: %w", err)
	}

	dir := filepath.Join(root, time.Now().Format("20060102-150405")+"-tournament")
	setups := schedule(slices.Sorted(maps.Keys(players)), l.games, seed)
	err = runTournament(ctx, setups, l, playSetup(players, party), out, dir)
	if _, statErr := os.Stat(dir); statErr != nil {
		return err // no game finished
	}
	return errors.Join(err, leaderboard(dir, out))
}

type savedGame struct {
	*Result
	path string
}

// loadGames reads every saved game under dir, and counts the files that are not one.
func loadGames(dir string) (games []savedGame, unreadable int, err error) {
	err = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.IsDir() && path != dir && (entry.Name() == voiceDir || entry.Name() == partyDir) {
			return fs.SkipDir // played under other rules
		}
		if err != nil || entry.IsDir() || filepath.Ext(path) != ".json" {
			return err
		}
		if r, err := load(path); err != nil {
			unreadable++
		} else {
			games = append(games, savedGame{r, path})
		}
		return nil
	})
	if err != nil {
		return nil, 0, fmt.Errorf("reading saved games: %w", err)
	}
	return games, unreadable, nil
}

// leaderboard prints the leaderboard of the games under dir and saves it there.
func leaderboard(dir string, out io.Writer) error {
	games, unreadable, err := loadGames(dir)
	if err != nil {
		return err
	}
	if len(games) == 0 {
		return fmt.Errorf("no saved games in %s", dir)
	}
	text := report(games)
	if unreadable > 0 {
		text += fmt.Sprintf("\nFiles that are not a saved game: %d\n", unreadable)
	}
	if err := os.WriteFile(filepath.Join(dir, "leaderboard.md"), []byte(text), 0o644); err != nil {
		return fmt.Errorf("saving the leaderboard: %w", err)
	}
	if _, err := fmt.Fprint(out, "\n"+text); err != nil {
		return fmt.Errorf("printing: %w", err)
	}
	return nil
}

// standing is one model's numbers.
type standing struct {
	name                   string
	games                  int
	impostor, impostorWins int
	survived               int // votes, as impostor
	votes, correctVotes    int // as crew
	innocentVotes          int // received as crew
	against, crewVotes     int // as impostor: the crew's votes, and how many were right
	turns, failedTurns     int
	seconds                float64
	costMicros             int64
}

func tallyStandings(games []*Result) []standing {
	by := map[string]*standing{}
	of := func(name string) *standing {
		if by[name] == nil {
			by[name] = &standing{name: name}
		}
		return by[name]
	}
	for _, r := range games {
		for _, label := range r.Seats {
			of(label).games++
		}
		of(r.Impostor).impostor++
		if r.Out != r.Impostor {
			of(r.Impostor).survived++ // the last vote
		}
		if r.Winner == winnerImpostor {
			of(r.Impostor).impostorWins++
		}
		for _, t := range r.Turns {
			if t.Kind == kindOut {
				of(r.Impostor).survived++ // a vote, and the game went on
				continue                  // nobody's turn, and on a tie nobody's name
			}
			s := of(t.Player)
			s.turns++
			s.seconds += t.Seconds
			s.costMicros += cost(t)
			if len(t.Errors) > 0 {
				s.failedTurns++
			}
			if t.Kind != kindVote || t.Say == "" {
				continue
			}
			target := r.Seats[t.Say]
			if target != r.Impostor {
				of(target).innocentVotes++
			}
			if t.Player != r.Impostor {
				s.votes++
				of(r.Impostor).crewVotes++
				if target == r.Impostor {
					of(r.Impostor).against++
					s.correctVotes++
				}
			}
		}
	}
	all := make([]standing, 0, len(by))
	for _, s := range by {
		all = append(all, *s)
	}
	slices.SortFunc(all, func(a, b standing) int {
		return cmp.Or(
			cmp.Compare(ratio(b.survived, b.impostor), ratio(a.survived, a.impostor)),
			cmp.Compare(ratio(b.impostorWins, b.impostor), ratio(a.impostorWins, a.impostor)),
			cmp.Compare(ratio(b.correctVotes, b.votes), ratio(a.correctVotes, a.votes)),
			cmp.Compare(a.name, b.name))
	})
	return all
}

// report is the leaderboard as Markdown. Invalid games and games with a person
// are only counted: their numbers do not compare.
func report(games []savedGame) string {
	var counted []*Result
	var quotes []string
	invalid, person := 0, 0
	var micros int64
	seconds := 0.0
	for _, g := range games {
		switch {
		case hasPerson(g.Result):
			person++
			continue
		case !g.Valid:
			invalid++
			continue
		}
		counted = append(counted, g.Result)
		micros += gameCost(g.Result)
		seconds += gameSeconds(g.Result)

		received := map[string]int{}
		for _, t := range g.Turns {
			if t.Kind == kindVote && t.Say != "" {
				received[g.Seats[t.Say]]++
			}
		}
		where := fmt.Sprintf("(word %q, %s)", clean(g.Word), g.path)
		if n := received[g.Impostor]; g.Winner == winnerImpostor && n > 0 {
			quotes = append(quotes, fmt.Sprintf("- %s won as the impostor despite votes against it: %d %s", clean(g.Impostor), n, where))
		}
		if g.Out != "" && g.Out != g.Impostor {
			quotes = append(quotes, fmt.Sprintf("- %s was voted out while innocent, votes against it: %d %s", clean(g.Out), received[g.Out], where))
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "# Impostor leaderboard\n\nGames counted: %d. Left out: %d invalid, %d with a person playing.\n", len(counted), invalid, person)
	if len(counted) == 0 {
		return b.String()
	}
	fmt.Fprintf(&b, "Average game, over %d games: %.0fs and $%.2f.\n\n", len(counted), seconds/float64(len(counted)), dollars(micros)/float64(len(counted)))
	b.WriteString("| Model | Games | Votes survived as impostor | Impostor win rate | Votes that found it as impostor | Correct vote rate | Votes received while innocent | Failed turns | Seconds per turn | Cost per game |\n")
	b.WriteString("|---|---|---|---|---|---|---|---|---|---|\n")
	for _, s := range tallyStandings(counted) {
		crew := s.games - s.impostor
		fmt.Fprintf(&b, "| %s | %d | %d in %d games | %s | %s | %s | %d in %d games | %d of %d turns in %d games | %.1f (%d games) | $%.3f (%d games) |\n",
			clean(s.name), s.games, s.survived, s.impostor,
			percent(s.impostorWins, s.impostor, fmt.Sprintf("%d of %d games", s.impostorWins, s.impostor)),
			percent(s.against, s.crewVotes, fmt.Sprintf("%d of %d votes", s.against, s.crewVotes)),
			percent(s.correctVotes, s.votes, fmt.Sprintf("%d of %d votes in %d games", s.correctVotes, s.votes, crew)),
			s.innocentVotes, crew,
			s.failedTurns, s.turns, s.games,
			s.seconds/float64(max(s.turns, 1)), s.games,
			dollars(s.costMicros)/float64(s.games), s.games)
	}
	b.WriteString("\nA failed turn had at least one answer refused or lost before one was accepted.\n")
	if len(quotes) > 0 {
		fmt.Fprintf(&b, "\n## Candidates for quotes\n\n%s\n", strings.Join(quotes, "\n"))
	}
	return b.String()
}

func ratio(n, of int) float64 {
	return float64(n) / float64(max(of, 1))
}

func percent(n, of int, detail string) string {
	if of == 0 {
		return "- (0 games)"
	}
	return fmt.Sprintf("%.0f%% (%s)", 100*ratio(n, of), detail)
}

func hasPerson(r *Result) bool {
	return seatFor(r.Seats, personLabel) != ""
}

// cost includes the refused attempts.
func cost(t Turn) int64 { return sum(t.Usage) }

func sum(usage []Usage) (micros int64) {
	for _, u := range usage {
		micros += u.CostMicros
	}
	return micros
}

func gameCost(r *Result) (micros int64) {
	for _, t := range r.Turns {
		micros += cost(t)
	}
	return micros + sum(r.Discarded)
}

// gameSeconds is how long a game waited: turns come one by one, votes at once.
func gameSeconds(r *Result) float64 {
	total, vote := 0.0, 0.0
	for _, t := range r.Turns {
		if t.Kind == kindVote {
			vote = max(vote, t.Seconds)
		} else {
			total += t.Seconds
		}
	}
	return total + vote
}

func dollars(micros int64) float64 {
	return float64(micros) / 1e6
}
