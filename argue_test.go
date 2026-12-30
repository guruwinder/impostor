package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// table is a voice game of scripted models and people. Every seat's line comes
// from its script, and everything shown and said is recorded.
type voiceTable struct {
	stranger string   // what somebody who is not told the word guesses
	leaks    []string // questions to them that hold the word
	*Game
	mu      sync.Mutex
	seen    map[string][]string // by label
	said    []string            // "seat: line", as spoken aloud or by a person
	reply   func(seat, kind, prompt string) (string, error)
	overs   []Event
	onSpeak func(ctx context.Context, seat, line string)
}

type seated struct {
	table *voiceTable
	label string
	human *Human // nil for a model
}

func (s *seated) Person() *Human { return s.human }

func (s *seated) Ask(_ context.Context, instructions, prompt string) (string, Usage, error) {
	t := s.table
	t.mu.Lock()
	defer t.mu.Unlock()
	if strings.HasPrefix(prompt, "Party game.") { // is this clue too obvious?
		if strings.Contains(prompt, t.Word) {
			t.leaks = append(t.leaks, prompt)
		}
		return fmt.Sprintf(`{"say": %q}`, t.stranger), Usage{CostMicros: 1}, nil
	}
	seat := seatFor(t.Seats, s.label)
	kind := kindOf(prompt)
	if strings.Contains(prompt, "you have the floor") {
		kind = kindTalk
	}
	if s.human != nil {
		kind = s.human.Kind // people ignore the prompts
	} else {
		t.seen[s.label] = append(t.seen[s.label], instructions+"\n"+prompt)
	}
	line, err := t.reply(seat, kind, prompt)
	if err != nil {
		return "", Usage{}, err
	}
	if s.human != nil && kind == kindTalk {
		t.said = append(t.said, seat+": "+line)
	}
	data, err := json.Marshal(map[string]string{"plan": "secret-" + s.label, "say": line})
	return string(data), Usage{CostMicros: 1}, err
}

// newVoiceTable seats models labelled M0, M1 and so on, and a person for each name.
func newVoiceTable(t *testing.T, models int, people ...string) *voiceTable {
	t.Helper()
	tb := &voiceTable{seen: map[string][]string{}}
	players := map[string]Player{}
	for i := range models {
		label := fmt.Sprintf("M%d", i)
		players[label] = &seated{table: tb, label: label}
	}
	for _, name := range people {
		players[name] = &seated{table: tb, label: name, human: &Human{Name: name}}
	}
	g, err := NewGame(players, 3, func(e Event) { tb.overs = append(tb.overs, e) })
	if err != nil {
		t.Fatal(err)
	}
	tb.Game, g.Category, g.Word = g, "food", "pizza"
	g.Speak = func(ctx context.Context, seat, line string) {
		tb.mu.Lock()
		if tb.onSpeak != nil {
			tb.mu.Unlock()
			tb.onSpeak(ctx, seat, line)
			tb.mu.Lock()
		}
		tb.said = append(tb.said, seat+": "+line)
		tb.mu.Unlock()
	}
	tb.reply = func(seat, kind, prompt string) (string, error) {
		switch kind {
		case kindVote:
			return g.others(seat)[0], nil
		case kindClue:
			return "round", nil
		}
		if strings.Contains(prompt, "closing words") {
			return g.others(seat)[0] + ", says " + seat, nil
		}
		return asked(prompt) + "hmm from " + seat, nil
	}
	return tb
}

// asked starts a line with whoever the prompt says it must question.
func asked(prompt string) string {
	if _, after, ok := strings.Cut(prompt, "Your sentence must start with \""); ok {
		name, _, _ := strings.Cut(after, "\"")
		return name + " "
	}
	return ""
}

func (tb *voiceTable) models() (seats []string) {
	for _, seat := range tb.Order {
		if tb.person(seat) == nil {
			seats = append(seats, seat)
		}
	}
	return seats
}

// argued is the argument's lines, without the clue turns that were spoken.
func (tb *voiceTable) argued(r *Result) (lines []string) {
	for _, turn := range r.Turns {
		if turn.Kind == kindTalk {
			lines = append(lines, turn.Seat+": "+turn.Say)
		}
	}
	return lines
}

