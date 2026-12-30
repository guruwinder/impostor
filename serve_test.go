package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	mathrand "math/rand/v2"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/GetStream/stream-agents-go/stream"
)

const testSecret = "test-secret-that-must-not-leave-the-server"

// fakeCall is a call without Stream: it mints real tokens and says nothing.
type fakeCall struct {
	*streamCall
	perWord          time.Duration
	deaf, mute       bool // joining fails, or speaking does
	mu               sync.Mutex
	heard            func(userID, line, text string)
	said             []string
	opened, closed   int
	interruptedLines int
}

func newFakeCall() *fakeCall {
	return &fakeCall{streamCall: &streamCall{id: "c", backend: stream.Backend{
		APIKey: "test-key", APISecret: testSecret, URL: "http://localhost", Authenticate: true,
	}}}
}

func (f *fakeCall) open(_ context.Context, _ []string, heard func(userID, line, text string)) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.opened++
	if f.deaf {
		return errors.New("the agents could not join")
	}
	f.heard = heard
	return nil
}

func (f *fakeCall) say(ctx context.Context, seat, text string) (time.Duration, error) {
	f.mu.Lock()
	f.said = append(f.said, seat+": "+text)
	mute := f.mute || f.deaf
	f.mu.Unlock()
	if mute {
		return 0, errors.New("no speech")
	}
	select {
	case <-time.After(time.Duration(len(strings.Fields(text))) * f.perWord):
		return f.perWord, nil
	case <-ctx.Done():
		f.mu.Lock()
		defer f.mu.Unlock()
		f.interruptedLines++
		return 0, ctx.Err()
	}
}

func (f *fakeCall) listener() func(userID, line, text string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.heard
}

func (f *fakeCall) close(context.Context) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed++
}

// fakeAI answers every kind of turn without seeing the word.
type fakeAI struct {
	think time.Duration
	long  bool
}

func (f *fakeAI) Person() *Human { return nil }

func (f *fakeAI) Ask(ctx context.Context, instructions, prompt string) (string, Usage, error) {
	select {
	case <-time.After(f.think):
	case <-ctx.Done():
		return "", Usage{}, ctx.Err()
	}
	_, table, _ := strings.Cut(instructions, "The others are ")
	table, _, _ = strings.Cut(table, ".")
	others := strings.Split(table, ", ")
	pick := others[mathrand.IntN(len(others))]
	say := []string{"mildly soggy", "weekend ritual", "loud neighbours", "sticky fingers"}[mathrand.IntN(4)]
	switch {
	case strings.Contains(prompt, "you have the floor"):
		say = []string{
			pick + ", 'weekend ritual' could be anything, so what exactly do you do on weekends?",
			"Oh come on, " + pick + ", 'mildly soggy' is the laziest bluff I've heard all night!",
			pick + " is suspiciously quiet for someone whose clue fits a swimming pool.",
		}[mathrand.IntN(3)]
		say = asked(prompt) + say
		if f.long {
			say += " And another thing, " + pick + ", you have been copying everybody else's homework since the very first round, haven't you?"
		}
	case kindOf(prompt) == kindVote:
		say = pick
		if f.long { // the demo's way to get the person voted out
			if i := slices.IndexFunc(others, func(n string) bool { return !slices.Contains(aiNames, n) }); i >= 0 {
				say = others[i]
			}
		}
	case kindOf(prompt) == kindGuess:
		say = "nothing"
	}
	data, err := json.Marshal(map[string]string{"plan": "keep the pressure on " + pick, "say": say})
	return string(data), Usage{}, err
}

func fakeAIs(think time.Duration, long bool) map[string]Player {
	players := map[string]Player{}
	for label := range aiTargets {
		players[label] = &fakeAI{think: think, long: long}
	}
	return players
}

var testPace = pace{
	card: time.Second, clue: time.Second, asked: 30 * time.Millisecond,
	jumped: 100 * time.Millisecond, quietEnd: 30 * time.Millisecond, floor: 60 * time.Millisecond, typing: 60 * time.Millisecond, typed: 2 * time.Second,
	words: time.Millisecond, noWords: 30 * time.Millisecond, hush: 100 * time.Millisecond,
	patience: 50 * time.Millisecond, reveal: 2 * time.Millisecond, abandoned: 50 * time.Millisecond, tick: 2 * time.Millisecond,
}

