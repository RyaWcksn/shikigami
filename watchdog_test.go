package main

import (
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/andreykaipov/goobs"
	"github.com/gorilla/websocket"
)

func solid(c color.NRGBA) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, 10, 10))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = c.R, c.G, c.B, c.A
	}
	return img
}

var (
	empty = solid(color.NRGBA{})
	media = func() *image.NRGBA {
		i := solid(color.NRGBA{255, 255, 255, 255})
		i.SetNRGBA(0, 0, color.NRGBA{A: 255})
		return i
	}()
)

func feed(scores map[string]float32) *Feed {
	return &Feed{detect: func(*image.NRGBA) (map[string]float32, error) { return scores, nil },
		labels: map[string]bool{"porn": true}, threshold: 0.5, delay: 2 * time.Second}
}

func at(s float64) time.Time { return time.Unix(0, 0).Add(time.Duration(s * float64(time.Second))) }

func TestIsEmpty(t *testing.T) {
	if !isEmpty(empty) || isEmpty(media) {
		t.Fatal("isEmpty wrong")
	}
}

func TestBlockThenUnblockAfterDelay(t *testing.T) {
	f := feed(map[string]float32{"porn": 0.9})
	steps := []struct {
		t    float64
		img  *image.NRGBA
		want Action
	}{
		{0.0, media, Block},
		{0.3, media, None}, // stays blocked, no re-trigger
		{1.0, empty, None}, // flagged frame still in the delay buffer
		{2.9, empty, Unblock},
	}
	for _, s := range steps {
		if got, _, _ := f.Step(at(s.t), "", s.img); got != s.want {
			t.Fatalf("t=%.1f: got %v want %v", s.t, got, s.want)
		}
	}
}

func TestRestoreLetsClipFinishThenDetectsAgain(t *testing.T) {
	f := feed(map[string]float32{"porn": 0.9})
	f.Step(at(0), "", media)
	f.Restore()
	if got, _, _ := f.Step(at(0.3), "", media); got != None {
		t.Fatalf("restored clip re-blocked: %v", got)
	}
	f.Step(at(1), "", empty) // clip ended
	if got, _, _ := f.Step(at(5), "", media); got != Block {
		t.Fatalf("next clip not checked: %v", got)
	}
}

func TestSkipsAPictureOnlyWhenItWasScoredAsSafe(t *testing.T) {
	f := feed(map[string]float32{"porn": 0})
	want := func(s float64, hash string, action Action, ok bool) {
		t.Helper()
		if a, o := f.StepUnchanged(at(s), hash); a != action || o != ok {
			t.Fatalf("t=%.0f %q: got %v %v, want %v %v", s, hash, a, o, action, ok)
		}
	}
	want(0, "a", None, false)
	f.Step(at(0), "a", media)
	want(0, "a", None, true)
	want(0, "b", None, false)
	f.detect = func(*image.NRGBA) (map[string]float32, error) { return nil, errors.New("broken") }
	f.Step(at(0), "a", media)
	want(0, "a", None, false) // must be tried again after an error

	// A blocked clip still ends when the empty overlay repeats.
	f.detect = func(*image.NRGBA) (map[string]float32, error) { return map[string]float32{"porn": 1}, nil }
	f.Step(at(0), "c", media)
	want(0, "c", None, false)
	f.Step(at(1), "d", empty)
	want(2, "d", None, true)
	want(3, "d", Unblock, true)
}

func TestBorderlineScoreNeedsTwoInARow(t *testing.T) {
	score := float32(0)
	f := feed(nil) // threshold 0.5
	f.detect = func(*image.NRGBA) (map[string]float32, error) { return map[string]float32{"porn": score}, nil }
	for i, s := range []struct {
		score float32
		img   *image.NRGBA
		want  Action
	}{
		{0.66, media, None}, // one odd frame
		{0.1, media, None},
		{0.66, media, None},
		{0, empty, None}, // the clip ended
		{0.66, media, None},
		{0.55, media, Block},
	} {
		score = s.score
		if a, ok := f.StepUnchanged(at(float64(i)), "same"); ok && i == 5 {
			t.Fatalf("a still picture never got its second score: %v", a)
		}
		if got, _, _ := f.Step(at(float64(i)), "same", s.img); got != s.want {
			t.Fatalf("step %d: got %v want %v", i, got, s.want)
		}
	}
	score, f = 0.9, feed(map[string]float32{"porn": 0.9})
	if got, _, _ := f.Step(at(0), "", media); got != Block {
		t.Fatal("a sure score must block at once")
	}
}

