// The Stream call of a voice room: the people's tokens and the AI players on it.
package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/GetStream/stream-agents-go/acceleration"
	"github.com/GetStream/stream-agents-go/agents"
	"github.com/GetStream/stream-agents-go/edge"
	"github.com/GetStream/stream-agents-go/stream"
)

const (
	callType = "default"
	listener = "Scribe" // the agent that only listens
	// joinWithin and speakWithin keep the table from hanging.
	joinWithin  = 40 * time.Second
	speakWithin = 20 * time.Second
	leaveWithin = 10 * time.Second
	cutWithin   = 250 * time.Millisecond

	// An agent answers what it hears unless it is stopped. Its replies are never
	// wanted, so it is given a model that thinks before it writes and room for
	// one token: the thinking uses it up and the reply is empty. The target is
	// named in full because a shortcut such as llm-fast falls back to another
	// model, which does speak.
	muteModel  = "gemini/gemini-3.8-flash"
	muteTokens = 1

	speechModel = "cartesia/sonic-preview"

	// agentConfig is stored in the Stream app. Stream ends a voice session after a
	// minute without conversation, which is short for somebody waiting for their
	// turn, and only a stored config can change that.
	agentConfig = "impostor-game-voice"
)

// voices gives each AI seat its own Cartesia voice.
var voices = map[string]string{
	"Ada":   "6ccbfb76-1fc6-48f7-b71d-91ac6298247b", // Tessa: warm woman
	"Bruno": "5ee9feff-1265-424a-9d7f-8e4d431a12c7", // Ronald: intense, deep man
	"Cleo":  "f762e181-ddc7-486e-9a48-636bd7e229d4", // Chloe: confident English woman
	"Dev":   "2d5b8c3a-116c-4741-acaf-ba4fa289eba2", // Benji: excited, cheerful man
	"Esme":  "09ed0318-2f4a-41b1-abe5-d11da7537c31", // Daphne: expressive, excited woman
	"Finn":  "df872fcd-da17-4b01-a49f-a80d7aaee95e", // Cameron: laid-back man
	"Gus":   "db69127a-dbaf-4fa9-b425-2fe67680c348", // Clint: raspy, rugged man
	"Hana":  "8d8ce8c9-44a4-46c4-b10f-9a927b99a853", // Connie: cheery young woman
}

// errCutOff is a line that stopped part way because someone was heard over it.
var errCutOff = errors.New("cut off by someone talking")

// streamCall is a room's calls on Stream. The people are on the main one, with
// an agent that only listens to them. Each AI player has a call to itself,
// because the router cuts a line off when its agent hears somebody talk over
// it, and it takes another agent's last line, transcribed late, for that.
type streamCall struct {
	id      string
	sides   []string // the calls of the AI players
	backend stream.Backend
	// join puts an agent on a call. Tests replace it.
	join func(ctx context.Context, seat, callID string) (*voiceAgent, <-chan stream.Event, error)

	mu        sync.Mutex
	agents    map[string]*voiceAgent // by seat, while a game is on
	rejoining sync.WaitGroup
}

// voiceAgent is one AI player on the call.
type voiceAgent struct {
	seat     string
	pipeline *stream.Pipeline
	spoken   chan struct{} // the line being said has finished
	cut      chan struct{} // the line being said was cut off
	sounding chan struct{} // the line being said can be heard

	mu     sync.Mutex
	saying bool
}