type browser struct {
	t      *testing.T
	ctx    context.Context
	url    string
	client *http.Client
}

func newBrowser(ctx context.Context, t *testing.T, url string) *browser {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &browser{t: t, ctx: ctx, url: url, client: &http.Client{Jar: jar}}
}

func (b *browser) do(method, path, body string) (int, string) {
	b.t.Helper()
	req, err := http.NewRequestWithContext(b.ctx, method, b.url+path, strings.NewReader(body))
	if err != nil {
		b.t.Fatal(err)
	}
	res, err := b.client.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		b.t.Fatal(err)
	}
	return res.StatusCode, fmt.Sprint(res.Header, string(data))
}

func (b *browser) want(status int, method, path, body string) string {
	b.t.Helper()
	got, data := b.do(method, path, body)
	if got != status {
		b.t.Fatalf("%s %s %s: %d %s, want %d", method, path, body, got, data, status)
	}
	return data
}

// watch returns the next state the server sends, as sent and as read.
func (b *browser) watch(ctx context.Context) func() (string, roomState, bool) {
	b.t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.url+"/api/events", nil)
	if err != nil {
		b.t.Fatal(err)
	}
	res, err := b.client.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	b.t.Cleanup(func() { _ = res.Body.Close() })
	lines := bufio.NewScanner(res.Body)
	lines.Buffer(nil, 1<<20)
	return func() (string, roomState, bool) {
		for lines.Scan() {
			data, found := strings.CutPrefix(lines.Text(), "data: ")
			if !found {
				continue
			}
			var s roomState
			if err := json.Unmarshal([]byte(data), &s); err != nil {
				b.t.Fatal(err)
			}
			return data, s, true
		}
		return "", roomState{}, false
	}
}

// seedFor is a deal in which the person is, or is not, the impostor.
func seedFor(t *testing.T, name string, impostor bool) uint64 {
	t.Helper()
	players := map[string]Player{}
	for _, label := range slices.Sorted(maps.Keys(aiTargets))[:smallTable-1] {
		players[label] = &fakeAI{}
	}
	for seed := uint64(1); seed < 500; seed++ {
		players["person"] = &webPlayer{human: Human{Name: name}}
		g, err := NewGame(players, seed, nil)
		if err != nil {
			t.Fatal(err)
		}
		if (g.Impostor == name) == impostor {
			return seed
		}
	}
	t.Fatal("no such deal")
	return 0
}

