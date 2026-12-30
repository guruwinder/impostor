// Watching a game on the terminal, saving it and showing it again.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
)

const (
	gamesDir = "games"
	voiceDir = "voice" // in gamesDir
	dim      = "2"
)

// One colour per seat, in the order of seatNames.
var seatColours = []string{"36", "33", "32", "35", "34"}

// view is how a game is shown.
type view struct {
	colour   bool
	terminal bool // show who is thinking
	noNotes  bool
	spoilers bool
	you      string // the person's seat, empty when only watching
}

const howToPlay = `
HOW TO PLAY
Four players know a secret word. The fifth, the impostor, knows only the category.
  1. Clues: everyone gives a short clue about the word, twice.
  2. Talk:  everyone says who seems to be bluffing, twice.
  3. Vote:  the player with the most votes is out. A tie puts nobody out.
The impostor wins by staying in, or by guessing the word after being voted out.
`

// hint tells the person what to do in this part of the game, or is empty.
func (s *screen) hint(t Turn) string {
	impostor := s.game.Seats[s.you] == s.game.Impostor
	switch {
	case t.Kind == kindClue && t.Round == 1 && impostor:
		return "Give a clue that could fit many words. Read the others' clues to work out the word."
	case t.Kind == kindClue && t.Round == 1:
		return "Hint that you know the word without giving it away: the impostor reads your clue too.\nFor \"pizza\", \"cheesy food\" gives it away and \"Friday box\" does not. Never say the word itself."
	case t.Kind == kindClue:
		return "One more clue each. Look for clues that are vague or only repeat what others said."
	case t.Kind == kindTalk && t.Round == 1 && impostor:
		return "Say whose clue looks wrong, and give a reason. Turn the suspicion on somebody else."
	case t.Kind == kindTalk && t.Round == 1:
		return "Say whose clue looks wrong, and why. You can also ask somebody to explain a clue."
	case t.Kind == kindTalk:
		return "Last words before the vote. Answer anybody who accused you, or push your suspect."
	case t.Kind == kindVote && impostor:
		return "Vote for the player the others already suspect."
	case t.Kind == kindVote:
		return "Vote for the player you think is the impostor. Type a name."
	}
	return ""
}

// outcome tells the person whether they won, and why.
func (s *screen) outcome(r *Result) string {
	impostor := s.name(seatFor(r.Seats, r.Impostor))
	caught, stolen := r.Out == r.Impostor, r.Winner == winnerImpostor
	if r.Seats[s.you] == r.Impostor {
		switch {
		case !caught:
			return "YOU WIN: you were not voted out."
		case stolen:
			return "YOU WIN: you were voted out, but you guessed the word."
		}
		return "YOU LOSE: you were voted out and did not guess the word."
	}
	switch {
	case !caught:
		return "YOU LOSE: " + impostor + " was the impostor and was not voted out."
	case stolen:
		return "YOU LOSE: " + impostor + " was voted out, but guessed the word."
	}
	return "YOU WIN: " + impostor + " was the impostor and was voted out."
}

// screen prints a game from the engine's events.
type screen struct {
	view
	out      io.Writer
	game     *Result // what is known from the start: seats, impostor and word
	revealed bool    // mark the impostor and show notes
	header   string
	waiting  []string // seats that are thinking
	status   int      // width of the line saying so
}

func newScreen(out io.Writer, v view, game *Result) *screen {
	s := &screen{view: v, out: out, game: game}
	seats := make([]string, 0, len(game.Seats))
	for _, seat := range slices.Sorted(maps.Keys(game.Seats)) {
		seats = append(seats, s.who(seat))
	}
	s.line("%s", strings.Join(seats, ", "))
	impostor := seatFor(game.Seats, game.Impostor)
	switch {
	case v.you != "" && v.you == impostor:
		s.line(howToPlay)
		s.line("You are %s, the IMPOSTOR. The word is a kind of %s, and only the other four know it.", s.name(v.you), clean(game.Category))
		s.line("To win: do not get voted out. If you are, you can still win by guessing the word.")
		return s
	case v.you != "":
		s.line(howToPlay)
		s.line("You are %s, and you are NOT the impostor. The secret word is %q (%s).", s.name(v.you), clean(game.Word), clean(game.Category))
		s.line("To win: work out which of the other four is bluffing, and get them voted out.")
		return s
	}
	s.line("The category is %s and the word is %q.", clean(game.Category), clean(game.Word))
	if v.spoilers {
		s.line("The impostor is %s.", s.who(impostor))
	} else {
		s.line("One of them is the impostor and does not know it. Who?")
	}
	return s
}

