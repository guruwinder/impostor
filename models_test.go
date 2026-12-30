package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/GetStream/stream-agents-go/stream"
)

type fakeConnection struct{ answers chan stream.Answer }

func (f fakeConnection) Ask(stream.Question) error     { return nil }
func (f fakeConnection) Answers() <-chan stream.Answer { return f.answers }
func (f fakeConnection) Close() error                  { return nil }

// fakeModel answers every question with these frames, then closes if closed is set.
func fakeModel(closed bool, answers ...stream.Answer) *routedModel {
	return &routedModel{target: "acme/model", open: func(context.Context) (connection, error) {
		ch := make(chan stream.Answer, len(answers))
		for _, a := range answers {
			ch <- a
		}
		if closed {
			close(ch)
		}
		return fakeConnection{ch}, nil
	}}
}

func complete(incomplete string) stream.Answer {
	return stream.Answer{Text: `{"say":"ok"}`, Done: true, CostMicros: 7, Frame: stream.Frame{
		"model": "model", "input_tokens": 3.0, "output_tokens": 2.0, "incomplete_reason": incomplete,
	}}
}

func TestRoutedAnswers(t *testing.T) {
	want := Usage{Model: "model", InputTokens: 3, OutputTokens: 2, CostMicros: 7}
	for name, c := range map[string]struct {
		model *routedModel
		usage Usage
		err   string
	}{
		"normal": {fakeModel(false, stream.Answer{Delta: "{"}, stream.Answer{Balance: &stream.Balance{}}, complete("")), want, ""},
		"cut":    {fakeModel(false, complete("content_filter")), want, "content_filter"},
		"error":  {fakeModel(false, stream.Answer{Error: "boom", ErrorCode: "internal"}), Usage{}, "internal): boom"},
		"silent": {fakeModel(false), Usage{}, "deadline exceeded"},
		"closed": {fakeModel(true), Usage{}, "closed without an answer"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
			defer cancel()
			text, usage, err := c.model.Ask(ctx, "rules", "go")
			if usage != c.usage {
				t.Errorf("usage is %+v", usage)
			}
			if c.err == "" {
				if err != nil || text != `{"say":"ok"}` {
					t.Errorf("got %q, %v", text, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), c.err) || errors.Is(err, errStop) {
				t.Errorf("error is %v", err)
			}
		})
	}
}

func TestNoCreditEndsTheRunAfterOneAttempt(t *testing.T) {
	refusals := map[string]func(context.Context) (connection, error){
		"frame": fakeModel(false, stream.Answer{Error: "no credit left", ErrorCode: "insufficient_credits"}).open,
		"upgrade": func(context.Context) (connection, error) {
			return nil, &stream.RouterError{Status: 402, Code: "insufficient_credits"}
		},
		"credentials": func(context.Context) (connection, error) {
			return nil, &stream.RouterError{Status: 401}
		},
	}
	for name, open := range refusals {
		t.Run(name, func(t *testing.T) {
			var asked atomic.Int32
			players := map[string]Player{}
			for label := range models {
				players[label] = &routedModel{target: label, open: func(ctx context.Context) (connection, error) {
					asked.Add(1)
					return open(ctx)
				}}
			}
			g, err := NewGame(players, 1, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := g.Play(t.Context()); !errors.Is(err, errStop) {
				t.Errorf("error is %v", err)
			}
			if n := asked.Load(); n != 1 {
				t.Errorf("asked %d times", n)
			}
		})
	}
}

func TestDialErrorHidesTheKey(t *testing.T) {
	m := &routedModel{target: "acme/model", open: func(context.Context) (connection, error) {
		return nil, fmt.Errorf("stream: dialling wss://x/v1?api_key=SECRETKEY42: %w", io.EOF)
	}}
	_, _, err := m.Ask(t.Context(), "rules", "go")
	if !errors.Is(err, io.EOF) || strings.Contains(err.Error(), "SECRETKEY42") {
		t.Errorf("error is %v", err)
	}
}

func TestCheckPlayers(t *testing.T) {
	var out bytes.Buffer
	err := checkPlayers(t.Context(), map[string]Player{
		"Good": fakeModel(false, complete("")),
		"Bad":  fakeModel(true),
	}, &out)
	lines := strings.Split(out.String(), "\n")
	if err == nil || !strings.Contains(lines[0], "FAIL") || !strings.Contains(lines[1], "pass") {
		t.Errorf("got %v:\n%s", err, out.String())
	}
}
