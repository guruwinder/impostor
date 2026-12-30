// The argument of a voice game: an open floor in place of the talk rounds.
package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
)

const (
	argueFor      = 2 * time.Minute // and then the closing words
	maxSpokenRune = 300
	grudgeOdds    = 0.4 // of an AI line going after somebody who voted for its speaker
)

const argueAsk = `The argument is on and you have the floor. %s
The argument has one job: to work out together, before the vote, who the impostor is. Think first, in this order:
1. Clues and answers: what could link each one to the word? Think like a friend at a party: films, songs, children's shows, famous characters, jokes and somebody's own memories all count. Is that link in their FIRST clue? Then it clears them: say so and stand up for them. A good later clue proves little.
2. Points made so far: which were answered well, which still stand, and what do the votes show?
3. Who is most likely the impostor now, and what is the strongest reason?
Then say one or two short sentences, under 30 words in all, the way friends argue: blunt, everyday words, contractions, no speeches.
- Say the name of who you are talking to. The first name you say answers next.
- Every accusation needs a reason the others can check, such as: the clue fits nearly anything in the category, it only repeats what somebody had already hinted at, their answer does not match their clue, or they pushed out an innocent player for a bad reason. Check the votes above before you say who voted for whom. Calling something vague, weird or a dodge is not a reason: say what is missing.
- If you are accused, asked something or told to prove yourself, answer that very question first, and really try: a NEW subtle hint that fits this word and few others in the category. Never dodge, repeat your last answer, or only throw the question back. You may ask something back after your answer.
- Anybody may be asked to prove they know the word. Whoever gives a new hint that fits has proved something: accept it. Whoever dodges twice, or says the same thing again, gets more suspicious each time: say so. But a first clue with a real link counts for more than a clumsy answer. When you ask somebody, ask for that, and not for the exact name of a story, show or thing.
- If somebody has just given a good answer, accept it out loud and say who that makes more likely. If it was a bad one, say exactly what does not add up.
- Build on what others said: add new evidence to a point, or show why it is wrong. Never just repeat it. Change your mind when the evidence does.
%s
{"plan": "one line, hidden from the players: your top suspect and the strongest reason, and who you have cleared", "say": "what you say out loud"}`

// stages lead an argument to a decision, by how much of it is over.
var stages = [3]string{
	"It is early. Put a first suspect and a reason on the table, or answer one.",
	"Now test the suspicions. Ask the top suspect the one question that would settle it, weigh the answer you got, or clear somebody. Check what others claim against what was really said.",
	"The end is near. Weigh the two strongest suspects against each other, and get the answer that is still missing. Start no new side quarrels.",
}

const closeAsk = `The argument is over and you have the floor for your closing words, before everybody votes.
Say who you are voting for and the one best piece of evidence, in one short sentence under 15 words, in everyday words. Start with their name.
Decide for yourself from the clues and answers. If you only agree with somebody else's reason, check first that it is true.
{"plan": "one line, hidden from the players: what decided it", "say": "your sentence"}`

// TakeFloor gives the argument to a person at once: the line being said is
// stopped and they are asked for theirs. It is safe to call at any time.
func (g *Game) TakeFloor(seat string) {
	if _, seated := g.Seats[seat]; !seated || g.person(seat) == nil {
		return
	}
	select {
	case g.floor <- seat:
	default: // enough people are waiting already
	}
}

// jumper is who has asked for the floor, or "".
func (g *Game) jumper() string {
	select {
	case seat := <-g.floor:
		return seat
	default:
		return ""
	}
}

// prepared is a model's line being written ahead of its turn.
type prepared struct {
	seat, asks string // asks is the silent person it has to question
	done       chan Turn
	spare      *prepared // another model's line, in case this one is late
}

// argument is the state of one argument.
type argument struct {
	lines int
	spoke map[string]int // the line each seat last had the floor
	had   []string       // who had the floor, line by line
	asked map[string]bool
	limit int    // lines
	final string // who is to say their closing words next
	began time.Time
}

// stage is what the argument should be doing by now.
func (a *argument) stage() string {
	over := max(float64(a.lines)/float64(a.limit), float64(time.Since(a.began))/float64(argueFor))
	return stages[min(int(over*3), 2)]
}

func (a *argument) take(seat string) {
	a.lines++
	a.spoke[seat] = a.lines
	a.had = append(a.had, seat)
}

// count is how many lines a seat has had.
func (a *argument) count(seat string) (n int) {
	for _, had := range a.had {
		if had == seat {
			n++
		}
	}
	return n
}

func (g *Game) hasModel() bool {
	return slices.ContainsFunc(g.seats, func(s string) bool { return g.person(s) == nil })
}

