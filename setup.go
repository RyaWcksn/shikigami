package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/andreykaipov/goobs"
	"github.com/andreykaipov/goobs/api/requests/filters"
	"github.com/andreykaipov/goobs/api/requests/inputs"
	"github.com/andreykaipov/goobs/api/requests/sceneitems"
	"github.com/andreykaipov/goobs/api/requests/scenes"
)

// hiddenScene holds the unchecked sources; the streamer never shows it.
const hiddenScene = "Shikigami (never show this)"

// SetupOverlay builds everything one overlay needs in OBS, saves it and returns its name. The same
// link again reuses its sources; another link for the same platform becomes "Trakteer 2" and so on.
func (a *App) SetupOverlay(platform, scene, url string) (string, error) {
	url = strings.TrimSpace(url)
	if !strings.HasPrefix(url, "https://") {
		return "", errors.New("paste the full overlay link; it starts with https://")
	}
	if scene == "" || scene == hiddenScene {
		return "", errors.New("pick the scene your viewers see")
	}
	s := a.GetSettings()
	obs, err := connect(s)
	if err != nil {
		return "", err
	}
	defer obs.Disconnect()
	if missing, err := missingPlugins(obs); err != nil {
		return "", err
	} else if len(missing) > 0 {
		return "", fmt.Errorf("install these OBS plugins first, then restart OBS: %s", strings.Join(missing, ", "))
	}

	// The same link directly in the live scene would show every clip unchecked.
	items, err := obs.SceneItems.GetSceneItemList(sceneitems.NewGetSceneItemListParams().WithSceneName(scene))
	if err != nil {
		return "", err
	}
	for _, it := range items.SceneItems {
		if it.InputKind != "browser_source" {
			continue
		}
		in, err := obs.Inputs.GetInputSettings(inputs.NewGetInputSettingsParams().WithInputName(it.SourceName))
		if err != nil {
			return "", err
		}
		if in.InputSettings["url"] == url {
			return "", fmt.Errorf("%q in scene %q already shows this link unchecked. Remove it from that scene in OBS, then try again", it.SourceName, scene)
		}
	}

	list, err := obs.Scenes.GetSceneList()
	if err != nil {
		return "", err
	}
	hidden := false
	for _, sc := range list.Scenes {
		hidden = hidden || sc.SceneName == hiddenScene
	}
	if !hidden {
		if _, err := obs.Scenes.CreateScene(scenes.NewCreateSceneParams().WithSceneName(hiddenScene)); err != nil {
			return "", err
		}
	}

	name := platform
	for n := 2; ; n++ {
		i := slices.IndexFunc(s.Feeds, func(f FeedConfig) bool { return f.Name == name })
		if i < 0 {
			break
		}
		in, err := obs.Inputs.GetInputSettings(inputs.NewGetInputSettingsParams().WithInputName(s.Feeds[i].RawSource))
		if err != nil || in.InputSettings["url"] == url { // deleted in OBS, or the same link
			break
		}
		name = fmt.Sprintf("%s %d", platform, n)
	}
	raw, delayed := name+" Media RAW", name+" Media DELAYED"
	if err := ensureInput(obs, hiddenScene, raw, "browser_source", map[string]any{"url": url, "width": 1280, "height": 720,
		"reroute_audio": true, "shutdown": false, "restart_when_active": false}); err != nil {
		return "", err
	}
	if _, err := obs.Inputs.SetInputMute(inputs.NewSetInputMuteParams().WithInputName(raw).WithInputMuted(true)); err != nil {
		return "", err
	}
	if err := ensureInput(obs, scene, delayed, "source-clone", map[string]any{"clone": raw, "audio": true}); err != nil {
		return "", err
	}
	if _, err := obs.Inputs.SetInputAudioSyncOffset(inputs.NewSetInputAudioSyncOffsetParams().
		WithInputName(delayed).WithInputAudioSyncOffset(s.Delay * 1000)); err != nil {
		return "", err
	}
	fl, err := obs.Filters.GetSourceFilterList(filters.NewGetSourceFilterListParams().WithSourceName(delayed))
	if err != nil {
		return "", err
	}
	hasDelay := false
	for _, f := range fl.Filters {
		hasDelay = hasDelay || f.FilterKind == delayKind
	}
	if !hasDelay {
		if _, err := obs.Filters.CreateSourceFilter(filters.NewCreateSourceFilterParams().WithSourceName(delayed).
			WithFilterName("Dynamic Delay").WithFilterKind(delayKind).
			WithFilterSettings(map[string]any{"duration": s.Delay})); err != nil {
			return "", err
		}
	}

	fc := FeedConfig{Name: name, Scene: scene, RawSource: raw, DelayedSource: delayed}
	if i := slices.IndexFunc(s.Feeds, func(f FeedConfig) bool { return f.Name == name }); i >= 0 {
		fc.BlockedCard = s.Feeds[i].BlockedCard
		s.Feeds = slices.Clone(s.Feeds)
		s.Feeds[i] = fc
	} else {
		s.Feeds = append(slices.Clone(s.Feeds), fc)
	}
	s.remember(platform, url)
	return name, a.SaveSettings(s)
}

