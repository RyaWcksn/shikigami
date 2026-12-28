package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"hash/maphash"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/andreykaipov/goobs"
	"github.com/andreykaipov/goobs/api/events/subscriptions"
	"github.com/andreykaipov/goobs/api/requests/filters"
	"github.com/andreykaipov/goobs/api/requests/general"
	"github.com/andreykaipov/goobs/api/requests/inputs"
	"github.com/andreykaipov/goobs/api/requests/sceneitems"
)

const (
	interval     = 250 * time.Millisecond // screenshot round while something is showing
	idleInterval = time.Second            // and while every overlay is empty
	shotWidth    = 640.0
	restartWait  = 3 * time.Second
)

// "sexy" (swimwear, lingerie) is left out on purpose: it is usually allowed on stream.
var nsfwLabels = map[string]bool{"porn": true, "hentai": true}

type Settings struct {
	OBSHost     string            `json:"obsHost"`
	OBSPort     int               `json:"obsPort"`
	OBSPassword string            `json:"obsPassword"`
	Threshold   float32           `json:"threshold"` // lower = stricter
	Levels      int               `json:"levels"`    // 2 since the three levels moved up, see loadSettings
	Delay       float64           `json:"delay"`     // seconds; must match the Dynamic Delay filter
	Feeds       []FeedConfig      `json:"feeds"`
	Links       map[string]string `json:"links"` // last overlay link per platform; secret, stays in settings.json
}

type OBSSources struct {
	Scenes  []string `json:"scenes"`
	Current string   `json:"current"` // the scene that is live now
	Inputs  []string `json:"inputs"`
	Missing []string `json:"missing"` // OBS plugins that still need installing
}

// Blocked describes one blurred clip for the "Blurred clips" list.
type Blocked struct {
	Feed, Time string
	Labels     map[string]float32
	PNG        []byte
}

type App struct {
	// Set before use, or nil. Called with mu held, so they must not call back into App.
	onStatus  func(state, msg string)
	onBlocked func(Blocked)

	mu       sync.Mutex // guards everything below
	settings Settings
	det      *Detector
	obs      *goobs.Client
	shots    *shooter
	feeds    []*Feed
	stop     context.CancelFunc
	done     chan struct{}
}

func NewApp() *App { return &App{settings: loadSettings()} }

func appDir() string {
	d, _ := os.UserConfigDir()
	return filepath.Join(d, "shikigami")
}

func loadSettings() Settings {
	s := Settings{OBSHost: "localhost", OBSPort: 4455, Threshold: 0.6, Delay: 2.5}
	if raw, err := os.ReadFile(filepath.Join(appDir(), "settings.json")); err == nil {
		json.Unmarshal(raw, &s)
		if s.Levels < 2 { // saved by v0.1.1 or older: keep the level the user picked, not its old number
			if t, ok := map[float32]float32{0.3: 0.45, 0.45: 0.6, 0.6: 0.75}[s.Threshold]; ok {
				s.Threshold = t
			}
		}
	}
	s.Levels = 2
	if s.OBSPassword == "" {
		s.OBSPort, s.OBSPassword = obsWebsocketConfig(s.OBSPort)
	}
	return s
}

// obsWebsocketConfig reads the port and password OBS saved for its built-in
// WebSocket server, so the streamer never has to copy them by hand.
func obsWebsocketConfig(fallbackPort int) (int, string) {
	d, _ := os.UserConfigDir() // %APPDATA% on Windows, ~/.config on Linux
	raw, err := os.ReadFile(filepath.Join(d, "obs-studio", "plugin_config", "obs-websocket", "config.json"))
	var c struct {
		Port     int    `json:"server_port"`
		Password string `json:"server_password"`
	}
	if err != nil || json.Unmarshal(raw, &c) != nil || c.Port == 0 {
		return fallbackPort, ""
	}
	return c.Port, c.Password
}

func (a *App) GetSettings() Settings {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.settings
}

func (a *App) SaveSettings(s Settings) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.stop != nil {
		return errors.New("stop watching before changing settings")
	}
	a.settings = s
	raw, _ := json.MarshalIndent(s, "", "  ")
	if err := os.MkdirAll(appDir(), 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(appDir(), "settings.json"), raw, 0o600)
}

// ListOBSSources fills the dropdowns in the UI.
func (a *App) ListOBSSources(s Settings) (OBSSources, error) {
	obs, err := connect(s)
	if err != nil {
		return OBSSources{}, err
	}
	defer obs.Disconnect()
	var out OBSSources
	scenes, err := obs.Scenes.GetSceneList()
	if err != nil {
		return out, err
	}
	out.Current = scenes.CurrentProgramSceneName
	for _, sc := range scenes.Scenes {
		if sc.SceneName != hiddenScene {
			out.Scenes = append(out.Scenes, sc.SceneName)
		}
	}
	ins, err := obs.Inputs.GetInputList(inputs.NewGetInputListParams())
	if err != nil {
		return out, err
	}
	for _, in := range ins.Inputs {
		out.Inputs = append(out.Inputs, in.InputName)
	}
	out.Missing, err = missingPlugins(obs)
	return out, err
}