func TestVoiceGame(t *testing.T) {
	for _, tc := range []struct {
		name           string
		impostor       bool
		deaf, mute     bool
		jump, typeClue bool
	}{
		{name: "crew, speaking, jumping in", jump: true},
		{name: "impostor, typing", impostor: true, typeClue: true},
		{name: "nobody can join", deaf: true, typeClue: true},
		{name: "speech fails", mute: true, impostor: true, typeClue: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			call := newFakeCall()
			call.deaf, call.mute, call.perWord = tc.deaf, tc.mute, time.Millisecond
			r := newRoom(ctx, call, fakeAIs(time.Millisecond, false))
			r.pace = testPace
			seed := seedFor(t, "Nora", tc.impostor)
			r.deal = func() uint64 { return seed }
			server := httptest.NewServer(r.handler(""))
			defer server.Close()
			defer cancel() // first, so the event streams end
			me, other := newBrowser(ctx, t, server.URL), newBrowser(ctx, t, server.URL)

			sent := me.want(200, "GET", "/", "") + me.want(200, "GET", "/app.js", "") + me.want(200, "GET", "/style.css", "")
			sent += me.want(200, "POST", "/api/join", "")
			next := me.watch(ctx)
			next()
			sent += other.want(200, "POST", "/api/join", "")
			other.want(403, "POST", "/api/answer", `{"id":1,"text":"x"}`)
			other.want(403, "POST", "/api/floor", `{"open":true}`)
			me.want(400, "POST", "/api/start", `{"name":"Bruno"}`)
			me.want(400, "POST", "/api/start", `{"name":"<b>"}`)
			me.want(403, "POST", "/api/floor", `{"open":true}`)
			me.want(204, "POST", "/api/start", `{"name":"Nora"}`)
			me.want(409, "POST", "/api/start", `{"name":"Nora"}`)

			r.mu.Lock()
			word := r.match.game.Word
			r.mu.Unlock()
			answered, ready, jumped := 0, false, false
			long := "earlier words"
			var last roomState
			for {
				data, s, ok := next()
				if !ok {
					t.Fatalf("the events ended in the phase %q", last.Phase)
				}
				last = s
				sent += data
				// Before the votes are in, nothing names the impostor, and an
				// impostor is never sent the word.
				if s.Phase != phaseResult && (s.Result != nil || s.Phase != phaseOut && s.Accused != "" || strings.Contains(data, `"impostor":"`)) {
					t.Fatalf("the ending was sent early: %s", data)
				}
				if tc.impostor && s.Phase != phaseResult && (s.Word != "" || strings.Contains(data, `"`+word+`"`)) {
					t.Fatalf("the impostor was sent the word: %s", data)
				}
				if s.Phase == phaseCard && !ready {
					ready = true
					if !tc.deaf {
						for call.listener() == nil {
							time.Sleep(time.Millisecond)
						}
						call.listener()(r.guests[0].user, "long line", "earlier words")
					}
					if s.Impostor != tc.impostor || (s.Word == word) == tc.impostor || s.Category == "" {
						t.Fatalf("the card is wrong: %s", data)
					}
					me.want(204, "POST", "/api/ready", "")
				}
				if tc.jump && !jumped && s.Phase == phaseArgue && s.Doing == "speaking" && s.Ask == nil {
					jumped = true
					me.want(204, "POST", "/api/floor", `{"open":true}`)
					call.mu.Lock()
					heard := call.heard
					call.mu.Unlock()
					heard(r.guests[0].user, "jump", "Ada is bluffing")
				}
				if ask := s.Ask; ask != nil && ask.ID > answered && ask.Kind != kindTalk {
					answered = ask.ID
					answer := func(status int, text string) {
						me.want(status, "POST", "/api/answer", fmt.Sprintf(`{"id":%d,"text":%q}`, ask.ID, text))
					}
					switch ask.Kind {
					case kindClue:
						answer(400, "one two three four")
						if !tc.impostor {
							answer(400, word)
						}
						if !tc.typeClue {
							call.mu.Lock()
							heard := call.heard
							call.mu.Unlock()
							// The line was begun before the question, so only its new words count.
							long += " soggy bottom"
							heard(r.guests[0].user, "long line", long)
							heard("l-somebody", "noise", "not mine")
							for s.Ask == nil || s.Ask.Draft != "soggy bottom" {
								data, s, ok = next()
								if !ok {
									t.Fatal("no draft")
								}
								sent += data
							}
						}
						answer(204, "my clue")
					case kindVote:
						answer(400, "Nobody")
						answer(204, strings.ToLower(ask.Choices[0]))
					default:
						answer(204, "banana")
					}
				}
				if s.Phase == phaseResult {
					break
				}
			}
			r.rounds.Wait()
			res := last.Result
			if res == nil || res.Word != word || len(last.Rounds) == 0 || len(last.Rounds[0].Votes) != 5 || len(res.Notes) == 0 {
				t.Fatalf("result %+v", res)
			}
			for _, seat := range last.Seats {
				if len(seat.Clues) < clueRounds {
					t.Errorf("%s has the clues %v", seat.Name, seat.Clues)
				}
			}
			if !slices.ContainsFunc(last.History, func(l said) bool { return l.Kind == kindTalk }) {
				t.Error("there was no argument")
			}
			if jumped {
				if !slices.ContainsFunc(last.History, func(l said) bool { return l.Seat == "Nora" && l.Text == "Ada is bluffing" }) {
					t.Errorf("what was said after jumping in is missing: %v", last.History)
				}
				if call.interruptedLines == 0 {
					t.Error("jumping in stopped nobody")
				}
			}
			if tc.deaf && (last.Note == "" || len(call.said) == 0) {
				t.Errorf("note %q", last.Note)
			}
			if call.opened != 1 || call.closed != 1 {
				t.Errorf("opened %d times and closed %d", call.opened, call.closed)
			}
			if strings.Contains(sent, testSecret) {
				t.Error("the server sent the API secret")
			}
		})
	}
}

