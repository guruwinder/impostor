package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func testHall(ctx context.Context, t *testing.T, games int) (*hall, string) {
	t.Helper()
	h := newHall(ctx, games, func(ctx context.Context) (*room, error) {
		r := newRoom(ctx, newFakeCall(), fakeAIs(0, false))
		r.pace = testPace
		r.pace.asked, r.pace.reveal = 2*time.Millisecond, 0
		r.saveTo = filepath.Join(t.TempDir(), voiceDir)
		return r, nil
	})
	server := httptest.NewServer(h.handler())
	t.Cleanup(server.Close)
	return h, server.URL
}

// link makes a room and returns its address and the room.
func (h *hall) link(t *testing.T, b *browser) (string, *room) {
	t.Helper()
	sent := b.want(200, "POST", "/api/rooms", "")
	var made struct{ Path string }
	if err := json.Unmarshal([]byte(sent[strings.Index(sent, "{"):]), &made); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	path := strings.TrimSuffix(made.Path, "/")
	return path, h.rooms[strings.TrimPrefix(path, "/r/")]
}

func TestFriendsTakeAISeats(t *testing.T) {
	names := []string{"Nora", "Mo", "Zed", "Kim", "Lee", "Pat", "Ray", "Sky", "Val"}
	for _, tc := range []struct{ people, size int }{{1, 5}, {2, 5}, {3, 9}, {5, 5}, {1, 9}, {9, 9}} {
		people := tc.people
		t.Run(fmt.Sprintf("%d of %d", people, tc.size), func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			h, url := testHall(ctx, t, 9)
			path, r := h.link(t, newBrowser(ctx, t, url))
			var friends []*browser
			for _, name := range names[:people] {
				b := newBrowser(ctx, t, url+path)
				b.want(200, "POST", "/api/join", "")
				b.want(204, "POST", "/api/sit", `{"name":"`+name+`"}`)
				friends = append(friends, b)
			}
			watcher := newBrowser(ctx, t, url+path)
			watcher.want(200, "POST", "/api/join", "")
			watcher.want(400, "POST", "/api/sit", `{"name":"nora"}`) // taken
			if people == tableSize {
				watcher.want(400, "POST", "/api/sit", `{"name":"Late"}`)
			}
			results := make(chan error, people)
			for i, b := range friends {
				next := b.watch(ctx)
				next()
				go func() { results <- b.playThrough(names[i], next) }()
			}
			friends[0].want(204, "POST", "/api/start", fmt.Sprintf(`{"size":%d}`, tc.size))
			friends[people-1].want(409, "POST", "/api/start", "{}")
			watcher.want(403, "POST", "/api/ready", "")
			watcher.want(403, "POST", "/api/answer", `{"id":1,"text":"x"}`)
			for range friends {
				if err := <-results; err != nil {
					t.Error(err)
				}
			}
			r.rounds.Wait()
			journals, _ := filepath.Glob(filepath.Join(r.saveTo, "*.jsonl"))
			if len(journals) != 1 {
				t.Fatalf("%d journals", len(journals))
			}
			lines, err := os.ReadFile(journals[0])
			if err != nil {
				t.Fatal(err)
			}
			seen := map[string]int{}
			for line := range strings.Lines(string(lines)) {
				var e entry
				if err := json.Unmarshal([]byte(line), &e); err != nil {
					t.Fatal(err)
				}
				seen[e.What]++
				if e.What == "asked" && (e.Seat == "" || e.Prompt == "" || e.Reply == "" && e.Error == "") {
					t.Errorf("an incomplete line: %s", line)
				}
			}
			if seen["dealt"] != 1 || seen["said"] < 2*tc.size || (seen["asked"] == 0) != (people == tc.size) {
				t.Errorf("the journal has %v", seen)
			}
			if saved, unreadable, err := loadGames(r.saveTo); err != nil || len(saved) != 1 || unreadable > 0 {
				t.Errorf("%d games saved, %d unreadable: %v", len(saved), unreadable, err)
			}
			if counted, _, err := loadGames(filepath.Dir(r.saveTo)); err != nil || len(counted) != 0 {
				t.Errorf("the leaderboard counts %d voice games: %v", len(counted), err)
			}
			ais := 0
			for _, seat := range r.match.order {
				if r.match.people[seat] == nil {
					ais++
				}
			}
			if len(r.match.order) != tc.size || ais != tc.size-people {
				t.Errorf("%d seats with %d AI players", len(r.match.order), ais)
			}
		})
	}
}