func TestChecksSlowlyOnlyWhileEverythingIsEmpty(t *testing.T) {
	f, g := feed(map[string]float32{"porn": 0.9}), feed(map[string]float32{"porn": 0})
	a := &App{feeds: []*Feed{f, g}}
	f.delay, g.delay = 2500*time.Millisecond, 2500*time.Millisecond
	want := func(d time.Duration, when string) {
		t.Helper()
		if got := a.wait(); got != d {
			t.Fatalf("%s: got %v want %v", when, got, d)
		}
	}
	want(interval, "before the first check")
	f.Step(at(0), "e", empty)
	g.Step(at(0), "e", empty)
	want(idleInterval, "both empty")
	f.delay = time.Second
	want(400*time.Millisecond, "short delay")
	g.Step(at(1), "m", media)
	want(interval, "one is playing")
	g.Step(at(2), "e", empty)
	f.Step(at(2), "m", media)
	f.Step(at(3), "e", empty)
	want(interval, "blocked clip still in the delay buffer")
}

func TestRegionsSkipNearCopies(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 640, 360)) // a clip with a 2 px border
	draw.Draw(img, img.Bounds(), image.NewUniform(color.Black), image.Point{}, draw.Src)
	for y := 2; y < 358; y++ {
		for x := 2; x < 638; x++ {
			img.SetNRGBA(x, y, color.NRGBA{uint8(x * 7), uint8(y * 11), uint8(x * y), 255})
		}
	}
	if got := regions(img); len(got) != 1 {
		t.Fatalf("got %d regions, second %v", len(got), got[1].Bounds())
	}
}

func TestOldSettingsKeepTheirLevel(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()) // Linux; appDir() follows it
	for _, c := range []struct {
		saved string
		want  float32
	}{
		{`{"threshold": 0.3}`, 0.45}, {`{"threshold": 0.45}`, 0.6}, {`{"threshold": 0.6}`, 0.75}, {`{"threshold": 0.5}`, 0.5},
		{`{"threshold": 0.45, "levels": 2}`, 0.45},
	} {
		os.MkdirAll(appDir(), 0o755)
		os.WriteFile(filepath.Join(appDir(), "settings.json"), []byte(c.saved), 0o600)
		s := loadSettings()
		if s.Threshold != c.want {
			t.Fatalf("%s: got %v want %v", c.saved, s.Threshold, c.want)
		}
		(&App{}).SaveSettings(s)
		if again := loadSettings().Threshold; again != c.want {
			t.Fatalf("%s: moved again to %v after saving", c.saved, again)
		}
	}
}

func TestTrakteerSignalWakesAndFallsBack(t *testing.T) {
	msgs := make(chan string)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if q := r.URL.Query(); q.Get("token") != "secret" || q.Get("widget") != "alert-control" {
			t.Errorf("wrong query")
		}
		c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		for m := range msgs {
			if m == "close" {
				return
			}
			c.WriteMessage(websocket.TextMessage, []byte(m))
		}
	}))
	defer srv.Close()
	old := trakteerWS
	defer func() { trakteerWS = old }()
	trakteerWS = "ws" + strings.TrimPrefix(srv.URL, "http")

	wake := make(chan struct{}, 1)
	f := feed(nil)
	f.delay = 2500 * time.Millisecond
	f.signal = &donations{wake: wake}
	a := &App{feeds: []*Feed{f}}
	f.Step(at(0), "e", empty)
	if a.wait() != idleInterval {
		t.Fatal("must look for itself until connected")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go f.signal.run(ctx, trakteerToken("https://overlay.trakteer.id/widget/media-share?token=secret&layer-name=x"))
	awake := func(when string) {
		t.Helper()
		select {
		case <-wake:
		case <-time.After(5 * time.Second):
			t.Fatalf("not woken: %s", when)
		}
		if f.asleep(time.Now()) {
			t.Fatalf("asleep: %s", when)
		}
	}
	msgs <- `{"status":"authenticated"}`
	awake("connected, a donation may have been missed")
	later := time.Now().Add(stayAwake + time.Second)
	if !f.asleep(later) {
		t.Fatal("must sleep once it has been quiet for a while")
	}
	msgs <- `{"type":"media-share-queue:play","item":{"id":1}}`
	awake("donation")
	f.Step(at(1), "m", media)
	if f.asleep(later) {
		t.Fatal("must not sleep while something is showing")
	}
	f.Step(at(2), "e", empty)
	msgs <- "close"
	awake("connection lost")
	if f.asleep(later) || a.wait() != idleInterval {
		t.Fatal("must look for itself when the connection is lost")
	}
	msgs <- `{"status":"authenticated"}`
	awake("connected again")

	for _, link := range []string{"https://saweria.co/widgets/alert?token=secret", "https://stream.trakteer.id/notification/index.html?token=secret", ""} {
		if trakteerToken(link) != "" {
			t.Fatalf("token taken from %q", link)
		}
	}
}

