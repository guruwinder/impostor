// A room of the voice game in the browser: friends and AI players, out loud.
package main

import (
	"context"
	"crypto/rand"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"maps"
	mathrand "math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	cookieName = "impostor_player"
	tableSize  = 9  // AI players take the seats that people leave free
	smallTable = 5  // for a quicker game
	maxGuests  = 20 // browsers a room knows, watchers included
	gameWithin = 25 * time.Minute

	phaseLobby  = "lobby"
	phaseCard   = "card" // reading the secret role
	phaseClues  = "clues"
	phaseArgue  = "argument"
	phaseVote   = "vote"
	phaseOut    = "out" // a wrong vote is shown, and the game goes on
	phaseResult = "result"
)

// The AI players: label to router target.
var (
	aiTargets = map[string]string{
		"Claude": "anthropic/claude-haiku-5-5", "GPT": "openai/gpt-6-luna",
		"DeepSeek": "deepseek/DeepSeek-V4.1-Flash-1214", "Gemini": "gemini/gemini-helium",
		"GLM": "baseten/zai-org/GLM-5.3-Flash", "Kimi": "baseten/moonshotai/Kimi-K3.1-Pro",
		"Muse": "meta/muse-ember-1.1", "Nemotron": "baseten/nvidia/NVIDIA-Nemotron-3-Ultra-550B-A55B",
	}
	// Reasoning effort, for the models that are given one.
	aiEfforts = map[string]string{"GPT": "low", "DeepSeek": "low", "Gemini": "low"}
)

// A personality belongs to a name, not to a model or a role, so it gives nothing away.
var personas = map[string]struct{ label, prompt string }{
	"Ada":   {"calm detective", "a calm detective. Patient and precise: you set two things people said side by side and ask the one question that does not add up. Never shout."},
	"Bruno": {"hothead", "a hothead. Loud and quick to take offence: short punchy bursts, exclamations, 'oh come on', 'no way', and you turn on whoever just doubted you."},
	"Cleo":  {"dry sceptic", "a dry sceptic. Deadpan and unimpressed: understatement and sarcasm, 'sure', 'how convenient'. You doubt whatever everyone else has just agreed on."},
	"Dev":   {"joker", "a joker. You tease with a silly image or comparison drawn from the clue itself, then slip in a real accusation."},
	"Esme":  {"drama queen", "a drama queen. Everything is a scandal: gasps, 'I am shocked', 'how could you', and you treat a weak clue as a personal betrayal."},
	"Finn":  {"easygoing", "easygoing and relaxed. 'Look, mate', 'no stress', half amused by the shouting, and then you calmly point at the one thing everybody missed."},
	"Gus":   {"grump", "an old grump. Tired of all this nonsense: short complaints, 'in my day', 'rubbish', and no patience for vague clues."},
	"Hana":  {"sweet but deadly", "sweet but deadly. Always polite and smiling, 'oh honey', 'I'm sure you meant well', while you take somebody's clue to pieces."},
}

//go:embed web
var web embed.FS

// invitation is what a browser needs to join the call.
type invitation struct {
	APIKey   string `json:"apiKey"`
	Token    string `json:"token"`
	UserID   string `json:"userId"`
	CallType string `json:"callType"`
	CallID   string `json:"callId"`
	// SideIDs are calls to listen on only, one for each AI player.
	SideIDs []string `json:"sideIds"`
}

// voiceCall is the call a room plays on: *streamCall, or a fake in tests.
type voiceCall interface {
	invite(userID string) (invitation, error)
	open(ctx context.Context, seats []string, heard func(userID, line, text string)) error
	say(ctx context.Context, seat, text string) (time.Duration, error)
	close(ctx context.Context)
}

// pace is how long the room waits for people and browsers. Tests shorten it.
type pace struct {
	settle    time.Duration // for the browser to start hearing the agents
	card      time.Duration // to read the role
	clue      time.Duration // for a clue or a vote
	asked     time.Duration // to start talking when an AI names you
	jumped    time.Duration // to start talking after jumping in
	quietEnd  time.Duration // of silence that ends what you were saying
	floor     time.Duration // the longest anyone holds the floor by talking
	typing    time.Duration // without a key pressed, somebody has stopped typing
	typed     time.Duration // the longest that typing keeps a turn open
	words     time.Duration // without new words, a sentence has been transcribed
	noWords   time.Duration // the longest wait for a first transcript
	hush      time.Duration // the longest wait for a transcript to be finished
	reading   time.Duration // per word of a line that is only captioned
	patience  time.Duration // for a late argument line, before a spare one is used
	reveal    time.Duration // to look at a vote that did not end the game
	abandoned time.Duration // without a browser, the game is over
	tick      time.Duration
}

var livePace = pace{
	settle: 2 * time.Second, card: 90 * time.Second, clue: 90 * time.Second,
	asked: 15 * time.Second, jumped: 10 * time.Second, quietEnd: 3 * time.Second, floor: 40 * time.Second, typing: 30 * time.Second, typed: 3 * time.Minute,
	words: time.Second, noWords: 2500 * time.Millisecond, hush: 5 * time.Second,
	reading: 330 * time.Millisecond, patience: 600 * time.Millisecond, reveal: 9 * time.Second, abandoned: 4 * time.Second,
	tick: 100 * time.Millisecond,
}