func (s *screen) line(format string, args ...any) {
	// A terminal that stops taking output must not end a game that is paid for.
	_, _ = fmt.Fprintf(s.out, format+"\n", args...)
}

func (s *screen) paint(code, text string) string {
	if !s.colour || code == "" {
		return text
	}
	return "\x1b[" + code + "m" + text + "\x1b[0m"
}

func (s *screen) name(seat string) string {
	code := ""
	if i := slices.Index(aiNames, seat); i >= 0 {
		code = seatColours[i%len(seatColours)]
	}
	return s.paint(code, clean(seat))
}

func (s *screen) who(seat string) string {
	label := s.game.Seats[seat]
	mark := ""
	if label == s.game.Impostor && (s.spoilers || s.revealed) {
		mark = ", IMPOSTOR"
	}
	return fmt.Sprintf("%s (%s%s)", s.name(seat), clean(label), mark)
}

// event is the engine's callback. Calls never overlap.
func (s *screen) event(e Event) {
	s.clearStatus()
	switch e.Type {
	case TurnStarted:
		s.heading(e.Turn)
		if e.Turn.Seat != s.you { // the person is asked, not waited for
			s.waiting = append(s.waiting, e.Turn.Seat)
		}
	case TurnFinished:
		s.waiting = slices.DeleteFunc(s.waiting, func(seat string) bool { return seat == e.Turn.Seat })
		s.turn(e.Turn)
	case RoundOver:
		s.turn(e.Turn)
	case GameOver:
		s.end(e.Result)
	}
	if s.terminal && len(s.waiting) > 0 {
		text := "thinking: " + strings.Join(s.waiting, ", ")
		s.status = len(text)
		_, _ = fmt.Fprint(s.out, clean(text))
	}
}

func (s *screen) clearStatus() {
	if s.status > 0 {
		_, _ = fmt.Fprint(s.out, "\r"+strings.Repeat(" ", s.status)+"\r")
		s.status = 0
	}
}

// heading prints a title when a new round starts. Only a caught impostor gets to
// guess, so the guess is where the secret comes out.
func (s *screen) heading(t Turn) {
	if t.Kind == kindOut {
		return
	}
	title := "--- " + clean(t.Kind) + " ---"
	switch {
	case t.Kind == kindGuess:
		title = s.who(t.Seat) + " is out, and was the IMPOSTOR. One guess at the word."
	case t.Round > 0:
		title = fmt.Sprintf("--- %s round %d ---", clean(t.Kind), t.Round)
	}
	if title != s.header {
		s.header = title
		s.line("\n%s", title)
		if s.you != "" && !s.revealed {
			if hint := s.hint(t); hint != "" {
				s.line("%s\n", s.paint(dim, hint))
			}
		}
	}
}

// turn prints what a seat did. Notes and refusals give the impostor away, so
// they wait for the reveal unless the viewer asked for spoilers.
func (s *screen) turn(t Turn) {
	switch {
	case t.Kind == kindOut && t.Seat == "":
		s.line("\nA tie: nobody is out.")
	case t.Kind == kindOut:
		s.line("\n%s is out, and was innocent.", s.who(t.Seat))
	case t.Kind == kindVote && t.Say == "":
		s.line("%s casts no vote", s.who(t.Seat))
	case t.Kind == kindVote:
		s.line("%s votes for %s", s.who(t.Seat), s.name(t.Say))
	case t.Kind == kindGuess && t.Say == "":
		s.line("%s makes no guess", s.who(t.Seat))
	case t.Kind == kindGuess:
		s.line("%s guesses: %s", s.who(t.Seat), clean(t.Say))
	default:
		s.line("%s: %s", s.who(t.Seat), clean(t.Say))
	}
	if s.noNotes || !(s.spoilers || s.revealed) {
		return
	}
	if t.Plan != "" {
		s.line("%s", s.paint(dim, "    note: "+clean(t.Plan)))
	}
	if n := len(t.Errors); n > 0 {
		s.line("%s", s.paint(dim, fmt.Sprintf("    %d refused or failed: %s", n, clean(t.Errors[n-1]))))
	}
}