func TestTablesOfEverySize(t *testing.T) {
	for _, tc := range []struct {
		models int
		people []string
	}{
		{2, []string{"Nora"}}, {4, []string{"Nora"}}, {7, []string{"Nora"}},
		{1, []string{"Nora", "Mo"}}, {2, []string{"Nora", "Mo", "Ada"}}, {4, []string{"Nora", "Mo", "Sam", "Zed"}},
		{0, []string{"A1", "B1", "C1"}}, {0, []string{"A1", "B1", "C1", "D1", "E1", "F1", "G1", "H1"}},
	} {
		seats := tc.models + len(tc.people)
		t.Run(fmt.Sprintf("%d seats %d people", seats, len(tc.people)), func(t *testing.T) {
			tb := newVoiceTable(t, tc.models, tc.people...)
			r := play(t, tb.Game)
			if len(r.Seats) != seats || !r.Valid {
				t.Fatalf("seats %v valid %v", r.Seats, r.Valid)
			}
			for _, name := range tc.people {
				if r.Seats[name] != name {
					t.Errorf("%s is not at the table under that name: %v", name, r.Seats)
				}
			}
			if n := len(tb.argued(r)); n < seats || n > seats*12/5+1+seats+1 { // with everybody's closing words
				t.Errorf("%d lines in the argument", n)
			}
			// A silent person is asked a direct question, and answers it.
			if tc.models > 0 {
				for _, name := range tc.people {
					if !slices.ContainsFunc(tb.argued(r), func(l string) bool { return strings.HasPrefix(l, name+": ") }) {
						t.Errorf("%s never spoke: %v", name, tb.argued(r))
					}
				}
			}
		})
	}
	for _, players := range []int{2, maxSeats + 1} {
		few := map[string]Player{}
		for i := range players {
			few[fmt.Sprint(i)] = &fake{}
		}
		if _, err := NewGame(few, 1, nil); err == nil {
			t.Errorf("%d players were accepted", players)
		}
	}
}

func TestAccusedSpeaksNext(t *testing.T) {
	tb := newVoiceTable(t, 4, "Nora")
	ai := tb.models()
	// The first speaker always goes after the model that would otherwise be last.
	behave := tb.reply
	tb.reply = func(seat, kind, prompt string) (string, error) {
		if kind == kindTalk && seat == ai[0] && asked(prompt) == "" {
			return ai[3] + ", your clue 'round' is nothing.", nil
		}
		return behave(seat, kind, prompt)
	}
	lines := tb.argued(play(t, tb.Game))
	if !strings.HasPrefix(lines[0], ai[0]+": ") || !strings.HasPrefix(lines[1], ai[3]+": ") {
		t.Fatalf("the accused did not speak next: %v", lines)
	}
	if !strings.HasPrefix(lines[2], ai[1]+": ") {
		t.Errorf("the quietest did not follow: %v", lines)
	}
}

func TestTwoSeatsCannotHoldTheFloor(t *testing.T) {
	tb := newVoiceTable(t, 4, "Nora")
	ai := tb.models()
	behave := tb.reply
	tb.reply = func(seat, kind, prompt string) (string, error) {
		if kind != kindTalk || asked(prompt) != "" || seat == "Nora" {
			return behave(seat, kind, prompt)
		}
		if seat == ai[0] {
			return ai[1] + ", you", nil
		}
		return ai[0] + ", no, you", nil
	}
	var speakers []string
	for _, line := range tb.argued(play(t, tb.Game))[:5] {
		seat, _, _ := strings.Cut(line, ":")
		speakers = append(speakers, seat)
	}
	if want := []string{ai[0], ai[1], ai[0], ai[1], ai[2]}; !slices.Equal(speakers, want) {
		t.Fatalf("spoke %v, want %v", speakers, want)
	}
}

func TestNamedPersonSpeaksNextAmongPeople(t *testing.T) {
	tb := newVoiceTable(t, 0, "A1", "B1", "C1")
	first, named := tb.Order[0], tb.Order[2]
	behave := tb.reply
	tb.reply = func(seat, kind, prompt string) (string, error) {
		if kind == kindTalk && seat == first {
			return named + ", you", nil
		}
		return behave(seat, kind, prompt)
	}
	if lines := tb.argued(play(t, tb.Game)); !strings.HasPrefix(lines[1], named+": ") {
		t.Fatalf("%v", lines)
	}
}