func TestIgnoresLowScoreAndOtherLabels(t *testing.T) {
	f := feed(map[string]float32{"porn": 0.3, "neutral": 0.99})
	if got, _, _ := f.Step(at(0), "", media); got != None {
		t.Fatalf("got %v", got)
	}
}

// Compares against the original TFLite model run in Python (PIL NEAREST resize, /255) on the same image.
func TestModelMatchesReference(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	lib, err := onnxruntimePath() // the embedded library, unpacked the way the app does it
	if err != nil {
		t.Fatal(err)
	}
	det, err := NewDetector(lib)
	if err != nil {
		t.Fatal(err)
	}
	fh, _ := os.Open("testdata/astronaut.png")
	img, err := png.Decode(fh)
	if err != nil {
		t.Fatal(err)
	}
	got, err := det.Detect(toNRGBA(img))
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]float32
	raw, _ := os.ReadFile("testdata/astronaut.json")
	json.Unmarshal(raw, &want)
	for l, w := range want {
		if math.Abs(float64(got[l]-w)) > 0.03 {
			t.Errorf("%s: got %.3f, reference %.3f", l, got[l], w)
		}
	}
	t.Logf("scores: %v", got)
}

func BenchmarkDetect(b *testing.B) {
	b.Setenv("XDG_CONFIG_HOME", b.TempDir())
	lib, err := onnxruntimePath()
	if err != nil {
		b.Fatal(err)
	}
	det, err := NewDetector(lib)
	if err != nil {
		b.Fatal(err)
	}
	img := image.NewNRGBA(image.Rect(0, 0, 640, 360))
	for i := range img.Pix {
		img.Pix[i] = uint8(i)
	}
	for b.Loop() {
		det.Detect(img)
	}
}

func TestFlaggedClassesAddUp(t *testing.T) {
	f := feed(map[string]float32{"porn": 0.3, "hentai": 0.3, "neutral": 0.4})
	f.labels["hentai"] = true
	f.Step(at(0), "", media) // below sure, so the second one blocks
	if got, _, _ := f.Step(at(0), "", media); got != Block {
		t.Fatalf("porn+hentai 0.6 not blocked: %v", got)
	}
}

func TestOnnxruntimeUnpack(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()) // Linux; appDir() follows it
	t.Setenv("APPDATA", os.Getenv("XDG_CONFIG_HOME"))
	saved := ortLib
	defer func() { ortLib = saved }()
	ortLib = []byte("fake library")
	p1, err := onnxruntimePath()
	if err != nil {
		t.Fatal(err)
	}
	p2, _ := onnxruntimePath() // second start reuses the file
	if got, _ := os.ReadFile(p1); p1 != p2 || string(got) != "fake library" {
		t.Fatalf("p1=%s p2=%s content=%q", p1, p2, got)
	}
	ortLib = []byte("new version")
	if p3, _ := onnxruntimePath(); p3 == p1 {
		t.Fatal("new library reused the old file name")
	}
}