func (s *screen) end(r *Result) {
	out := "nobody (tie)"
	if r.Out != "" {
		out = s.who(seatFor(r.Seats, r.Out))
	}
	s.line("\nOut: %s", out)
	stolen := ""
	if r.Winner == winnerImpostor && r.Out == r.Impostor {
		stolen = " (guessed the word)"
	}
	s.revealed = true
	s.line("The impostor was %s. Winner: %s%s", s.who(seatFor(r.Seats, r.Impostor)), clean(r.Winner), stolen)
	if s.you != "" {
		s.line("The word was %q.", clean(r.Word))
		s.line("\n%s", s.outcome(r))
	}
	if !r.Valid {
		s.line("This game does not count: a turn went unanswered.")
	}
	if s.spoilers || s.noNotes {
		return
	}
	s.line("\n=== Replay with notes ===")
	s.header = ""
	for _, t := range r.Turns {
		s.heading(t)
		s.turn(t)
	}
	if s.you != "" {
		s.aboutYou(r.Turns)
	}
}

// aboutYou lists the notes that name the person's seat.
func (s *screen) aboutYou(turns []Turn) {
	s.line("\n=== What they planned about you ===")
	for _, t := range turns {
		words := strings.FieldsFunc(t.Plan, func(r rune) bool { return !unicode.IsLetter(r) })
		if t.Seat != s.you && slices.Contains(words, s.you) {
			s.line("%s, %s: %s", s.who(t.Seat), clean(t.Kind), clean(t.Plan))
		}
	}
}

func seatFor(seats map[string]string, label string) string {
	for seat, l := range seats {
		if l == label {
			return seat
		}
	}
	return ""
}

// clean removes control characters, so text from a model or a file cannot drive
// the terminal.
func clean(text string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return ' '
		case unicode.IsControl(r):
			return -1
		}
		return r
	}, text)
}

// watch plays one game, prints it and saves it in dir.
func watch(ctx context.Context, players map[string]Player, seed uint64, party bool, v view, out io.Writer, dir string) error {
	g, err := NewGame(players, seed, nil)
	if err != nil {
		return err
	}
	if party {
		g.partyRules(players)
		g.Speak, dir = inSilence, filepath.Join(dir, partyDir)
	}
	return show(ctx, g, v, out, dir)
}

// show plays a dealt game on the screen and saves it in dir.
func show(ctx context.Context, g *Game, v view, out io.Writer, dir string) error {
	s := newScreen(out, v, &Result{Seats: g.Seats, Impostor: g.Seats[g.Impostor], Category: g.Category, Word: g.Word})
	g.notify = s.event
	r, err := g.Play(ctx)
	if err != nil {
		s.clearStatus()
		return err
	}
	path, err := save(dir, r)
	if err != nil {
		return err
	}
	s.line("\nSaved to %s", path)
	return nil
}

// save writes the game in one step, so no file is ever half-written.
func save(dir string, r *Result) (string, error) {
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return "", fmt.Errorf("encoding the game: %w", err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("saving the game: %w", err)
	}
	file, err := os.CreateTemp(dir, "*.tmp")
	if err != nil {
		return "", fmt.Errorf("saving the game: %w", err)
	}
	defer func() { _ = os.Remove(file.Name()) }() // already renamed when all went well
	_, err = file.Write(data)
	if err = errors.Join(err, file.Close()); err != nil {
		return "", fmt.Errorf("saving the game: %w", err)
	}
	// A replayed game has the same seed and may end within the same second.
	name := fmt.Sprintf("%s-seed%d", time.Now().Format("20060102-150405"), r.Seed)
	path := filepath.Join(dir, name+".json")
	for n := 2; ; n++ {
		if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
			break
		} else if err != nil {
			return "", fmt.Errorf("saving the game: %w", err)
		}
		path = filepath.Join(dir, fmt.Sprintf("%s-%d.json", name, n))
	}
	if err := os.Rename(file.Name(), path); err != nil {
		return "", fmt.Errorf("saving the game: %w", err)
	}
	return path, nil
}

func load(path string) (*Result, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading the game: %w", err)
	}
	r := &Result{}
	if err := json.Unmarshal(data, r); err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	if seatFor(r.Seats, r.Impostor) == "" || len(r.Turns) == 0 {
		return nil, fmt.Errorf("%s is not a saved game", path)
	}
	return r, nil
}

// replay shows a saved game again. It asks no model.
func replay(path string, v view, out io.Writer) error {
	r, err := load(path)
	if err != nil {
		return err
	}
	v.terminal = false // nobody is thinking
	s := newScreen(out, v, r)
	for _, t := range r.Turns {
		if t.Kind != kindOut {
			s.event(Event{Type: TurnStarted, Turn: t})
		}
		s.event(Event{Type: TurnFinished, Turn: t})
	}
	s.event(Event{Type: GameOver, Result: r})
	return nil
}