func TestPersonCutsIn(t *testing.T) {
	tb := newVoiceTable(t, 4, "Nora")
	ai := tb.models()
	behave := tb.reply
	tb.reply = func(seat, kind, prompt string) (string, error) {
		switch {
		case kind != kindTalk:
		case seat == "Nora":
			return "I think " + ai[2] + " is bluffing", nil
		case asked(prompt) == "":
			// Every line accuses somebody, so a line is always prepared for them.
			next := ai[(slices.Index(ai, seat)+1)%len(ai)]
			return fmt.Sprintf("%s, you again, says %s", next, seat), nil
		}
		return behave(seat, kind, prompt)
	}
	cut, stopped := false, false
	tb.onSpeak = func(ctx context.Context, seat, _ string) {
		tb.mu.Lock()
		first := !cut && seat == ai[1] && len(tb.seen) > 0 && slices.ContainsFunc(tb.said, func(l string) bool { return strings.Contains(l, "you again") })
		cut = cut || first
		tb.mu.Unlock()
		if first {
			tb.TakeFloor("Nora")
			tb.TakeFloor("Nora") // twice is once
			<-ctx.Done()
			stopped = true
		}
	}
	lines := tb.argued(play(t, tb.Game))
	i := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, "Nora: I think") })
	if i < 1 || !stopped || !strings.HasPrefix(lines[i-1], ai[1]+": ") {
		t.Fatalf("the person did not cut in (stopped %v): %v", stopped, lines)
	}
	// ai[1] had named ai[2], whose line was being prepared. The person also
	// names ai[2], so it is ai[2] that answers, with a line written afterwards.
	if !strings.HasPrefix(lines[i+1], ai[2]+": ") {
		t.Fatalf("the person was not answered next: %v", lines)
	}
	label := tb.Seats[ai[2]]
	stale, fresh := 0, 0
	for _, prompt := range tb.seen[label] {
		if strings.Contains(prompt, fmt.Sprintf("%s just said", ai[1])) {
			stale++
		}
		if strings.Contains(prompt, "Nora just said") {
			fresh++
		}
	}
	if stale == 0 || fresh == 0 {
		t.Fatalf("%d prepared lines and %d rewritten", stale, fresh)
	}
	if i+2 < len(lines) && strings.HasPrefix(lines[i+2], "Nora: ") {
		t.Errorf("two presses gave two turns: %v", lines)
	}
}

// A line prepared before a person cut in is never said, even when the person
// names somebody else, and its cost is still counted.
func TestOutOfDateLineIsNotSaid(t *testing.T) {
	tb := newVoiceTable(t, 4, "Nora")
	ai := tb.models()
	pressed := false
	written := map[string]int{}
	tb.reply = func(seat, kind, prompt string) (string, error) {
		switch {
		case kind == kindVote:
			return tb.others(seat)[0], nil
		case kind == kindClue:
			return "round", nil
		case seat == "Nora":
			return "no, " + ai[3], nil
		}
		written[seat]++
		return fmt.Sprintf("%sline %d of %s for %s", asked(prompt), written[seat], seat, ai[1]), nil
	}
	tb.onSpeak = func(ctx context.Context, seat, line string) {
		if !pressed && strings.Contains(line, "line 1 of "+ai[0]) {
			pressed = true
			tb.TakeFloor("Nora")
			<-ctx.Done()
		}
	}
	r := play(t, tb.Game)
	lines := tb.argued(r)
	if !pressed || !strings.HasPrefix(lines[1], "Nora: ") || !strings.HasPrefix(lines[2], ai[3]+": ") {
		t.Fatalf("%v", lines)
	}
	// ai[1]'s first line was prepared while ai[0] spoke, before the person did.
	for _, l := range append(slices.Clone(tb.said), lines...) {
		if strings.Contains(l, "line 1 of "+ai[1]) {
			t.Fatalf("an out of date line was said: %v", tb.said)
		}
	}
	if len(r.Discarded) == 0 {
		t.Error("the unused line was not counted")
	}
}