// argue runs the open floor until the lines or the time run out. Whoever was
// named speaks next, a person can cut in, and a model's next line is prepared
// while the current one is spoken.
func (g *Game) argue(ctx context.Context) {
	for g.jumper() != "" { // pressed before there was a floor to take
	}
	a := &argument{spoke: map[string]int{}, asked: map[string]bool{}, limit: len(g.seats) * 12 / 5, began: time.Now()}
	next := g.quietest(a)
	var ready *prepared
	throw := func(p *prepared) {
		if p != nil {
			g.thrown = append(g.thrown, p)
		}
	}
	discard := func() {
		if ready != nil {
			throw(ready.spare)
			throw(ready)
			ready = nil
		}
	}
	owed := false // a person cut in and has not been answered
	passes := 0   // in a row: once round the table, nobody has more to say
	// At the end every model says who it votes for, and then the people it named
	// have the last word.
	closing, defended := false, false
	var queue, accused []string

	for ctx.Err() == nil {
		if seat := g.jumper(); seat != "" {
			discard()
			next, owed, a.final = seat, false, ""
		} else if !owed && (a.lines >= a.limit || passes >= len(g.seats) || time.Since(a.began) >= argueFor || closing) {
			if !closing {
				closing = true
				discard()
				queue = slices.DeleteFunc(slices.Clone(g.Order), func(s string) bool { return g.person(s) != nil })
			}
			if len(queue) == 0 && !defended {
				defended, queue = true, accused
			}
			if len(queue) == 0 {
				break
			}
			next, queue = queue[0], queue[1:]
			a.final = next
		}

		if g.person(next) != nil {
			discard()
			// A patient table writes a model's line meanwhile, to follow a pass at once.
			if g.Patience > 0 && g.hasModel() && !closing {
				a.asked[next] = true
				ready = g.prepareAhead(ctx, a, g.quietest(a, next))
			}
			t := g.personLine(ctx, next)
			passedTo := ""
			if t.Silent {
				passes++
				a.spoke[next] = a.lines + 1 // a pass is not one of the lines
				if ready != nil {
					passedTo = ready.seat
				}
			} else {
				discard() // written before they spoke
				passes = 0
				a.take(next)
				g.turns = append(g.turns, t)
				owed = g.hasModel()
			}
			next = g.after(a, t)
			if passedTo != "" {
				next = passedTo
			}
			continue
		}

		fresh := ready == nil || ready.seat != next
		if fresh {
			discard()
			ready = g.prepareAhead(ctx, a, next)
		}
		g.emit(Event{Type: TurnStarted, Turn: Turn{Kind: kindTalk, Seat: next, Player: g.Seats[next]}})
		// The spare's line is used only once the next speaker's is late.
		var late <-chan time.Time
		var other <-chan Turn
		if ready.spare != nil {
			patience := g.Patience
			if fresh {
				patience *= 4 // nothing was written ahead, so both start now
			}
			late = time.After(patience)
		}
		var t Turn
		cut := ""
		for waiting := true; waiting; {
			select {
			case t = <-ready.done:
				waiting = false
			case <-late:
				other = ready.spare.done
			case t = <-other:
				if t.Silent {
					ready.spare.done <- t // buffered, and empty again
					other = nil
					continue
				}
				throw(ready)
				ready, ready.spare = ready.spare, nil
				next, waiting = ready.seat, false
				g.emit(Event{Type: TurnStarted, Turn: Turn{Kind: kindTalk, Seat: next, Player: g.Seats[next]}})
			case cut = <-g.floor:
				waiting = false
			}
		}
		if cut != "" {
			discard()
			next = cut
			g.TakeFloor(cut) // for the top of the loop
			continue
		}
		if seat := g.jumper(); seat != "" {
			ready.done <- t // buffered, and empty again: discard reads it for its cost
			discard()
			next = seat
			g.TakeFloor(seat)
			continue
		}
		if ctx.Err() != nil {
			return
		}
		g.turns = append(g.turns, t)
		g.emit(Event{Type: TurnFinished, Turn: t})
		a.take(next)
		owed, passes = false, 0
		if ready.asks != "" && !t.Silent {
			a.asked[ready.asks] = true
		}
		throw(ready.spare)
		ready = nil
		a.final = ""
		if closing {
			for _, seat := range g.named(t.Say, t.Seat) {
				if g.person(seat) != nil && !slices.Contains(accused, seat) && !defended {
					accused = append(accused, seat)
				}
			}
			if len(queue) > 0 && g.person(queue[0]) == nil {
				a.final = queue[0]
				ready = g.prepareAhead(ctx, a, queue[0])
			}
		} else if next = g.after(a, t); g.person(next) == nil && a.lines < a.limit {
			ready = g.prepareAhead(ctx, a, next)
		}
		if !t.Silent {
			g.speak(ctx, t)
		}
	}
	discard()
}