func connect(s Settings) (*goobs.Client, error) {
	// No events: we use none, and goobs panics when one arrives during Disconnect.
	obs, err := goobs.New(fmt.Sprintf("%s:%d", s.OBSHost, s.OBSPort), goobs.WithPassword(s.OBSPassword),
		goobs.WithEventSubscriptions(subscriptions.None))
	if err != nil {
		return nil, fmt.Errorf("can't reach OBS (is it open, with Tools > WebSocket Server Settings > Enable on?): %w", err)
	}
	return obs, nil
}

func (a *App) IsRunning() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.stop != nil
}

func (a *App) Start() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.stop != nil {
		return nil
	}
	if len(a.settings.Feeds) == 0 {
		return errors.New("add at least one overlay first")
	}
	if a.det == nil {
		lib, err := onnxruntimePath()
		if err != nil {
			return fmt.Errorf("couldn't unpack the detector library: %w", err)
		}
		det, err := NewDetector(lib)
		if err != nil {
			return fmt.Errorf("couldn't load the detector (%s): %w", lib, err)
		}
		a.det = det
	}
	a.feeds = nil
	for _, fc := range a.settings.Feeds {
		a.feeds = append(a.feeds, &Feed{Cfg: fc, detect: a.det.Detect, labels: nsfwLabels,
			threshold: a.settings.Threshold, delay: time.Duration(a.settings.Delay * float64(time.Second))})
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.stop, a.done = cancel, make(chan struct{})
	go a.loop(ctx, a.settings, a.done)
	return nil
}

func (a *App) Stop() {
	a.mu.Lock()
	stop, done := a.stop, a.done
	a.mu.Unlock()
	if stop == nil {
		return
	}
	stop()
	<-done
	a.mu.Lock()
	a.stop = nil
	a.mu.Unlock()
	a.status("stopped", "Stopped")
}

// Restore re-shows an overlay the streamer judged a false positive.
func (a *App) Restore(name string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, f := range a.feeds {
		if f.Cfg.Name == name {
			f.Restore()
			if a.obs == nil {
				return errors.New("not connected to OBS")
			}
			return a.apply(f, Unblock, nil, nil)
		}
	}
	return fmt.Errorf("no overlay named %q", name)
}

// onnxruntimePath writes the embedded ONNX Runtime library to the config folder,
// because the OS can only load a library from a file. The name identifies its
// contents, so an update never overwrites a copy another running instance has loaded.
func onnxruntimePath() (string, error) {
	if ortLib == nil {
		exe, _ := os.Executable()
		return filepath.Join(filepath.Dir(exe), ortName), nil
	}
	// The start of the file holds its build id and layout. Hashing all of it would pull 35 MB into memory.
	sum := sha256.Sum256(ortLib[:min(len(ortLib), 4096)])
	dir := filepath.Join(appDir(), "runtime")
	path := filepath.Join(dir, fmt.Sprintf("%x-%d-%s", sum[:6], len(ortLib), ortName))
	if fi, err := os.Stat(path); err == nil && fi.Size() == int64(len(ortLib)) {
		return path, nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	// Write to a temp file and rename, so a crash never leaves a half-written library.
	tmp, err := os.CreateTemp(dir, "ort-*")
	if err != nil {
		return "", err
	}
	_, err = tmp.Write(ortLib)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		os.Remove(tmp.Name())
		return "", err
	}
	return path, nil
}

func (a *App) status(state, msg string) {
	if a.onStatus != nil {
		a.onStatus(state, msg)
	}
}

func (a *App) loop(ctx context.Context, s Settings, done chan struct{}) {
	defer close(done)
	for ctx.Err() == nil {
		err := a.watch(ctx, s)
		if ctx.Err() != nil {
			return
		}
		a.status("error", fmt.Sprintf("%v. Retrying in 3 s…", err))
		select {
		case <-ctx.Done():
		case <-time.After(restartWait):
		}
	}
}

