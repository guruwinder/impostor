// The five models, reached through Stream Agents' router.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/GetStream/stream-agents-go/acceleration"
	"github.com/GetStream/stream-agents-go/stream"
)

const (
	callTimeout     = 90 * time.Second
	maxOutputTokens = 4000
)

// models is who sits at the table: label to router target.
var models = map[string]string{
	"Claude":   "anthropic/claude-opus-5-6",
	"GPT":      "openai/gpt-6.3-astra",
	"Gemini":   "gemini/gemini-4-neon",
	"Grok":     "xai/grok-4.7",
	"DeepSeek": "deepseek/DeepSeek-V4.1-Flash-1214",
}

// Person is nil: a model is not one.
func (m *routedModel) Person() *Human { return nil }

// errPass is a person with nothing to say.
var errPass = errors.New("nothing was said")

// errStop marks a failure every later call would repeat, so it ends the run.
var errStop = errors.New("stopping the run")

// keyInURL matches the API key in an address. The SDK quotes the address it
// could not dial.
var keyInURL = regexp.MustCompile(`api_key=[^&:\s"]+`)

// redacted is an error printed without the API key; errors.Is still sees through it.
type redacted struct{ error }

func (r redacted) Error() string { return keyInURL.ReplaceAllString(r.error.Error(), "api_key=***") }

func (r redacted) Unwrap() error { return r.error }

// connection is what a turn needs of a *stream.Model.
type connection interface {
	Ask(stream.Question) error
	Answers() <-chan stream.Answer
	Close() error
}

// routedModel is a Player that opens a new connection for each question, so a
// late reply cannot leak into the next one.
type routedModel struct {
	target string
	effort string // reasoning effort, empty for the model's own
	open   func(context.Context) (connection, error)
}

// newPlayers reads the credentials from the environment.
func newPlayers() (map[string]Player, error) {
	return routedPlayers(models)
}

// routedPlayers is a Player for each label, reached at its router target.
func routedPlayers(targets map[string]string) (map[string]Player, error) {
	client, err := stream.NewClient(stream.Backend{})
	if err != nil {
		return nil, fmt.Errorf("bad credentials: %w", err)
	}
	router := client.Router("")
	router.Tags = map[string]string{"project": "impostor"}
	players := map[string]Player{}
	for label, target := range targets {
		players[label] = &routedModel{target: target, open: func(ctx context.Context) (connection, error) {
			return router.LLM().Realtime(ctx, &acceleration.LlmOptions{Target: &target})
		}}
	}
	return players, nil
}

func (m *routedModel) Ask(ctx context.Context, instructions, prompt string) (_ string, _ Usage, failure error) {
	// Every error leaves through here, to be printed or saved with the game.
	defer func() {
		if failure != nil {
			failure = redacted{failure}
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	conn, err := m.open(ctx)
	if err != nil {
		var refused *stream.RouterError
		if errors.As(err, &refused) {
			switch {
			case refused.Status == http.StatusUnauthorized || refused.Status == http.StatusForbidden:
				// The router's message names the API key, so it is left out.
				err = fmt.Errorf("%w: bad credentials or no access (HTTP %d), check STREAM_API_KEY and STREAM_API_SECRET", errStop, refused.Status)
			case refused.PaymentRequired():
				err = fmt.Errorf("%w: out of credit (%s): %w", errStop, refused.Code, err)
			}
		}
		return "", Usage{}, fmt.Errorf("connecting to %s: %w", m.target, err)
	}
	defer func() { _ = conn.Close() }()

	err = conn.Ask(stream.Question{
		Instructions:    instructions,
		Messages:        []stream.Said{{Role: "user", Content: prompt}},
		MaxOutputTokens: maxOutputTokens,
		Format:          "json_object",
		ReasoningEffort: m.effort,
	})
	if err != nil {
		return "", Usage{}, fmt.Errorf("asking %s: %w", m.target, err)
	}
	for {
		select {
		case <-ctx.Done():
			return "", Usage{}, fmt.Errorf("no answer from %s: %w", m.target, ctx.Err())
		case answer, ok := <-conn.Answers():
			if !ok {
				return "", Usage{}, fmt.Errorf("%s closed without an answer", m.target)
			}
			usage := Usage{
				Model:        answer.Frame.String("model"),
				InputTokens:  answer.Frame.Int("input_tokens"),
				OutputTokens: answer.Frame.Int("output_tokens"),
				CostMicros:   answer.CostMicros,
			}
			switch {
			case answer.ErrorCode == "insufficient_credits":
				return "", usage, fmt.Errorf("%w: out of credit (%s): %s", errStop, answer.ErrorCode, answer.Error)
			case answer.Error != "" || answer.ErrorCode != "":
				return "", usage, fmt.Errorf("%s failed (%s): %s", m.target, answer.ErrorCode, answer.Error)
			case !answer.Done:
				continue
			}
			if why := answer.Frame.String("incomplete_reason"); why != "" {
				return "", usage, fmt.Errorf("the reply was cut short: %s", why)
			}
			return answer.Text, usage, nil
		}
	}
}

// hurried is a player who may not keep the table waiting: when an answer is
// not there in time, another model is asked for it too and the first one counts.
type hurried struct {
	Player
	spare Player
	after time.Duration
}

func (h hurried) Ask(ctx context.Context, instructions, prompt string) (string, Usage, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel() // stops whoever was slower
	type reply struct {
		text  string
		usage Usage
		err   error
	}
	replies := make(chan reply, 2)
	ask := func(p Player) {
		text, usage, err := p.Ask(ctx, instructions, prompt)
		replies <- reply{text, usage, err}
	}
	go ask(h.Player)
	waiting := 1
	late := time.After(h.after)
	for {
		select {
		case <-late:
			waiting++
			go ask(h.spare)
		case r := <-replies:
			if waiting--; r.err == nil || waiting == 0 {
				return r.text, r.usage, r.err
			}
		}
	}
}

// checkPlayers asks every player one tiny question at the same time and
// prints how each did.
func checkPlayers(ctx context.Context, players map[string]Player, out io.Writer) error {
	labels := slices.Sorted(maps.Keys(players))
	lines := make([]string, len(labels))
	failed := make([]bool, len(labels))
	var wg sync.WaitGroup
	for i, label := range labels {
		wg.Go(func() {
			started := time.Now()
			text, usage, err := players[label].Ask(ctx, "Answer with one JSON object and nothing else.",
				`Reply with exactly this JSON object: {"say": "ok"}`)
			if err == nil {
				_, _, err = parse(text)
			}
			verdict := "pass"
			if err != nil {
				verdict, failed[i] = "FAIL", true
			}
			lines[i] = fmt.Sprintf("%-10s%s %6.1fs  $%.4f  %s", label, verdict, time.Since(started).Seconds(),
				float64(usage.CostMicros)/1e6, usage.Model)
			if err != nil {
				lines[i] += "  " + strings.Join(strings.Fields(err.Error()), " ")
			}
		})
	}
	wg.Wait()
	for _, line := range lines {
		if _, err := fmt.Fprintln(out, line); err != nil {
			return fmt.Errorf("printing: %w", err)
		}
	}
	if slices.Contains(failed, true) {
		return errors.New("not every model answered")
	}
	return nil
}