// Somebody who looks away is told what they missed, and the game goes on.
func TestMissedTurnsAreShown(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	call := newFakeCall()
	r := newRoom(ctx, call, fakeAIs(0, false))
	r.pace = testPace
	r.pace.clue = 30 * time.Millisecond
	seed := seedFor(t, "Nora", false)
	r.deal = func() uint64 { return seed }
	server := httptest.NewServer(r.handler(""))
	defer server.Close()
	defer cancel()
	me := newBrowser(ctx, t, server.URL)
	me.want(200, "POST", "/api/join", "")
	next := me.watch(ctx)
	next()
	me.want(204, "POST", "/api/start", `{"name":"Nora"}`)
	me.want(204, "POST", "/api/ready", "")
	missed := map[string]bool{}
	for {
		_, s, ok := next()
		if !ok {
			t.Fatal("the events ended")
		}
		missed[s.Missed] = true
		if s.Ask != nil && s.Missed != "" {
			t.Fatalf("asked again while told of missing %q", s.Missed)
		}
		if s.Phase == phaseResult {
			if s.Result == nil || !missed[kindVote] || !missed[kindClue] {
				t.Fatalf("missed %v, at the end %q, result %+v", missed, s.Missed, s.Result)
			}
			if n := s.Result.Notes[0]; n.Say == "" || n.Text == "" {
				t.Errorf("note %+v", n)
			}
			return
		}
	}
}

// Typing keeps a turn open past its time, and what was typed is not lost.
func TestTypingHoldsTheTurn(t *testing.T) {
	for _, kind := range []string{kindTalk, kindClue} {
		t.Run(kind, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			r := newRoom(ctx, newFakeCall(), nil)
			r.pace = testPace
			r.pace.clue = 30 * time.Millisecond
			who := &guest{id: "x", name: "Nora"}
			r.guests = []*guest{who}
			r.match = &match{phase: phaseArgue, people: map[string]*guest{"Nora": who}}
			type said struct {
				text string
				err  error
			}
			done := make(chan said, 1)
			started := time.Now()
			go func() {
				text, err := r.ask(ctx, who, kind, nil, "")
				done <- said{text, err}
			}()
			handler, id := r.handler(""), 0
			for typed := ""; len(typed) < 12; typed += "a" { // for longer than the floor lasts
				time.Sleep(20 * time.Millisecond)
				r.mu.Lock()
				if who.asking != nil {
					id = who.asking.ID
				}
				r.mu.Unlock()
				req := httptest.NewRequest("POST", "/api/typed", strings.NewReader(fmt.Sprintf(`{"id":%d,"text":%q}`, id, typed+"a")))
				req.AddCookie(&http.Cookie{Name: cookieName, Value: "x"})
				res := httptest.NewRecorder()
				handler.ServeHTTP(res, req)
				if res.Code != http.StatusNoContent {
					t.Fatalf("after %v: %d %s", time.Since(started), res.Code, res.Body)
				}
			}
			if got := <-done; got.err != nil || got.text != strings.Repeat("a", 12) {
				t.Fatalf("%+v", got)
			}
		})
	}
}

