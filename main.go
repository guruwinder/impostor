// Command impostor is a word game where one of five AI models is lying.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"math/rand/v2"
	"os"
	"os/signal"
	"time"
)

const usage = `usage:
  impostor check
  impostor serve [--addr localhost:8080] [--max-games N]
  impostor watch [--party] [--seed N] [--no-notes] [--spoilers]
  impostor play [--as impostor|crew]
  impostor replay [--no-notes] [--spoilers] <file>
  impostor tournament [--party] [--games N] [--parallel P] [--max-cost USD]
  impostor leaderboard <folder>`

var errUsage = errors.New(usage)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	context.AfterFunc(ctx, func() {
		// A connection still being opened may not notice the cancel. Saving is
		// atomic, so leaving now loses nothing.
		grace := 1500 * time.Millisecond
		if len(os.Args) > 1 && os.Args[1] == "serve" {
			grace = 20 * time.Second // to take the AI players off the call
		}
		time.Sleep(grace)
		os.Exit(130)
	})
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "impostor:", err)
		if errors.Is(err, errUsage) {
			os.Exit(2)
		}
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errUsage
	}
	info, err := os.Stdout.Stat()
	v := view{terminal: err == nil && info.Mode()&os.ModeCharDevice != 0}
	v.colour = v.terminal && os.Getenv("NO_COLOR") == ""

	command := args[0]
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	var seed uint64
	var role string
	var l limits
	var maxCost float64
	var addr string
	var maxGames int
	var party bool
	if command == "serve" {
		flags.StringVar(&addr, "addr", "localhost:8080", "where to serve the page")
		flags.IntVar(&maxGames, "max-games", 30, "start no more voice games than this, in all rooms together")
	}
	if command == "tournament" {
		flags.IntVar(&l.games, "games", 0, "how many games, a multiple of the number of models (default one each)")
		flags.IntVar(&l.parallel, "parallel", 3, "games at once")
		flags.Float64Var(&maxCost, "max-cost", 2, "start no new game after spending this many dollars")
	}
	if command == "watch" || command == "tournament" {
		flags.BoolVar(&party, "party", false, "play the game of the browser: eight players, an open argument, several votes")
	}
	if command == "play" {
		flags.StringVar(&role, "as", "", "your role: impostor or crew (random if not set)")
	}
	if command == "watch" {
		flags.Uint64Var(&seed, "seed", rand.Uint64N(1_000_000), "deals the seats, order, impostor and word")
	}
	if command == "watch" || command == "replay" {
		flags.BoolVar(&v.noNotes, "no-notes", false, "never show the players' notes")
		flags.BoolVar(&v.spoilers, "spoilers", false, "show the impostor and the notes from the start")
	}
	if err := flags.Parse(args[1:]); err != nil {
		return fmt.Errorf("%w\n%w", err, errUsage)
	}

	if role != "" && role != winnerImpostor && role != winnerCrew {
		return fmt.Errorf("--as is %s or %s\n%w", winnerImpostor, winnerCrew, errUsage)
	}

	if command == "tournament" {
		l.maxMicros = int64(maxCost * 1e6)
		count := len(models)
		if party {
			count = len(aiTargets)
		}
		if l.games == 0 {
			l.games = count
		}
		if err := l.check(count); err != nil {
			return fmt.Errorf("%w\n%w", err, errUsage)
		}
	}

	switch {
	case command == "serve" && flags.NArg() == 0:
		return serve(ctx, addr, maxGames, os.Stdout)
	case command == "leaderboard" && flags.NArg() == 1:
		return leaderboard(flags.Arg(0), os.Stdout)
	case command == "replay" && flags.NArg() == 1:
		return replay(flags.Arg(0), v, os.Stdout)
	case (command == "check" || command == "watch" || command == "play" || command == "tournament") && flags.NArg() == 0:
		deal := newPlayers
		if party {
			deal = partyPlayers
		}
		players, err := deal()
		if err != nil {
			return err
		}
		switch command {
		case "check":
			return checkPlayers(ctx, players, os.Stdout)
		case "tournament":
			return tournament(ctx, players, l, rand.Uint64N(1_000_000), party, os.Stdout, gamesDir)
		case "play":
			return playAs(ctx, players, rand.Uint64N(1_000_000), role, v, os.Stdin, os.Stdout, gamesDir)
		}
		return watch(ctx, players, seed, party, v, os.Stdout, gamesDir)
	}
	return errUsage
}
