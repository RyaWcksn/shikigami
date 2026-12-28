package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

// shooter takes the screenshots on its own OBS connection. goobs copies and parses every reply
// several times, which for 1 MB pictures four times a second cost as much CPU as reading them.
type shooter struct {
	conn     *websocket.Conn
	msg, png bytes.Buffer // reused for every screenshot
}

// errNoPicture: OBS can't screenshot a 0x0 source, such as an Image source with no file.
var errNoPicture = errors.New("nothing to screenshot")

func newShooter(s Settings) (*shooter, error) {
	d := websocket.Dialer{HandshakeTimeout: 10 * time.Second}
	conn, _, err := d.Dial("ws://"+net.JoinHostPort(s.OBSHost, strconv.Itoa(s.OBSPort)), nil)
	if err != nil {
		return nil, err
	}
	conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	var hello struct {
		D struct {
			Authentication *struct{ Challenge, Salt string }
		}
	}
	err = conn.ReadJSON(&hello)
	identify := map[string]any{"rpcVersion": 1, "eventSubscriptions": 0}
	if a := hello.D.Authentication; a != nil {
		hash := func(s string) string {
			sum := sha256.Sum256([]byte(s))
			return base64.StdEncoding.EncodeToString(sum[:])
		}
		identify["authentication"] = hash(hash(s.OBSPassword+a.Salt) + a.Challenge)
	}
	if err == nil {
		err = conn.WriteJSON(map[string]any{"op": 1, "d": identify})
	}
	if err == nil {
		err = conn.ReadJSON(&struct{}{}) // Identified; a wrong password closes the connection instead
	}
	if err != nil {
		conn.Close()
		return nil, err
	}
	return &shooter{conn: conn}, nil
}

// shot returns the source as a PNG, valid until the next call.
func (s *shooter) shot(source string) ([]byte, error) {
	s.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	s.conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	if err := s.conn.WriteJSON(map[string]any{"op": 6, "d": map[string]any{"requestType": "GetSourceScreenshot", "requestId": "s",
		"requestData": map[string]any{"sourceName": source, "imageFormat": "png", "imageWidth": shotWidth,
			"imageCompressionQuality": 100}}}); err != nil { // 100 = not compressed: faster to make and to read
		return nil, err
	}
	_, r, err := s.conn.NextReader()
	if err != nil {
		return nil, err
	}
	s.msg.Reset()
	if _, err := s.msg.ReadFrom(r); err != nil {
		return nil, err
	}
	// Base64 needs no unescaping, so cut the picture out instead of parsing all of it.
	if _, rest, ok := bytes.Cut(s.msg.Bytes(), []byte(`"imageData":"data:image/png;base64,`)); ok {
		data, _, _ := bytes.Cut(rest, []byte(`"`))
		s.png.Reset()
		s.png.Grow(base64.StdEncoding.DecodedLen(len(data)))
		out := s.png.AvailableBuffer()[:base64.StdEncoding.DecodedLen(len(data))]
		n, err := base64.StdEncoding.Decode(out, data)
		return out[:n], err
	}
	var reply struct {
		D struct{ RequestStatus struct{ Comment string } }
	}
	if err := json.Unmarshal(s.msg.Bytes(), &reply); err != nil {
		return nil, err
	}
	if strings.Contains(reply.D.RequestStatus.Comment, "Failed to render screenshot") {
		return nil, errNoPicture
	}
	return nil, fmt.Errorf("OBS sent no picture: %s", reply.D.RequestStatus.Comment)
}