func (a *App) watch(ctx context.Context, s Settings) error {
	obs, err := connect(s)
	if err != nil {
		return err
	}
	shots, err := newShooter(s)
	if err != nil {
		obs.Disconnect()
		return err
	}
	defer shots.conn.Close()
	defer func() {
		a.mu.Lock()
		// Leaving (Stop or error): put every overlay back so nothing stays hidden.
		for _, f := range a.feeds {
			if f.blocked {
				f.blocked = false
				a.apply(f, Unblock, nil, nil)
			}
		}
		a.obs = nil
		a.mu.Unlock()
		obs.Disconnect()
	}()
	a.mu.Lock()
	a.obs, a.shots = obs, shots
	// Start visible: never leave the stream stuck blocked after a restart.
	for _, f := range a.feeds {
		if err := armDelay(obs, f.Cfg.DelayedSource, s.Delay); err != nil {
			a.mu.Unlock()
			return err
		}
		f.blocked, f.allowed, f.suspect, f.seen = false, false, false, ""
		if err := a.apply(f, Unblock, nil, nil); err != nil {
			a.mu.Unlock()
			return err
		}
	}
	wake := make(chan struct{}, 1)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	signals := map[string]*donations{}
	for _, f := range a.feeds {
		f.signal = nil
		in, err := obs.Inputs.GetInputSettings(inputs.NewGetInputSettingsParams().WithInputName(f.Cfg.RawSource))
		if err != nil {
			a.mu.Unlock()
			return err
		}
		link, _ := in.InputSettings["url"].(string)
		token := trakteerToken(link)
		if token == "" {
			continue
		}
		if signals[token] == nil {
			signals[token] = &donations{wake: wake}
			go signals[token].run(ctx, token)
		}
		f.signal = signals[token]
	}
	a.mu.Unlock()
	a.status("running", "Watching")
	for {
		t0 := time.Now()
		if err := a.round(); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-wake:
		case <-time.After(a.wait() - time.Since(t0)):
		}
	}
}

// wait is the time between two rounds. A new clip must be noticed, scored twice and blurred
// before it leaves the delay buffer, so a shorter delay also shortens the idle wait.
func (a *App) wait() time.Duration {
	a.mu.Lock()
	defer a.mu.Unlock()
	d, now := aliveCheck, time.Now()
	for _, f := range a.feeds {
		switch {
		case f.asleep(now):
		case !f.idle():
			return interval
		default:
			d = min(d, idleInterval, f.delay*2/5)
		}
	}
	return max(d, interval)
}

var hashSeed = maphash.MakeSeed()

func (a *App) round() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	now, looked := time.Now(), false
	for _, f := range a.feeds {
		if f.asleep(now) {
			continue
		}
		looked = true
		raw, err := a.shots.shot(f.Cfg.RawSource)
		if err != nil && err != errNoPicture {
			return fmt.Errorf("screenshot of %q failed: %w", f.Cfg.RawSource, err)
		}
		hash := strconv.FormatUint(maphash.Bytes(hashSeed, raw), 16)
		action, unchanged := f.StepUnchanged(time.Now(), hash)
		var img *image.NRGBA
		var hits map[string]float32
		switch {
		case unchanged:
		case err == errNoPicture: // the clone shows nothing either, so this is an empty overlay
			img = image.NewNRGBA(image.Rect(0, 0, 1, 1))
		default:
			decoded, err := png.Decode(bytes.NewReader(raw))
			if err != nil {
				return err
			}
			img = toNRGBA(decoded)
		}
		if !unchanged {
			if action, hits, err = f.Step(time.Now(), hash, img); err != nil {
				return err
			}
		}
		if action != None {
			if action == Block { // only reachable with a real screenshot: an empty image never blocks
				raw = bytes.Clone(raw) // the window keeps it
				saveShot(f.Cfg.Name, raw)
			}
			if err := a.apply(f, action, hits, raw); err != nil {
				return err
			}
		}
	}
	if !looked { // OBS may have been closed meanwhile
		_, err := a.obs.General.GetVersion()
		return err
	}
	return nil
}

// apply blurs and mutes the delayed copy (or undoes that) and tells the UI. Caller holds a.mu.
func (a *App) apply(f *Feed, action Action, hits map[string]float32, png []byte) error {
	block := action == Block
	visible := true
	if block {
		visible = blur(a.obs, f) == nil // can't blur or mute: hide it instead
	} else if err := unblur(a.obs, f); err != nil {
		return err
	}
	if err := setVisible(a.obs, f.Cfg.Scene, f.Cfg.DelayedSource, visible); err != nil {
		return err
	}
	if f.Cfg.BlockedCard != "" {
		if err := setVisible(a.obs, f.Cfg.Scene, f.Cfg.BlockedCard, block); err != nil {
			return err
		}
	}
	if a.onBlocked != nil && block {
		a.onBlocked(Blocked{f.Cfg.Name, time.Now().Format("15:04:05"), hits, png})
	}
	return nil
}