func TestArgumentKeepsSecrets(t *testing.T) {
	tb := newVoiceTable(t, 3, "Nora", "Mo")
	r := play(t, tb.Game)
	impostor := tb.Seats[tb.Impostor]
	for label, prompts := range tb.seen {
		own := seatFor(r.Seats, label)
		for _, p := range prompts {
			if label == impostor && strings.Contains(p, "pizza") {
				t.Errorf("the impostor saw the word: %s", p)
			}
			if own != tb.Impostor && !strings.Contains(p, "pizza") {
				t.Errorf("crew %s was not told the word: %s", label, p)
			}
			for other := range tb.seen {
				if other != label && strings.Contains(p, "secret-"+other) {
					t.Errorf("%s saw the note of %s", label, other)
				}
			}
			low := strings.ToLower(p)
			for _, giveaway := range []string{"human", "person", "secret-nora", "secret-mo", "is an ai", "model"} {
				if strings.Contains(low, giveaway) {
					t.Errorf("a prompt says %q: %s", giveaway, p)
				}
			}
			if !strings.Contains(p, "one of 5 players") || !strings.Contains(p, "Nora") && own != "Nora" {
				t.Errorf("the table is not described: %s", p)
			}
		}
	}
	// Events carry a seat's own turn and nothing about the deal until the end.
	for _, e := range tb.overs {
		if e.Type != GameOver && e.Result != nil {
			t.Errorf("an early event carries the result: %+v", e)
		}
		if e.Type == TurnStarted && (e.Turn.Say != "" || e.Turn.Plan != "") {
			t.Errorf("a started turn already says something: %+v", e.Turn)
		}
	}
}

// A wrong vote takes a player out and the game goes on, with the votes known to
// all. It ends when the impostor is caught, or two are left, or the ties run out.
func TestElimination(t *testing.T) {
	for _, tc := range []struct {
		name   string
		vote   func(tb *voiceTable, seat string, ballot int) string
		votes  int // ballots in the whole game
		outs   int
		winner string
	}{
		{"two wrong votes leave three, a third ends it", func(tb *voiceTable, seat string, _ int) string {
			for _, other := range tb.seats {
				if other != tb.Impostor && other != seat {
					return other
				}
			}
			return ""
		}, 5 + 4 + 3, 2, winnerImpostor},
		{"caught at the second vote", func(tb *voiceTable, seat string, _ int) string {
			target := tb.Impostor
			if len(tb.seats) == 5 {
				target = tb.seats[(slices.Index(tb.seats, tb.Impostor)+1)%5]
			}
			if target == seat {
				target = tb.others(seat)[0]
			}
			return target
		}, 5 + 4, 1, winnerCrew},
		{"caught at once", func(tb *voiceTable, seat string, _ int) string {
			if seat == tb.Impostor {
				return tb.others(seat)[0]
			}
			return tb.Impostor
		}, 5, 0, winnerCrew},
		{"ties only", func(tb *voiceTable, seat string, _ int) string {
			return tb.seats[(slices.Index(tb.seats, seat)+1)%len(tb.seats)]
		}, 5 * 3, 0, winnerImpostor},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tb := newVoiceTable(t, 4, "Nora")
			tb.Elimination = true
			ballots := 0
			behave := tb.reply
			tb.reply = func(seat, kind, prompt string) (string, error) {
				if kind == kindVote {
					ballots++
					return tc.vote(tb, seat, ballots), nil
				}
				return behave(seat, kind, prompt)
			}
			r := play(t, tb.Game)
			if slices.ContainsFunc(r.Turns, func(t Turn) bool { return t.Kind == kindGuess }) {
				t.Error("the impostor got a guess")
			}
			gone := map[string]bool{}
			over := 0
			for _, turn := range r.Turns {
				if turn.Kind == kindOut {
					over++
					gone[turn.Seat] = turn.Seat != ""
				} else if gone[turn.Seat] {
					t.Fatalf("%s is out and still plays: %+v", turn.Seat, turn)
				}
			}
			outs := 5 - len(tb.seats)
			if ballots != tc.votes || outs != tc.outs || r.Winner != tc.winner {
				t.Fatalf("%d ballots, %d out, %s wins", ballots, outs, r.Winner)
			}
			if ballots == 5 {
				return // there was no later round to remember the votes in
			}
			known := slices.ContainsFunc(tb.seen[tb.Seats[tb.Impostor]], func(p string) bool {
				return strings.Contains(p, " voted for ") && strings.Contains(p, "[result]")
			})
			if tb.person(tb.Impostor) == nil && !known {
				t.Error("the votes were not remembered")
			}
			// Later rounds are told who put an innocent player out, and only the
			// impostor is told to exploit it.
			for label, prompts := range tb.seen {
				last := prompts[len(prompts)-1]
				if gone[seatFor(tb.Seats, label)] {
					continue
				}
				if tc.outs > 0 && (!strings.Contains(last, "was innocent, and ") || !strings.Contains(last, " was voted out by ")) {
					t.Errorf("%s does not know who was voted out by whom: %s", label, last)
				}
				if tc.outs == 1 && !strings.Contains(last, ", now proven honest, had voted for ") {
					t.Errorf("%s does not know whom the innocent player suspected: %s", label, last)
				}
				if strings.Contains(last, "Turn this to your advantage") != (label == tb.Seats[tb.Impostor]) {
					t.Errorf("%s got the wrong advice: %s", label, last)
				}
			}
			for _, p := range tb.seen[tb.Seats[tb.Impostor]] {
				if strings.Contains(p, "pizza") {
					t.Fatalf("the impostor saw the word: %s", p)
				}
			}
		})
	}
}