// newStreamCall makes the calls for this many AI players.
func newStreamCall(ctx context.Context, ais int) (*streamCall, error) {
	backend, err := stream.Backend{}.Resolve()
	if err != nil {
		return nil, fmt.Errorf("bad credentials: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, joinWithin)
	defer cancel()
	if _, err := agents.DefineAgent(ctx, backend, acceleration.AgentConfigRequest{
		Name:   agentConfig,
		Mode:   new(acceleration.AgentModeVoice),
		Sts:    new(""), // or Stream picks a speech-to-speech model, with which Say does nothing
		Limits: &acceleration.AgentLimits{MaxIdleTimeoutSeconds: new(int(gameWithin.Seconds()))},
	}); err != nil {
		return nil, redacted{fmt.Errorf("storing the voice settings: %w", err)}
	}
	calls, err := edge.New(edge.Options{})
	if err != nil {
		return nil, fmt.Errorf("setting up calls: %w", err)
	}
	ids := make([]string, ais+1)
	failures := make([]error, len(ids))
	var wg sync.WaitGroup
	for i := range ids {
		wg.Go(func() {
			call, err := calls.CreateCall(ctx, edge.Call{Type: callType}, edge.User{ID: "impostor-server"})
			if err != nil {
				failures[i] = redacted{fmt.Errorf("creating a call: %w", err)}
				return
			}
			ids[i] = call.ID
		})
	}
	wg.Wait()
	if err := errors.Join(failures...); err != nil {
		return nil, err
	}
	return &streamCall{id: ids[0], sides: ids[1:], backend: backend, join: joinCall}, nil
}

// invite is what a browser needs to join the call as userID.
func (c *streamCall) invite(userID string) (invitation, error) {
	token, err := c.backend.UserToken(userID, stream.UserTokenOptions{})
	if err != nil {
		return invitation{}, fmt.Errorf("making a token: %w", err)
	}
	return invitation{APIKey: c.backend.APIKey, Token: token, UserID: userID, CallType: callType, CallID: c.id, SideIDs: c.sides}, nil
}

// open puts a silent listener on the people's call, whose transcript goes to
// heard, and an agent on a call of its own for each seat.
func (c *streamCall) open(ctx context.Context, seats []string, heard func(userID, line, text string)) error {
	// A join in progress is not cancelled: the router could open the session
	// anyway, and then nothing here would know it has to be closed.
	stopped := ctx
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), joinWithin)
	defer cancel()
	c.mu.Lock()
	c.agents = map[string]*voiceAgent{}
	c.mu.Unlock()
	if err := stopped.Err(); err != nil {
		return fmt.Errorf("stopped before the agents joined: %w", err)
	}
	var wg sync.WaitGroup
	failures := make([]error, len(seats)+1)
	if len(seats) > len(c.sides) {
		return fmt.Errorf("there are calls for %d AI players, not %d", len(c.sides), len(seats))
	}
	ids := append([]string{c.id}, c.sides...)
	for i, seat := range append([]string{listener}, seats...) {
		wg.Go(func() {
			words := heard
			if i > 0 {
				words = nil
			}
			a, events, err := c.join(ctx, seat, ids[i])
			if err != nil {
				failures[i] = err
				return
			}
			c.mu.Lock()
			c.agents[seat] = a
			c.mu.Unlock()
			go c.keep(a, ids[i], events, words)
		})
	}
	wg.Wait()
	return errors.Join(failures...)
}

// keep follows an agent, and puts it back on its call if its connection to
// Stream is lost during a game. A voice session is not resumed by the SDK.
func (c *streamCall) keep(a *voiceAgent, callID string, events <-chan stream.Event, heard func(userID, line, text string)) {
	for a.watch(events, heard); ; a.watch(events, heard) {
		c.mu.Lock()
		on := c.agents[a.seat] == a
		if on {
			c.rejoining.Add(1)
		}
		c.mu.Unlock()
		if !on {
			return // it was taken off
		}
		log.Printf("%s fell off the call, putting it back", a.seat)
		ctx, cancel := context.WithTimeout(context.Background(), joinWithin)
		back, again, err := c.join(ctx, a.seat, callID)
		cancel()
		if err != nil {
			log.Print(err) // the game goes on with captions
			c.rejoining.Done()
			return
		}
		c.mu.Lock()
		if on = c.agents[a.seat] == a; on {
			c.agents[a.seat] = back
		}
		c.mu.Unlock()
		if !on { // the game ended meanwhile
			back.leave(context.Background())
			c.rejoining.Done()
			return
		}
		c.rejoining.Done()
		a, events = back, again
	}
}

// joinCall puts one agent on a call.
func joinCall(ctx context.Context, seat, callID string) (*voiceAgent, <-chan stream.Event, error) {
	a := &voiceAgent{
		seat:     seat,
		pipeline: stream.Accelerated(stream.Config{Interim: seat == listener, Logger: slog.New(slog.DiscardHandler)}),
		spoken:   make(chan struct{}, 1),
		cut:      make(chan struct{}, 1),
		sounding: make(chan struct{}, 1),
	}
	_, err := a.pipeline.JoinWith(ctx, acceleration.CreateSessionRequest{
		Agent:        new(agentConfig),
		StartVoice:   new(true),
		Call:         &acceleration.SessionCall{Type: callType, Id: callID},
		UserId:       new("ai-" + strings.ToLower(seat)),
		UserName:     new(seat),
		Instructions: new("You are a player in a party game. You never speak on your own."),
		Llm:          new(muteModel),
		MaxTokens:    new(muteTokens),
		ModelOverwrites: &acceleration.ModelOverwrites{
			Thinking: new(acceleration.ModelOverwritesThinkingHigh),
		},
		Tts:       new(speechModel),
		Voice:     new(cmp.Or(voices[seat], voices["Ada"])),
		Keyterms:  new(append([]string{"impostor", "clue", "vote"}, aiNames...)), // or it hears other words
		Languages: new([]string{"en"}),
		Search:    new("none"),
		Incognito: new(true),
		Tags:      &map[string]string{"project": "impostor"},
	})
	if err != nil {
		return nil, nil, redacted{fmt.Errorf("putting %s on the call: %w", seat, err)}
	}
	return a, a.pipeline.Events(), nil
}

