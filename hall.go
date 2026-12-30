// The rooms of the voice game: each has a link, its own calls and its own games.
package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	tooSlow   = 6 * time.Second // for one answer of an AI, before another is asked too
	maxRooms  = 5
	idleAfter = 10 * time.Minute // an empty room may make way for a new one
)

// hall keeps the rooms, in memory only.
type hall struct {
	ctx     context.Context
	newRoom func(ctx context.Context) (*room, error)
	left    atomic.Int64 // games this server may still start

	making sync.Mutex // one room is made at a time
	mu     sync.Mutex
	rooms  map[string]*room // by the code in their link
}

func newHall(ctx context.Context, maxGames int, makeRoom func(ctx context.Context) (*room, error)) *hall {
	h := &hall{ctx: ctx, newRoom: makeRoom, rooms: map[string]*room{}}
	h.left.Store(int64(maxGames))
	return h
}

func serve(ctx context.Context, addr string, maxGames int, out io.Writer) error {
	players, err := partyPlayers()
	if err != nil {
		return err
	}
	players = inAHurry(players)
	return listen(ctx, addr, out, newHall(ctx, maxGames, func(ctx context.Context) (*room, error) {
		call, err := newStreamCall(ctx, len(players))
		if err != nil {
			return nil, err
		}
		r := newRoom(ctx, call, players)
		r.saveTo = filepath.Join(gamesDir, voiceDir)
		return r, nil
	}))
}

// listen serves the rooms until ctx ends, then waits for their games to be over.
func listen(ctx context.Context, addr string, out io.Writer, h *hall) error {
	listener, err := new(net.ListenConfig).Listen(ctx, "tcp", addr)
	if err != nil {
		return fmt.Errorf("listening on %s: %w", addr, err)
	}
	server := &http.Server{Handler: h.handler(), ReadHeaderTimeout: 10 * time.Second}
	defer context.AfterFunc(ctx, func() { _ = server.Close() })()
	if _, err := fmt.Fprintf(out, "Open http://%s in your browser. Ctrl+C stops.\n", addr); err != nil {
		return fmt.Errorf("printing: %w", err)
	}
	err = server.Serve(listener)
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, r := range h.rooms {
		r.rounds.Wait() // the agents are leaving the call
	}
	if !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serving: %w", err)
	}
	return nil
}

func (h *hall) handler() http.Handler {
	files, err := fs.Sub(web, "web")
	if err != nil {
		panic(err) // the folder is compiled in
	}
	mux := http.NewServeMux()
	mux.Handle("/", http.FileServerFS(files))
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, req *http.Request) {
		http.ServeFileFS(w, req, files, "home.html")
	})
	mux.HandleFunc("POST /api/rooms", h.create)
	mux.HandleFunc("/r/{code}/", func(w http.ResponseWriter, req *http.Request) {
		code := req.PathValue("code")
		h.mu.Lock()
		r := h.rooms[code]
		h.mu.Unlock()
		switch {
		case r != nil:
			r.handler("/r/"+code).ServeHTTP(w, req)
		case req.Method == http.MethodGet && strings.HasSuffix(req.URL.Path, code+"/"):
			http.Redirect(w, req, "/?closed", http.StatusSeeOther)
		default:
			http.Error(w, "this room has closed", http.StatusNotFound)
		}
	})
	return http.NewCrossOriginProtection().Handler(mux)
}

// create opens a room and answers with its link.
func (h *hall) create(w http.ResponseWriter, _ *http.Request) {
	h.making.Lock()
	defer h.making.Unlock()
	h.mu.Lock()
	for code, r := range h.rooms {
		if len(h.rooms) >= maxRooms && r.idle() {
			delete(h.rooms, code)
		}
	}
	full := len(h.rooms) >= maxRooms
	h.mu.Unlock()
	if full {
		http.Error(w, "all the rooms are in use, try again in a few minutes", http.StatusServiceUnavailable)
		return
	}
	r, err := h.newRoom(h.ctx)
	if err != nil {
		log.Print(redacted{err})
		http.Error(w, "could not make a room, see the terminal", http.StatusInternalServerError)
		return
	}
	r.size = tableSize
	r.allow = func() bool { return h.left.Add(-1) >= 0 }
	code := strings.ToLower(rand.Text()[:12]) // 60 random bits, as the link is the key
	h.mu.Lock()
	h.rooms[code] = r
	h.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(map[string]string{"path": "/r/" + code + "/"}); err != nil {
		log.Printf("sending the link: %v", err)
	}
}

// idle says whether the room has been empty for a while.
func (r *room) idle() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.watchers) == 0 && !r.running() && time.Since(r.seen) > idleAfter
}