func TestMemories(t *testing.T) {
	past := []pastGame{
		{impostor: "Dev", word: "old", winner: winnerCrew},
		{impostor: "Ada", word: "fridge", winner: winnerCrew},
		{impostor: "Nora", word: "pizza", winner: winnerImpostor, rounds: []voteRound{
			{Votes: []ballot{{"Bruno", "Ada"}, {"Nora", "Ada"}, {"Ada", "Bruno"}}, Out: "Ada"},
		}},
	}
	seats := []string{"Ada", "Bruno", "Cleo", "Nora"}
	if memories(nil, seats, nil) != nil {
		t.Error("a first game has memories")
	}
	calm := memories(past, seats, func() bool { return false })
	if m := calm["Ada"]; !strings.Contains(m, "Voted against you: Bruno, Nora.") || !strings.Contains(m, "Nora was the impostor and got away with it") || strings.Contains(m, "grudge") || strings.Contains(m, "old") {
		t.Errorf("Ada recalls: %s", m)
	}
	if m := memories(past, seats, func() bool { return true }); !strings.Contains(m["Ada"], "grudge against") || strings.Contains(m["Cleo"], "grudge") {
		t.Errorf("grudges: %v", m)
	}
}

// Somebody who was voted out can end the game, and nobody else can.
func TestLeavingOnceOut(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	call := newFakeCall()
	r := newRoom(ctx, call, fakeAIs(time.Millisecond, true)) // all vote for the person
	r.pace = testPace
	r.pace.reveal = time.Minute
	seed := seedFor(t, "Nora", false)
	r.deal = func() uint64 { return seed }
	server := httptest.NewServer(r.handler(""))
	defer server.Close()
	defer cancel()
	me := newBrowser(ctx, t, server.URL)
	me.want(200, "POST", "/api/join", "")
	next := me.watch(ctx)
	next()
	me.want(204, "POST", "/api/start", `{"name":"Nora"}`)
	me.want(409, "POST", "/api/leave", "")
	me.want(204, "POST", "/api/ready", "")
	left := false
	for {
		data, s, ok := next()
		if !ok {
			t.Fatal("the events ended")
		}
		if s.Phase == phaseOut && !left {
			left = true
			if !s.Out || s.Accused != "Nora" || len(s.Rounds) != 1 || strings.Contains(data, `"impostor":"`) {
				t.Fatalf("voted out: %s", data)
			}
			me.want(409, "POST", "/api/floor", `{"open":true}`)
			me.want(204, "POST", "/api/leave", "")
		}
		if s.Phase == phaseResult {
			if !left || s.Result == nil || s.Result.Winner != "" || s.Result.Impostor == "" || s.Note != "" {
				t.Fatalf("left %v: %s", left, data)
			}
			break
		}
	}
	r.rounds.Wait()
	me.want(204, "POST", "/api/start", `{"name":"Nora"}`)
}

func TestClosedPageEndsTheGame(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	call := newFakeCall()
	r := newRoom(ctx, call, fakeAIs(0, false))
	r.pace = testPace
	r.pace.card = time.Minute
	server := httptest.NewServer(r.handler(""))
	defer server.Close()
	me := newBrowser(ctx, t, server.URL)
	me.want(200, "POST", "/api/join", "")
	page, closePage := context.WithCancel(ctx)
	next := me.watch(page)
	next()
	me.want(204, "POST", "/api/start", `{"name":"Nora"}`)
	closePage()
	r.rounds.Wait()
	if ctx.Err() != nil || call.closed != 1 {
		t.Fatalf("the game outlived the page: closed %d times", call.closed)
	}
}

// TestDemo serves the page with fake players and no network, to look at it:
//
//	IMPOSTOR_DEMO=localhost:8099 go test -run TestDemo -timeout 0 .
func TestDemo(t *testing.T) {
	addr := os.Getenv("IMPOSTOR_DEMO")
	if addr == "" {
		t.Skip("set IMPOSTOR_DEMO to an address")
	}
	call := newFakeCall()
	call.perWord = 300 * time.Millisecond
	makeRoom := func(ctx context.Context) (*room, error) {
		r := newRoom(ctx, call, fakeAIs(700*time.Millisecond, os.Getenv("IMPOSTOR_LONG") != ""))
		if os.Getenv("IMPOSTOR_ROLE") != "" {
			seed := seedFor(t, "Maximiliana Longname", os.Getenv("IMPOSTOR_ROLE") == winnerImpostor)
			r.deal = func() uint64 { return seed }
		}
		return r, nil
	}
	if err := listen(t.Context(), addr, os.Stdout, newHall(t.Context(), 100, makeRoom)); err != nil {
		t.Fatal(err)
	}
}