// watch follows one agent until it has left the call.
func (a *voiceAgent) watch(events <-chan stream.Event, heard func(userID, line, text string)) {
	for event := range events {
		switch event.Kind {
		case "heard", "hearing":
			if heard != nil {
				heard(event.Participant.UserID, event.LineID, event.Text)
			}
		case "responding":
			// The second guard: abandon the reply before it can be spoken.
			if !a.busy() {
				if err := a.pipeline.Interrupt(); err != nil {
					log.Printf("%s: stopping a reply: %v", a.seat, redacted{err})
				}
			}
		case "speaking":
			if !strings.HasPrefix(event.Frame.String("turn_id"), "say-") || !a.busy() {
				log.Printf("OUT OF TURN: %s is saying %q", a.seat, event.Text)
				continue
			}
			poke(a.sounding)
		case "spoke":
			if strings.HasPrefix(event.Frame.String("turn_id"), "say-") {
				poke(a.spoken)
			}
		case "interrupted":
			if strings.HasPrefix(event.Frame.String("turn_id"), "say-") {
				log.Printf("%s was cut off after %d ms", a.seat, event.Frame.Int("heard_ms"))
				poke(a.cut)
			}
		case "error":
			log.Printf("%s: %v", a.seat, redacted{errors.New(event.Error)})
		}
	}
}

func poke(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (a *voiceAgent) busy() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.saying
}

func (a *voiceAgent) setBusy(saying bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.saying = saying
}

// say speaks text in seat's voice and returns when it has been heard, with how
// long the sound took to start.
func (c *streamCall) say(ctx context.Context, seat, text string) (time.Duration, error) {
	c.mu.Lock()
	a := c.agents[seat]
	c.mu.Unlock()
	if a == nil {
		return 0, fmt.Errorf("%s is not on the call", seat)
	}
	ctx, cancel := context.WithTimeout(ctx, speakWithin)
	defer cancel()
	for _, stale := range []chan struct{}{a.spoken, a.sounding, a.cut} {
		select {
		case <-stale:
		default:
		}
	}
	a.setBusy(true)
	defer a.setBusy(false)
	started := time.Now()
	if err := a.pipeline.Say(text, true); err != nil {
		return 0, redacted{fmt.Errorf("speaking for %s: %w", seat, err)}
	}
	var toSound time.Duration
	for {
		select {
		case <-a.sounding:
			toSound = time.Since(started)
		case <-a.spoken:
			// A cut can be reported after the synthesis has ended.
			select {
			case <-a.cut:
				return toSound, errCutOff
			case <-time.After(cutWithin):
				return toSound, nil
			case <-ctx.Done():
				return toSound, nil
			}
		case <-a.cut:
			return toSound, errCutOff
		case <-ctx.Done():
			// A person has taken the floor, or the game is over.
			if err := a.pipeline.Interrupt(); err != nil {
				log.Printf("%s: stopping a line: %v", a.seat, redacted{err})
			}
			return toSound, fmt.Errorf("waiting for %s to finish speaking: %w", seat, ctx.Err())
		}
	}
}

// close takes every agent off the call. It runs even when ctx has ended.
func (c *streamCall) close(ctx context.Context) {
	c.mu.Lock()
	agents := c.agents
	c.agents = nil
	c.mu.Unlock()
	var wg sync.WaitGroup
	for _, a := range agents {
		wg.Go(func() { a.leave(ctx) })
	}
	wg.Wait()
	c.rejoining.Wait() // one on its way back leaves by itself
}

func (a *voiceAgent) leave(ctx context.Context) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), leaveWithin)
	defer cancel()
	if err := a.pipeline.Leave(ctx); err != nil {
		log.Printf("%s may still be on the call: %v", a.seat, redacted{err})
	}
}