// fakeOBS accepts every request except the kind named in fail, and records what it was sent.
func fakeOBS(t *testing.T, fail string) (*goobs.Client, *[]string, Settings) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		c.WriteJSON(map[string]any{"op": 0, "d": map[string]any{"rpcVersion": 1}})
		for {
			var m struct {
				Op int `json:"op"`
				D  struct {
					Type string          `json:"requestType"`
					ID   string          `json:"requestId"`
					Data json.RawMessage `json:"requestData"`
				} `json:"d"`
			}
			if c.ReadJSON(&m) != nil {
				return
			}
			if m.Op == 1 {
				c.WriteJSON(map[string]any{"op": 2, "d": map[string]any{"negotiatedRpcVersion": 1}})
				continue
			}
			got = append(got, m.D.Type+" "+string(m.D.Data))
			code := 100 // success
			if m.D.Type == fail {
				code = 702
			}
			data := map[string]any{"sceneItemId": 1, "imageData": "data:image/png;base64,cGljdHVyZQ==", "inputMuted": false,
				"sceneItemTransform": map[string]any{"sourceWidth": 800, "sourceHeight": 600}}
			if code != 100 {
				data = nil // OBS sends none with an error
			}
			c.WriteJSON(map[string]any{"op": 7, "d": map[string]any{"requestType": m.D.Type, "requestId": m.D.ID,
				"requestStatus": map[string]any{"result": code == 100, "code": code, "comment": "Failed to render screenshot."},
				"responseData":  data}})
		}
	}))
	t.Cleanup(srv.Close)
	obs, err := goobs.New(strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { obs.Disconnect() })
	host, port, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
	n, _ := strconv.Atoi(port)
	return obs, &got, Settings{OBSHost: host, OBSPort: n}
}

func TestShooterReadsPicture(t *testing.T) {
	_, _, s := fakeOBS(t, "")
	shots, err := newShooter(s)
	if err != nil {
		t.Fatal(err)
	}
	defer shots.conn.Close()
	for range 2 { // the buffers are reused
		if got, err := shots.shot("RAW"); err != nil || string(got) != "picture" {
			t.Fatalf("got %q, %v", got, err)
		}
	}
	_, _, s = fakeOBS(t, "GetSourceScreenshot")
	if shots, err = newShooter(s); err != nil {
		t.Fatal(err)
	}
	defer shots.conn.Close()
	if _, err := shots.shot("RAW"); err != errNoPicture {
		t.Fatalf("got %v, want errNoPicture", err)
	}
}

func TestBlockBlursOrElseHides(t *testing.T) {
	for fail, wantVisible := range map[string]string{"": "true", "CreateSourceFilter": "false", "SetInputMute": "false"} {
		obs, got, _ := fakeOBS(t, fail)
		f := &Feed{Cfg: FeedConfig{Scene: "Main", DelayedSource: "Delayed"}}
		if err := (&App{obs: obs}).apply(f, Block, nil, nil); err != nil {
			t.Fatalf("fail=%q: %v", fail, err)
		}
		if !slices.ContainsFunc(*got, func(r string) bool {
			return strings.HasPrefix(r, "SetSceneItemEnabled") && strings.Contains(r, `"sceneItemEnabled":`+wantVisible)
		}) {
			t.Fatalf("fail=%q: want visible=%s, sent %v", fail, wantVisible, *got)
		}
		if f.muted != (fail == "") {
			t.Fatalf("fail=%q: muted=%v", fail, f.muted)
		}
	}
}

// A photo on a white donation card with a dark border and a line of text, as Trakteer shows it.
func TestRegionsFindPhotoOnCard(t *testing.T) {
	fh, err := os.Open("testdata/astronaut.png")
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	pic, err := png.Decode(fh)
	if err != nil {
		t.Fatal(err)
	}
	img := image.NewNRGBA(image.Rect(0, 0, 640, 360))
	fill := func(r image.Rectangle, c color.Color) {
		draw.Draw(img, r, image.NewUniform(c), image.Point{}, draw.Src)
	}
	fill(image.Rect(10, 10, 450, 250), color.Black)
	fill(image.Rect(12, 12, 448, 246), color.White)
	for x := 30; x < 180; x += 6 {
		fill(image.Rect(x, 222, x+3, 234), color.NRGBA{200, 0, 30, 255})
	}
	photo := image.Rect(170, 14, 290, 200)
	draw.Draw(img, photo, pic, image.Pt(100, 0), draw.Src)
	got := regions(img)
	if len(got) > maxRegions || got[0].Bounds() != img.Bounds() {
		t.Fatalf("got %d regions, first %v", len(got), got[0].Bounds())
	}
	for _, r := range got {
		if b := r.Bounds(); b.In(photo.Inset(-3)) && photo.Inset(3).In(b) {
			return
		}
	}
	for _, r := range got {
		t.Log(r.Bounds())
	}
	t.Fatal("photo not found")
}

func BenchmarkRegions(b *testing.B) {
	img := image.NewNRGBA(image.Rect(0, 0, 640, 360))
	for i := range img.Pix {
		img.Pix[i] = uint8(i * i >> 8)
	}
	for b.Loop() {
		regions(img)
	}
}