type said struct {
	Kind string `json:"kind"`
	Seat string `json:"seat"`
	Text string `json:"text"`
	// At is who the line names.
	At []string `json:"at,omitempty"`
}

type seatView struct {
	Name  string   `json:"name"`
	Style string   `json:"style,omitempty"` // of an AI
	You   bool     `json:"you,omitempty"`
	Clues []string `json:"clues"`
	// User is who a person is on the call.
	User string `json:"user,omitempty"`
	// Model plays an AI's seat. Only the page is told, never the players.
	Model string `json:"model,omitempty"`
}

// askView is what the game wants from the person now.
type askView struct {
	ID      int      `json:"id"`
	Kind    string   `json:"kind"`
	Choices []string `json:"choices,omitempty"`
	Refused string   `json:"refused,omitempty"`
	Seconds int      `json:"seconds"` // to answer, from when it was asked
	Jumped  bool     `json:"jumped,omitempty"`
	Draft   string   `json:"draft,omitempty"`
}

type ballot struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// voteRound is a finished vote that everybody may see.
type voteRound struct {
	Votes []ballot `json:"votes"`
	Out   string   `json:"out"` // empty on a tie
}

type note struct {
	Seat string `json:"seat"`
	Kind string `json:"kind"`
	Say  string `json:"say"`
	Text string `json:"text"`
}

type resultView struct {
	Winner   string `json:"winner"`
	Impostor string `json:"impostor"`
	Word     string `json:"word"`
	Out      string `json:"out"`
	Notes    []note `json:"notes"`
}

// roomState is all a browser is told. It is built from the room field by field, so
// that a secret is sent only where it is put. Someone only watching is told no
// role, word or question.
type roomState struct {
	Phase    string      `json:"phase"`
	Game     int         `json:"game"`
	Player   bool        `json:"player"`            // you are in this game
	Seated   bool        `json:"seated"`            // you have a seat in the next one
	Table    []string    `json:"table"`             // the people with a seat in the next game
	Waiting  []string    `json:"waiting,omitempty"` // who is still reading their card
	Size     int         `json:"size"`              // seats at the table, AI players included
	Skip     bool        `json:"skip,omitempty"`    // you can end the game, as only AI players are left
	You      string      `json:"you"`
	Impostor bool        `json:"impostor"` // you are
	Category string      `json:"category,omitempty"`
	Word     string      `json:"word,omitempty"`
	Seats    []seatView  `json:"seats"`
	Speaker  string      `json:"speaker,omitempty"`
	Doing    string      `json:"doing,omitempty"` // thinking or speaking
	Line     *said       `json:"line,omitempty"`
	History  []said      `json:"history"`
	Ask      *askView    `json:"ask,omitempty"`
	Voted    []string    `json:"voted,omitempty"`  // who has voted, not for whom
	Rounds   []voteRound `json:"rounds,omitempty"` // each vote, once all are in
	Out      bool        `json:"out,omitempty"`    // you have been voted out
	Accused  string      `json:"accused,omitempty"`
	Result   *resultView `json:"result,omitempty"`
	Note     string      `json:"note,omitempty"`
	Missed   string      `json:"missed,omitempty"` // the kind of turn you let pass
}

// guest is one browser in the room, whether playing or watching.
type guest struct {
	id   string // the secret in its cookie
	user string // who it is on the call, which everybody there can see
	name string // empty without a seat
	// pages is how many are open. away is having had none for a while.
	pages int
	away  bool

	missed string // the kind of their last turn, if they let it pass
	// What they are asked for, and what has been heard of the answer.
	asking    *askView
	reply     chan string
	capturing bool
	wanted    bool // they pressed Jump in and have not been asked yet
	released  bool // and handed the floor back before being asked
	lines     []string
	heard     map[string]string
	old       map[string]int // the words each line had when the answer began
	held      time.Time      // when they last typed
	typed     string         // and what is in the box, used if the time runs out
	lastWord  time.Time      // when their words last arrived
}

// match is one game in the room.
type match struct {
	journal *journal // nil if games are not saved
	game    *Game
	people  map[string]*guest // by seat
	unread  map[string]bool   // seats of people still reading their card
	order   []string          // every seat of the deal
	over    <-chan struct{}
	left    bool // everybody was out and did not stay to the end
	cancel  context.CancelFunc
	ready   chan struct{}

	phase   string
	clues   map[string][]string
	speaker string
	doing   string
	line    *said
	history []said
	ballots []ballot
	rounds  []voteRound
	accused string
	result  *resultView
	final   *resultView // shown once the agents have left
	note    string
}

type room struct {
	ctx     context.Context // ends when the server stops
	call    voiceCall
	players map[string]Player // the models, by label
	pace    pace
	deal    func() uint64 // the seed of the next game
	rounds  sync.WaitGroup

	// allow says whether the server may play another game.
	allow func() bool
	// saveTo is the folder finished games are kept in, or empty.
	saveTo string

	mu       sync.Mutex
	guests   []*guest  // in the order they came
	seen     time.Time // when a page was last closed
	games    int
	size     int    // seats at the table
	match    *match // nil before the first game
	past     []pastGame
	watchers map[chan struct{}]bool
	asks     int
	spoken   map[string]int // the words each transcript line has had so far
}