// playThrough plays one person's part to the end, checking what they are sent.
func (b *browser) playThrough(name string, next func() (string, roomState, bool)) error {
	answered, ready := 0, false
	for {
		data, s, ok := next()
		if !ok {
			return fmt.Errorf("%s: the events ended", name)
		}
		if s.Phase == phaseLobby {
			continue
		}
		mine := slices.IndexFunc(s.Seats, func(seat seatView) bool { return seat.You })
		if !s.Player || s.You != name || mine < 0 || s.Seats[mine].Name != name || s.Impostor == (s.Word != "") {
			return fmt.Errorf("%s was sent somebody else's view: %s", name, data)
		}
		if s.Phase == phaseCard && !ready {
			ready = true
			b.do("POST", "/api/ready", "")
		}
		if ask := s.Ask; ask != nil && ask.ID > answered && ask.Kind != kindTalk {
			answered = ask.ID
			text := "my clue"
			if ask.Kind == kindVote {
				text = ask.Choices[0]
			}
			b.do("POST", "/api/answer", fmt.Sprintf(`{"id":%d,"text":%q}`, ask.ID, text))
		}
		if s.Phase == phaseResult {
			if s.Result == nil {
				return fmt.Errorf("%s got no result: %s", name, data)
			}
			return nil
		}
	}
}

// A friend who closes the page does not stop the game for the others, and one
// who reloads is back in their seat.
func TestAFriendLeaves(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	h, url := testHall(ctx, t, 9)
	path, r := h.link(t, newBrowser(ctx, t, url))
	r.pace.card, r.pace.clue = time.Minute, time.Minute // only being away moves it on
	me, friend := newBrowser(ctx, t, url+path), newBrowser(ctx, t, url+path)
	me.want(200, "POST", "/api/join", "")
	friend.want(200, "POST", "/api/join", "")
	me.want(204, "POST", "/api/sit", `{"name":"Nora"}`)
	friend.want(204, "POST", "/api/sit", `{"name":"Mo"}`)
	next := me.watch(ctx)
	page, closePage := context.WithCancel(ctx)
	friend.watch(page)()
	me.want(204, "POST", "/api/start", "{}")
	closePage()
	page, closePage = context.WithCancel(ctx)
	friend.want(200, "POST", "/api/join", "")
	if _, s, _ := friend.watch(page)(); !s.Player || s.You != "Mo" {
		t.Fatalf("after a reload: %+v", s)
	}
	closePage()
	if err := me.playThrough("Nora", next); err != nil {
		t.Fatal(err)
	}
	if _, s, _ := friend.watch(ctx)(); s.You != "Mo" {
		t.Errorf("back as %q", s.You)
	}
}

func TestRoomsAreSeparateAndLimited(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	h, url := testHall(ctx, t, 2)
	b := newBrowser(ctx, t, url)
	if page := b.want(200, "GET", "/", ""); !strings.Contains(page, "Create a game room") {
		t.Error("the first page does not offer a room")
	}
	if page := b.want(200, "GET", "/r/nope/", ""); !strings.Contains(page, "Create a game room") {
		t.Error("a closed room does not lead back")
	}
	b.want(404, "POST", "/r/nope/api/join", "")

	// The same browser plays in two rooms at once.
	var rooms []*room
	for i := range maxRooms {
		path, r := h.link(t, b)
		rooms = append(rooms, r)
		if page := b.want(200, "GET", path+"/", ""); !strings.Contains(page, "Take a seat") {
			t.Fatal("no room page")
		}
		b.want(200, "POST", path+"/api/join", "")
		want := 204
		if i >= 2 {
			want = 503 // the server's games are used up
		}
		b.want(want, "POST", path+"/api/start", `{"name":"Nora"}`)
	}
	if !rooms[0].running() || !rooms[1].running() || rooms[0].guests[0].id == rooms[1].guests[0].id {
		t.Error("the rooms are not separate")
	}
	b.want(503, "POST", "/api/rooms", "")
	rooms[4].mu.Lock()
	rooms[4].seen = time.Now().Add(-time.Hour)
	rooms[4].mu.Unlock()
	b.want(200, "POST", "/api/rooms", "")
	b.want(503, "POST", "/api/rooms", "")
	cancel()
	for _, r := range rooms {
		r.rounds.Wait()
	}
}