// A late line gives way to another model's, so a slow one does not stop the argument.
func TestSpareLineCoversASlowModel(t *testing.T) {
	tb := newVoiceTable(t, 4, "Nora")
	ai := tb.models()
	slow := tb.Seats[ai[1]]
	tb.Patience = time.Millisecond
	release := make(chan struct{})
	tb.players[slow] = &slowPlayer{Player: tb.players[slow], until: release}
	spoken := 0
	tb.onSpeak = func(context.Context, string, string) {
		spoken++
		if spoken == 2*len(tb.Order)-2+2 { // the clues, then two argument lines
			close(release)
		}
	}
	behave := tb.reply
	tb.reply = func(seat, kind, prompt string) (string, error) {
		if kind == kindTalk && seat == ai[0] && asked(prompt) == "" {
			return ai[1] + ", explain yourself", nil
		}
		return behave(seat, kind, prompt)
	}
	lines := tb.argued(play(t, tb.Game))
	if strings.HasPrefix(lines[1], ai[1]+": ") {
		t.Fatalf("the argument waited for the slow model: %v", lines)
	}
}

// slowPlayer answers argument lines only once it is let go.
type slowPlayer struct {
	Player
	until chan struct{}
}

func (s *slowPlayer) Ask(ctx context.Context, instructions, prompt string) (string, Usage, error) {
	if strings.Contains(prompt, "you have the floor") {
		<-s.until
	}
	return s.Player.Ask(ctx, instructions, prompt)
}

// An AI gets a few more tries at a clue that gives the word away, and always says something.
func TestObviousClue(t *testing.T) {
	for _, obvious := range []bool{false, true} {
		tb := newVoiceTable(t, 4, "Nora")
		if obvious {
			tb.stranger = tb.Word
		}
		tb.Stranger = tb.players["M0"]
		r := play(t, tb.Game)
		refused := 0
		for _, turn := range r.Turns {
			if turn.Kind != kindClue {
				continue
			}
			for _, reason := range turn.Errors {
				if !strings.Contains(reason, "too obvious") || turn.Seat == tb.Impostor || tb.person(turn.Seat) != nil {
					t.Errorf("%s was refused: %s", turn.Seat, reason)
				}
				refused++
			}
			if turn.Silent {
				t.Errorf("%s gave no clue", turn.Seat)
			}
		}
		// First clues are picked in secret, so each is checked. After that, once the
		// word is out, the others are left alone.
		want := 0
		if obvious {
			want = rewrites
			for _, seat := range tb.models() {
				if seat != tb.Impostor {
					want += rewrites
				}
			}
		}
		if refused != want || len(tb.leaks) > 0 {
			t.Errorf("obvious %v: %d refused, want %d, leaks %q", obvious, refused, want, tb.leaks)
		}
	}
}