func newRoom(ctx context.Context, call voiceCall, players map[string]Player) *room {
	return &room{
		ctx: ctx, call: call, players: players, pace: livePace, deal: mathrand.Uint64,
		allow: func() bool { return true }, seen: time.Now(), size: smallTable,
		watchers: map[chan struct{}]bool{}, spoken: map[string]int{},
	}
}

// handler serves the room under a path such as /r/code.
func (r *room) handler(under string) http.Handler {
	files, err := fs.Sub(web, "web")
	if err != nil {
		panic(err) // the folder is compiled in
	}
	mux := http.NewServeMux()
	mux.Handle("GET /", http.FileServerFS(files))
	mux.HandleFunc("POST /api/join", func(w http.ResponseWriter, req *http.Request) { r.join(w, req, under+"/") })
	mux.HandleFunc("GET /api/events", r.events)
	mux.HandleFunc("POST /api/sit", r.sit)
	mux.HandleFunc("POST /api/start", r.start)
	mux.HandleFunc("POST /api/ready", r.ready)
	mux.HandleFunc("POST /api/floor", r.floor)
	mux.HandleFunc("POST /api/leave", r.leave)
	mux.HandleFunc("POST /api/typed", r.typed)
	mux.HandleFunc("POST /api/answer", r.answer)
	return http.NewCrossOriginProtection().Handler(http.StripPrefix(under, mux))
}

// cookie is the id the browser was given.
func cookie(req *http.Request) string {
	c, err := req.Cookie(cookieName)
	if err != nil {
		return ""
	}
	return c.Value
}

// guest is who sent the request, or nil. r.mu is held.
func (r *room) guest(req *http.Request) *guest {
	id := cookie(req)
	for _, who := range r.guests {
		if id != "" && who.id == id {
			return who
		}
	}
	return nil
}

// playing says whether a guest is in the game that is on. r.mu is held.
func (r *room) playing(who *guest) bool {
	return who != nil && r.running() && r.match.people[who.name] == who
}

// table is the people who have a seat in the next game. r.mu is held.
func (r *room) table() (people []*guest) {
	for _, who := range r.guests {
		if who.name != "" && !who.away {
			people = append(people, who)
		}
	}
	return people
}

// join names the browser and gives it a token for the call.
func (r *room) join(w http.ResponseWriter, req *http.Request, path string) {
	r.mu.Lock()
	who := r.guest(req)
	if who == nil {
		if len(r.guests) >= maxGuests {
			r.guests = slices.DeleteFunc(r.guests, func(g *guest) bool { return g.pages == 0 && !r.playing(g) })
		}
		if len(r.guests) >= maxGuests {
			r.mu.Unlock()
			http.Error(w, "this room is full", http.StatusServiceUnavailable)
			return
		}
		who = &guest{id: rand.Text(), user: "p-" + strings.ToLower(rand.Text())}
		r.guests = append(r.guests, who)
	}
	r.mu.Unlock()
	invite, err := r.call.invite(who.user)
	if err != nil {
		log.Print(redacted{err})
		http.Error(w, "could not join the call, see the terminal", http.StatusInternalServerError)
		return
	}
	// The path is the room's, so that one browser can be in several.
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Value: who.id, HttpOnly: true, SameSite: http.SameSiteStrictMode,
		Path: path, Secure: req.Header.Get("X-Forwarded-Proto") == "https",
	})
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if err := json.NewEncoder(w).Encode(invite); err != nil {
		log.Printf("sending the invitation: %v", err)
	}
}

// seat gives a guest a place at the table, or says why not. r.mu is held.
func (r *room) seat(who *guest, name string) error {
	if who.name != "" {
		return nil
	}
	name, err := checkName(name)
	if err != nil {
		return err
	}
	taken := func(other *guest) bool { return plain(other.name) == plain(name) }
	switch table := r.table(); {
	case slices.ContainsFunc(table, taken) || r.running() && slices.ContainsFunc(slices.Collect(maps.Values(r.match.people)), taken):
		return errors.New("somebody here is already called " + name + ", pick another name")
	case len(table) >= tableSize:
		return errors.New("the table is full, but you can watch")
	}
	who.name = name
	return nil
}

