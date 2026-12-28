package main

import (
	"context"
	"net/url"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// trakteerWS is where Trakteer's own overlay page learns about donations. It is not documented,
// so everything here only decides when to look at the overlay, never whether a clip is safe.
var trakteerWS = "wss://ws.trakteer.id/ws"

const (
	stayAwake  = 15 * time.Second // keep looking this long after a message, for slow pictures and videos
	signalPing = 20 * time.Second
	aliveCheck = 5 * time.Second // while asleep, only ask OBS if it is still there
)

// donations listens for a platform's donation messages, so an empty overlay needn't be watched.
type donations struct {
	mu        sync.Mutex
	connected bool
	last      time.Time // latest message
	wake      chan<- struct{}
}

// trakteerToken returns the token in a Trakteer 2.0 overlay link, or "" for any other link.
func trakteerToken(link string) string {
	u, err := url.Parse(link)
	if err != nil || u.Host != "overlay.trakteer.id" {
		return ""
	}
	return u.Query().Get("token")
}

// quiet: connected, and nothing has come in for a while.
func (s *donations) quiet(now time.Time) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.connected && now.Sub(s.last) > stayAwake
}

// set notes a message or a lost connection. Both wake the app: after a loss it must look for itself.
func (s *donations) set(connected bool) {
	s.mu.Lock()
	s.connected, s.last = connected, time.Now()
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default: // already waking
	}
}

func (s *donations) run(ctx context.Context, token string) {
	for retry := 2 * time.Second; ctx.Err() == nil; retry = min(retry*2, time.Minute) {
		if s.listen(ctx, token) {
			retry = 2 * time.Second
		}
		select {
		case <-ctx.Done():
		case <-time.After(retry):
		}
	}
}

// listen returns when the connection is lost, and whether Trakteer had accepted it.
func (s *donations) listen(ctx context.Context, token string) (accepted bool) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// "alert-control" is the role of Trakteer's control panel: unlike an overlay, it takes no alerts from the queue.
	q := url.Values{"token": {token}, "widget": {"alert-control"}}
	conn, _, err := websocket.DefaultDialer.DialContext(ctx, trakteerWS+"?"+q.Encode(), nil)
	if err != nil {
		return false // not logged: the error can hold the token
	}
	defer conn.Close()
	go func() { // the only writer; also ends the read below when the app stops
		defer conn.Close()
		t := time.NewTicker(signalPing)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				conn.SetWriteDeadline(time.Now().Add(signalPing / 2))
				if conn.WriteJSON(map[string]string{"type": "ping"}) != nil {
					return
				}
			}
		}
	}()
	for {
		conn.SetReadDeadline(time.Now().Add(signalPing * 3 / 2)) // each ping is answered with a pong
		var m struct{ Type, Status string }
		if conn.ReadJSON(&m) != nil {
			if accepted {
				s.set(false)
			}
			return accepted
		}
		accepted = accepted || m.Status == "authenticated"
		// Any message wakes the app, not only the known ones, in case Trakteer renames them.
		if accepted && m.Type != "pong" {
			s.set(true)
		}
	}
}