// A slow or failing answer is made up for by the spare model.
func TestHurried(t *testing.T) {
	answer := func(text string, after time.Duration, err error) Player {
		return askFunc(func(ctx context.Context) (string, error) {
			select {
			case <-time.After(after):
				return text, err
			case <-ctx.Done():
				return "", ctx.Err()
			}
		})
	}
	broken := errors.New("broken")
	for _, tc := range []struct {
		name        string
		main, spare Player
		want        string
		err         error
	}{
		{"quick enough", answer("main", 0, nil), answer("spare", 0, nil), "main", nil},
		{"too slow", answer("main", time.Hour, nil), answer("spare", 0, nil), "spare", nil},
		{"the spare fails", answer("main", 60*time.Millisecond, nil), answer("", 0, broken), "main", nil},
		{"fails at once", answer("", 0, broken), answer("spare", 0, nil), "", broken},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, _, err := hurried{tc.main, tc.spare, 30 * time.Millisecond}.Ask(t.Context(), "", "")
			if got != tc.want || !errors.Is(err, tc.err) {
				t.Fatalf("%q, %v", got, err)
			}
		})
	}
}

type askFunc func(context.Context) (string, error)

func (f askFunc) Person() *Human { return nil }

func (f askFunc) Ask(ctx context.Context, _, _ string) (string, Usage, error) {
	text, err := f(ctx)
	return text, Usage{}, err
}

// An argument starts with suspicions and ends on a decision.
func TestStages(t *testing.T) {
	for lines, want := range map[int]int{0: 0, 3: 0, 4: 1, 7: 1, 8: 2, 12: 2, 20: 2} {
		if got := (&argument{lines: lines, limit: 12, began: time.Now()}).stage(); got != stages[want] {
			t.Errorf("line %d: %s", lines, got)
		}
	}
	if got := (&argument{limit: 12, began: time.Now().Add(-argueFor)}).stage(); got != stages[2] {
		t.Errorf("out of time: %s", got)
	}
}

// Before an argument the clues are judged, for those who know the word only.
func TestNotesOnTheClues(t *testing.T) {
	tb := newVoiceTable(t, 4, "Nora")
	expert := &fakeExpert{}
	tb.Experts = []Player{expert}
	play(t, tb.Game)
	know := 4 // the AIs, but for the impostor
	if tb.person(tb.Impostor) == nil {
		know = 3
	}
	if len(expert.asked) != know || !strings.Contains(expert.asked[0], "Nora: ") || strings.Contains(expert.asked[0], "[talk]") {
		t.Fatalf("the expert was asked %q", expert.asked)
	}
	for label, prompts := range tb.seen {
		for _, p := range prompts {
			late := strings.Contains(p, "you have the floor") || strings.Contains(p, "Vote for one of")
			if want := late && label != tb.Seats[tb.Impostor]; strings.Contains(p, "Nora, STRONG") != want {
				t.Errorf("%s: notes %v, want %v: %s", label, !want, want, p)
			}
		}
	}
}

type fakeExpert struct {
	mu    sync.Mutex
	asked []string
}

func (f *fakeExpert) Person() *Human { return nil }

func (f *fakeExpert) Ask(_ context.Context, _, prompt string) (string, Usage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, prompt)
	return `{"say": "Nora, STRONG, a film"}`, Usage{}, nil
}