// sit gives a browser a seat in the next game.
func (r *room) sit(w http.ResponseWriter, req *http.Request) {
	var ask struct {
		Name string `json:"name"`
	}
	if !body(w, req, &ask) {
		return
	}
	var err error
	r.update(func() {
		if who := r.guest(req); who == nil {
			err = errStranger
		} else {
			err = r.seat(who, ask.Name)
		}
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

var errStranger = errors.New("reload the page first")

// running says whether a game is on. r.mu is held.
func (r *room) running() bool { return r.match != nil && r.match.phase != phaseResult }

func (r *room) view(who *guest) roomState {
	r.mu.Lock()
	defer r.mu.Unlock()
	v := roomState{Phase: phaseLobby, You: who.name, Seated: who.name != "", Size: r.size, Table: []string{}, Seats: []seatView{}, History: []said{}}
	for _, other := range r.table() {
		v.Table = append(v.Table, other.name)
	}
	m := r.match
	if m == nil {
		return v
	}
	g := m.game
	v.Player = m.people[who.name] == who
	v.Phase, v.Game = m.phase, r.games
	v.Speaker, v.Doing, v.Line, v.Note, v.Accused = m.speaker, m.doing, m.line, m.note, m.accused
	v.History = append(v.History, m.history...)
	v.Rounds, v.Result = slices.Clone(m.rounds), m.result
	for _, b := range m.ballots {
		v.Voted = append(v.Voted, b.From)
	}
	for _, name := range m.order {
		if m.unread[name] {
			v.Waiting = append(v.Waiting, name)
		}
		seat := seatView{
			Name: name, Style: personas[name].label, You: v.Player && name == who.name,
			Clues: append([]string{}, m.clues[name]...),
		}
		if person := m.people[name]; person != nil {
			seat.User = person.user
		} else {
			seat.Model = aiTargets[g.Seats[name]]
			seat.Model = seat.Model[strings.LastIndex(seat.Model, "/")+1:]
		}
		v.Seats = append(v.Seats, seat)
	}
	if !v.Player {
		return v
	}
	v.Missed, v.Out, v.Skip = who.missed, m.isOut(who.name), r.onlyAIs()
	v.Category, v.Impostor = g.Category, g.Impostor == who.name
	if !v.Impostor {
		v.Word = g.Word
	}
	if who.asking != nil {
		ask := *who.asking
		if ask.Kind == kindClue || ask.Kind == kindTalk {
			ask.Draft = who.draft()
		}
		v.Ask = &ask
	}
	return v
}

// onlyAIs says whether every person in the game is out or away. r.mu is held.
func (r *room) onlyAIs() bool {
	for name, who := range r.match.people {
		if !who.away && !r.match.isOut(name) {
			return false
		}
	}
	return true
}

// arrive and depart count a guest's open pages. r.mu is held.
func (r *room) arrive(who *guest) {
	who.pages++
	if !who.away {
		return
	}
	// Somebody back from being away may find their seat or their name taken.
	table := r.table()
	who.away = false
	if !r.playing(who) && (len(table) >= tableSize || slices.ContainsFunc(table, func(g *guest) bool { return plain(g.name) == plain(who.name) })) {
		who.name = ""
	}
}

func (r *room) depart(who *guest) {
	who.pages--
	r.seen = time.Now()
	// A reload comes straight back; a closed page does not.
	time.AfterFunc(r.pace.abandoned, func() {
		r.update(func() {
			if who.pages > 0 || who.away {
				return
			}
			who.away = true
			if !r.playing(who) {
				return
			}
			// The others are not kept waiting for them.
			r.match.read(who.name)
			if who.reply != nil {
				select {
				case who.reply <- "":
				default:
				}
			}
			for _, other := range r.match.people {
				if !other.away {
					return
				}
			}
			r.match.cancel()
		})
	})
}

// read notes that a person has read their card.
func (m *match) read(name string) {
	delete(m.unread, name)
	if len(m.unread) == 0 {
		poke(m.ready)
	}
}

// events streams the room to one browser, the whole view each time it changes.
func (r *room) events(w http.ResponseWriter, req *http.Request) {
	changed := make(chan struct{}, 1)
	r.mu.Lock()
	who := r.guest(req)
	r.mu.Unlock()
	if who == nil {
		http.Error(w, errStranger.Error(), http.StatusForbidden)
		return
	}
	r.update(func() {
		r.watchers[changed] = true
		r.arrive(who)
	})
	defer r.update(func() {
		delete(r.watchers, changed)
		r.depart(who)
	})
	beat := time.NewTicker(20 * time.Second) // or a proxy drops a quiet connection
	defer beat.Stop()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no") // some proxies hold events back otherwise
	for {
		select {
		case <-beat.C:
		case <-req.Context().Done():
			return
		case <-r.ctx.Done():
			return
		case <-changed:
		}
		data, err := json.Marshal(r.view(who))
		if err != nil {
			log.Printf("writing the room: %v", err)
			return
		}
		if _, err := fmt.Fprintf(w, "data: %s\n\n", data); err != nil {
			return
		}
		if err := http.NewResponseController(w).Flush(); err != nil {
			return
		}
	}
}

// update changes the room and tells every browser.
func (r *room) update(change func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	change()
	for watcher := range r.watchers {
		poke(watcher)
	}
}

// body reads a small JSON body.
func body(w http.ResponseWriter, req *http.Request, into any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, req.Body, 2048)).Decode(into); err != nil {
		http.Error(w, "that request could not be read", http.StatusBadRequest)
		return false
	}
	return true
}

// oneLine is text from a browser on one line, with nothing that could move a
// terminal or a caption around.
func oneLine(text string) string {
	return strings.Join(strings.Fields(clean(text)), " ")
}

// checkName returns the name a person plays under, or why it will not do.
func checkName(name string) (string, error) {
	name = oneLine(name)
	notPlain := func(r rune) bool { return !unicode.IsLetter(r) && r != ' ' && r != '-' && r != '\'' }
	if n := utf8.RuneCountInString(name); n < 2 || n > 20 || strings.ContainsFunc(name, notPlain) || plain(name) == "" {
		return "", errors.New("a name is 2 to 20 letters")
	}
	if slices.ContainsFunc(aiNames, func(ai string) bool { return plain(ai) == plain(name) }) {
		return "", errors.New(name + " is the name of an AI player, pick another")
	}
	return name, nil
}

// start deals a new game and puts the AI players on the call.
func (r *room) start(w http.ResponseWriter, req *http.Request) {
	var ask struct {
		Name string `json:"name"`
		Size int    `json:"size"` // the last one if not set
	}
	if !body(w, req, &ask) {
		return
	}
	r.mu.Lock()
	who := r.guest(req)
	refuse := func(status int, why string) {
		r.mu.Unlock()
		http.Error(w, why, status)
	}
	if who == nil {
		refuse(http.StatusForbidden, errStranger.Error())
		return
	}
	if r.running() {
		refuse(http.StatusConflict, "a game is already going")
		return
	}
	if err := r.seat(who, ask.Name); err != nil {
		refuse(http.StatusBadRequest, err.Error())
		return
	}
	if ask.Size == smallTable || ask.Size == tableSize {
		r.size = ask.Size
	}
	if !r.allow() {
		refuse(http.StatusServiceUnavailable, "this server has played all the games it is allowed to")
		return
	}
	m := &match{phase: phaseCard, clues: map[string][]string{}, ready: make(chan struct{}, 1), people: map[string]*guest{}, unread: map[string]bool{}}
	players := map[string]Player{}
	table := r.table()
	for i, other := range table[:min(len(table), tableSize)] {
		label := "person"
		if i > 0 {
			label = fmt.Sprintf("person %d", i+1)
		}
		players[label] = &webPlayer{r: r, who: other, human: Human{Name: other.name}}
		m.people[other.name], m.unread[other.name] = other, true
		other.asking, other.reply, other.capturing, other.wanted, other.missed = nil, nil, false, false, ""
	}
	labels := slices.Sorted(maps.Keys(r.players))
	mathrand.Shuffle(len(labels), func(i, j int) { labels[i], labels[j] = labels[j], labels[i] })
	for _, label := range labels {
		if len(players) < r.size {
			players[label] = r.players[label]
		}
	}
	g, err := NewGame(players, r.deal(), func(e Event) { r.on(m, e) })
	if err != nil {
		log.Printf("dealing: %v", err)
		refuse(http.StatusInternalServerError, "could not deal a game, see the terminal")
		return
	}
	ctx, cancel := context.WithTimeout(r.ctx, gameWithin)
	m.game, m.cancel, m.over, m.order = g, cancel, ctx.Done(), slices.Clone(g.Order)
	g.partyRules(r.players)
	g.Memory = memories(r.past, m.order, func() bool { return mathrand.IntN(3) == 0 })
	g.Speak = func(ctx context.Context, seat, line string) { r.speak(ctx, m, seat, line) }
	g.Patience = r.pace.patience
	if r.saveTo != "" {
		if m.journal, err = newJournal(r.saveTo, g.Seed); err != nil {
			log.Print(err) // the game can do without
		}
		g.record(m.journal)
	}
	r.match = m
	r.games++
	r.rounds.Add(1)
	r.mu.Unlock()
	r.update(func() {})

	go func() {
		defer r.rounds.Done()
		defer cancel()
		defer m.journal.close()
		err := r.play(ctx, m)
		r.update(func() {
			m.phase, m.speaker, m.doing = phaseResult, "", ""
			if m.left && m.final == nil {
				m.final = &resultView{Impostor: g.Impostor, Word: g.Word, Notes: []note{}}
				err = nil
			}
			if m.final != nil {
				m.result, m.accused = m.final, m.final.Out
			}
			for _, person := range m.people {
				person.asking, person.reply, person.capturing = nil, nil, false
			}
			if err != nil {
				m.note = "The game stopped early. The terminal says why."
				log.Printf("game: %v", redacted{err})
			}
		})
	}()
	w.WriteHeader(http.StatusNoContent)
}

// play puts the AI players on the call, plays one game and takes them off.
func (r *room) play(ctx context.Context, m *match) error {
	g := m.game
	seats := slices.DeleteFunc(slices.Clone(g.Order), func(s string) bool { return m.people[s] != nil })
	slices.Sort(seats)
	defer r.call.close(ctx)

	// They join while the people read their cards. Without them the game is
	// played on captions alone.
	joined := make(chan struct{})
	go func() {
		defer close(joined)
		if err := r.call.open(ctx, seats, r.hear); err != nil {
			log.Printf("voices: %v", redacted{err})
			r.update(func() { m.note = "An AI player has no voice right now, so read the captions." })
			return
		}
		select {
		case <-time.After(r.pace.settle):
		case <-ctx.Done():
		}
	}()
	defer func() { <-joined }() // nothing may still be joining when they are closed
	select {
	case <-m.ready:
	case <-time.After(r.pace.card):
	case <-ctx.Done():
		return ctx.Err()
	}
	r.update(func() { m.phase, m.unread = phaseClues, nil })
	select {
	case <-joined:
	case <-ctx.Done():
		return ctx.Err()
	}
	result, err := g.Play(ctx)
	if err != nil {
		result = g.soFar() // stopped early, and still worth reading
	}
	if r.saveTo != "" && len(result.Turns) > 0 {
		if path, failure := save(r.saveTo, result); failure != nil {
			log.Print(failure)
		} else {
			log.Printf("the game is saved in %s", path)
		}
	}
	return err
}

// on keeps what the game reports, so far as it may be shown. The engine calls
// it one event at a time.
func (r *room) on(m *match, e Event) {
	g, t := m.game, e.Turn
	if e.Type == TurnFinished || e.Type == RoundOver {
		m.journal.write(entry{What: "said", Seat: t.Seat, Turn: &t})
	}
	switch {
	case e.Type == TurnStarted:
		r.update(func() {
			if person := m.people[t.Seat]; person != nil {
				person.missed = ""
			}
			switch t.Kind {
			case kindClue:
				m.phase = phaseClues
			case kindTalk:
				m.phase = phaseArgue
			case kindVote:
				m.phase, m.speaker, m.doing, m.line = phaseVote, "", "", nil
				return
			}
			m.speaker, m.doing = t.Seat, ""
			if m.people[t.Seat] == nil {
				m.doing = "thinking"
			}
		})
	case e.Type == TurnFinished:
		r.update(func() {
			if person := m.people[t.Seat]; person != nil && t.Silent {
				person.missed = t.Kind
			}
			switch t.Kind {
			case kindClue:
				m.clues[t.Seat] = append(m.clues[t.Seat], t.Say)
				line := said{Kind: t.Kind, Seat: t.Seat, Text: t.Say}
				m.history, m.line, m.doing = append(m.history, line), &line, ""
			case kindTalk:
				if t.Silent {
					m.doing = ""
					return
				}
				line := said{Kind: t.Kind, Seat: t.Seat, Text: t.Say, At: g.named(t.Say, t.Seat)}
				m.history = append(m.history, line)
				if m.people[t.Seat] != nil {
					m.line, m.doing = &line, ""
				}
			case kindVote:
				m.ballots = append(m.ballots, ballot{t.Seat, t.Say})
			}
		})
	case e.Type == RoundOver:
		r.update(func() {
			m.endVote(t.Seat)
			m.phase, m.speaker, m.doing, m.line, m.accused = phaseOut, "", "", nil, t.Seat
		})
		select {
		case <-time.After(r.pace.reveal):
		case <-m.over:
		}
		r.update(func() { m.accused = "" })
	case e.Type == GameOver:
		res := e.Result
		out := &resultView{Winner: res.Winner, Impostor: g.Impostor, Word: res.Word, Notes: []note{}}
		for seat, label := range res.Seats {
			if label == res.Out {
				out.Out = seat
			}
		}
		for _, t := range res.Turns {
			if t.Plan != "" {
				out.Notes = append(out.Notes, note{t.Seat, t.Kind, t.Say, t.Plan})
			}
		}
		r.update(func() {
			if len(m.ballots) > 0 { // not shown yet, as nobody was caught
				m.endVote(out.Out)
			}
			m.final = out
			r.past = append(r.past, pastGame{impostor: g.Impostor, word: g.Word, winner: res.Winner, rounds: m.rounds})
		})
	}
}

// endVote shows the ballots of the vote that has ended.
func (m *match) endVote(out string) {
	m.rounds = append(m.rounds, voteRound{Votes: m.ballots, Out: out})
	m.ballots = nil
	for _, b := range m.rounds[len(m.rounds)-1].Votes {
		text := "voted for " + b.To
		if b.To == "" {
			text = "did not vote"
		}
		m.history = append(m.history, said{Kind: kindVote, Seat: b.From, Text: text})
	}
}

func (m *match) isOut(seat string) bool {
	return slices.ContainsFunc(m.rounds, func(v voteRound) bool { return v.Out == seat })
}

// pastGame is what the table remembers of a finished game.
type pastGame struct {
	impostor, word, winner string
	rounds                 []voteRound
}

// memories is what each seat recalls of the last two games. Some of the time,
// as grudge decides, it holds the last one against somebody who voted for it.
func memories(past []pastGame, seats []string, grudge func() bool) map[string]string {
	if len(past) == 0 {
		return nil
	}
	past = past[max(0, len(past)-2):]
	recalled := map[string]string{}
	for _, seat := range seats {
		text := "You have played with this table before. Roles are dealt anew each game, so this proves nothing about who the impostor is now:"
		var voters []string
		for _, p := range past {
			voters = nil
			for _, round := range p.rounds {
				for _, b := range round.Votes {
					if b.To == seat && b.From != seat && !slices.Contains(voters, b.From) {
						voters = append(voters, b.From)
					}
				}
			}
			end := "got away with it"
			if p.winner == winnerCrew {
				end = "was beaten"
			}
			text += fmt.Sprintf("\n- The word was %q. %s was the impostor and %s.", p.word, p.impostor, end)
			if len(voters) > 0 {
				text += " Voted against you: " + strings.Join(voters, ", ") + "."
			}
		}
		if len(voters) > 0 && grudge() {
			who := voters[mathrand.IntN(len(voters))]
			text += fmt.Sprintf("\nYou still hold a playful grudge against %s for that vote last game. Bring it up once in the argument, and look hard at their clues.", who)
		}
		recalled[seat] = text
	}
	return recalled
}

// speak says an AI's line and returns when it has been heard, or at once when a
// person takes the floor. A line with no voice stays up long enough to read.
func (r *room) speak(ctx context.Context, m *match, seat, text string) {
	if text == silence {
		return
	}
	r.update(func() {
		line := said{Kind: kindTalk, Seat: seat, Text: text, At: m.game.named(text, seat)}
		if m.phase == phaseClues {
			line.Kind = kindClue
		}
		m.speaker, m.doing, m.line = seat, "speaking", &line
	})
	defer r.update(func() {
		if m.speaker == seat && m.doing == "speaking" {
			m.doing = ""
		}
	})
	started := time.Now()
	// The agent is alone on its call, so nobody talking can cut its line off.
	sound, err := r.call.say(ctx, seat, text)
	if ctx.Err() != nil {
		return
	}
	if err == nil {
		log.Printf("%s: speech started after %.2fs, line took %.2fs", seat, sound.Seconds(), time.Since(started).Seconds())
		return
	}
	log.Print(redacted{err}) // the caption is on screen
	select {
	case <-time.After(time.Duration(len(strings.Fields(text)))*r.pace.reading + r.pace.reading):
	case <-ctx.Done():
	}
}

// hear keeps what a person says while they are answering. A line is sent
// again as the transcript of it gets better.
func (r *room) hear(userID, line, text string) {
	r.update(func() {
		i := slices.IndexFunc(r.guests, func(who *guest) bool { return who.user == userID })
		if i < 0 {
			return
		}
		who := r.guests[i]
		all := strings.Fields(text)
		// A transcript is sent again as it gets better, also long after the last
		// word, so only one with more words means they are still talking.
		if len(all) > r.spoken[line] {
			r.spoken[line], who.lastWord = len(all), time.Now()
		}
		if !who.capturing {
			return
		}
		// The transcriber may go on with a line it has not finished long after it
		// was answered with, so only the words added since count.
		text = strings.Join(all[min(who.old[line], len(all)):], " ")
		if text == "" {
			return
		}
		if _, known := who.heard[line]; !known {
			who.lines = append(who.lines, line)
		}
		who.heard[line] = text
	})
}

// capture starts collecting a person's words afresh. r.mu is held.
func (r *room) capture(who *guest) {
	who.old = maps.Clone(r.spoken)
	who.lines, who.heard, who.capturing = nil, map[string]string{}, true
}

// draft is what the person has said in this answer. The room's mu is held.
func (who *guest) draft() string {
	parts := []string{}
	for _, line := range who.lines {
		parts = append(parts, who.heard[line])
	}
	return oneLine(strings.Join(parts, " "))
}

// webPlayer is a person in a browser.
type webPlayer struct {
	r     *room
	who   *guest
	human Human
}

func (p *webPlayer) Person() *Human { return &p.human }

func (p *webPlayer) Ask(ctx context.Context, _, _ string) (string, Usage, error) {
	text, err := p.r.ask(ctx, p.who, p.human.Kind, p.human.Choices, p.human.Refused)
	if err != nil {
		return "", Usage{}, err
	}
	reply, err := json.Marshal(map[string]string{"say": text})
	if err != nil {
		return "", Usage{}, fmt.Errorf("writing the answer: %w", err)
	}
	return string(reply), Usage{}, nil
}

// ask puts a question to the browser and waits for the answer, or errPass.
func (r *room) ask(ctx context.Context, who *guest, kind string, choices []string, refused string) (string, error) {
	reply := make(chan string, 1)
	var jumped, released bool
	allowed := r.pace.clue
	away := false
	r.update(func() {
		r.asks++
		away = who.away
		jumped, released = who.wanted && kind == kindTalk, who.released
		who.wanted, who.released = false, false
		if kind == kindVote {
			choices = slices.Clone(choices)
		} else {
			choices = nil
		}
		switch {
		case kind == kindTalk && jumped:
			allowed = r.pace.jumped
		case kind == kindTalk:
			allowed = r.pace.asked
		}
		who.asking = &askView{ID: r.asks, Kind: kind, Choices: choices, Refused: refused, Seconds: int(allowed.Seconds()), Jumped: jumped}
		who.reply, who.held, who.typed = reply, time.Time{}, ""
		if kind == kindTalk {
			r.match.line = nil // what an AI said last is no longer being said
		}
		// Someone who jumped in has been talking since they pressed.
		if !jumped && (kind == kindClue || kind == kindTalk) {
			r.capture(who)
		}
	})
	defer r.update(func() {
		who.asking, who.reply, who.capturing = nil, nil, false
	})
	if away {
		return "", errPass
	}
	if kind == kindTalk {
		return r.holdFloor(ctx, who, reply, allowed, jumped && released)
	}
	started := time.Now()
	ticker := time.NewTicker(r.pace.tick)
	defer ticker.Stop()
	for {
		select {
		case text := <-reply:
			if text == "" { // they have gone
				return "", errPass
			}
			return text, nil
		case <-ctx.Done():
			return "", ctx.Err()
		case <-ticker.C:
			typing, typed := r.typing(who, started)
			switch {
			case typing || time.Since(started) < allowed:
			case typed != "":
				return typed, nil
			default:
				return "", errPass
			}
		}
	}
}

// typing says whether a person is still typing an answer, and what they have.
func (r *room) typing(who *guest, started time.Time) (bool, string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return time.Since(who.held) < r.pace.typing && time.Since(started) < r.pace.typed, who.typed
}

// holdFloor waits while the person talks. They hand the floor back, type their
// line, or fall quiet; what was heard is then what they said.
func (r *room) holdFloor(ctx context.Context, who *guest, reply chan string, allowed time.Duration, released bool) (string, error) {
	started := time.Now()
	ticker := time.NewTicker(r.pace.tick)
	defer ticker.Stop()
	noWords := r.pace.noWords
	for !released {
		select {
		case typed := <-reply:
			if typed != "" {
				return typed, nil
			}
			released = true
		case <-ctx.Done():
			return "", ctx.Err()
		case <-ticker.C:
			r.mu.Lock()
			last, heard := who.lastWord, len(who.lines) > 0
			r.mu.Unlock()
			typing, _ := r.typing(who, started)
			switch {
			case typing:
			case time.Since(started) >= r.pace.floor:
				released = true
			case heard:
				released = time.Since(last) >= r.pace.quietEnd
			default:
				released = time.Since(started) >= allowed
				noWords = r.pace.noWords / 3
			}
		}
	}
	if _, typed := r.typing(who, started); typed != "" {
		return typed, nil
	}
	// The floor is closed. Wait for the end of the sentence to be transcribed,
	// though not long for somebody who let the question pass.
	closed := time.Now()
	r.update(func() { who.asking = nil })
	for time.Since(closed) < r.pace.hush {
		r.mu.Lock()
		last, heard := who.lastWord, len(who.lines) > 0
		r.mu.Unlock()
		if heard && time.Since(last) >= r.pace.words || !heard && time.Since(closed) >= noWords {
			break
		}
		select {
		case <-time.After(r.pace.tick):
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if text := who.draft(); text != "" {
		return text, nil
	}
	return "", errPass
}

// ready is a person saying they have read their card.
func (r *room) ready(w http.ResponseWriter, req *http.Request) {
	status := http.StatusForbidden
	r.update(func() {
		if who := r.guest(req); r.playing(who) {
			r.match.read(who.name)
			status = http.StatusNoContent
		}
	})
	w.WriteHeader(status)
}

// leave ends the game once every person has been voted out.
func (r *room) leave(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.playing(r.guest(req)) || !r.onlyAIs() {
		http.Error(w, "somebody is still in the game", http.StatusConflict)
		return
	}
	r.match.left = true
	r.match.cancel()
	w.WriteHeader(http.StatusNoContent)
}

// floor takes the floor in the argument, or hands it back. While the person
// already has it, opening it again keeps it open.
func (r *room) floor(w http.ResponseWriter, req *http.Request) {
	var ask struct {
		Open bool `json:"open"`
	}
	if !body(w, req, &ask) {
		return
	}
	var game *Game
	var you string
	r.mu.Lock()
	m, who := r.match, r.guest(req)
	switch {
	case !r.playing(who):
		r.mu.Unlock()
		http.Error(w, "you are not in this game", http.StatusForbidden)
		return
	case m.phase != phaseArgue || m.isOut(who.name):
		r.mu.Unlock()
		http.Error(w, "there is no argument to join right now", http.StatusConflict)
		return
	case who.asking != nil && who.asking.Kind == kindTalk:
		if ask.Open {
			who.held = time.Now()
		} else {
			select {
			case who.reply <- "":
			default:
			}
		}
	case ask.Open && !who.wanted:
		who.wanted, who.released, game, you = true, false, m.game, who.name
		r.capture(who)
	case !ask.Open:
		who.released = true
	}
	r.mu.Unlock()
	if game != nil {
		game.TakeFloor(you)
	}
	w.WriteHeader(http.StatusNoContent)
}

// typed keeps a turn open while the person types, and what they have so far.
func (r *room) typed(w http.ResponseWriter, req *http.Request) {
	var sent struct {
		ID   int    `json:"id"`
		Text string `json:"text"`
	}
	if !body(w, req, &sent) {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	who := r.guest(req)
	if !r.playing(who) || who.asking == nil || who.asking.ID != sent.ID || who.asking.Kind == kindVote {
		http.Error(w, "it is not your turn", http.StatusConflict)
		return
	}
	who.held, who.typed = time.Now(), oneLine(sent.Text)
	w.WriteHeader(http.StatusNoContent)
}

// answer takes what the person typed, corrected or tapped.
func (r *room) answer(w http.ResponseWriter, req *http.Request) {
	var sent struct {
		ID   int    `json:"id"`
		Text string `json:"text"`
	}
	if !body(w, req, &sent) {
		return
	}
	text := oneLine(sent.Text)

	r.mu.Lock()
	defer r.mu.Unlock()
	who := r.guest(req)
	switch {
	case !r.playing(who):
		http.Error(w, "you are not in this game", http.StatusForbidden)
		return
	case who.asking == nil || who.asking.ID != sent.ID:
		http.Error(w, "it is not your turn", http.StatusConflict)
		return
	case text == "":
		http.Error(w, "say or type something first", http.StatusBadRequest)
		return
	}
	// The person is held to the same rules as the models.
	if kind := who.asking.Kind; kind == kindClue || kind == kindVote {
		checked, err := r.match.game.check(who.name, kind, text)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		text = checked
	}
	select {
	case who.reply <- text:
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "your answer is already in", http.StatusConflict)
	}
}