// prepareAhead prepares the next line and, at a patient table, a spare one.
func (g *Game) prepareAhead(ctx context.Context, a *argument, seat string) *prepared {
	p := g.prepare(ctx, a, seat)
	last := g.turns[len(g.turns)-1]
	// Nobody else can answer what a person asked this seat.
	mustAnswer := g.person(last.Seat) != nil && !last.Silent && slices.Contains(g.named(last.Say, last.Seat), seat)
	if g.Patience > 0 && a.final != seat && !mustAnswer {
		if other := g.quietest(a, seat, last.Seat); g.person(other) == nil {
			p.spare = g.prepare(ctx, a, other)
		}
	}
	return p
}

// speak says a line, and stops it if a person takes the floor.
func (g *Game) speak(ctx context.Context, t Turn) {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan struct{})
	go func() {
		defer close(done)
		g.Speak(ctx, t.Seat, t.Say)
	}()
	select {
	case <-done:
	case seat := <-g.floor:
		stop()
		<-done
		g.TakeFloor(seat)
	}
}

// personLine gives a person the floor. What they say was heard by everyone, so
// it counts as it is.
func (g *Game) personLine(ctx context.Context, seat string) Turn {
	t := Turn{Kind: kindTalk, Seat: seat, Player: g.Seats[seat]}
	g.emit(Event{Type: TurnStarted, Turn: t})
	t = g.answer(ctx, t, "", "", 1, func(say string) (string, error) {
		r := []rune(say)
		return string(r[:min(len(r), maxSpokenRune)]), nil
	})
	// Pressing twice must not give them a second turn.
	var others []string
	for other := g.jumper(); other != ""; other = g.jumper() {
		if other != seat {
			others = append(others, other)
		}
	}
	for _, other := range others {
		g.TakeFloor(other)
	}
	if ctx.Err() == nil {
		g.emit(Event{Type: TurnFinished, Turn: t})
	}
	return t
}

// prepare starts writing a model's line from what has been said so far.
func (g *Game) prepare(ctx context.Context, a *argument, seat string) *prepared {
	p := &prepared{seat: seat, done: make(chan Turn, 1)}
	last := g.turns[len(g.turns)-1]
	cue := "Nobody has spoken yet. Start with the clue that has the weakest link to the word, and say why."
	accused := false
	// A new round opens on the vote that has just been.
	if wronged, voters, _ := g.wronged(); a.lines == 0 && len(wronged) > 0 {
		out := wronged[len(wronged)-1]
		if by := slices.DeleteFunc(voters[out], func(s string) bool { return s == seat || !slices.Contains(g.seats, s) }); len(by) > 0 {
			cue = fmt.Sprintf("%s was voted out and was innocent. Start from what that tells you: was their own suspect right, and which of the players who voted them out (%s) had the worst reason?", out, strings.Join(by, ", "))
		}
	}
	if last.Kind == kindTalk && !last.Silent {
		cue = fmt.Sprintf("%s just said: %q", last.Seat, last.Say)
		if accused = slices.Contains(g.named(last.Say, last.Seat), seat); accused {
			cue += " That was aimed at you. Answer exactly what they asked, with something you have not said before."
		} else if g.Speak != nil && g.person(last.Seat) != nil {
			cue += " Answer that first, saying their name. Look hard for the link before you doubt it: people hint with things from their own life. Judge them no harder than anyone else."
		}
	}
	if voter := g.grudge(seat); voter != "" && !accused {
		cue += fmt.Sprintf(" %s voted for you in the last vote. You have not forgotten: go after them for it, if there is anything at all to go on.", voter)
	}
	// Somebody who has said nothing is asked straight out, early if the floor
	// is free and by halfway at the latest.
	if a.lines >= 2 && (!accused || a.lines >= a.limit/2) {
		for _, other := range g.Order {
			if g.person(other) != nil && a.spoke[other] == 0 && !a.asked[other] {
				p.asks = other
				cue += fmt.Sprintf("\n%s has not said a word in this argument. Your sentence must start with %q and put one direct question to them about their clue.", other, other+",")
				break
			}
		}
	}

	t := Turn{Kind: kindTalk, Seat: seat, Player: g.Seats[seat]}
	instructions := g.instructions(seat)
	final := a.final == seat
	ask := fmt.Sprintf(argueAsk, cue, a.stage())
	if final {
		ask, p.asks = closeAsk, ""
	}
	prompt := g.said(seat) + "\n\n" + ask + g.evidence(seat)
	asks, seats := p.asks, g.seats // the game may have moved on when the check runs
	check := func(say string) (string, error) {
		say, err := g.check(seat, kindTalk, say)
		if err != nil {
			return "", err
		}
		if final && len(namedIn(seats, say, seat)) == 0 {
			return "", errors.New("name the player you are voting for")
		}
		if named := namedIn(seats, say, seat); asks != "" && (len(named) == 0 || named[0] != asks) {
			return "", errors.New("put your question to " + asks + ", starting with that name")
		}
		return say, nil
	}
	var mine []string // what this seat has said in this argument
	for i := len(g.turns) - 1; i >= 0 && g.turns[i].Kind == kindTalk; i-- {
		if g.turns[i].Seat == seat {
			mine = append(mine, g.turns[i].Say)
		}
	}
	told, inner := false, check
	check = func(say string) (string, error) {
		say, err := inner(say)
		if err == nil && !final && !told && slices.ContainsFunc(mine, func(old string) bool { return repeats(say, old, seats) }) {
			told = true // once: a repeated line is better than none
			return "", errors.New("you have already said that. Say something new: another hint, new evidence, or a changed mind")
		}
		return say, err
	}
	notes := g.noted(seat)
	go func() { p.done <- g.answer(ctx, t, instructions, prompt+notes(), attempts, check) }()
	return p
}