// The blur is two of OBS's built-in scaling filters: shrink to 6x4 pixels, then stretch back.
// At 16x9 a person was still recognisable.
const shrinkFilter, stretchFilter = "Shikigami shrink", "Shikigami stretch"

func blur(obs *goobs.Client, f *Feed) error {
	src := f.Cfg.DelayedSource
	item, err := obs.SceneItems.GetSceneItemId(sceneitems.NewGetSceneItemIdParams().
		WithSceneName(f.Cfg.Scene).WithSourceName(src))
	if err != nil {
		return err
	}
	t, err := obs.SceneItems.GetSceneItemTransform(sceneitems.NewGetSceneItemTransformParams().
		WithSceneName(f.Cfg.Scene).WithSceneItemId(item.SceneItemId))
	if err != nil {
		return err
	}
	w, h := int(t.SceneItemTransform.SourceWidth), int(t.SceneItemTransform.SourceHeight)
	if w == 0 || h == 0 {
		return fmt.Errorf("%q has no size", src)
	}
	// Created per block, because OBS runs the newest filter last: a blur that ran before
	// Dynamic Delay would reach viewers as late as the clip itself.
	for _, x := range []struct{ name, res string }{{shrinkFilter, "6x4"}, {stretchFilter, fmt.Sprintf("%dx%d", w, h)}} {
		if _, err := obs.Filters.CreateSourceFilter(filters.NewCreateSourceFilterParams().
			WithSourceName(src).WithFilterName(x.name).WithFilterKind("scale_filter").
			WithFilterSettings(map[string]any{"resolution": x.res, "sampling": "bicubic"})); err != nil {
			return err
		}
	}
	m, err := obs.Inputs.GetInputMute(inputs.NewGetInputMuteParams().WithInputName(src))
	if err != nil || m.InputMuted {
		return err
	}
	if _, err := obs.Inputs.SetInputMute(inputs.NewSetInputMuteParams().WithInputName(src).WithInputMuted(true)); err != nil {
		return err
	}
	f.muted = true
	return nil
}

func unblur(obs *goobs.Client, f *Feed) error {
	for _, name := range []string{shrinkFilter, stretchFilter} {
		// Fails when there is no blur to remove, which is the normal case at startup.
		obs.Filters.RemoveSourceFilter(filters.NewRemoveSourceFilterParams().
			WithSourceName(f.Cfg.DelayedSource).WithFilterName(name))
	}
	if !f.muted { // leave a mute the streamer set alone
		return nil
	}
	if _, err := obs.Inputs.SetInputMute(inputs.NewSetInputMuteParams().
		WithInputName(f.Cfg.DelayedSource).WithInputMuted(false)); err != nil {
		return err
	}
	f.muted = false
	return nil
}

const delayKind = "dynamic_delay_filter"

// armDelay turns the Dynamic Delay filter on. It starts at zero delay every time OBS starts,
// whatever its Duration says, until its "Skip Begin" hotkey is pressed.
func armDelay(obs *goobs.Client, src string, seconds float64) error {
	list, err := obs.Filters.GetSourceFilterList(filters.NewGetSourceFilterListParams().WithSourceName(src))
	if err != nil {
		return fmt.Errorf("can't read the filters of %q: %w", src, err)
	}
	for _, x := range list.Filters {
		if x.FilterKind != delayKind || !x.FilterEnabled {
			continue
		}
		// A longer Duration would still be playing flagged frames when the blur is removed.
		if _, err := obs.Filters.SetSourceFilterSettings(filters.NewSetSourceFilterSettingsParams().
			WithSourceName(src).WithFilterName(x.FilterName).
			WithFilterSettings(map[string]any{"duration": seconds})); err != nil {
			return err
		}
		_, err := obs.General.TriggerHotkeyByName(general.NewTriggerHotkeyByNameParams().
			WithHotkeyName("skip_begin").WithContextName(src))
		return err
	}
	return fmt.Errorf("add a Dynamic Delay filter to %q in OBS, or viewers see clips before they are checked", src)
}

func saveShot(feed string, png []byte) {
	dir := filepath.Join(appDir(), "blocked")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, fmt.Sprintf("%s-%s.png", feed, time.Now().Format("20060102-150405"))), png, 0o644)
}

func setVisible(obs *goobs.Client, scene, source string, on bool) error {
	item, err := obs.SceneItems.GetSceneItemId(sceneitems.NewGetSceneItemIdParams().
		WithSceneName(scene).WithSourceName(source))
	if err != nil {
		return fmt.Errorf("%q is not in scene %q: %w", source, scene, err)
	}
	_, err = obs.SceneItems.SetSceneItemEnabled(sceneitems.NewSetSceneItemEnabledParams().
		WithSceneName(scene).WithSceneItemId(item.SceneItemId).WithSceneItemEnabled(on))
	return err
}