// RemoveOverlay forgets an overlay and deletes the OBS sources SetupOverlay made for it, so no
// unchecked copy stays on stream. Sources the streamer made by hand are left alone.
func (a *App) RemoveOverlay(name string) error {
	s := a.GetSettings()
	i := slices.IndexFunc(s.Feeds, func(f FeedConfig) bool { return f.Name == name })
	if i < 0 {
		return fmt.Errorf("no overlay named %q", name)
	}
	if a.IsRunning() {
		return errors.New("stop protection first")
	}
	obs, err := connect(s)
	if err != nil {
		return err
	}
	defer obs.Disconnect()
	f := s.Feeds[i]
	if in, err := obs.Inputs.GetInputSettings(inputs.NewGetInputSettingsParams().WithInputName(f.RawSource)); err == nil {
		if url, _ := in.InputSettings["url"].(string); url != "" {
			s.remember(strings.Fields(name)[0], url) // "Trakteer 2" is Trakteer
		}
	}
	if item, err := obs.SceneItems.GetSceneItemId(sceneitems.NewGetSceneItemIdParams().
		WithSceneName(hiddenScene).WithSourceName(f.RawSource)); err == nil {
		for _, src := range []string{f.DelayedSource, f.RawSource} {
			if _, err := obs.Inputs.GetInputSettings(inputs.NewGetInputSettingsParams().WithInputName(src)); err != nil {
				continue // the streamer already deleted it
			}
			if _, err := obs.Inputs.RemoveInput(inputs.NewRemoveInputParams().WithInputName(src)); err != nil {
				return err
			}
		}
		// OBS drops a deleted source from a scene only when it draws that scene, and this one is
		// never drawn. An error here means the item is already gone.
		obs.SceneItems.RemoveSceneItem(sceneitems.NewRemoveSceneItemParams().
			WithSceneName(hiddenScene).WithSceneItemId(item.SceneItemId))
	}
	s.Feeds = slices.Delete(slices.Clone(s.Feeds), i, i+1)
	return a.SaveSettings(s)
}

func (s *Settings) remember(platform, url string) {
	links := map[string]string{platform: url}
	for p, u := range s.Links {
		if p != platform {
			links[p] = u
		}
	}
	s.Links = links
}

// ensureInput creates the source, or updates it and puts it in the scene when it already exists.
func ensureInput(obs *goobs.Client, scene, name, kind string, settings map[string]any) error {
	list, err := obs.Inputs.GetInputList(inputs.NewGetInputListParams())
	if err != nil {
		return err
	}
	for _, in := range list.Inputs {
		if in.InputName != name {
			continue
		}
		if in.InputKind != kind {
			return fmt.Errorf("OBS already has a different source named %q. Rename it, then try again", name)
		}
		if _, err := obs.Inputs.SetInputSettings(inputs.NewSetInputSettingsParams().WithInputName(name).WithInputSettings(settings)); err != nil {
			return err
		}
		if _, err := obs.SceneItems.GetSceneItemId(sceneitems.NewGetSceneItemIdParams().WithSceneName(scene).WithSourceName(name)); err == nil {
			return nil
		}
		_, err := obs.SceneItems.CreateSceneItem(sceneitems.NewCreateSceneItemParams().WithSceneName(scene).WithSourceName(name))
		return err
	}
	_, err = obs.Inputs.CreateInput(inputs.NewCreateInputParams().WithSceneName(scene).WithInputName(name).
		WithInputKind(kind).WithInputSettings(settings))
	return err
}

func missingPlugins(obs *goobs.Client) ([]string, error) {
	in, err := obs.Inputs.GetInputKindList(inputs.NewGetInputKindListParams())
	if err != nil {
		return nil, err
	}
	fl, err := obs.Filters.GetSourceFilterKindList()
	if err != nil {
		return nil, err
	}
	missing := []string{}
	if !slices.Contains(in.InputKinds, "source-clone") {
		missing = append(missing, "Source Clone")
	}
	if !slices.Contains(fl.SourceFilterKinds, delayKind) {
		missing = append(missing, "Dynamic Delay")
	}
	return missing, nil
}