// repeats says whether most of a line's longer words, names aside, were in an
// older one.
func repeats(say, old string, seats []string) bool {
	words := func(s string) map[string]bool {
		set := map[string]bool{}
		for _, w := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) }) {
			if len(w) > 3 && !slices.ContainsFunc(seats, func(seat string) bool { return strings.EqualFold(seat, w) }) {
				set[w] = true
			}
		}
		return set
	}
	now, before, same := words(say), words(old), 0
	for w := range now {
		if before[w] {
			same++
		}
	}
	return len(now) >= 4 && same*2 > len(now)
}

// grudge is, some of the time, a player who voted for this seat in the last
// round and is still here.
func (g *Game) grudge(seat string) string {
	if g.votes == 0 || g.luck.Float64() >= grudgeOdds {
		return ""
	}
	end := len(g.turns) - 1
	for end >= 0 && g.turns[end].Kind != kindOut {
		end--
	}
	var voters []string
	for i := end - 1; i >= 0 && g.turns[i].Kind == kindVote; i-- {
		if t := g.turns[i]; t.Say == seat && slices.Contains(g.seats, t.Seat) {
			voters = append(voters, t.Seat)
		}
	}
	if len(voters) == 0 {
		return ""
	}
	return voters[g.luck.IntN(len(voters))]
}

// after is who gets the floor once t has been said: the first one it names, or
// else the model that has been quiet longest. A person's line is always
// answered by a model if there is one, and by the one it names. Nobody else gets
// a third line in five just by being named, or the same two or three would do all
// the arguing. For the same reason a model that names another gets no third line
// out of it while a model has had none.
func (g *Game) after(a *argument, t Turn) string {
	not := []string{t.Seat}
	if !t.Silent {
		for _, seat := range g.named(t.Say, t.Seat) {
			if g.person(t.Seat) != nil && g.person(seat) != nil && g.hasModel() {
				continue
			}
			if quiet := g.quietest(a, not...); g.person(t.Seat) == nil && g.person(seat) == nil && g.person(quiet) == nil && a.spoke[quiet] == 0 && a.count(seat) >= 2 {
				return quiet
			}
			if g.person(t.Seat) != nil {
				return seat // whoever a person asks has to answer
			}
			recent := a.had[max(len(a.had)-4, 0):]
			if i := slices.Index(recent, seat); i >= 0 && slices.Contains(recent[i+1:], seat) {
				not = append(not, seat)
				break
			}
			return seat
		}
	}
	return g.quietest(a, not...)
}

// quietest is the model, other than those in not, that has been quiet longest,
// or the person at a table with no other model.
func (g *Game) quietest(a *argument, not ...string) string {
	seats := slices.DeleteFunc(slices.Clone(g.Order), func(s string) bool { return slices.Contains(not, s) })
	return slices.MinFunc(seats, func(x, y string) int {
		if px, py := g.person(x) != nil, g.person(y) != nil; px != py {
			if px {
				return 1
			}
			return -1
		}
		return a.spoke[x] - a.spoke[y]
	})
}

// named lists the other seats a line names, in the order it names them.
func (g *Game) named(line, speaker string) []string { return namedIn(g.seats, line, speaker) }

func namedIn(seats []string, line, speaker string) []string {
	words := func(s string) string {
		return " " + strings.Join(strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
			return !unicode.IsLetter(r) && !unicode.IsDigit(r)
		}), " ") + " "
	}
	text := words(line)
	at := map[string]int{}
	var named []string
	for _, seat := range seats {
		if i := strings.Index(text, words(seat)); i >= 0 && seat != speaker {
			at[seat], named = i, append(named, seat)
		}
	}
	slices.SortFunc(named, func(x, y string) int { return at[x] - at[y] })
	return named
}