// Everybody gets a word in, every AI says who it votes for before the vote, and
// a person it named has the last word.
func TestClosingWords(t *testing.T) {
	tb := newVoiceTable(t, 8, "Nora")
	behave := tb.reply
	closed := map[string]bool{}
	tb.reply = func(seat, kind, prompt string) (string, error) {
		switch {
		case strings.Contains(prompt, "closing words"):
			closed[seat] = true
			return "Nora, closing", nil
		case kind == kindTalk && tb.person(seat) == nil: // two who only talk to each other
			if pair := tb.models()[:2]; seat == pair[0] {
				return asked(prompt) + pair[1] + ", you again", nil
			} else {
				return asked(prompt) + pair[0] + ", you again", nil
			}
		}
		return behave(seat, kind, prompt)
	}
	r := play(t, tb.Game)
	lines, talk := map[string]int{}, []Turn{}
	for _, turn := range r.Turns {
		if turn.Kind == kindTalk && !turn.Silent {
			talk = append(talk, turn)
			if !strings.Contains(turn.Say, "closing") {
				lines[turn.Seat]++
			}
		}
	}
	last := -1
	for i, turn := range talk {
		if strings.Contains(turn.Say, "closing") {
			last = i
		}
	}
	for _, seat := range tb.Order {
		if tb.person(seat) == nil && (lines[seat] == 0 || !closed[seat]) {
			t.Errorf("%s had %d lines, closing words %v", seat, lines[seat], closed[seat])
		}
	}
	if last < 0 || last+1 >= len(talk) || talk[last+1].Seat != "Nora" {
		t.Errorf("Nora did not get the last word: %v", talk)
	}
}

func TestSameWord(t *testing.T) {
	for _, tc := range []struct {
		guess, word string
		want        bool
	}{
		{"drum", "drums", true}, {"Drums!", "drums", true}, {"a mirror", "mirror", true}, {"mirrors", "mirror", true},
		{"torch", "torches", true}, {"drumming", "drums", false}, {"Dracula", "vampire", false}, {"", "s", false},
	} {
		if got := sameWord(tc.guess, tc.word); got != tc.want {
			t.Errorf("%q for %q: %v", tc.guess, tc.word, got)
		}
	}
}

// No AI hears another first clue before it has picked its own.
func TestFirstCluesAreSecret(t *testing.T) {
	tb := newVoiceTable(t, 4, "Nora")
	play(t, tb.Game)
	for label, prompts := range tb.seen {
		if strings.Contains(prompts[0], "[clue]") {
			t.Errorf("%s heard clues before its first: %s", label, prompts[0])
		}
		if !strings.Contains(prompts[1], "[clue]") {
			t.Errorf("%s did not hear the clues before its second: %s", label, prompts[1])
		}
	}
}

// An AI that only gets too obvious and too long clues out still gives one.
func TestClueOfLastResort(t *testing.T) {
	tb := newVoiceTable(t, 4, "Nora")
	tb.stranger = tb.Word
	tb.Stranger = tb.players["M0"]
	n := map[string]int{}
	behave := tb.reply
	tb.reply = func(seat, kind, prompt string) (string, error) {
		if kind != kindClue || tb.person(seat) != nil {
			return behave(seat, kind, prompt)
		}
		if n[seat]++; n[seat]%2 == 1 && seat != tb.Impostor {
			return "far too many words", nil
		}
		return "obvious", nil
	}
	for _, turn := range play(t, tb.Game).Turns {
		if turn.Kind == kindClue && turn.Silent {
			t.Errorf("%s gave no clue: %q", turn.Seat, turn.Errors)
		}
	}
}

func TestRepeats(t *testing.T) {
	seats := []string{"Gus", "Ada"}
	old := "Ada, family fuss is a memory of squabbles over who's boss at home."
	if !repeats("Gus, family fuss is a memory: squabbles over the boss.", old, seats) {
		t.Error("the same answer again was let through")
	}
	if repeats("Ada, somebody hovering over little ones all day.", old, seats) {
		t.Error("a new answer was refused")
	}
}

// Whoever a person names answers, however much they have just said.
func TestPersonIsAnsweredByWhoeverTheyAsk(t *testing.T) {
	g := newVoiceTable(t, 4, "Nora").Game
	ai := slices.DeleteFunc(slices.Clone(g.Order), func(s string) bool { return g.person(s) != nil })
	a := &argument{spoke: map[string]int{}, asked: map[string]bool{}, limit: 12, began: time.Now()}
	for _, seat := range []string{ai[0], ai[1], ai[0], "Nora"} {
		a.take(seat)
	}
	if got := g.after(a, Turn{Kind: kindTalk, Seat: "Nora", Say: ai[0] + ", what is your link?"}); got != ai[0] {
		t.Errorf("%s answered instead of %s", got, ai[0])
	}
}
